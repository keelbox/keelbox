package bring

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const prefix = ".keelbox-bring-"

var ErrNoProjects = errors.New("missing projects directory")

// ErrHistory means Git refused an object that is intact but malformed.
var ErrHistory = errors.New("malformed object in the Git history")

var errBadCopy = errors.New("incomplete or inconsistent project copy")

// Prepare finishes packing and reading the working tree before SSH starts.
// Allow a little over a minute for a slow read of the frozen copy. Only
// time spent waiting for input counts, never local Git or disk work.
const inputIdle = 75 * time.Second

type idleInput struct {
	r     io.Reader
	timer *time.Timer
}

func (in idleInput) Read(p []byte) (int, error) {
	in.timer.Reset(inputIdle)
	defer in.timer.Stop()
	return in.r.Read(p)
}

// Receive runs entirely as the agent. A directory lock keeps another
// receiver from reclaiming a live attempt. The final rename also refuses
// a target created by someone else during verification.
func Receive(ctx context.Context, parent string, in io.Reader) error {
	// Inherited stdin can be a blocking descriptor without deadline
	// support. Isolate that read in the single-use receiver process.
	// Cancellation must unblock even os/exec's copy into git index-pack.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	r, w := io.Pipe()
	defer func() { _ = r.Close() }()
	go func() {
		_, err := io.Copy(w, in)
		_ = w.CloseWithError(err)
	}()
	stop := context.AfterFunc(ctx, func() { _ = w.CloseWithError(context.Cause(ctx)) })
	defer stop()
	timer := time.AfterFunc(inputIdle, func() { cancel(os.ErrDeadlineExceeded) })
	defer timer.Stop()
	err := receiveStream(ctx, parent, idleInput{r, timer}, publish)
	if err != nil && ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

func receiveStream(ctx context.Context, parent string, in io.Reader, publish func(*os.File, string, string) error) error {
	d := json.NewDecoder(in)
	var h header
	if err := d.Decode(&h); err != nil {
		return err
	}
	if !projectName.MatchString(h.Name) {
		return errBadCopy
	}
	projects, err := os.OpenRoot(parent)
	if errors.Is(err, os.ErrNotExist) {
		return ErrNoProjects
	}
	if err != nil {
		return err
	}
	defer func() { _ = projects.Close() }()
	dir, err := projects.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	if err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	reap(projects, dir)
	if _, err := projects.Lstat(h.Name); err == nil {
		return os.ErrExist
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp := prefix + rand.Text()
	if err = projects.Mkdir(tmp, 0o700); err != nil {
		return err
	}
	defer func() { _ = projects.RemoveAll(tmp) }()
	if err = projects.WriteFile(tmp+"/owner", []byte(marker(tmp)), 0o600); err != nil {
		return err
	}
	if err = projects.Mkdir(tmp+"/project", 0o777); err != nil {
		return err
	}
	project := filepath.Join(parent, tmp, "project")
	g := git{ctx: ctx, dir: project}
	stream := io.MultiReader(d.Buffered(), in)
	if h.Format != "" {
		if err = h.unpack(g, stream); err != nil {
			return err
		}
	}
	if err = h.extract(ctx, project, stream); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return publish(dir, tmp+"/project", h.Name)
}

func marker(name string) string { return "Managed by keelbox\n" + name + "\n" }

// Only remove an abandoned attempt carrying its own marker. In particular,
// neither a matching prefix nor a symlink to a marker is enough.
func reap(projects *os.Root, parent *os.File) {
	entries, _ := parent.ReadDir(-1)
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		file := e.Name() + "/owner"
		want := marker(e.Name())
		if fi, err := projects.Lstat(file); err == nil && fi.Mode().IsRegular() && fi.Size() == int64(len(want)) {
			if b, err := projects.ReadFile(file); err == nil && string(b) == want {
				_ = projects.RemoveAll(e.Name())
			}
		}
	}
}

func (h header) unpack(g git, in io.Reader) error {
	if h.Format != "sha1" && h.Format != "sha256" || h.Pack < 0 {
		return errBadCopy
	}
	if err := g.init(h.Format); err != nil {
		return err
	}
	if h.Pack > 0 {
		pack := &io.LimitedReader{R: in, N: h.Pack}
		// A clone runs none of these checks. Tolerate every fault in who
		// wrote a commit, when, and its message: they are text that Git
		// only shows. Old tools also padded file modes in trees. Keep the
		// checks on tree names, .gitmodules, objects and connectivity.
		const strict = "--strict=badName=ignore,missingNameBeforeEmail=ignore,badEmail=ignore,missingEmail=ignore,missingSpaceBeforeEmail=ignore," +
			"badDate=ignore,badDateOverflow=ignore,zeroPaddedDate=ignore,missingSpaceBeforeDate=ignore,badTimezone=ignore," +
			"multipleAuthors=ignore,nulInCommit=ignore,zeroPaddedFilemode=ignore"
		var last tail
		check := g
		check.diagnostics = &last
		if err := check.run(pack, nil, "index-pack", strict, "--stdin"); err != nil {
			if bytes.Contains(last, []byte("fsck error in pack")) {
				return ErrHistory
			}
			return err
		}
		if pack.N != 0 {
			return errBadCopy
		}
	}
	if h.Branch != "" {
		if _, err := g.read("symbolic-ref", "HEAD", "refs/heads/"+h.Branch); err != nil {
			return err
		}
	}
	if h.Head != "" {
		args := []string{"update-ref"}
		if h.Branch == "" {
			args = append(args, "--no-deref")
		}
		if _, err := g.read(append(args, "HEAD", h.Head)...); err != nil {
			return err
		}
	}
	if err := h.restoreIndex(g); err != nil {
		return err
	}
	head, err := g.read("rev-parse", "--verify", "-q", "HEAD^{commit}")
	if head != h.Head || err != nil && (head != "" || !exitOne(err)) {
		return errBadCopy
	}
	idx, _, err := g.index()
	if err != nil || !slices.Equal(idx, h.Index) {
		return errBadCopy
	}
	if len(h.GitExcludes) != 0 {
		if err := writeExcludes(g.dir, h.GitExcludes); err != nil {
			return err
		}
	}
	// Write only the validated fetch settings, never the laptop config.
	var config strings.Builder
	for name, u := range h.Remotes {
		if !remoteName.MatchString(name) || cleanURL(u) != u || u == "" {
			return errBadCopy
		}
		fmt.Fprintf(&config, "\n[remote \"%s\"]\n\turl = %s\n\tfetch = +refs/heads/*:refs/remotes/%s/*\n", name, u, name)
	}
	f, err := os.OpenFile(filepath.Join(g.dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(config.String())
	return errors.Join(err, f.Close())
}

// The new repository has no template. Keep each included, ignored path
// literal and anchored, without copying any of the laptop's ignore rules.
func writeExcludes(dir string, names []string) error {
	escape := strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[", " ", "\\ ")
	var rules strings.Builder
	rules.WriteString("# Managed by keelbox\n")
	for _, name := range names {
		if !validPath(name) || strings.ContainsAny(name, "\r\n") {
			return errBadCopy
		}
		fmt.Fprintln(&rules, "/"+escape.Replace(name))
	}
	info := filepath.Join(dir, ".git", "info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(info, "exclude"), []byte(rules.String()), 0o600)
}

// tail keeps the end of Git's diagnostics, where the fatal line is.
type tail []byte

func (t *tail) Write(p []byte) (int, error) {
	*t = append(*t, p...)
	*t = append((*t)[:0], (*t)[max(0, len(*t)-4096):]...)
	return len(p), nil
}

func (h header) restoreIndex(g git) error {
	var records, intent strings.Builder
	// add -N needs a file, even when the laptop copy has since been
	// deleted or changed type. Use placeholders outside the project.
	tmp := filepath.Join(filepath.Dir(g.dir), "intent")
	for _, e := range h.Index {
		if !validPath(e.Path) {
			return errBadCopy
		}
		if !e.Intent {
			fmt.Fprintf(&records, "%s %s\t%s\x00", e.Mode, e.ID, e.Path)
			continue
		}
		p := filepath.Join(tmp, e.Path)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if e.Mode == "100755" {
			mode = 0o700
		}
		var err error
		if e.Mode == "120000" {
			err = os.Symlink("placeholder", p)
		} else {
			err = os.WriteFile(p, nil, mode)
		}
		if err != nil {
			return err
		}
		intent.WriteString(e.Path + "\x00")
	}
	if err := g.run(strings.NewReader(records.String()), nil, "update-index", "-z", "--index-info"); err != nil {
		return err
	}
	if intent.Len() == 0 {
		return nil
	}
	g.env = []string{"GIT_DIR=" + filepath.Join(g.dir, ".git"), "GIT_WORK_TREE=" + tmp}
	g.dir = tmp
	return g.run(strings.NewReader(intent.String()), nil, "add", "-N", "--force", "--pathspec-from-file=-", "--pathspec-file-nul")
}

func (h header) extract(ctx context.Context, project string, in io.Reader) error {
	root, err := os.OpenRoot(project)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	// No project link exists until all file writes and Git commands
	// have finished. Links are stored and compared as link text only.
	for _, dir := range h.Submodules {
		if !validPath(dir) {
			return errBadCopy
		}
		if err := root.MkdirAll(dir, 0o777); err != nil {
			return err
		}
	}
	links := map[string]string{}
	for _, f := range h.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !validPath(f.Path) || f.Bytes < 0 || f.Bytes > maxFile {
			return errBadCopy
		}
		if err := root.MkdirAll(path.Dir(f.Path), 0o777); err != nil {
			return err
		}
		if f.Mode&os.ModeSymlink != 0 {
			var buf bytes.Buffer
			if _, err := io.CopyN(&buf, in, f.Bytes); err != nil {
				return err
			}
			links[f.Path] = buf.String()
			continue
		}
		perm := os.FileMode(0o666)
		if f.Mode&0o100 != 0 {
			perm = 0o777
		}
		if f.OwnerOnly || sensitive(f.Path) != "" {
			perm &= 0o700
		}
		out, err := root.OpenFile(f.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
		if err != nil {
			return err
		}
		_, err = io.CopyN(out, in, f.Bytes)
		if err = errors.Join(err, out.Close()); err != nil {
			return err
		}
	}
	if n, err := io.ReadFull(in, make([]byte, 1)); n != 0 || err != io.EOF {
		return errBadCopy
	}
	for name, to := range links {
		if err := root.Symlink(to, name); err != nil {
			return err
		}
	}
	for _, f := range h.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := f.verify(root); err != nil {
			return err
		}
	}
	return nil
}

func (f workFile) verify(root *os.Root) error {
	info, err := root.Lstat(f.Path)
	if err != nil || info.Mode()&(os.ModeType|0o100) != f.Mode&(os.ModeType|0o100) {
		return errBadCopy
	}
	if f.Mode&os.ModeSymlink != 0 {
		to, err := root.Readlink(f.Path)
		if err != nil || sha256.Sum256([]byte(to)) != f.Hash {
			return errBadCopy
		}
		return nil
	}
	in, err := openRegular(root, f.Path, info)
	if err != nil {
		return err
	}
	defer in.Close()
	h := sha256.New()
	if _, err := io.Copy(h, in); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), f.Hash[:]) {
		return errBadCopy
	}
	return nil
}
