// Package settings selects portable agent settings on each end of an SSH
// connection. The inventories omit flagged text and credential values.
package settings

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/plain"
)

const (
	claude       = ".claude/settings.json"
	global       = ".claude.json"
	codex        = ".codex/config.toml"
	agents       = ".codex/AGENTS.md"
	instructions = ".claude/CLAUDE.md"
	markets      = ".claude/plugins/known_marketplaces.json"
	plugins      = ".claude/plugins/installed_plugins.json"
	Blocked      = "-"
	Primer       = "primer"
)

type Item struct {
	Tool, Kind, Name, Path string
	Value                  string // Only the selected field or file, after filtering.
	Command                string
	Needs, Notes, Paths    []string
	Review                 bool
	Version                string // Expected version of an individual ~/.claude.json server.
	Locked                 bool
}

func (i Item) ID() string  { return strings.TrimSuffix(i.Tool+":"+i.Kind+":"+i.Name, ":") }
func (i Item) Code() bool  { return i.Kind == "plugin" || i.Kind == "marketplace" }
func (i Item) Plain() bool { return !i.Review && !i.Code() && i.Kind != "mcp" && i.Kind != "import" }

type Inventory struct {
	Home     string
	Items    map[string]Item
	Versions map[string]string
	Skipped  []string
}

var folders = map[string]string{
	".claude/commands": "command", ".claude/agents": "subagent",
	".codex/prompts": "command", ".codex/agents": "subagent",
}

func sorted[T any](m map[string]T) []string { return slices.Sorted(maps.Keys(m)) }
func str(m object, key string) string       { s, _ := m[key].(string); return s }
func obj(m object, key string) object       { o, _ := m[key].(object); return o }

func fileItem(rel string) (Item, bool) {
	i := Item{Tool: "claude", Path: rel}
	if strings.HasPrefix(rel, ".codex/") {
		i.Tool = "codex"
	}
	if rel == instructions || rel == agents {
		i.Kind = "instructions"
		return i, true
	}
	for dir, kind := range folders {
		sub, ok := strings.CutPrefix(rel, dir+"/")
		if !ok {
			continue
		}
		ext := ".md"
		if dir == ".codex/agents" {
			ext = ".toml"
		}
		if PrivateFile(path.Base(sub)) || !strings.HasSuffix(sub, ext) || i.Tool == "codex" && strings.Contains(sub, "/") {
			break
		}
		i.Kind, i.Name = kind, strings.TrimSuffix(sub, ext)
		for _, part := range strings.Split(i.Name, "/") {
			if !name(part) || privateFile.MatchString(part) || strings.HasPrefix(part, "id_") {
				return i, false
			}
		}
		return i, true
	}
	return i, false
}

func serverVersion(v any) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(encode(v)))) }

var primerPath = modules.PrimerPath

// Refuse links (including linked parent directories), hard links and
// special files before opening anything. Only the box's known primer link
// gets special handling, and we never read through it.
func read(home, rel string, box bool) (string, string) {
	p := home
	for _, part := range strings.Split(rel, "/") {
		p = filepath.Join(p, part)
		st, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return "", ""
		}
		if err != nil {
			return "it could not be read", Blocked
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			if box && rel == agents && p == filepath.Join(home, agents) {
				if dest, _ := os.Readlink(p); dest == primerPath {
					return "", Primer
				}
			}
			return "it is a link or under a linked directory", Blocked
		}
		if p != filepath.Join(home, rel) {
			if !st.IsDir() {
				return "it could not be read", Blocked
			}
			continue
		}
		if !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
			return "it is a hard link or special file", Blocked
		}
	}
	limit := int64(1 << 20)
	if rel == global {
		limit = 16 << 20
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "it could not be read", Blocked
	}
	defer f.Close()
	buf, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(buf)) > limit {
		return fmt.Sprintf("it exceeds %d MiB", limit>>20), Blocked
	}
	if err != nil {
		return "it could not be read", Blocked
	}
	return string(buf), fmt.Sprintf("%x", sha256.Sum256(buf))
}

func Read(home, dest string, box bool) Inventory {
	in := Inventory{Home: home, Items: map[string]Item{}, Versions: map[string]string{}}
	paths := []string{instructions, agents, claude, global, codex, markets, plugins}
	for _, dir := range sorted(folders) {
		parent, err := os.Lstat(filepath.Join(home, path.Dir(dir)))
		if err != nil || !parent.IsDir() {
			continue
		}
		_ = filepath.WalkDir(filepath.Join(home, dir), func(p string, e fs.DirEntry, err error) error {
			rel, _ := filepath.Rel(home, p)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					in.skip(rel, "it could not be read")
				}
				return nil
			}
			if e.IsDir() {
				return nil
			}
			if BackupName(e.Name()) {
				return nil
			}
			if _, ok := fileItem(rel); ok {
				paths = append(paths, rel)
			} else {
				why := "it has an unsupported name or file type"
				if PrivateFile(e.Name()) {
					why = "its name may indicate credentials"
				}
				in.skip(rel, why)
			}
			return nil
		})
	}
	for _, rel := range paths {
		s, version := read(home, rel, box)
		if version == "" {
			continue
		}
		in.Versions[rel] = version
		if version == Primer {
			i, _ := fileItem(rel)
			in.add(i)
			continue
		}
		if version == Blocked {
			in.skip(rel, s)
			continue
		}
		if i, ok := fileItem(rel); ok {
			in.document(i, s, box)
			continue
		}
		if !in.collect(rel, s, dest, box) {
			in.Versions[rel] = Blocked
			in.skip(rel, "its configuration is malformed or unsupported")
		}
	}
	if !box {
		in.imports()
	}
	return in
}

func (in *Inventory) skip(rel, why string) {
	if WithholdName(rel) {
		rel = "[key-like name withheld]"
	}
	in.Skipped = append(in.Skipped, "Left out ~/"+plain.Line(rel)+" because "+why+".")
}

func (in *Inventory) add(i Item) { in.Items[i.ID()] = i }

func (in *Inventory) collect(rel, s, dest string, box bool) bool {
	var root object
	tool := "claude"
	if rel == codex {
		tool = "codex"
		d, err := parseTOML(s)
		if err != nil {
			return false
		}
		root = d.root
	} else if json.Unmarshal([]byte(s), &root) != nil || root == nil {
		return false
	}
	if rel == claude || rel == codex {
		for _, k := range preferences[tool] {
			v, present := root[k]
			if !present {
				continue
			}
			if preference(tool, k, v) {
				in.add(Item{Tool: tool, Kind: "preference", Name: k, Path: rel, Value: encode(v)})
			} else {
				in.skip(rel, "the preference "+k+" is unsupported")
				if box {
					in.add(Item{Tool: tool, Kind: "preference", Name: k, Path: rel, Locked: true})
				}
			}
		}
	}
	if rel == global || rel == codex {
		key := "mcpServers"
		if rel == codex {
			key = "mcp_servers"
		}
		m := obj(root, key)
		if _, present := root[key]; present && m == nil {
			return false
		}
		for _, k := range sorted(m) {
			if !name(k) {
				in.skip(rel, "a server name is invalid or key-like")
				continue
			}
			i := Item{Tool: tool, Kind: "mcp", Name: k, Path: rel}
			if !i.server(obj(m, k), in.Home, dest) {
				in.skip(rel, "the MCP server "+k+" is unsupported")
				if !box {
					continue
				}
				i.Locked = true
			}
			// Do not discard box-only options or replace a filled-in value.
			if box && encode(m[k]) != i.Value {
				i.Locked = true
			} else if box && rel == global {
				i.Version = serverVersion(m[k])
			}
			in.add(i)
		}
	}
	in.extensions(rel, tool, root)
	return true
}

func (in *Inventory) extensions(rel, tool string, root object) {
	var enabled, known object
	switch rel {
	case claude:
		enabled, known = obj(root, "enabledPlugins"), obj(root, "extraKnownMarketplaces")
	case markets:
		known = root
	case plugins:
		enabled = obj(root, "plugins")
	case codex:
		enabled, known = obj(root, "plugins"), obj(root, "marketplaces")
	}
	for _, k := range sorted(known) {
		if !name(k) {
			in.skip(rel, "a marketplace name is invalid or key-like")
			continue
		}
		entry := obj(known, k)
		source := str(entry, "source")
		if tool == "claude" {
			src := obj(entry, "source")
			switch str(src, "source") {
			case "github":
				source = str(src, "repo")
			case "git", "url":
				source = str(src, "url")
			}
			entry = src
		}
		i := Item{Tool: tool, Kind: "marketplace", Name: k, Path: rel}
		owner, repo, _ := strings.Cut(source, "/")
		if (name(owner) && name(repo) || strings.HasPrefix(source, "https://") && i.endpoint(source, "") != "") &&
			entry["ref"] == nil && entry["sha"] == nil && entry["sparse_paths"] == nil && entry["source_type"] != "local" {
			i.Value = source
		} else {
			i.Locked = true
			i.warn("The marketplace source is private, local, pinned or unknown. Add it yourself on the box.")
		}
		if old, exists := in.Items[i.ID()]; exists && (old.Locked || old.Value != i.Value) {
			i.Locked = true
			i.warn("Check the conflicting marketplace sources.")
		}
		in.add(i)
	}
	for _, k := range sorted(enabled) {
		if rel == plugins {
			user := false
			entries, _ := enabled[k].([]any)
			for _, v := range entries {
				if m, _ := v.(object); str(m, "scope") == "user" {
					user = true
				}
			}
			if !user {
				continue
			}
		}
		plugin, market, _ := strings.Cut(k, "@")
		if !name(plugin) || !name(market) {
			in.skip(rel, "a plugin name is invalid or key-like")
			continue
		}
		i := Item{Tool: tool, Kind: "plugin", Name: k, Path: rel, Value: k}
		if _, exists := in.Items[i.ID()]; exists && rel == plugins {
			continue
		}
		if rel == claude && enabled[k] != true || rel == codex && obj(enabled, k)["enabled"] != true {
			i.Locked = true
			i.warn("This plugin is disabled.")
		}
		in.add(i)
	}
}
