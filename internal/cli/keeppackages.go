package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/installs"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/ui"
)

// keepPackages is the end of an apply that named packages installed for
// the agent and missing from the config (a keep record): it says which,
// and with p, at a terminal, offers to add them to host.packages in the
// config at path. Without one (p nil), or when the file cannot be edited
// that way, it prints the YAML that keeps them. The box already has them,
// so nothing needs applying after.
func keepPackages(cfg *config.Config, path string, names []string, st ui.Style, p *prompt.Prompter, out io.Writer) {
	var pkgs []string
	for _, n := range names {
		if installs.ValidName(n) && !slices.Contains(cfg.Host.Packages, n) && !slices.Contains(pkgs, n) {
			pkgs = append(pkgs, n)
		}
	}
	if len(pkgs) == 0 {
		return
	}
	fmt.Fprintln(out)
	packagesNote(out, st, cfg, pkgs)
	shown := displayPath(path)
	if path != "" && p != nil {
		ok, err := p.Confirm("Add them to "+cfg.Box+"'s config?", true)
		if err == nil && !ok {
			say(out, st, st.Dim("-"), "left out of the config; keelbox status "+cfg.Box+" lists them")
			return
		}
		if err == nil {
			if err = addPackagesToConfig(path, pkgs); err == nil {
				say(out, st, st.Tick(), "added to host.packages in "+shown+". The box already has them.")
				return
			}
			say(out, st, st.Bang(), "could not edit "+shown+" ("+err.Error()+"); add them by hand")
		}
	}
	fmt.Fprintf(out, "To keep them, %s's config should read:\n", cfg.Box)
	fmt.Fprint(out, packagesHint(cfg, pkgs, "    "))
}

// displayPath is path with the home directory written as ~.
func displayPath(path string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rest, ok := strings.CutPrefix(path, home+string(os.PathSeparator)); ok {
			return "~/" + rest
		}
	}
	return path
}

// addPackagesToConfig adds pkgs to host.packages in the config at path,
// keeping every other byte of the file. The edited text must parse and
// list every package the file listed and the new ones before anything is
// written; it then replaces the file in one rename, beside the file a
// symlink points to, synced first, with the file's mode and owner.
func addPackagesToConfig(path string, pkgs []string) error {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return err
	}
	before, err := config.Parse(data, real)
	if err != nil {
		return err
	}
	out, err := addPackageLines(string(data), pkgs)
	if err != nil {
		return err
	}
	next, err := config.Parse([]byte(out), real)
	if err != nil {
		return err
	}
	for _, p := range append(slices.Clone(before.Host.Packages), pkgs...) {
		if !slices.Contains(next.Host.Packages, p) {
			return errors.New("the edited file would not list " + p)
		}
	}
	fi, err := os.Stat(real)
	if err != nil {
		return err
	}
	return replaceFile(real, []byte(out), fi)
}

// replaceFile writes data to a new file beside path, with the mode and,
// where this process may, the owner of fi, syncs it and renames it over
// path, so a crash leaves the old file or the new one.
func replaceFile(path string, data []byte, fi os.FileInfo) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = tmp.Chmod(fi.Mode().Perm())
	if err == nil {
		keepOwner(tmp, fi)
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

var (
	// hostLine is the top-level host key, with nothing but a comment after it.
	hostLine = regexp.MustCompile(`^host:[ \t]*(#.*)?$`)
	// packagesLine is host's packages key: m[1] its indent, m[2] the rest.
	packagesLine = regexp.MustCompile(`^([ \t]+)packages:(.*)$`)
	// packagesFlow is a one-line list after the key: m[1] the items, m[2]
	// what follows the closing bracket.
	packagesFlow = regexp.MustCompile(`^[ \t]*\[([^\]#]*)\](.*)$`)
	// packagesExample is the commented example keelbox init writes:
	// m[1] its indent, m[2] its trailing comment.
	packagesExample = regexp.MustCompile(`^([ \t]+)#[ \t]*packages:[^#]*(#.*)?$`)
	listItem        = regexp.MustCompile(`^([ \t]+)-[ \t]`)
)

// addPackageLines adds pkgs to host.packages in a config's text: to a
// one-line list, as more items of a list written out in lines, as the
// key itself in place of the commented example keelbox writes, or as a new
// key under host, or a new host at the end of the file.
func addPackageLines(doc string, pkgs []string) (string, error) {
	// Added lines end as the file's do; a last line without an end gets
	// one, so nothing is joined onto it.
	eol := "\n"
	if strings.Contains(doc, "\r\n") {
		eol = "\r\n"
	}
	if doc != "" && !strings.HasSuffix(doc, "\n") {
		doc += eol
	}
	lines := strings.SplitAfter(doc, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	trim := func(i int) string { return strings.TrimRight(lines[i], "\r\n") }
	blank := func(s string) bool { t := strings.TrimSpace(s); return t == "" || strings.HasPrefix(t, "#") }
	block := func(items []string, indent string) string {
		var b strings.Builder
		for _, p := range items {
			b.WriteString(indent + "- " + p + eol)
		}
		return b.String()
	}

	host := -1
	for i := range lines {
		if hostLine.MatchString(trim(i)) {
			host = i
			break
		}
	}
	if host < 0 {
		if slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "host:") }) {
			return "", errors.New("host is not written as a block of keys")
		}
		return strings.Join(lines, "") + "host:" + eol + "  packages:" + eol + block(pkgs, "    "), nil
	}
	// host's block: the lines after it up to the next one at column 0.
	end := len(lines)
	indent := ""
	for i := host + 1; i < len(lines); i++ {
		l := trim(i)
		if strings.TrimSpace(l) == "" {
			continue
		}
		if l[0] != ' ' && l[0] != '\t' {
			if !strings.HasPrefix(l, "#") {
				end = i
				break
			}
			continue
		}
		if indent == "" && !blank(l) {
			indent = l[:len(l)-len(strings.TrimLeft(l, " \t"))]
		}
	}
	if indent == "" {
		indent = "  "
	}
	join := func(before []string, add string, after []string) string {
		return strings.Join(before, "") + add + strings.Join(after, "")
	}
	for i := host + 1; i < end; i++ {
		m := packagesLine.FindStringSubmatch(trim(i))
		if m == nil || m[1] != indent {
			continue
		}
		rest := m[2]
		if f := packagesFlow.FindStringSubmatch(rest); f != nil {
			items := strings.TrimSpace(f[1])
			for _, p := range pkgs {
				if items != "" {
					items += ", "
				}
				items += p
			}
			nl := lines[i][len(trim(i)):]
			lines[i] = m[1] + "packages: [" + items + "]" + f[2] + nl
			return strings.Join(lines, ""), nil
		}
		if !blank(rest) {
			return "", errors.New("host.packages is not written as a list")
		}
		// A list in lines: add after its last item.
		last, itemIndent := i, ""
		for j := i + 1; j < end; j++ {
			l := trim(j)
			if blank(l) {
				continue
			}
			im := listItem.FindStringSubmatch(l)
			if im == nil || len(im[1]) < len(indent) {
				break
			}
			last, itemIndent = j, im[1]
		}
		if itemIndent == "" {
			itemIndent = indent + "  "
		}
		return join(lines[:last+1], block(pkgs, itemIndent), lines[last+1:]), nil
	}
	for i := host + 1; i < end; i++ {
		if m := packagesExample.FindStringSubmatch(trim(i)); m != nil && m[1] == indent {
			key := indent + "packages:"
			if m[2] != "" {
				key += strings.Repeat(" ", max(1, len(trim(i))-len(m[2])-len(key))) + m[2]
			}
			return join(lines[:i], key+eol+block(pkgs, indent+"  "), lines[i+1:]), nil
		}
	}
	return join(lines[:host+1], indent+"packages:"+eol+block(pkgs, indent+"  "), lines[host+1:]), nil
}
