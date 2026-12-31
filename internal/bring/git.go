// Package bring copies one project from a laptop to a new directory on a box.
// The only Git objects sent are those reachable from HEAD or the index.
package bring

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Never inherit the caller's index, common directory, tracing, lazy fetch
// or replacement refs. Never relay diagnostics: they can quote credentials.
type git struct {
	ctx context.Context
	dir string
	env []string
	// Diagnostics, only for the caller to classify. Never print them.
	diagnostics io.Writer
}

func (g git) run(in io.Reader, out io.Writer, args ...string) error {
	opts := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
		"-c", "core.untrackedCache=false",
		"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "color.ui=false"}
	if args[0] != "config" {
		opts = append(opts, "-c", "core.autocrlf=false")
	}
	env := []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C.UTF-8", "LANGUAGE=",
		"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0", "GIT_NO_REPLACE_OBJECTS=1"}
	switch args[0] {
	case "config", "check-ignore", "check-attr":
		// These read-only queries must agree on the user's attributes,
		// excludes and filter commands. None applies a filter. check-ignore
		// rejects literal pathspec magic, so each input starts with ./.
		for _, v := range os.Environ() {
			if strings.HasPrefix(v, "HOME=") || strings.HasPrefix(v, "XDG_CONFIG_HOME=") ||
				strings.HasPrefix(v, "GIT_CONFIG_") || strings.HasPrefix(v, "GIT_ATTR_NOSYSTEM=") {
				env = append(env, v)
			}
		}
	default:
		env = append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_LITERAL_PATHSPECS=1")
	}
	c := exec.CommandContext(g.ctx, "git", append(opts, args...)...)
	c.Dir, c.Env, c.Stdin, c.Stdout, c.Stderr = g.dir, append(env, g.env...), in, out, g.diagnostics
	if err := c.Run(); err != nil {
		return fmt.Errorf("git %s failed: %w", args[0], err)
	}
	return nil
}

func (g git) read(args ...string) (string, error) {
	var out strings.Builder
	err := g.run(nil, &out, args...)
	return strings.TrimSuffix(out.String(), "\n"), err
}

func exitOne(err error) bool {
	var e *exec.ExitError
	return errors.As(err, &e) && e.ExitCode() == 1
}

func (g git) init(format string) error {
	return g.run(nil, nil, "init", "-q", "--template=", "--initial-branch=main", "--object-format="+format)
}

func (s *snapshot) checkState(g git) error {
	dir, err := g.read("rev-parse", "--absolute-git-dir")
	if err != nil {
		if fi, statErr := os.Lstat(filepath.Join(g.dir, ".git")); statErr == nil && fi.Mode().IsRegular() {
			return fmt.Errorf("cannot find this worktree's Git directory. From the main checkout run git worktree repair %q", g.dir)
		}
		return err
	}
	if rel, err := filepath.Rel(g.dir, dir); err != nil || !filepath.IsLocal(rel) {
		s.GitDir = dir
	}
	for _, op := range []struct{ file, fix string }{
		{"rebase-merge", "git rebase --continue"}, {"rebase-apply", "git rebase --continue"},
		{"MERGE_HEAD", "git merge --continue"}, {"BISECT_START", "git bisect reset"},
		{"BISECT_LOG", "git bisect reset"}, {"CHERRY_PICK_HEAD", "git cherry-pick --continue"},
		{"REVERT_HEAD", "git revert --continue"},
	} {
		if _, err := os.Lstat(filepath.Join(dir, op.file)); err == nil {
			return fmt.Errorf("unfinished operation (%s). Resolve any conflicts and finish with %s", op.file, op.fix)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	shallow, err := g.read("rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if shallow != "false" {
		return errors.New("a shallow clone lacks history. Run git fetch --unshallow")
	}
	return nil
}

type entry struct {
	Mode, ID, Path string
	Intent         bool
	protect        string // Local index hints only. The receiver builds a normal index.
}

// Diff against an empty tree to list every staged path except intent-to-add.
// This also works for a tracked file removed and then added with -N.
func (g git) index() ([]entry, []string, error) {
	raw, err := g.read("ls-files", "-v", "--stage", "-z")
	if err != nil {
		return nil, nil, err
	}
	empty, err := g.read("hash-object", "-t", "tree", "--stdin")
	if err != nil {
		return nil, nil, err
	}
	diff := []string{"diff", "--cached", "--ita-invisible-in-index", "--no-ext-diff", "--no-textconv", "-U3",
		"--src-prefix=a/", "--dst-prefix=b/", "--submodule=short", "--ignore-submodules=none", "--no-renames", "--name-only", "-z"}
	changes, err := g.read(append(diff, "--")...)
	if err != nil {
		return nil, nil, err
	}
	names, err := g.read(append(diff, empty, "--")...)
	if err != nil {
		return nil, nil, err
	}
	present := map[string]bool{}
	for name := range strings.SplitSeq(names, "\x00") {
		present[name] = true
	}
	var entries []entry
	for line := range strings.SplitSeq(raw, "\x00") {
		if line == "" {
			continue
		}
		meta, name, _ := strings.Cut(line, "\t")
		f := strings.Fields(meta)
		if len(f) != 4 || f[3] != "0" {
			return nil, nil, errors.New("the index has unresolved conflicts. Resolve them and run git add -- <resolved-file>")
		}
		if !validPath(name) {
			return nil, nil, fmt.Errorf("invalid index path %q. Rename it using UTF-8 with git mv", name)
		}
		e := entry{Mode: f[1], ID: f[2], Path: name, Intent: !present[name]}
		switch f[0] {
		case "S":
			e.protect = "skip-worktree"
		case "s":
			e.protect = "skip-worktree and assume-unchanged"
		case "h":
			e.protect = "assume-unchanged"
		}
		entries = append(entries, e)
	}
	return entries, strings.FieldsFunc(changes, func(r rune) bool { return r == 0 }), nil
}

func (s *snapshot) repository(g, scratch git, branch string) error {
	if err := s.checkState(g); err != nil {
		return err
	}
	cfg, err := g.read("config", "--local", "--null", "--list")
	if err != nil {
		return err
	}
	// Git normally keeps this setting in the worktree's config.
	sparse, err := g.read("config", "--bool", "--get", "core.sparseCheckout")
	if err != nil && !exitOne(err) {
		return err
	}
	if sparse == "true" {
		return errors.New("a sparse checkout omits tracked files. Run git sparse-checkout disable")
	}
	// Older Git lacks bool-or-str. "input" converts on add only.
	// For all other values Git itself recognises boolean aliases.
	crlf, err := g.read("config", "--get", "core.autocrlf")
	if err != nil && !exitOne(err) {
		return err
	}
	s.trustFileMode = true // Git's default when core.filemode is unset.
	flags := map[string]*bool{
		"core.ignorecase":        &s.ignoreCase,
		"core.precomposeunicode": &s.precompose,
		"core.filemode":          &s.trustFileMode,
	}
	if err == nil && !strings.EqualFold(crlf, "input") {
		flags["core.autocrlf"] = &s.autoCRLF
	}
	for key, flag := range flags {
		value, err := g.read("config", "--bool", "--get", key)
		if exitOne(err) {
			continue
		}
		if err != nil {
			return err
		}
		*flag = value == "true"
	}
	if err = s.localConfig(cfg); err != nil {
		return err
	}
	format, err := g.read("rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	s.headerData.Format = format
	if err := scratch.init(format); err != nil {
		return err
	}
	objects, err := g.read("rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return err
	}
	// Git writes only in this disposable repository. Even pack-objects
	// sees none of the source's config, grafts, refs or hooks.
	// Git unquotes C-style octal bytes, including colons and control
	// characters that Go would quote with unsupported x or u escapes.
	var quoted strings.Builder
	for i := 0; i < len(objects); i++ {
		fmt.Fprintf(&quoted, `\%03o`, objects[i])
	}
	scratch.env = []string{`GIT_ALTERNATE_OBJECT_DIRECTORIES="` + quoted.String() + `"`}
	ref, err := g.read("symbolic-ref", "-q", "HEAD")
	if err != nil && !exitOne(err) {
		return err
	}
	head, err := g.read("rev-parse", "--verify", "-q", "HEAD^{commit}")
	if err != nil && (!exitOne(err) || ref == "") {
		return err
	}
	if head == "" {
		if _, err := g.read("show-ref", "--verify", "--quiet", ref); !exitOne(err) {
			return errors.New("the current commit is unreadable. Check git fsck")
		}
	}
	s.Head = head
	s.Branch = strings.TrimPrefix(ref, "refs/heads/")
	if branch != "" {
		s.Branch = branch
	}
	if s.Branch != "" {
		if _, err := scratch.read("check-ref-format", "refs/heads/"+s.Branch); err != nil || strings.HasPrefix(s.Branch, "-") {
			return errors.New("invalid branch name. Use --branch main")
		}
	}
	refs, err := g.read("for-each-ref", "--format=%(refname)")
	if err != nil {
		return err
	}
	for name := range strings.SplitSeq(refs, "\n") {
		switch {
		case name == "" || name == ref:
		case name == "refs/stash":
			s.omit("stashes", "only HEAD and the current edits go")
		case strings.HasPrefix(name, "refs/heads/"):
			s.OtherBranches++
		case strings.HasPrefix(name, "refs/tags/"):
			s.Tags++
		case strings.HasPrefix(name, "refs/remotes/"):
			s.RemoteRefs++
		case strings.HasPrefix(name, "refs/notes/"):
			s.Notes++
		default:
			s.OtherRefs++
		}
	}
	var staged []string
	s.headerData.Index, staged, err = g.index()
	if err != nil {
		return err
	}
	s.Staged = len(staged)
	for _, name := range staged {
		s.changes[name] = Change{Path: name, Staged: true}
	}
	if err = s.checkBlobs(scratch); err != nil {
		return err
	}
	return s.pack(scratch)
}

func (s *snapshot) pack(g git) error {
	var revs strings.Builder
	if s.Head != "" {
		n, err := g.read("rev-list", "--count", s.Head)
		if err != nil {
			return err
		}
		s.Commits, err = strconv.Atoi(n)
		if err != nil {
			return err
		}
		fmt.Fprintln(&revs, s.Head)
	}
	for _, e := range s.headerData.Index {
		if e.Mode != "160000" && !e.Intent {
			fmt.Fprintln(&revs, e.ID)
		}
	}
	if revs.Len() == 0 {
		return nil
	}
	if err := g.run(strings.NewReader(revs.String()), s.data, "pack-objects", "--stdout", "--revs", "--quiet", "--threads=2"); err != nil {
		return err
	}
	var err error
	s.headerData.Pack, err = s.data.Seek(0, io.SeekCurrent)
	return err
}
