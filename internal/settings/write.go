package settings

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/modules"
)

// Change is one file, sent on stdin after the preview. The expected
// version is empty for a new file. Backup names are never reused.
type Change struct {
	Path, Version, Suffix string
	Items                 []Item
}

// ErrNotWritten is a failure that left the file as it was.
var ErrNotWritten = errors.New("nothing was written")

func (c Change) Write(home string) error {
	return outcome(home, c.Path, func() error { return c.write(home, read) })
}

// outcome compares the file before and after a failed write. An error can
// also come after the new file is in place, when the disk does not confirm.
func outcome(home, rel string, write func() error) error {
	_, before := read(home, rel, true)
	err := write()
	if err == nil {
		return nil
	}
	if _, after := read(home, rel, true); after == before {
		return errors.Join(ErrNotWritten, err)
	}
	return err
}

func (c Change) write(home string, load func(string, string, bool) (string, string)) error {
	if !nameRE.MatchString(c.Suffix) || len(c.Items) == 0 {
		return errUnsupported
	}
	_, file := fileItem(c.Path)
	newImport := c.Version == "" && len(c.Items) == 1 && c.Items[0].Kind == "import" && importPath(c.Path)
	if !file && c.Path != claude && c.Path != global && c.Path != codex && !newImport {
		return errUnsupported
	}
	old, version := load(home, c.Path, true)
	if version == Blocked {
		return errUnsupported
	}
	if version != c.Version && (c.Path != global || c.Version == "" || version == "" || !c.sameServers(old)) {
		return errUnsupported
	}
	next := old
	if version == Primer {
		b, err := os.ReadFile(primerPath)
		if err != nil {
			return err
		}
		next = modules.PrimerBlock(string(b)).Render("")
	}
	for _, i := range c.Items {
		var err error
		next, err = merge(c.Path, next, i)
		if err != nil {
			return err
		}
	}
	if next == old {
		return nil
	}
	dest := filepath.Join(home, c.Path)
	if version == "" {
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		return durable.CreateFile(dest, []byte(next), 0o600)
	}
	backup := dest + ".keelbox-" + c.Suffix + ".bak"
	if version == Primer {
		if err := os.Symlink(primerPath, backup); err != nil {
			return err
		}
	} else if err := durable.CreateFile(backup, []byte(old), 0o600); err != nil {
		return err
	}
	// A running CLI may have changed its settings since the preview.
	if _, now := load(home, c.Path, true); now != version {
		return errUnsupported
	}
	return durable.WriteFile(dest, []byte(next), 0o600)
}

// Claude updates unrelated account and project fields frequently. The
// backup and final recheck still cover the exact bytes we merge into.
func (c Change) sameServers(old string) bool {
	var root object
	if json.Unmarshal([]byte(old), &root) != nil || root == nil {
		return false
	}
	servers := obj(root, "mcpServers")
	if _, ok := root["mcpServers"]; ok && servers == nil {
		return false
	}
	for _, i := range c.Items {
		v, ok := servers[i.Name]
		if ok && serverVersion(v) != i.Version || !ok && i.Version != "" {
			return false
		}
	}
	return true
}

func merge(rel, s string, i Item) (string, error) {
	switch rel {
	case instructions, agents:
		return (engine.Block{ID: "settings", Content: i.Value}).Render(s), nil
	case global, claude, codex:
		if !name(i.Name) || !json.Valid([]byte(i.Value)) {
			return "", errUnsupported
		}
		switch rel {
		case global:
			return setJSON(s, "mcpServers", i.Name, i.Value)
		case claude:
			return setJSON(s, "", i.Name, i.Value)
		default:
			d, err := parseTOML(s)
			if err != nil {
				return "", err
			}
			out, err := d.edit(s, i)
			if err != nil {
				return "", err
			}
			_, err = parseTOML(out)
			return out, err
		}
	default:
		return i.Value, nil
	}
}

// Replace one JSON value in place. In particular, do not decode and
// re-encode unrelated account data, numbers, permissions or hooks.
func setJSON(s, parent, key, value string) (string, error) {
	if s == "" {
		s = "{}"
	}
	if !json.Valid([]byte(s)) {
		return "", errUnsupported
	}
	d := json.NewDecoder(strings.NewReader(s))
	if t, _ := d.Token(); t != json.Delim('{') {
		return "", errUnsupported
	}
	want := key
	if parent != "" {
		want = parent
	}
	comma := ""
	var from, to int64
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return "", errUnsupported
		}
		var raw json.RawMessage
		if err = d.Decode(&raw); err != nil {
			return "", err
		}
		if k == want {
			if to != 0 {
				return "", errUnsupported
			}
			to = d.InputOffset()
			from = to - int64(len(raw))
		}
		comma = ","
	}
	if parent != "" {
		var err error
		value, err = setJSON(s[from:to], "", key, value)
		if err != nil {
			return "", err
		}
	}
	if to == 0 {
		from = d.InputOffset()
		to = from
		value = comma + "\n  " + encode(want) + ": " + value + "\n"
	}
	return s[:from] + value + s[to:], nil
}
