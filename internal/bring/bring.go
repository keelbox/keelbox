package bring

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // Git's default blob identifier, only for comparing the working copy with the index.
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const maxFile = 50 << 20

type File struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

type Change struct {
	Path     string `json:"path"`
	Staged   bool   `json:"staged"`
	Unstaged bool   `json:"unstaged"`
}

type Remote struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type Exclusion struct {
	Group     string `json:"-"` // common excluded directory for the short review
	Filter    string `json:"-"` // common reason of files held back by one Git filter
	Path      string `json:"path"`
	Reason    string `json:"reason"`
	Sensitive bool   `json:"sensitive,omitempty"`
	Include   bool   `json:"can_include,omitempty"`
	Edited    bool   `json:"edited,omitempty"`
	Entries   *int   `json:"entries,omitempty"`
}

// Report is also the public JSON. It contains no URLs, file data or Git
// messages. The private transfer header below never goes to the terminal.
type Report struct {
	Name           string            `json:"name"`
	GitDir         string            `json:"git_dir,omitempty"`
	Enclosing      string            `json:"enclosing_repository,omitempty"`
	Changes        []Change          `json:"changes"`
	CRLF           []string          `json:"autocrlf_files,omitempty"`
	CaseRenames    map[string]string `json:"case_renames,omitempty"` // working directory to index spelling
	Sensitive      []string          `json:"sensitive,omitempty"`
	History        []string          `json:"history,omitempty"`
	Remotes        []Remote          `json:"remotes,omitempty"`
	Tags           int               `json:"tags"`
	OtherBranches  int               `json:"other_branches"`
	RemoteRefs     int               `json:"remote_refs"`
	Notes          int               `json:"notes"`
	OtherRefs      int               `json:"other_refs"`
	LocalIdentity  bool              `json:"local_identity,omitempty"`
	Head           string            `json:"head,omitempty"`
	Branch         string            `json:"branch,omitempty"`
	Commits        int               `json:"commits"`
	Staged         int               `json:"staged"`
	Unstaged       int               `json:"unstaged"`
	GitBytes       int64             `json:"git_bytes"`
	Overrides      map[string]string `json:"overrides,omitempty"`
	Included       []string          `json:"included,omitempty"`
	GitExcludes    []string          `json:"git_excludes,omitempty"`
	UntrackedCount int               `json:"untracked_count"`
	Untracked      []File            `json:"untracked"`
	UntrackedBytes int64             `json:"untracked_bytes"`
	Files          int               `json:"files"`
	ChangedFiles   int               `json:"-"` // only changes with a file in the transfer, excluding deletions
	Bytes          int64             `json:"bytes"`
	Left           []Exclusion       `json:"left"`
}

type workFile struct {
	File
	Mode      fs.FileMode
	Hash      [32]byte
	OwnerOnly bool `json:",omitempty"` // An untracked file sent with --include.
}

type header struct {
	Name, Format, Head, Branch string
	Remotes                    map[string]string
	Index                      []entry
	Pack                       int64
	Files                      []workFile
	Submodules                 []string
	GitExcludes                []string
}

type snapshot struct {
	Report
	headerData             header
	data                   *os.File
	include                map[string]bool
	changes                map[string]Change
	enclosed               []string // files here that the enclosing repository tracks
	stats                  *indexStats
	ignoreCase, precompose bool
	trustFileMode          bool
	autoCRLF               bool
}

func (s *snapshot) omit(name, why string) *Exclusion {
	// Held back only for its name, so --include sends it. Another reason,
	// such as its size, would still stop it.
	named := nameRisk(name, false)
	s.Left = append(s.Left, Exclusion{Path: name, Reason: why, Sensitive: named != "", Include: named != "" && !strings.HasSuffix(name, "/") && strings.HasPrefix(why, named)})
	return &s.Left[len(s.Left)-1]
}

// Count direct entries only. Never stat, open or recurse into any of them.
func (x *Exclusion) countEntries(root *os.Root) {
	dir, err := openNoFollow(root, strings.TrimSuffix(x.Path, "/"))
	if err != nil {
		return
	}
	defer dir.Close()
	count := 0
	for {
		names, err := dir.Readdirnames(256)
		count += len(names)
		if err == io.EOF {
			x.Entries = &count
			return
		}
		if err != nil {
			return
		}
	}
}

var projectName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func validPath(p string) bool {
	if !fs.ValidPath(p) || p == "." || strings.ContainsRune(p, 0) {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

// Prepare freezes the reviewed bytes in a private, unlinked file. No file
// is reopened by name after confirmation, even if a directory replaces it.
func Prepare(ctx context.Context, dir, name, branch string, include []string) (Report, io.ReadCloser, error) {
	s := &snapshot{Report: Report{Changes: []Change{}, Untracked: []File{}, Left: []Exclusion{}}, include: map[string]bool{}, changes: map[string]Change{}}
	for _, item := range include {
		item = strings.TrimPrefix(item, "./")
		if !validPath(item) {
			return Report{}, nil, errors.New("--include needs one relative file name. Try --include .env.local")
		}
		if _, seen := s.include[item]; !seen {
			s.Included = append(s.Included, item)
		}
		s.include[item] = false
	}
	dir, gitRoot, err := source(dir)
	if err != nil {
		return Report{}, nil, err
	}
	if name == "" {
		name = filepath.Base(dir)
	}
	if !projectName.MatchString(name) {
		return Report{}, nil, errors.New("use a project name starting with a letter or digit and containing only letters, digits, dots, underscores or hyphens. Try --name shop")
	}
	s.Name = name
	tmp, err := os.MkdirTemp("", "keelbox-bring-")
	if err != nil {
		return Report{}, nil, temporaryError(err, nil)
	}
	defer os.RemoveAll(tmp)
	s.data, err = os.CreateTemp(tmp, "data-")
	if err != nil {
		return Report{}, nil, temporaryError(err, nil)
	}
	var diagnostics tail
	if err = os.Remove(s.data.Name()); err == nil {
		err = s.prepare(git{ctx: ctx, dir: dir}, git{ctx: ctx, dir: tmp, diagnostics: &diagnostics}, gitRoot, branch)
	}
	if err != nil {
		s.data.Close()
		return s.Report, nil, temporaryError(err, diagnostics)
	}
	for _, p := range slices.Sorted(maps.Keys(s.changes)) {
		s.Changes = append(s.Changes, s.changes[p])
	}
	s.GitBytes = s.headerData.Pack
	s.UntrackedCount = len(s.Untracked)
	slices.Sort(s.Sensitive)
	s.Sensitive = slices.Compact(s.Sensitive)
	h := s.headerData
	h.Name, h.Head, h.Branch = name, s.Head, s.Branch
	h.GitExcludes = s.GitExcludes
	buf, err := json.Marshal(h)
	if err == nil {
		_, err = s.data.Seek(0, io.SeekStart)
	}
	if err != nil {
		s.data.Close()
		return s.Report, nil, err
	}
	return s.Report, struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(buf), s.data), s.data}, nil
}

// Git writes the pack directly to the temporary file. In that case
// the OS error only appears in Git's diagnostics. Never relay those.
func temporaryError(err error, diagnostics tail) error {
	message := strings.ToLower(string(diagnostics))
	for _, cause := range []syscall.Errno{syscall.ENOSPC, syscall.EDQUOT, syscall.EFBIG} {
		if strings.Contains(message, cause.Error()) {
			err = fmt.Errorf("%w: %w", err, cause)
		}
		if errors.Is(err, cause) {
			return fmt.Errorf("%w. Free space in the temporary directory %q or set TMPDIR to a directory on another disk", err, os.TempDir())
		}
	}
	return err
}

func (s *snapshot) prepare(g, scratch git, gitRoot, branch string) error {
	if gitRoot != g.dir && branch != "" {
		return errors.New("this folder has no repository. Leave out --branch")
	}
	// A damaged .git must never make Git discover a parent project.
	g.env = []string{"GIT_DIR=" + filepath.Join(gitRoot, ".git"), "GIT_WORK_TREE=" + gitRoot}
	switch gitRoot {
	case g.dir:
		if err := s.repository(g, scratch, branch); err != nil {
			return err
		}
	case "":
		if err := scratch.init("sha1"); err != nil {
			return err
		}
		g.env = []string{"GIT_DIR=" + filepath.Join(scratch.dir, ".git"), "GIT_WORK_TREE=" + g.dir}
	default:
		s.Enclosing = gitRoot
		names, err := g.read("ls-files", "-z")
		if err != nil {
			return fmt.Errorf("cannot read the ignore rules of the repository at %q. Check it with git -C %q status", gitRoot, gitRoot)
		}
		s.enclosed = strings.FieldsFunc(names, func(r rune) bool { return r == 0 })
	}
	if err := s.worktree(g); err != nil {
		return err
	}
	if s.Enclosing != "" && s.Files == 0 && len(s.Left) > 0 && !slices.ContainsFunc(s.Left, func(x Exclusion) bool { return !strings.HasSuffix(x.Reason, ignoredByGit) }) {
		return fmt.Errorf("the repository at %q ignores everything in this folder. Give the folder its own ignore rules with git init %q", s.Enclosing, g.dir)
	}
	for _, name := range s.Included {
		if !s.include[name] {
			return fmt.Errorf("cannot include %q. Check the path and name one file outside nested repositories and submodules", name)
		}
	}
	return nil
}

const ignoredByGit = "ignored by Git"

func resolvedDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// An enclosing checkout supplies ignore rules even for an explicit DIR.
// Never silently widen the copy to the whole repository. The second result
// is the root of the repository whose rules apply: the folder itself, "" for
// a plain folder, or an enclosing root that can never be a project (home
// kept in Git). Asking for that root would lead to a refusal.
func source(dir string) (string, string, error) {
	if dir == "" {
		dir = "."
	}
	abs, err := resolvedDir(dir)
	if err != nil {
		return "", "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	home, err = resolvedDir(home)
	if err != nil {
		return "", "", err
	}
	var ancestors []os.FileInfo
	for d := home; ; d = filepath.Dir(d) {
		info, err := os.Stat(d)
		if err != nil {
			return "", "", err
		}
		ancestors = append(ancestors, info)
		if d == filepath.Dir(d) {
			break
		}
	}
	for d := abs; ; d = filepath.Dir(d) {
		info, err := os.Stat(d)
		if err != nil {
			return "", "", err
		}
		refused := slices.ContainsFunc(ancestors, func(a os.FileInfo) bool { return os.SameFile(info, a) })
		if d == abs && refused {
			return "", "", errors.New("the home directory and its ancestors cannot be projects. Choose a project folder")
		}
		if fi, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			enclosing := d != abs && refused
			if !fi.IsDir() && !fi.Mode().IsRegular() && !enclosing {
				return "", "", errors.New("unexpected .git link or special file. Choose a working directory")
			}
			if d != abs {
				// An empty .git directory in an ancestor is not a checkout.
				if fi.IsDir() {
					if entries, err := os.ReadDir(filepath.Join(d, ".git")); err == nil && len(entries) == 0 {
						if d == filepath.Dir(d) {
							return abs, "", nil
						}
						continue
					}
				}
				if enclosing {
					return abs, d, nil
				}
				return "", "", &SubdirectoryError{Root: d}
			}
			return d, d, nil
		} else if !os.IsNotExist(err) {
			return "", "", err
		}
		if bare(d) || filepath.Base(d) == ".git" {
			return "", "", errors.New("this looks like Git metadata. Choose a working directory")
		}
		if d == filepath.Dir(d) {
			return abs, "", nil
		}
	}
}

type SubdirectoryError struct{ Root string }

func (e *SubdirectoryError) Error() string {
	return fmt.Sprintf("this folder is inside a repository. Choose its root at %q", e.Root)
}

func bare(dir string) bool {
	for _, name := range []string{"HEAD", "objects", "refs"} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || (name == "HEAD" && !fi.Mode().IsRegular()) || (name != "HEAD" && !fi.IsDir()) {
			return false
		}
	}
	return true
}

func (s *snapshot) key(name string) string {
	if s.precompose {
		name = decomposed(name)
	}
	if s.ignoreCase {
		name = strings.ToLower(name)
	}
	return name
}

func (s *snapshot) unstaged(name string) {
	c := s.changes[name]
	c.Path, c.Unstaged = name, true
	s.changes[name] = c
	s.Unstaged++
}

func (s *snapshot) worktree(g git) error {
	idx := map[string]entry{}
	needed := map[string]string{} // retain the index spelling of each parent
	markParents := func(p string) {
		for d := filepath.Dir(p); d != "."; d = filepath.Dir(d) {
			key := s.key(d)
			if needed[key] != "" {
				break
			}
			needed[key] = d
		}
	}
	for _, e := range s.headerData.Index {
		key := s.key(e.Path)
		if prev, exists := idx[key]; exists {
			return fmt.Errorf("ambiguous index paths %q and %q. Rename one with git mv", prev.Path, e.Path)
		}
		idx[key] = e
		markParents(e.Path)
		if e.Mode == "160000" {
			s.omit(e.Path, "submodule contents, only the pointer goes")
		}
	}
	for name := range s.include {
		markParents(name)
	}
	// Git never ignores a file it tracks, whatever the rules say.
	enclosed := map[string]bool{}
	for _, name := range s.enclosed {
		for ; name != "."; name = filepath.Dir(name) {
			enclosed[name] = true
		}
	}
	root, err := os.OpenRoot(g.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	// Ask Git about one level at a time, before opening any child.
	// Only a tracked file or an exact inclusion needs an ignored parent.
	var names []string
	for dirs := []string{"."}; len(dirs) > 0; {
		var level []string
		for _, dir := range dirs {
			if err := g.ctx.Err(); err != nil {
				return err
			}
			entries, err := fs.ReadDir(root.FS(), dir)
			if errors.Is(err, fs.ErrPermission) && dir != "." && needed[s.key(dir)] == "" {
				s.omit(dir+"/", "unreadable directory")
				continue
			}
			if err != nil {
				return err
			}
			if len(entries) == 0 && dir != "." && s.headerData.Format == "" {
				s.omit(dir+"/", "empty folder").Entries = new(int)
			}
			for _, d := range entries {
				if strings.EqualFold(d.Name(), ".git") {
					continue
				}
				name := filepath.Join(dir, d.Name())
				if d.IsDir() {
					name += "/"
				}
				level = append(level, name)
			}
		}
		ignored, err := g.ignored(level)
		if err != nil {
			return err
		}
		dirs = nil
		for _, item := range level {
			name, isDir := strings.CutSuffix(item, "/")
			key := s.key(name)
			e, tracked := idx[key]
			_, include := s.include[name]
			if ignored[name] && !tracked && !include && needed[key] == "" && !enclosed[name] {
				why := ignoredByGit
				if reason := nameRisk(name, false); reason != "" {
					why = reason + ", " + why
				}
				x := s.omit(item, why)
				if isDir {
					x.countEntries(root)
				}
				continue
			}
			if !validPath(name) {
				return fmt.Errorf("invalid path %q. Rename it using UTF-8", name)
			}
			if !isDir {
				if ignored[name] && include && !tracked && s.headerData.Format != "" {
					if strings.ContainsAny(name, "\r\n") {
						return fmt.Errorf("cannot keep %q ignored by Git on the box. Rename the file without line breaks", name)
					}
					s.GitExcludes = append(s.GitExcludes, name)
				}
				names = append(names, name)
				continue
			}
			if e.Mode == "160000" {
				s.headerData.Submodules = append(s.headerData.Submodules, e.Path)
				delete(idx, key)
				continue
			}
			_, err := root.Lstat(name + "/.git")
			if errors.Is(err, fs.ErrPermission) && needed[key] == "" {
				s.omit(item, "unreadable directory")
				continue
			}
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			if err == nil || bare(filepath.Join(g.dir, name)) {
				if needed[key] != "" {
					return fmt.Errorf("selected files inside %q. Move the nested repository out first", name)
				}
				s.omit(item, "nested repository or worktree")
				continue
			}
			// The keys already match. Ignore changes of Unicode composition
			// and report a renamed parent just once, at its own level.
			if indexed := needed[key]; s.ignoreCase && indexed != "" && decomposed(filepath.Base(indexed)) != decomposed(filepath.Base(name)) {
				if s.CaseRenames == nil {
					s.CaseRenames = map[string]string{}
				}
				s.CaseRenames[name] = indexed
			}
			dirs = append(dirs, name)
		}
	}
	slices.Sort(names)
	paths := slices.Clone(names)
	for _, name := range names {
		if p := idx[s.key(name)].Path; p != "" && p != name {
			paths = append(paths, p)
		}
	}
	filters, err := g.filters(paths)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, name := range names {
		if err := g.ctx.Err(); err != nil {
			return err
		}
		key := s.key(name)
		if seen[key] {
			return fmt.Errorf("ambiguous working path %q. Rename one of the matching files", name)
		}
		seen[key] = true
		e, tracked := idx[key]
		delete(idx, key)
		filter := filters[name]
		if tracked && (filter == "" || filters[e.Path] == "lfs") {
			filter = filters[e.Path]
		}
		if err := s.copyFile(g, root, name, e, tracked, filter); err != nil {
			return err
		}
	}
	for _, key := range slices.Sorted(maps.Keys(idx)) {
		e := idx[key]
		if e.protect != "" && !e.Intent && e.Mode != "160000" {
			s.omit(e.Path, e.protect+", working file absent, only the index version goes").Sensitive = true
			if err := s.indexFile(g, e, false); err != nil {
				return err
			}
		} else {
			s.unstaged(e.Path)
		}
	}
	return nil
}

func (g git) ignored(names []string) (map[string]bool, error) {
	var candidates, ignored strings.Builder
	for _, name := range names {
		// A trailing slash also matches patterns for the directory's
		// contents, which can have exceptions further down the tree.
		candidates.WriteString("./" + strings.TrimSuffix(name, "/") + "\x00")
	}
	if candidates.Len() > 0 {
		err := g.run(strings.NewReader(candidates.String()), &ignored, "check-ignore", "--no-index", "-z", "--stdin")
		if err != nil && !exitOne(err) {
			return nil, err
		}
	}
	skip := map[string]bool{}
	for name := range strings.SplitSeq(ignored.String(), "\x00") {
		skip[strings.TrimPrefix(name, "./")] = true
	}
	return skip, nil
}

func (g git) filters(names []string) (map[string]string, error) {
	paths := map[string]string{}
	if len(names) == 0 {
		return paths, nil
	}
	active, err := g.activeFilters()
	if err != nil {
		return nil, err
	}
	// An unstaged edit to .gitattributes must not send plaintext or
	// a materialised LFS object. Read both versions without running filters.
	input := strings.Join(names, "\x00") + "\x00"
	for _, args := range [][]string{{"check-attr", "-z", "--stdin", "filter"}, {"check-attr", "--cached", "-z", "--stdin", "filter"}} {
		var out strings.Builder
		if err := g.run(strings.NewReader(input), &out, args...); err != nil {
			return nil, err
		}
		fields := strings.Split(out.String(), "\x00")
		for len(fields) >= 3 {
			if active[fields[2]] && paths[fields[0]] != "lfs" {
				paths[fields[0]] = fields[2]
			}
			fields = fields[3:]
		}
	}
	return paths, nil
}

func (s *snapshot) indexFile(g git, e entry, lfs bool) error {
	var buf bytes.Buffer
	if err := g.run(nil, &buf, "cat-file", "blob", e.ID); err != nil {
		return err
	}
	if lfs && !bytes.HasPrefix(buf.Bytes(), []byte("version https://git-lfs.github.com/spec/v1\n")) {
		return fmt.Errorf("missing LFS pointer for %q. Check git lfs status", e.Path)
	}
	var mode fs.FileMode
	switch e.Mode {
	case "100755":
		mode = 0o100
	case "120000":
		mode = os.ModeSymlink
	}
	return s.store(&buf, e.Path, mode, int64(buf.Len()), e, true)
}

// Git runs a filter when staging only if it has a clean or process command.
// Without one Git stores the file as it is, so its edits can go. Git LFS is
// always held: a downloaded object can be on disk with or without the tool.
// Read every level of configuration, as Git does when it stages a file.
// Reading never runs a filter.
func (g git) activeFilters() (map[string]bool, error) {
	var out strings.Builder
	err := g.run(nil, &out, "config", "--includes", "--null", "--get-regexp", `^filter\..*\.(clean|process)$`)
	if err != nil && !exitOne(err) {
		return nil, err
	}
	commands := map[string]string{}
	for item := range strings.SplitSeq(out.String(), "\x00") {
		if key, value, _ := strings.Cut(item, "\n"); key != "" {
			commands[key] = value // The last level wins, and an empty command is none.
		}
	}
	active := map[string]bool{"lfs": true}
	for key, command := range commands {
		if command != "" {
			name := strings.TrimPrefix(key, "filter.")
			active[name[:strings.LastIndex(name, ".")]] = true
		}
	}
	return active, nil
}

type indexStats struct {
	written time.Time
	files   map[string]fileStat
}

type fileStat struct {
	sec, size uint32
	nsec      int
}

var statRecord = regexp.MustCompile(`([^\x00]+)\x00  ctime: \d+:\d+\n  mtime: (\d+):(\d+)\n  dev: .*\n  uid: .*\n  size: (\d+)\t.*\n`)

func (g git) indexStats() (*indexStats, error) {
	name, err := g.read("rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	if err := g.run(nil, &out, "ls-files", "--debug", "-z"); err != nil {
		return nil, err
	}
	stats := &indexStats{fi.ModTime(), map[string]fileStat{}}
	for _, m := range statRecord.FindAllStringSubmatch(out.String(), -1) {
		sec, _ := strconv.ParseUint(m[2], 10, 32)
		nsec, _ := strconv.Atoi(m[3])
		size, _ := strconv.ParseUint(m[4], 10, 32)
		stats.files[m[1]] = fileStat{uint32(sec), uint32(size), nsec}
	}
	return stats, nil
}

// edited reports whether a held-back file may differ from the index. Only
// the filter could say for certain, and running it would run the project's
// code. Compare the size and time Git recorded, as Git does before it reads
// a file. Anything unknown, or written as late as the index, counts as edited.
func (s *snapshot) edited(g git, e entry, fi fs.FileInfo) (bool, error) {
	if s.stats == nil {
		var err error
		if s.stats, err = g.indexStats(); err != nil {
			return false, err
		}
	}
	was, known := s.stats.files[e.Path]
	now, written := fi.ModTime(), s.stats.written
	if was.nsec == 0 { // Some Git builds record whole seconds only.
		now, written = now.Truncate(time.Second), written.Truncate(time.Second)
	}
	same := known && was.sec == uint32(now.Unix()) && was.nsec == now.Nanosecond() && was.size == uint32(fi.Size()) && //nolint:gosec // Git keeps the low 32 bits too.
		now.Before(written) && gitMode(s.workingMode(e, fi.Mode())) == e.Mode
	return !same, nil
}

// With core.filemode=false Git trusts the index for the executable bit.
// Preserve type changes and the actual mode of files outside the index.
func (s *snapshot) workingMode(e entry, mode fs.FileMode) fs.FileMode {
	if !s.trustFileMode && mode.IsRegular() {
		switch e.Mode {
		case "100644":
			return mode &^ 0o100
		case "100755":
			return mode | 0o100
		}
	}
	return mode
}

func gitMode(mode fs.FileMode) string {
	switch {
	case mode&os.ModeSymlink != 0:
		return "120000"
	case mode&0o100 != 0:
		return "100755"
	}
	return "100644"
}

func (s *snapshot) copyFile(g git, root *os.Root, name string, e entry, tracked bool, filter string) error {
	dest := name
	if tracked {
		dest = e.Path
	}
	_, include := s.include[dest]
	if include {
		s.include[dest] = true
	}
	reason := e.protect
	if filter == "lfs" {
		reason = "Git LFS object"
	} else if filter != "" {
		if reason != "" {
			reason += ", "
		}
		reason += "Git filter " + filter
		if !tracked || e.Intent || include {
			reason += ", working file may contain plaintext"
		}
	}
	held := reason != "" && (!include || filter == "lfs")
	if reason != "" && !held {
		if s.Overrides == nil {
			s.Overrides = map[string]string{}
		}
		s.Overrides[dest] = reason
	}
	fi, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if held && tracked && !e.Intent && e.Mode != "160000" {
		edited, err := s.edited(g, e, fi)
		if err != nil {
			return err
		}
		reason += ", only the index version goes"
		x := s.omit(e.Path, reason)
		if filter != "" {
			x.Filter = reason
		}
		if edited {
			x.Edited = true
			x.Reason += ", any edits stay here"
		}
		if filter != "lfs" {
			x.Sensitive, x.Include = true, true
		}
		return s.indexFile(g, e, filter == "lfs")
	}
	why, group := "", ""
	if held {
		// No index version to send. Name each working file separately.
		why = reason
	} else if !include && (!tracked || e.Intent) {
		why = nameRisk(name, false)
		if why == "" && s.headerData.Format == "" {
			why, group = generated(name)
		}
	}
	mode, size := s.workingMode(e, fi.Mode()), fi.Size()
	switch {
	case !mode.IsRegular() && mode&os.ModeSymlink == 0:
		why = "special file"
	case size > maxFile:
		why = "over 50 MiB"
	}
	if why != "" {
		x := s.omit(name, why)
		x.Group = group
		if held {
			x.Sensitive = true
			x.Include = why == reason && filter != "lfs"
		}
		if tracked && !e.Intent || include {
			return fmt.Errorf("cannot copy %q (%s). Review the file and move it out of the project", name, why)
		}
		return nil
	}
	if mode&os.ModeSymlink != 0 {
		to, err := root.Readlink(name)
		if err != nil {
			return err
		}
		return s.store(strings.NewReader(to), dest, mode, int64(len(to)), e, tracked)
	}
	f, err := openRegular(root, name, fi)
	if errors.Is(err, fs.ErrPermission) && !tracked && !include {
		s.omit(name, "unreadable file")
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if err := s.store(f, dest, mode, size, e, tracked); err != nil {
		return err
	}
	return unchanged(f, fi)
}

func openRegular(root *os.Root, name string, fi fs.FileInfo) (*os.File, error) {
	f, err := openNoFollow(root, name)
	if err != nil {
		return nil, err
	}
	if err := unchanged(f, fi); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func unchanged(f *os.File, fi fs.FileInfo) error {
	now, err := f.Stat()
	if err != nil || !os.SameFile(fi, now) || fi.Size() != now.Size() || fi.Mode() != now.Mode() || !fi.ModTime().Equal(now.ModTime()) {
		return fmt.Errorf("%q changed. Pause writers", fi.Name())
	}
	return nil
}

// Observe the same bytes that go to the box, including CRLF split across
// reads. Git does not normally convert files containing a NUL.
type lineEndings struct{ cr, crlf, binary bool }

func (l *lineEndings) Write(p []byte) (int, error) {
	if len(p) > 0 && !l.binary {
		l.binary = bytes.IndexByte(p, 0) >= 0
		l.crlf = l.crlf || l.cr && p[0] == '\n' || bytes.Contains(p, []byte("\r\n"))
		l.cr = p[len(p)-1] == '\r'
	}
	return len(p), nil
}

func (s *snapshot) store(r io.Reader, name string, mode fs.FileMode, size int64, e entry, tracked bool) error {
	// Keep Git's executable bit. Linux assigns fixed permissions to links.
	file := workFile{File: File{name, size}, Mode: mode & 0o100}
	file.OwnerOnly = (!tracked || e.Intent) && s.include[name]
	if mode&os.ModeSymlink != 0 {
		file.Mode = os.ModeSymlink | 0o111
	}
	digest := sha256.New()
	blob := sha1.New() //nolint:gosec // Matches Git's SHA-1 object names. Transfers are verified with SHA-256.
	if s.headerData.Format == "sha256" {
		blob = sha256.New()
	}
	fmt.Fprintf(blob, "blob %d\x00", size)
	var endings lineEndings
	out := io.MultiWriter(s.data, digest, blob)
	if s.autoCRLF && tracked && !e.Intent && mode.IsRegular() {
		out = io.MultiWriter(out, &endings)
	}
	n, err := io.Copy(out, io.LimitReader(r, size+1))
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("%q changed size. Pause writers", name)
	}
	copy(file.Hash[:], digest.Sum(nil))
	s.headerData.Files = append(s.headerData.Files, file)
	s.Files++
	s.Bytes += size
	if (!tracked || e.Intent) && nameRisk(name, true) != "" {
		s.Sensitive = append(s.Sensitive, name)
	}
	if !tracked {
		s.Untracked = append(s.Untracked, file.File)
		s.UntrackedBytes += size
	} else {
		changed := e.ID != fmt.Sprintf("%x", blob.Sum(nil))
		if changed && endings.crlf && !endings.binary {
			s.CRLF = append(s.CRLF, name)
		}
		if e.Intent || e.Mode != gitMode(mode) || changed {
			s.unstaged(name)
		}
	}
	if _, changed := s.changes[name]; changed || !tracked {
		s.ChangedFiles++
	}
	return nil
}
