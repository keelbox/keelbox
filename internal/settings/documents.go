package settings

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/engine"
)

var (
	backupName = regexp.MustCompile(`\.keelbox-[A-Za-z0-9_.-]+\.bak$`)
	reference  = regexp.MustCompile("(^|[\\s(`])((?:@~?/|~/|/|@)(?:[A-Za-z0-9_./-]|\\\\ )+)")
)

// importRef tells an import from a package such as @types/node, a person
// and an import alias such as @/components.
func importRef(ref string) bool {
	switch p := ref[1:]; {
	case strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "/home/") || strings.HasPrefix(p, "/Users/") || strings.HasPrefix(p, ".") && strings.Contains(p, "/"):
		return true
	default:
		return strings.Contains(p, "/") && slices.Contains([]string{".md", ".mdx", ".markdown", ".txt", ".rst"}, path.Ext(p))
	}
}

func BackupName(base string) bool { return backupName.MatchString(base) }

func (in *Inventory) document(i Item, s string, box bool) {
	rel := i.Path
	refuse := func(reason string) {
		in.Versions[rel] = Blocked
		in.skip(rel, reason)
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if i.Kind == "instructions" && box {
		_, body, _, found := (engine.Block{ID: "settings"}).Split(s)
		if !found {
			if strings.Contains(s, "# >>> keelbox settings >>>") || strings.Contains(s, "# <<< keelbox settings <<<") {
				refuse("the settings block is incomplete")
				return
			}
			in.add(i)
			return
		}
		s = body
	}
	if strings.HasSuffix(rel, ".toml") {
		if why := TextProblem(s); why != "" {
			refuse(why)
			return
		}
		if !subagentTOML(s) {
			refuse("the subagent has unsupported fields or values")
			return
		}
	} else if why := MarkdownProblem(s, i.Kind == "subagent"); why != "" {
		refuse(why)
		return
	}
	if why := TextProblem(s); why != "" {
		// Only an individual choice can send the file. Do not put the text in
		// inventories, diagnostics or diffs, including when reading on the box.
		i.Review = true
		i.Locked = box
		i.warn("~/" + rel + " " + why + ". Review the file before selecting it.")
	} else {
		i.Value = documentValue(i, s)
		if mac.MatchString(s) {
			i.warn("A macOS path may be missing on the box.")
		}
		if !box {
			for _, m := range reference.FindAllStringSubmatch(s, -1) {
				ref := strings.ReplaceAll(strings.TrimRight(m[2], "."), `\ `, " ")
				if strings.HasPrefix(ref, "/") && !strings.HasPrefix(ref, in.Home+"/") && !strings.HasPrefix(ref, "/home/") && !strings.HasPrefix(ref, "/Users/") {
					continue
				}
				if strings.HasPrefix(ref, "@") && (m[1] == "`" || !importRef(ref)) {
					continue
				}
				if !slices.Contains(i.Paths, ref) && !suspect(strings.TrimPrefix(ref, in.Home+"/")) {
					i.Paths = append(i.Paths, ref)
				}
			}
		}
	}
	in.add(i)
}

func subagentTOML(s string) bool {
	d, err := parseTOML(s)
	if err != nil || !clean(s) || len(d.spans) != len(d.root) || str(d.root, "name") == "" || str(d.root, "description") == "" || str(d.root, "developer_instructions") == "" {
		return false
	}
	for k, v := range d.root {
		switch k {
		case "name", "description", "developer_instructions":
			if !clean(str(d.root, k)) {
				return false
			}
		default:
			if !preference("codex", k, v) {
				return false
			}
		}
	}
	return true
}

func documentValue(i Item, s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if i.Kind == "instructions" {
		s = strings.TrimRight(s, "\n") + "\n"
	}
	return s
}

// Resolve reads a flagged document only after consent, checking it is the
// same file the user reviewed. Never render the result on the terminal.
func (in Inventory) Resolve(i Item) (Item, error) {
	if i.Review {
		s, v := read(in.Home, i.Path, false)
		if v == "" || v == Blocked || v != in.Versions[i.Path] {
			return Item{}, errUnsupported
		}
		i.Value = documentValue(i, s)
	}
	return i, nil
}

// A home import can create a document. It cannot replace an existing
// file or write a dotfile, executable or configuration file.
func importPath(rel string) bool {
	if rel == instructions || rel == agents || PrivateFile(path.Base(rel)) || BackupName(rel) {
		return false
	}
	switch path.Ext(rel) {
	case "", ".md", ".txt":
	default:
		return false
	}
	for n, part := range strings.Split(rel, "/") {
		if n == 0 && part == ".claude" && path.Dir(rel) == ".claude" && path.Ext(rel) == ".md" {
			continue
		}
		if !name(strings.ReplaceAll(part, " ", "-")) || privateFile.MatchString(part) {
			return false
		}
	}
	return true
}

func (in *Inventory) imports() {
	i := in.Items["claude:instructions"]
	for _, ref := range i.Paths {
		rel, ok := strings.CutPrefix(ref, "@~/")
		if !ok || rel == instructions {
			continue
		}
		if !importPath(rel) {
			in.skip(rel, "this import is outside the supported document paths")
			continue
		}
		s, v := read(in.Home, rel, false)
		switch v {
		case "":
			in.skip(rel, "the import is missing")
		case Blocked:
			in.skip(rel, s)
		default:
			in.Versions[rel] = v
			in.document(Item{Tool: "claude", Kind: "import", Name: rel, Path: rel}, s, false)
		}
	}
}
