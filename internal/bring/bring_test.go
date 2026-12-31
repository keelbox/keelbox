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
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=Test", "GIT_CONFIG_KEY_1=user.email", "GIT_CONFIG_VALUE_1=test@example.org"}
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %s %v", args, out, err)
	}
	return string(out)
}

func put(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	put(t, dir, "file", "original")
	put(t, dir, "deleted", "old")
	put(t, dir, ".gitignore", "ignored/\n.env\n")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-qm", "first")
	return dir
}

func TestAutoCRLFWithOlderGitConfig(t *testing.T) {
	dir := repo(t)
	put(t, dir, "file", "changed\r\n")
	bin := t.TempDir()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Reject the newer config type even on a machine with a recent Git.
	script := "#!/bin/sh\nfor arg do [ \"$arg\" != --type=bool-or-str ] || exit 129; done\nexec " + strconv.Quote(realGit) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for value, want := range map[string]bool{"TrUe": true, "YES": true, "On": true, "1": true, "-2": true, "0": false, "off": false, "input": false} {
		gitIn(t, dir, "config", "core.autocrlf", value)
		r, stream, err := Prepare(t.Context(), dir, "project", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		stream.Close()
		if (len(r.CRLF) > 0) != want {
			t.Errorf("core.autocrlf %q: %v", value, r.CRLF)
		}
	}
}

func box(t *testing.T) string {
	home := t.TempDir()
	if err := os.Mkdir(home+"/projects", 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

func prepare(t *testing.T, src string, inc ...string) (Report, []byte) {
	t.Helper()
	r, in, err := Prepare(t.Context(), src, "shop", "", inc)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	b, err := io.ReadAll(in)
	if err != nil {
		t.Fatal(err)
	}
	return r, b
}

// Only Ubuntu publishes projects. For round trips on a Mac, exercise
// unpacking and verification, then rename inside the private test folder.
// The race with another writer needs Linux's atomic no-replace operation.
func receiveForTest(ctx context.Context, parent string, in io.Reader) error {
	if runtime.GOOS == "linux" {
		return Receive(ctx, parent, in)
	}
	return receiveStream(ctx, parent, in, func(_ *os.File, from, to string) error {
		return os.Rename(filepath.Join(parent, from), filepath.Join(parent, to))
	})
}

func receive(t *testing.T, data []byte) string {
	t.Helper()
	home := box(t)
	if err := receiveForTest(t.Context(), home+"/projects", bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	return home + "/projects/shop"
}

func tree(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		fmt.Fprintln(h, p, string(b))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func TestExactCopy(t *testing.T) {
	src := repo(t)
	g := func(args ...string) string { return gitIn(t, src, args...) }
	g("branch", "other")
	put(t, src, "file", "only in stash")
	g("stash", "push", "-q")
	put(t, src, "file", "unpushed")
	put(t, src, "mode", "mode")
	put(t, src, "type", "regular")
	put(t, src, ".gitattributes", "file filter=evil diff=evil\n")
	g("add", ".")
	g("commit", "-qm", "unpushed")
	put(t, src, "file", "staged\n")
	put(t, src, "image", "binary\x00")
	g("add", "file", "image")
	put(t, src, "file", "work\r\n")
	put(t, src, "image", "different\x00")
	os.Remove(src + "/deleted")
	os.Remove(src + "/type")
	if err := os.Symlink("../../outside", src+"/type"); err != nil {
		t.Fatal(err)
	}
	os.Chmod(src+"/mode", 0o700)
	put(t, src, "intent", "later")
	g("add", "-N", "intent")
	for k, v := range map[string]string{"diff.noprefix": "true", "diff.context": "0", "diff.mnemonicPrefix": "true", "diff.external": "false", "diff.submodule": "log", "diff.evil.textconv": "false", "core.autocrlf": "true", "filter.evil.clean": "touch ran && false", "filter.evil.smudge": "touch ran && false", "filter.evil.required": "true", "core.fsmonitor": "touch ran"} {
		g("config", k, v)
	}
	for _, name := range []string{"sub/a file", "line\nbreak", "-dash", "*", "a:b", ":(glob)all"} {
		put(t, src, name, name)
	}
	for _, name := range []string{"ignored/data", ".env", "sub/.env.local", "token.json", "keys.pem", "id_ed25519", "api_key.json", "accessToken.conf", "private_key.yml"} {
		put(t, src, name, "PRIVATE")
	}
	g("config", "remote.origin.url", "https://name:PRIVATE@example.org/me/shop.git?token=PRIVATE#secret")
	g("config", "remote.me.url", "git@example.org:me/shop.git")
	before := tree(t, src+"/.git")
	r, b := prepare(t, src, "file")
	if after := tree(t, src+"/.git"); after != before {
		t.Fatal("laptop Git data changed")
	}
	if strings.Contains(string(b), "PRIVATE") || strings.Contains(fmt.Sprint(r), "PRIVATE") {
		t.Fatal("sent credentials")
	}
	if r.Commits != 2 || r.Staged != 2 || r.Unstaged != 6 || len(r.Untracked) != 6 {
		t.Errorf("%+v", r)
	}
	dst := receive(t, b)
	for _, args := range [][]string{{"rev-parse", "HEAD"}, {"ls-files", "-s", "-z"}, {"symbolic-ref", "HEAD"}} {
		if got, want := gitIn(t, dst, args...), g(append([]string{"-c", "core.fsmonitor=false"}, args...)...); got != want {
			t.Errorf("%v got %q want %q", args, got, want)
		}
	}
	if got := gitIn(t, dst, "diff", "--cached", "--name-only"); strings.Contains(got, "intent") {
		t.Error(got)
	}
	if got := gitIn(t, dst, "remote", "-v"); !strings.Contains(got, "https://example.org/me/shop.git") || !strings.Contains(got, "git@example.org:me/shop.git") {
		t.Error(got)
	}
	for _, name := range []string{"file", "mode", "image", "intent", "sub/a file", "line\nbreak", "-dash", "*", "a:b", ":(glob)all"} {
		got, err := os.ReadFile(dst + "/" + name)
		want, _ := os.ReadFile(src + "/" + name)
		if err != nil || !bytes.Equal(got, want) {
			t.Error(name, err)
		}
	}
	if fi, _ := os.Stat(dst + "/mode"); fi.Mode()&0o100 == 0 {
		t.Error("lost executable bit")
	}
	if got, _ := os.Readlink(dst + "/type"); got != "../../outside" {
		t.Error("lost symlink")
	}
	for _, p := range []string{dst + "/deleted", src + "/ran", dst + "/ran", dst + "/.env", dst + "/ignored"} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Error(p, err)
		}
	}
}

func TestIntentAfterRemoval(t *testing.T) {
	src := repo(t)
	gitIn(t, src, "rm", "--cached", "file")
	gitIn(t, src, "add", "-N", "file")
	put(t, src, "empty", "")
	gitIn(t, src, "add", "empty")
	_, data := prepare(t, src)
	dst := receive(t, data)
	args := []string{"diff", "--cached", "--ita-invisible-in-index", "--name-status"}
	if got, want := gitIn(t, dst, args...), gitIn(t, src, args...); got != want {
		t.Fatalf("staged changes %q, want %q", got, want)
	}
}

func TestPlainAndUnborn(t *testing.T) {
	for _, repo := range []bool{false, true} {
		src := t.TempDir()
		if repo {
			gitIn(t, src, "init", "-q", "-b", "test")
		}
		put(t, src, ".gitignore", "ignored/\n")
		put(t, src, "added", "first")
		if repo {
			gitIn(t, src, "add", "added")
		}
		put(t, src, "added", "second")
		put(t, src, "ignored/leave", "PRIVATE")
		put(t, src, "ignored/keep", "ignored")
		put(t, src, ".env", "wanted")
		r, b := prepare(t, src, "ignored/keep", ".env")
		if bytes.Contains(b, []byte("PRIVATE")) {
			t.Fatal(r)
		}
		dst := receive(t, b)
		if repo && gitIn(t, dst, "show", ":added") != "first" {
			t.Fatal("lost staged change")
		}
		if !repo {
			if _, err := os.Stat(dst + "/.git"); !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
		if fi, err := os.Stat(dst + "/.env"); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatal(err)
		}
	}
}

func TestInterrupted(t *testing.T) {
	src := repo(t)
	_, b := prepare(t, src)
	home := box(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Receive(ctx, home+"/projects", bytes.NewReader(b)); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	for _, size := range []int{0, len(b) / 2, len(b) - 1} {
		if err := receiveForTest(t.Context(), home+"/projects", bytes.NewReader(b[:size])); err == nil {
			t.Fatal("accepted truncated copy")
		}
		if entries, _ := os.ReadDir(home + "/projects"); len(entries) > 0 {
			t.Fatal(entries)
		}
	}
}

func TestNestedAndStale(t *testing.T) {
	src := repo(t)
	gitIn(t, src, "init", "-q", "nested")
	gitIn(t, src, "init", "-q", "--bare", "bare")
	gitIn(t, src, "worktree", "add", "-q", "--detach", ".claude/worktrees/t1")
	put(t, src, "broken/.git", "invalid")
	if err := os.Rename(src, src+"-moved"); err != nil {
		t.Fatal(err)
	}
	src += "-moved"
	t.Cleanup(func() { os.RemoveAll(src) })
	names := []string{"nested", "bare", "broken", ".claude/worktrees/t1"}
	for _, name := range names {
		put(t, src, name+"/child", "PRIVATE")
	}
	r, b := prepare(t, src)
	if len(r.Left) != len(names) || bytes.Contains(b, []byte("PRIVATE")) {
		t.Fatal(r)
	}
	dst := receive(t, b)
	for _, name := range names {
		if _, err := os.Stat(dst + "/" + name); !os.IsNotExist(err) {
			t.Error(name)
		}
		if _, _, err := Prepare(t.Context(), src, "shop", "", []string{name + "/child"}); err == nil {
			t.Error("included", name)
		}
	}
}

func TestSubmodule(t *testing.T) {
	src, sub := repo(t), repo(t)
	gitIn(t, src, "submodule", "add", "-q", sub, "library")
	gitIn(t, src, "commit", "-qm", "library")
	lib := src + "/library"
	put(t, lib, "file", "PRIVATE")
	gitIn(t, lib, "commit", "-qam", "new")
	gitIn(t, src, "add", "library")
	put(t, lib, "other", "PRIVATE")
	gitIn(t, src, "config", "diff.submodule", "diff")
	r, b := prepare(t, src)
	if r.Staged != 1 || !strings.Contains(fmt.Sprint(r.Left), "submodule") || bytes.Contains(b, []byte("PRIVATE")) {
		t.Fatal(r)
	}
	dst := receive(t, b)
	if got, want := gitIn(t, dst, "ls-files", "-s", "library"), gitIn(t, src, "ls-files", "-s", "library"); got != want {
		t.Error(got, want)
	}
	if entries, err := os.ReadDir(dst + "/library"); err != nil || len(entries) != 0 {
		t.Error(entries, err)
	}
	id := strings.TrimSpace(gitIn(t, lib, "rev-parse", "HEAD"))
	if _, err := (git{ctx: t.Context(), dir: dst}).read("cat-file", "-e", id); err == nil {
		t.Error("submodule commit copied")
	}
}

func TestRefusals(t *testing.T) {
	src := repo(t)
	check := func(dir, want string) {
		t.Helper()
		_, in, err := Prepare(t.Context(), dir, "shop", "", nil)
		if err == nil {
			in.Close()
			t.Fatalf("wanted %s", want)
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("want %s, got %v", want, err)
		}
	}
	for p, want := range map[string]string{"MERGE_HEAD": "git merge --continue", "rebase-merge/onto": "git rebase --continue", "BISECT_START": "git bisect reset"} {
		put(t, src, ".git/"+p, "main")
		check(src, want)
		os.RemoveAll(src + "/.git/" + strings.Split(p, "/")[0])
	}
	shallow := t.TempDir()
	gitIn(t, src, "clone", "--depth=1", "file://"+src, shallow)
	check(shallow, "git fetch --unshallow")
	gitIn(t, src, "sparse-checkout", "init", "--cone")
	check(src, "git sparse-checkout disable")
	gitIn(t, src, "sparse-checkout", "disable")
	gitIn(t, src, "config", "remote.origin.promisor", "true")
	check(src, "full clone")
	gitIn(t, src, "config", "--unset", "remote.origin.promisor")
	put(t, src, ".env", "PRIVATE")
	gitIn(t, src, "add", "-f", ".env")
	prepare(t, src)
	gitIn(t, src, "commit", "-qm", "env")
	gitIn(t, src, "rm", "-q", ".env")
	gitIn(t, src, "commit", "-qm", "deleted")
	prepare(t, src)
}

func TestLFSAndSize(t *testing.T) {
	src := repo(t)
	put(t, src, ".gitattributes", "large filter=lfs\n")
	const pointer = "version https://git-lfs.github.com/spec/v1\noid sha256:aaaa\nsize 1234\n"
	put(t, src, "large", pointer)
	gitIn(t, src, "add", ".")
	put(t, src, "large", "PRIVATE")
	put(t, src, "huge", "")
	if err := os.Truncate(src+"/huge", maxFile+1); err != nil {
		t.Fatal(err)
	}
	r, b := prepare(t, src)
	if !strings.Contains(fmt.Sprint(r.Left), "50 MiB") || bytes.Contains(b, []byte("PRIVATE")) {
		t.Fatal(r)
	}
	if got, err := os.ReadFile(receive(t, b) + "/large"); string(got) != pointer || err != nil {
		t.Error(err, string(got))
	}
	put(t, src, ".gitattributes", "")
	if _, data := prepare(t, src); bytes.Contains(data, []byte("PRIVATE")) {
		t.Error("unstaged attributes exposed an LFS object")
	}
}

func TestRenamedBranchAndDetached(t *testing.T) {
	src := repo(t)
	gitIn(t, src, "switch", "--detach", "-q")
	put(t, src, "src/sub/file", "frozen")
	t.Chdir(src)
	for _, branch := range []string{"", "review/change"} {
		r, in, err := Prepare(t.Context(), "", "shop", branch, nil)
		if err != nil {
			t.Fatal(err)
		}
		if r.Branch != branch || r.Commits != 1 {
			t.Error(r)
		}
		b, err := io.ReadAll(in)
		in.Close()
		if err != nil {
			t.Fatal(err)
		}
		dst := receive(t, b)
		want := branch
		if want == "" {
			want = "HEAD"
		}
		if got := strings.TrimSpace(gitIn(t, dst, "rev-parse", "--abbrev-ref", "HEAD")); got != want {
			t.Error(got)
		}
	}
}

func TestExistingTargetAndRecovery(t *testing.T) {
	src := repo(t)
	_, b := prepare(t, src)
	parent := box(t) + "/projects"
	recv := func() error { return receiveForTest(t.Context(), parent, bytes.NewReader(b)) }
	put(t, parent, prefix+"mine/file", "keep")
	put(t, parent, prefix+"wrong/owner", marker(prefix+"other"))
	put(t, parent, prefix+"lost/owner", marker(prefix+"lost"))
	os.Mkdir(parent+"/shop", 0o700)
	if err := recv(); !errors.Is(err, fs.ErrExist) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(parent + "/shop"); err != nil || len(entries) > 0 {
		t.Fatal(entries, err)
	}
	if _, err := os.Stat(parent + "/" + prefix + "lost"); !os.IsNotExist(err) {
		t.Error("abandoned directory remains")
	}
	for _, dir := range []string{"mine", "wrong"} {
		if _, err := os.Stat(parent + "/" + prefix + dir); err != nil {
			t.Error(err)
		}
	}
	os.Remove(parent + "/shop")
	if err := os.Symlink("missing", parent+"/shop"); err != nil {
		t.Fatal(err)
	}
	if err := recv(); !errors.Is(err, fs.ErrExist) {
		t.Fatal(err)
	}
	os.Remove(parent + "/shop")
	if err := recv(); err != nil {
		t.Fatal(err)
	}
	before := tree(t, parent+"/shop")
	if err := recv(); !errors.Is(err, fs.ErrExist) || before != tree(t, parent+"/shop") {
		t.Fatal("replaced project", err)
	}
}

type onEOF struct {
	io.Reader
	fn func()
}

func (r onEOF) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		r.fn()
	}
	return n, err
}

func TestInterruptedBeforePublish(t *testing.T) {
	_, b := prepare(t, repo(t))
	parent := box(t) + "/projects"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := Receive(ctx, parent, onEOF{bytes.NewReader(b), cancel})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDiskFull(t *testing.T) {
	// The destination's file-size limit fails writes just like exhausted
	// storage, scoped to a child that has no access to a real project.
	if path := os.Getenv("KB_TEST_FULL"); path != "" {
		signal.Ignore(syscall.SIGXFSZ)
		limit := syscall.Rlimit{Cur: 4096, Max: 4096}
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
			t.Fatal(err)
		}
		if err := receiveForTest(t.Context(), path, os.Stdin); !errors.Is(err, syscall.EFBIG) {
			t.Fatalf("write failure: %v", err)
		}
		return
	}
	src := repo(t)
	put(t, src, "big", strings.Repeat("x", 8192))
	_, b := prepare(t, src)
	parent := box(t) + "/projects"
	c := exec.Command(os.Args[0], "-test.run=^TestDiskFull$")
	c.Stdin = bytes.NewReader(b)
	c.Env = append(os.Environ(), "KB_TEST_FULL="+parent)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestDamageAndTraversal(t *testing.T) {
	_, b := prepare(t, repo(t))
	parent := box(t) + "/projects"
	for _, pos := range []int{bytes.Index(b, []byte("PACK")) + 14, len(b) - 1} {
		b[pos] ^= 1
		if err := receiveForTest(t.Context(), parent, bytes.NewReader(b)); err == nil {
			t.Fatal("accepted corrupt copy")
		}
		b[pos] ^= 1
	}
	for _, name := range []string{"../outside", ".git/config", "link/other"} {
		h := header{Name: "shop", Files: []workFile{{File: File{"link", 2}, Mode: os.ModeSymlink | 0o777}, {File: File{name, 1}}}}
		meta, _ := json.Marshal(h)
		if err := receiveForTest(t.Context(), parent, bytes.NewReader(append(meta, "..x"...))); err == nil {
			t.Fatal(name)
		}
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) > 0 {
		t.Fatal(entries, err)
	}
}

// Run real Git and cut the operation immediately after each stage. Any
// Git writes on the laptop must be confined to the temporary directory.
func TestInterruptedGitStages(t *testing.T) {
	src := repo(t)
	put(t, src, "later", "local")
	gitIn(t, src, "add", "-N", "later")
	put(t, src, "new", "untracked")
	put(t, src, ".env", "ignored")
	_, b := prepare(t, src)
	before := tree(t, src+"/.git")
	bin := t.TempDir()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	parent := box(t) + "/projects"
	cut := func(op string) {
		t.Helper()
		script := fmt.Sprintf(`#!/bin/sh
"%s" "$@" || exit $?
while [ "$1" = "-c" ]; do shift 2; done
[ "$1" != "%s" ] || exit 130
`, real, op)
		if err := os.WriteFile(bin+"/git", []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range []string{"rev-parse", "ls-files", "hash-object", "diff", "log", "cat-file", "pack-objects", "check-ignore", "check-attr"} {
		cut(op)
		if _, _, err := Prepare(t.Context(), src, "shop", "", nil); err == nil {
			t.Fatalf("did not stop at %s", op)
		}
		if tree(t, src+"/.git") != before {
			t.Fatalf("laptop changed at %s", op)
		}
		if files, _ := os.ReadDir(scratch); len(files) > 0 {
			t.Fatalf("scratch files after %s: %v", op, files)
		}
	}
	for _, op := range []string{"init", "index-pack", "symbolic-ref", "update-ref", "update-index", "add", "rev-parse", "ls-files"} {
		cut(op)
		if err := receiveForTest(t.Context(), parent, bytes.NewReader(b)); err == nil {
			t.Fatalf("did not stop at %s", op)
		}
		if files, _ := os.ReadDir(parent); len(files) > 0 {
			t.Fatalf("files after %s: %v", op, files)
		}
	}
}

func TestReviewFreezesFilesAndLinkedWorktree(t *testing.T) {
	main := repo(t)
	src := t.TempDir() + "/linked"
	gitIn(t, main, "worktree", "add", "-q", "-b", "linked", src)
	put(t, src, "changed", "local")
	put(t, src, "removed", "staged")
	gitIn(t, src, "add", "removed")
	gitIn(t, src, "rm", "-q", "deleted")
	put(t, src, "deleted", "new")
	t.Setenv("GIT_DIR", main+"/.git")
	t.Setenv("GIT_INDEX_FILE", main+"/.git/index")
	r, in, err := Prepare(t.Context(), src, "shop", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if r.Branch != "linked" || r.Staged != 2 {
		t.Error(r)
	}
	os.Remove(src + "/changed")
	put(t, src, "changed/.env", "PRIVATE")
	data, err := io.ReadAll(in)
	if err != nil || bytes.Contains(data, []byte("PRIVATE")) {
		t.Fatal(err)
	}
	dst := receive(t, data)
	if b, err := os.ReadFile(dst + "/changed"); err != nil || string(b) != "local" {
		t.Error(err)
	}
	if gitIn(t, dst, "ls-files", "deleted") != "" {
		t.Fatal("lost staged deletion")
	}
	if b, err := os.ReadFile(dst + "/deleted"); err != nil || string(b) != "new" {
		t.Error(err)
	}
}

func TestDropURLSecrets(t *testing.T) {
	for raw, want := range map[string]string{
		"https://user:password@example.org/path.git?token=foo#extra": "https://example.org/path.git",
		"ssh://user@example.org:2222/app.git":                        "ssh://user@example.org:2222/app.git",
		"git@example.org:org/app.git":                                "git@example.org:org/app.git",
		"https://example.org/ghp_private/app.git":                    "", "https://example.org/token/abc": "",
		"ext::some-command": "", "file:///home/me/app": "", "/tmp/repo.git": "", "https://example.org/abc%0Adef": "",
	} {
		if got := cleanURL(raw); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

// A silent connection holds stdin open, even after the sender is gone.
// Keep it open through the retry to prove that EOF did not release the lock.
func TestReceiveIdle(t *testing.T) {
	for _, part := range []string{"header", "file", "end"} {
		t.Run(part, func(t *testing.T) {
			parent := box(t) + "/projects"
			synctest.Test(t, func(t *testing.T) {
				in, send := io.Pipe()
				defer send.Close()
				done := make(chan error, 1)
				go func() { done <- Receive(t.Context(), parent, in) }()
				for _, chunk := range []string{`{"Name":"shop",`, `"Files":[{"Path":"part","Bytes":3}]}`, "xy", "z"} {
					if _, err := io.WriteString(send, chunk); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					if part == "header" || part == "file" && chunk == "xy" {
						break
					}
					// The whole copy may take several minutes.
					time.Sleep(40 * time.Second)
				}
				if entries, err := os.ReadDir(parent); err != nil || (part != "header" && len(entries) != 1) {
					t.Fatal(entries, err)
				}
				select {
				case err := <-done:
					if !errors.Is(err, os.ErrDeadlineExceeded) {
						t.Fatalf("idle copy: %v", err)
					}
				case <-time.After(90 * time.Second):
					t.Fatal("receiver still waiting for input")
				}
				if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
					t.Fatalf("abandoned attempt: %v %v", entries, err)
				}
				if err := receiveForTest(t.Context(), parent, strings.NewReader(`{"Name":"shop"}`)); err != nil {
					t.Fatalf("retry: %v", err)
				}
			})
		})
	}
}

func TestLaptopTemporarySpace(t *testing.T) {
	if os.Getenv("KB_TEST_LAPTOP_FULL") == "1" {
		signal.Ignore(syscall.SIGXFSZ)
		limit := syscall.Rlimit{Cur: 4096, Max: 4096}
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
			t.Fatal(err)
		}
		_, _, err := Prepare(t.Context(), ".", "shop", "", nil)
		if !errors.Is(err, syscall.EFBIG) || !strings.Contains(err.Error(), "TMPDIR") || !strings.Contains(err.Error(), os.TempDir()) {
			t.Errorf("temporary write failure: %v", err)
		}
		return
	}
	for _, cause := range []syscall.Errno{syscall.ENOSPC, syscall.EDQUOT} {
		direct := temporaryError(cause, nil)
		packed := temporaryError(errors.New("git pack-objects failed"), tail("PRIVATE: "+cause.Error()))
		for _, err := range []error{direct, packed} {
			if !errors.Is(err, cause) || !strings.Contains(err.Error(), "TMPDIR") || !strings.Contains(err.Error(), os.TempDir()) || strings.Contains(err.Error(), "PRIVATE") {
				t.Error(err)
			}
		}
	}
	for _, kind := range []string{"plain", "packed"} {
		t.Run(kind, func(t *testing.T) {
			src := t.TempDir()
			buf := make([]byte, 128<<10)
			rand.Read(buf)
			put(t, src, "big", string(buf))
			if kind == "packed" {
				gitIn(t, src, "init", "-q", "-b", "main")
				gitIn(t, src, "add", "big")
			}
			tmp := t.TempDir()
			c := exec.Command(os.Args[0], "-test.run=^TestLaptopTemporarySpace$")
			c.Dir = src
			c.Env = append(os.Environ(), "KB_TEST_LAPTOP_FULL=1", "TMPDIR="+tmp)
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("%s %v", out, err)
			}
			if files, err := os.ReadDir(tmp); err != nil || len(files) > 0 {
				t.Fatal(files, err)
			}
		})
	}
}
