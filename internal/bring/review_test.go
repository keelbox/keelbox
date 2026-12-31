package bring

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSensitiveNames(t *testing.T) {
	for _, name := range []string{
		"prod.env", "app.env.local", ".dev.vars", "a.tfstate", "b.tfvars", "kubeconfig", ".pgpass", ".htpasswd",
		"key.p8", "a.ppk", "secring.gpg", "deploy_rsa", ".vault_pass", ".config/gh/hosts.yml", ".bash_history",
		".zsh_history", "fish_history", ".ssh/config", ".aws/config", ".gnupg/gpg.conf", ".kube/config", "token.json",
		"terraform.tfstate.backup", "prod.tfstate.123.backup", "dev.tfvars.json", ".terraformrc", "terraform.rc",
		"prod.agekey", "login.keytab", ".s3cfg", ".boto", ".my.cnf", ".mylogin.cnf", ".pg_service.conf",
		".psql_history", ".mysql_history", "other_history", "ConsoleHost_history.txt",
		".mcp.json", ".yarnrc.yml", ".yarnrc", ".dockercfg", ".curlrc", "_netrc",
		"firebase-adminsdk-abc.json", "shop-firebase-adminsdk-123-abc.JSON", "serviceAccountKey.json",
	} {
		if sensitive("sub/"+name) == "" {
			t.Error("missed", name)
		}
	}
	for _, name := range []string{
		"src/auth/route.ts", "reset-password.tsx", "token.go", filepath.Join("docs", "credentials.md"), ".env.example",
		".env.sample", "credentials.template", "api_key.js", "auth/README", "password.py",
		"firebase-adminsdk-helper.js", ".mcp.json.example", "terraform.tfstate.md", "release_history.go", "history.json", "file.backup",
	} {
		if why := sensitive(name); why != "" {
			t.Error(name, why)
		}
	}
}

func TestSensitiveFoldersAndLocalFiles(t *testing.T) {
	src := repo(t)
	held := []string{
		"secrets/prod.yaml", "credentials/aws.txt", "private/token/value.txt", "tokens/file.json",
		"sub/.SeCrEtS/db", ".credentials/config", "a/.azure/profile.json", "passwords/dev",
		"sub/.claude/settings.local.json", ".vscode/sftp.json", "env.production", "cookies.txt",
		"wg0.conf", "home.ovpn", ".databrickscfg",
	}
	for _, name := range held {
		put(t, src, name, "held content")
	}
	for _, name := range []string{"secrets.sh", "passwords.md", ".env.md", "internal/secrets/store.go", "src/credentials/index.ts", ".env.example", "env.example"} {
		put(t, src, name, "source")
	}
	r, data := prepare(t, src)
	if bytes.Contains(data, []byte("held content")) || len(r.Left) != len(held) || len(r.Untracked) != 7 {
		t.Fatal("wrong selection of sensitive names")
	}
	for _, x := range r.Left {
		if !x.Sensitive || !x.Include {
			t.Errorf("no exact inclusion for %q", x.Path)
		}
	}
	_, data = prepare(t, src, held...)
	if bytes.Count(data, []byte("held content")) != len(held) {
		t.Error("explicit inclusions did not arrive")
	}
}

func TestRefuseHomeAndAncestors(t *testing.T) {
	parent := t.TempDir()
	home := filepath.Join(parent, "users", "Alex")
	put(t, home, "shop/file", "project")
	alias := filepath.Join(parent, "alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", alias)
	for _, dir := range []string{home, alias, filepath.Dir(home), parent} {
		if _, _, err := source(dir); err == nil || !strings.Contains(err.Error(), "home") {
			t.Errorf("expected home refusal at %q", dir)
		}
	}
	if _, _, err := source(filepath.Join(home, "shop")); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(parent, "users", "alex")
	if _, err := os.Stat(other); err == nil {
		if _, _, err := source(other); err == nil {
			t.Error("accepted home with different capitalisation")
		}
	}
	t.Chdir(parent)
	t.Setenv("HOME", "alias")
	for _, dir := range []string{home, parent, "/"} {
		if _, _, err := source(dir); err == nil {
			t.Errorf("accepted %q with relative HOME", dir)
		}
	}
}

func TestSensitiveHistory(t *testing.T) {
	src := repo(t)
	for _, name := range []string{"past.env", "old.key", "prod.env", "secret.json"} {
		put(t, src, name, "value")
	}
	gitIn(t, src, "add", ".")
	gitIn(t, src, "commit", "-qm", "names")
	gitIn(t, src, "rm", "past.env", "old.key")
	gitIn(t, src, "commit", "-qm", "deleted")
	put(t, src, "prod.env", "new")
	gitIn(t, src, "add", "prod.env")
	r, data := prepare(t, src)
	b, _ := json.Marshal(r)
	if !bytes.Contains(b, []byte(`"sensitive":["prod.env","secret.json"]`)) || !bytes.Contains(b, []byte(`"history":["old.key","past.env"]`)) {
		t.Error(string(b))
	}
	dst := receive(t, data)
	if v := gitIn(t, dst, "show", ":prod.env"); v != "new" {
		t.Error(v)
	}
}

func TestProtectedWorkFiles(t *testing.T) {
	src := repo(t)
	gitIn(t, src, "config", "filter.git-crypt.clean", "touch ran && false")
	gitIn(t, src, "config", "filter.sops.process", "touch ran && false")
	put(t, src, ".gitattributes", "a filter=git-crypt\n")
	names := []string{"a", "b", "c", "d"}
	for _, name := range names {
		put(t, src, name, "index")
	}
	gitIn(t, src, "add", ".")
	gitIn(t, src, "update-index", "--skip-worktree", "c")
	gitIn(t, src, "update-index", "--assume-unchanged", "d")
	put(t, src, ".gitattributes", "b filter=sops\n")
	for _, name := range names {
		put(t, src, name, "PLAINTEXT")
	}
	r, data := prepare(t, src)
	if bytes.Contains(data, []byte("PLAINTEXT")) {
		t.Error("sent working data")
	}
	for _, why := range []string{"git-crypt", "sops", "skip-worktree", "assume-unchanged"} {
		if !strings.Contains(fmt.Sprint(r.Left), why) {
			t.Error(why, r.Left)
		}
	}
	_, included := prepare(t, src, names...)
	for dst, want := range map[string]string{receive(t, data): "index", receive(t, included): "PLAINTEXT"} {
		for _, name := range names {
			if b, err := os.ReadFile(dst + "/" + name); err != nil || string(b) != want {
				t.Error(name, err, string(b))
			}
		}
	}
}

func TestUntrackedFilteredFiles(t *testing.T) {
	src := repo(t)
	put(t, src, ".gitattributes", "*.vault filter=git-crypt\n")
	gitIn(t, src, "add", ".gitattributes")
	put(t, src, ".gitattributes", "*.enc filter=sops\n*.raw filter=unconfigured\n*.bin filter=lfs\n")
	put(t, src, "a.vault", "FIRST PLAINTEXT")
	put(t, src, "b.enc", "SECOND PLAINTEXT")
	put(t, src, "intent.enc", "INTENT PLAINTEXT")
	gitIn(t, src, "add", "-N", "intent.enc")
	put(t, src, "normal.raw", "ordinary")
	put(t, src, "large.bin", "LFS DATA")
	gitIn(t, src, "config", "filter.git-crypt.clean", "touch ran && false")
	gitIn(t, src, "config", "filter.sops.process", "touch ran && false")

	r, data := prepare(t, src)
	if bytes.Contains(data, []byte("PLAINTEXT")) || bytes.Contains(data, []byte("LFS DATA")) ||
		r.UntrackedCount != 1 || r.Untracked[0].Path != "normal.raw" || len(r.Left) != 4 {
		t.Error(r)
	}
	for _, x := range r.Left {
		if x.Path == "large.bin" {
			if x.Include {
				t.Error("offered to send an LFS object")
			}
		} else if !x.Include || !strings.Contains(x.Reason, "Git filter") || !strings.Contains(x.Reason, "plaintext") {
			t.Error(x)
		}
	}
	r, data = prepare(t, src, "b.enc")
	if !strings.Contains(r.Overrides["b.enc"], "sops") || !strings.Contains(r.Overrides["b.enc"], "plaintext") ||
		bytes.Count(data, []byte("PLAINTEXT")) != 1 || !bytes.Contains(data, []byte("SECOND PLAINTEXT")) {
		t.Error(r)
	}
	if _, err := os.Stat(src + "/ran"); !os.IsNotExist(err) {
		t.Error("ran a filter", err)
	}
}

func TestDirectorySelection(t *testing.T) {
	src := repo(t)
	put(t, src, "sub/ignored/secret", "PRIVATE")
	put(t, src, "src/objects/a", "ordinary")
	put(t, src, "src/config", "ordinary")
	put(t, src, "scripts/build/two.sh", "source")
	put(t, src, "ignored/deep/.env", "PRIVATE")
	put(t, src, "locked/child", "PRIVATE")
	if os.Geteuid() == 0 {
		t.Skip("root can still read the locked directory")
	}
	if err := os.Chmod(src+"/locked", 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(src+"/locked", 0700)
	r, data := prepare(t, src)
	if !bytes.Contains(data, []byte("ordinary")) || !bytes.Contains(data, []byte("source")) || bytes.Contains(data, []byte("PRIVATE")) || !strings.Contains(fmt.Sprint(r.Left), "unreadable") || strings.Contains(fmt.Sprint(r.Left), "deep") {
		t.Fatal(r)
	}
}

func TestSourceGuards(t *testing.T) {
	src := repo(t)
	put(t, src, "sub/a", "data")
	t.Chdir(src + "/sub")
	for _, dir := range []string{"", src + "/sub"} {
		if _, _, err := source(dir); err == nil || !strings.Contains(err.Error(), src) {
			t.Error(dir, err)
		}
	}
	t.Setenv("HOME", src)
	for _, dir := range []string{src, "/"} {
		if _, _, err := source(dir); err == nil {
			t.Error(dir)
		}
	}
}

func TestMatchIndexNames(t *testing.T) {
	src := repo(t)
	gitIn(t, src, "config", "core.ignorecase", "true")
	gitIn(t, src, "config", "core.precomposeunicode", "true")
	for _, n := range []string{"Build/app", "café.txt"} {
		put(t, src, n, "index")
	}
	gitIn(t, src, "add", ".")
	for old, next := range map[string]string{"Build": "build", "café.txt": "cafe\u0301.txt"} {
		if err := os.Rename(src+"/"+old, src+"/"+next); err != nil {
			t.Fatal(err)
		}
	}
	put(t, src, "cafe\u0301.txt", "working")
	r, data := prepare(t, src)
	if r.UntrackedCount != 0 || r.Unstaged != 1 {
		t.Error(r)
	}
	dst := receive(t, data)
	if b, err := os.ReadFile(dst + "/café.txt"); err != nil || string(b) != "working" {
		t.Error(err)
	}
}

func TestExternalGitAndRepair(t *testing.T) {
	main := repo(t)
	src := t.TempDir() + "/linked"
	gitIn(t, main, "worktree", "add", "-q", "--detach", src)
	r, _ := prepare(t, src)
	if !strings.Contains(fmt.Sprint(r), main+"/.git") {
		t.Error(r)
	}
	if err := os.Rename(main, main+"-moved"); err != nil {
		t.Fatal(err)
	}
	defer os.Rename(main+"-moved", main)
	if _, _, err := Prepare(t.Context(), src, "shop", "", nil); err == nil || !strings.Contains(err.Error(), "git worktree repair") {
		t.Error(err)
	}
}

func TestGitPathWithControls(t *testing.T) {
	src := repo(t)
	next := filepath.Join(t.TempDir(), "dir:\u001b\u202e")
	if err := os.Rename(src, next); err != nil {
		t.Fatal(err)
	}
	_, data := prepare(t, next)
	receive(t, data)
}

// GitHub, svn importers and old Git versions all wrote commits like these.
// A clone takes them without a word, so the copy must too.
func TestOldCommitFaults(t *testing.T) {
	src := repo(t)
	tree := strings.TrimSpace(gitIn(t, src, "rev-parse", "HEAD^{tree}"))
	first := strings.TrimSpace(gitIn(t, src, "rev-parse", "HEAD"))
	const good = "A <a@b> 1300000000 +0000"
	for fault, author := range map[string]string{
		"missingNameBeforeEmail":  "<a@b> 1300000000 +0000",
		"zeroPaddedDate":          "A <a@b> 01300000000 +0000",
		"badName":                 "A> <a@b> 1300000000 +0000",
		"badEmail":                "A <a<b> 1300000000 +0000",
		"missingEmail":            "A 1300000000 +0000",
		"missingSpaceBeforeEmail": "A<a@b> 1300000000 +0000",
		"missingSpaceBeforeDate":  "A <a@b>1300000000 +0000",
		"badDate":                 "A <a@b> x +0000",
		"badDateOverflow":         "A <a@b> 99999999999999999999999 +0000",
		"badTimezone":             "A <a@b> 1300000000 +051800",
		"multipleAuthors":         good + "\nauthor " + good,
		"nulInCommit":             good,
	} {
		message := "old\n"
		if fault == "nulInCommit" {
			message = "old\x00\n"
		}
		put(t, src, ".git/old", "tree "+tree+"\nparent "+first+"\nauthor "+author+"\ncommitter "+good+"\n\n"+message)
		id := strings.TrimSpace(gitIn(t, src, "hash-object", "-t", "commit", "--literally", "-w", ".git/old"))
		gitIn(t, src, "update-ref", "HEAD", id)
		_, data := prepare(t, src)
		if err := receiveForTest(t.Context(), box(t)+"/projects", bytes.NewReader(data)); err != nil {
			t.Errorf("%s: %v", fault, err)
		}
	}
}

func TestZeroPaddedTree(t *testing.T) {
	src := repo(t)
	sub := strings.TrimSpace(gitIn(t, src, "rev-parse", "HEAD^{tree}"))
	raw, err := hex.DecodeString(sub)
	if err != nil {
		t.Fatal(err)
	}
	put(t, src, ".git/old", "040000 dir\x00"+string(raw))
	top := strings.TrimSpace(gitIn(t, src, "hash-object", "-t", "tree", "--literally", "-w", ".git/old"))
	gitIn(t, src, "update-ref", "HEAD", strings.TrimSpace(gitIn(t, src, "commit-tree", top, "-m", "old")))
	_, data := prepare(t, src)
	receive(t, data)
}

func TestOldCommit(t *testing.T) {
	src := repo(t)
	tree := gitIn(t, src, "rev-parse", "HEAD^{tree}")
	put(t, src, ".git/old", "tree "+tree+"author A <a@b> 1300000000 +051800\ncommitter A <a@b> 1300000000 +051800\n\nold\n")
	id := strings.TrimSpace(gitIn(t, src, "hash-object", "-t", "commit", "--literally", "-w", ".git/old"))
	gitIn(t, src, "update-ref", "HEAD", id)
	_, data := prepare(t, src)
	receive(t, data)
	put(t, src, ".gitmodules", "[submodule \"../bad\"]\npath = bad\nurl = -bad\n")
	gitIn(t, src, "add", ".gitmodules")
	gitIn(t, src, "commit", "-qm", "bad module")
	_, data = prepare(t, src)
	if err := receiveForTest(t.Context(), box(t)+"/projects", bytes.NewReader(data)); err == nil {
		t.Fatal("accepted invalid .gitmodules")
	}
}

func TestReceiverLockAndModes(t *testing.T) {
	src := t.TempDir()
	for _, name := range []string{"dir/run", "dir/file", ".env"} {
		put(t, src, name, "content")
	}
	os.Chmod(src+"/dir/run", 0700)
	_, data := prepare(t, src, ".env")
	parent := box(t) + "/projects"
	dir, err := os.Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	put(t, parent, prefix+"live/owner", marker(prefix+"live"))
	if err := receiveForTest(t.Context(), parent, bytes.NewReader(data)); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal(err)
	}
	if _, err := os.Stat(parent + "/" + prefix + "live/owner"); err != nil {
		t.Fatal(err)
	}
	defer syscall.Umask(syscall.Umask(0027))
	dst := receive(t, data)
	for name, want := range map[string]os.FileMode{"": 0750, "dir": 0750, "dir/run": 0750, "dir/file": 0640, ".env": 0600} {
		if fi, err := os.Stat(dst + "/" + name); err != nil || fi.Mode().Perm() != want {
			t.Error(name, fi, err)
		}
	}
}

func TestGitGuardsAndReceiverComparison(t *testing.T) {
	src := repo(t)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for _, which := range []string{"HEAD", "index"} {
		put(t, bin, "git", fmt.Sprintf(`#!/bin/sh
[ "$GIT_OPTIONAL_LOCKS" = 0 ] || exit 90
case " $* " in *" -c core.hooksPath=/dev/null "*) ;; *) exit 91;; esac
case " $* " in *" log "*|*" diff "*)
  case " $* " in *" --no-ext-diff --no-textconv "*) ;; *) exit 92;; esac ;;
esac
case "%s:$PWD:$*" in
  HEAD:*/project:*"rev-parse --verify -q HEAD"*) echo 0000000000000000000000000000000000000000; exit 0 ;;
  index:*/project:*"ls-files "*) exit 0 ;;
esac
exec "%s" "$@"
`, which, real))
		os.Chmod(bin+"/git", 0700)
		_, data := prepare(t, src)
		if err := receiveForTest(t.Context(), box(t)+"/projects", bytes.NewReader(data)); !errors.Is(err, errBadCopy) {
			t.Error(which, err)
		}
	}
}

func TestReadsStayInOpenedDirectory(t *testing.T) {
	dir := box(t) + "/projects"
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	parent, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()

	// Swap the directory after opening it. The replacement has the same
	// names and sizes, but the opposite owner markers.
	opened := dir + "-opened"
	if err := os.Rename(dir, opened); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{prefix + "ours", prefix + "keep"} {
		valid, wrong := marker(name), strings.Repeat("x", len(marker(name)))
		if name == prefix+"keep" {
			valid, wrong = wrong, valid
		}
		put(t, opened, name+"/owner", valid)
		put(t, dir, name+"/owner", wrong)
	}
	t.Chdir(dir)
	reap(root, parent)
	if _, err := root.Stat(prefix + "ours"); !os.IsNotExist(err) {
		t.Error("left our abandoned copy", err)
	}
	if _, err := root.Stat(prefix + "keep"); err != nil {
		t.Error("trusted an owner marker outside the opened directory", err)
	}
}

func TestFileReadGuards(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "file", "abc")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	fi, err := root.Lstat("file")
	if err != nil {
		t.Fatal(err)
	}
	// A link to the very same inode passes SameFile. Only O_NOFOLLOW rejects it.
	if err := root.Symlink("file", "link"); err != nil {
		t.Fatal(err)
	}
	if f, err := openRegular(root, "link", fi); err == nil {
		f.Close()
		t.Error("followed link")
	}
	put(t, dir, "other", "abc")
	if err := os.Chtimes(dir+"/other", fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if f, err := openRegular(root, "other", fi); err == nil {
		f.Close()
		t.Error("accepted replacement")
	}
	f, err := openRegular(root, "file", fi)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Chtimes(dir+"/file", fi.ModTime(), fi.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := unchanged(f, fi); err == nil {
		t.Error("missed in-place edit")
	}
	for _, content := range []string{"ab", "abcd"} {
		data, err := os.CreateTemp(dir, "snapshot")
		if err != nil {
			t.Fatal(err)
		}
		s := snapshot{data: data}
		if err := s.store(strings.NewReader(content), "file", 0600, 3, entry{}, false); err == nil {
			t.Error("accepted size change")
		}
		data.Close()
	}
}

func TestSSHRemoteForms(t *testing.T) {
	for _, raw := range []string{"git@github.com:me/shop.git", "git@host:/srv/shop.git", "gh:me/shop", "git@host:me/my repo.git", "ssh://me@host:2222/auth.git", "https://example.org/me/oauth-demo.git", "https://host/My%20Project/repo", "https://host/" + strings.Repeat("abc", 20)} {
		if got := cleanURL(raw); got != raw {
			t.Error(raw, got)
		}
	}
	if got := cleanURL("ssh://me:PRIVATE@host/path?x=PRIVATE"); got != "ssh://me@host/path" {
		t.Error(got)
	}
}

func TestPlainFolderExcludesBuildAndDatabaseByName(t *testing.T) {
	src := t.TempDir()
	names := []string{"scripts/build/two.sh", "dist/a", "dist/b", "local.db", "sub/data.sqlite3", "node_modules/dep"}
	for _, p := range names {
		put(t, src, p, "PRIVATE")
	}
	r, data := prepare(t, src)
	if bytes.Contains(data, []byte("PRIVATE")) || len(r.Left) != len(names) {
		t.Fatal(r)
	}
	for _, p := range names {
		if !strings.Contains(fmt.Sprint(r.Left), p) {
			t.Error(p)
		}
	}
}

func TestMarkedFilesRemainVisibleWhenIncluded(t *testing.T) {
	src := repo(t)
	gitIn(t, src, "update-index", "--assume-unchanged", "file")
	r, _ := prepare(t, src, "file")
	b, _ := json.Marshal(r)
	if !bytes.Contains(b, []byte("assume-unchanged")) {
		t.Error(string(b))
	}
}

func TestTrackedInIgnoredTree(t *testing.T) {
	src := repo(t)
	put(t, src, "ignored/keep", "tracked")
	gitIn(t, src, "add", "-f", "ignored/keep")
	put(t, src, "ignored/other/.env", "PRIVATE")
	r, data := prepare(t, src)
	if bytes.Contains(data, []byte("PRIVATE")) || !bytes.Contains(data, []byte("tracked")) {
		t.Error(r)
	}
}

func TestEditDuringRead(t *testing.T) {
	src := t.TempDir()
	put(t, src, "file", strings.Repeat("a", 2<<20))
	root, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	// Block the snapshot in a write larger than the pipe. Change the
	// source's timestamp after the first byte and before draining the rest.
	done := make(chan error, 1)
	go func() {
		defer w.Close()
		s := snapshot{data: w}
		done <- s.copyFile(git{}, root, "file", entry{}, false, "")
	}()
	if _, err := io.ReadFull(r, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(src+"/file", time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatal(err)
	}
}

func TestFilterFromGlobalAttributes(t *testing.T) {
	src := repo(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home+"/.config")
	put(t, home, ".config/git/attributes", "file filter=sops\n")
	put(t, home, ".gitconfig", "[filter \"sops\"]\n\tclean = false\n")
	put(t, src, "file", "PLAINTEXT")
	r, data := prepare(t, src)
	if bytes.Contains(data, []byte("PLAINTEXT")) || !strings.Contains(fmt.Sprint(r.Left), "sops") {
		t.Error(r)
	}
}

func TestSelectionUsesGitConfiguration(t *testing.T) {
	for _, source := range []string{"SYSTEM", "GLOBAL", "COUNT", "PARAMETERS"} {
		t.Run(source, func(t *testing.T) {
			src := repo(t)
			put(t, src, "a.vault", "ciphertext")
			gitIn(t, src, "add", "a.vault")
			put(t, src, "a.vault", "PLAINTEXT")
			put(t, src, "local.tmp", "IGNORED")

			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", home+"/.config")
			t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
			t.Setenv("GIT_CONFIG_COUNT", "0")
			t.Setenv("GIT_CONFIG_PARAMETERS", "")
			put(t, home, "attributes", "*.vault filter=crypt\n")
			put(t, home, "ignore", "*.tmp\n")
			settings := [][2]string{
				{"core.attributesFile", home + "/attributes"},
				{"core.excludesFile", home + "/ignore"},
				{"filter.crypt.clean", "touch ran"},
				{"core.fsmonitor", "touch ran"},
			}
			switch source {
			case "SYSTEM", "GLOBAL":
				for _, kv := range settings {
					gitIn(t, src, "config", "--file", home+"/config", kv[0], kv[1])
				}
				t.Setenv("GIT_CONFIG_"+source, home+"/config")
			case "COUNT":
				t.Setenv("GIT_CONFIG_COUNT", fmt.Sprint(len(settings)))
				for i, kv := range settings {
					t.Setenv(fmt.Sprintf("GIT_CONFIG_KEY_%d", i), kv[0])
					t.Setenv(fmt.Sprintf("GIT_CONFIG_VALUE_%d", i), kv[1])
				}
			case "PARAMETERS":
				var params []string
				for _, kv := range settings {
					params = append(params, "'"+kv[0]+"="+kv[1]+"'")
				}
				t.Setenv("GIT_CONFIG_PARAMETERS", strings.Join(params, " "))
			}
			r, data := prepare(t, src)
			if bytes.Contains(data, []byte("PLAINTEXT")) || bytes.Contains(data, []byte("IGNORED")) {
				t.Error("sent a filtered or ignored working file")
			}
			if len(r.Left) != 2 || r.Left[0].Path != "local.tmp" || r.Left[0].Reason != ignoredByGit ||
				r.Left[1].Path != "a.vault" || !strings.Contains(r.Left[1].Reason, "Git filter crypt") || r.Unstaged != 0 {
				t.Error(r)
			}
			if b, err := os.ReadFile(receive(t, data) + "/a.vault"); err != nil || string(b) != "ciphertext" {
				t.Error("missing index version", err)
			}
			if _, err := os.Stat(src + "/ran"); !os.IsNotExist(err) {
				t.Error("ran a Git command from the configuration", err)
			}
		})
	}
}

func TestRejectGitMetadataInHistory(t *testing.T) {
	src := repo(t)
	id := strings.TrimSpace(gitIn(t, src, "rev-parse", ":file"))
	tree := exec.Command("git", "mktree")
	tree.Dir = src
	tree.Stdin = strings.NewReader("100644 blob " + id + "\t.git\n")
	b, err := tree.Output()
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.TrimSpace(gitIn(t, src, "commit-tree", strings.TrimSpace(string(b)), "-m", "invalid tree"))
	gitIn(t, src, "update-ref", "HEAD", commit)
	_, data := prepare(t, src)
	if err := receiveForTest(t.Context(), box(t)+"/projects", bytes.NewReader(data)); err == nil {
		t.Fatal("accepted .git entry")
	}
}

func TestSensitiveExecutable(t *testing.T) {
	src := repo(t)
	put(t, src, "bin/get-token", "#!/bin/sh\necho ran\n")
	put(t, src, "bin/token.txt", "content")
	put(t, src, "bin/secrets.sh", "#!/bin/sh\n")
	put(t, src, "bin/run.sh", "#!/bin/sh\n")
	put(t, src, "bin/main.go", "package main\n")
	ordinary := []string{"secrets/store.go", "src/auth.ts", "token.go", "keys.ts", "tokens/colors.json", "tokens/env.d.ts"}
	for _, name := range ordinary {
		put(t, src, "bin/"+name, "source")
	}
	put(t, src, "bin/env.d.ts", "declarations")
	os.Chmod(src+"/bin/get-token", 0o755)
	os.Chmod(src+"/bin/secrets.sh", 0o755)
	os.Chmod(src+"/bin/run.sh", 0o755)
	gitIn(t, src, "add", "bin")
	gitIn(t, src, "commit", "-qm", "script")
	put(t, src, "ignored/tokens/local.json", "local")
	put(t, src, "ignored/local.txt", "local")
	r, data := prepare(t, src, "ignored/tokens/local.json", "ignored/local.txt")
	dst := receive(t, data)
	mode := func(name string) os.FileMode {
		t.Helper()
		fi, err := os.Stat(dst + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	for name, want := range map[string]os.FileMode{"bin/get-token": 0o700, "bin/token.txt": 0o600, "ignored/tokens/local.json": 0o600, "ignored/local.txt": 0o600} {
		if got := mode(name); got != want {
			t.Errorf("%s: got %o, want %o", name, got, want)
		}
	}
	for _, name := range append(ordinary, "secrets.sh") {
		want := mode("bin/main.go")
		if name == "secrets.sh" {
			want = mode("bin/run.sh")
		}
		if got := mode("bin/" + name); got != want || !slices.Contains(r.Sensitive, "bin/"+name) {
			t.Errorf("%s: got %o, want %o and a warning. Review: %v", name, got, want, r.Sensitive)
		}
	}
	if slices.Contains(r.Sensitive, "bin/env.d.ts") {
		t.Error("flagged a TypeScript declaration as an environment file")
	}
	if got := gitIn(t, dst, "status", "--porcelain"); got != "" {
		t.Error("changed on the box", got)
	}
	if out, err := exec.Command(dst + "/bin/get-token").Output(); err != nil || string(out) != "ran\n" {
		t.Error(string(out), err)
	}
}

func TestVerifyComparesMode(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "get-token", "data")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f := workFile{File: File{"get-token", 4}, Mode: 0o100, Hash: sha256.Sum256([]byte("data"))}
	if err := f.verify(root); !errors.Is(err, errBadCopy) {
		t.Error("accepted a lost executable bit", err)
	}
	os.Chmod(dir+"/get-token", 0o700)
	if err := f.verify(root); err != nil {
		t.Error(err)
	}
}

// Dotfiles kept in a repository at $HOME.
func homeRepo(t *testing.T, ignore string) string {
	t.Helper()
	home := repo(t)
	put(t, home, ".gitignore", ignore)
	gitIn(t, home, "add", ".gitignore")
	gitIn(t, home, "commit", "-qm", "dotfiles")
	t.Setenv("HOME", home)
	return home
}

func TestFolderBelowHomeRepository(t *testing.T) {
	home := homeRepo(t, "*.private\n/shop/data/\n")
	put(t, home, ".git/info/exclude", "excluded\n")
	src := home + "/shop"
	for _, name := range []string{"a.private", "sub/b.private", "data/c", "excluded", "node_modules/dep", ".env"} {
		put(t, src, name, "PRIVATE")
	}
	put(t, src, "main.go", "ordinary")
	before := tree(t, home+"/.git")
	r, data := prepare(t, src)
	if bytes.Contains(data, []byte("PRIVATE")) || r.Files != 1 || r.Commits != 0 || r.Head != "" {
		t.Error(r)
	}
	b, _ := json.Marshal(r)
	for _, want := range []string{`"enclosing_repository":"` + home + `"`, `"a.private"`, `"sub/b.private"`, `"data/"`, `"excluded"`, `".env"`, "node_modules/dep"} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("missing %s in %s", want, b)
		}
	}
	if tree(t, home+"/.git") != before {
		t.Error("changed the repository at home")
	}
	dst := receive(t, data)
	if _, err := os.Stat(dst + "/.git"); !os.IsNotExist(err) {
		t.Error(err)
	}
	if _, data := prepare(t, src, "a.private"); bytes.Count(data, []byte("PRIVATE")) != 1 {
		t.Error("an exact inclusion sends that file alone")
	}
	// A repository made below a tracked file stays out, as anywhere else.
	put(t, src, "lib/old", "ordinary")
	gitIn(t, home, "add", "shop/lib/old")
	gitIn(t, home, "init", "-q", src+"/lib")
	if r, _ := prepare(t, src); r.Files != 1 || !strings.Contains(fmt.Sprint(r.Left), "nested repository") {
		t.Error(r)
	}
	// Dotfiles repositories also use a .git file or link.
	if err := os.Rename(home+"/.git", home+"/dotfiles"); err != nil {
		t.Fatal(err)
	}
	for _, link := range []func() error{
		func() error { return os.WriteFile(home+"/.git", []byte("gitdir: "+home+"/dotfiles\n"), 0o600) },
		func() error { return os.Symlink("dotfiles", home+"/.git") },
	} {
		if err := link(); err != nil {
			t.Fatal(err)
		}
		if r, data := prepare(t, src); bytes.Contains(data, []byte("PRIVATE")) || r.Files != 1 {
			t.Error(r)
		}
		os.Remove(home + "/.git")
	}
	put(t, home, ".git", "damaged")
	if _, _, err := Prepare(t.Context(), src, "shop", "", nil); err == nil || !strings.Contains(err.Error(), "git -C") {
		t.Error("sent files without the ignore rules", err)
	}
}

// Many dotfiles repositories ignore everything and add files by force.
func TestHomeRepositoryIgnoresEverything(t *testing.T) {
	home := homeRepo(t, "*\n")
	src := home + "/shop"
	put(t, src, "main.go", "PRIVATE")
	_, _, err := Prepare(t.Context(), src, "shop", "", nil)
	if err == nil || !strings.Contains(err.Error(), "git init") || !strings.Contains(err.Error(), src) {
		t.Fatal(err)
	}
	gitIn(t, home, "init", "-q", src)
	if r, _ := prepare(t, src); r.Files != 1 {
		t.Error("the suggested fix does not work", r)
	}
	nvim := home + "/.config/nvim"
	put(t, nvim, "lua/init.lua", "tracked")
	put(t, nvim, "cache", "PRIVATE")
	gitIn(t, home, "add", "-f", ".config/nvim/lua/init.lua")
	r, data := prepare(t, nvim)
	if r.Files != 1 || !bytes.Contains(data, []byte("tracked")) || bytes.Contains(data, []byte("PRIVATE")) || !strings.Contains(fmt.Sprint(r.Left), "cache") {
		t.Error(r)
	}
}

func TestHomeRepositoryFilters(t *testing.T) {
	home := homeRepo(t, "")
	src := home + "/shop"
	put(t, home, ".gitattributes", "shop/vault filter=git-crypt\n")
	put(t, src, "main.go", "ordinary")
	put(t, src, "vault", "PRIVATE")
	gitIn(t, home, "add", "shop/vault")
	gitIn(t, home, "config", "filter.git-crypt.clean", "touch ran && false")
	r, data := prepare(t, src)
	if bytes.Contains(data, []byte("PRIVATE")) || !strings.Contains(fmt.Sprint(r.Left), "git-crypt") {
		t.Error(r)
	}
	if _, data := prepare(t, src, "vault"); !bytes.Contains(data, []byte("PRIVATE")) {
		t.Error("lost the inclusion")
	}
}

// Without a command Git stores the file as it is, so there is nothing to hold.
func TestFilterNeedsConfiguration(t *testing.T) {
	src := repo(t)
	put(t, src, ".gitattributes", "vault filter=crypt.v2\n")
	put(t, src, "vault", "index")
	gitIn(t, src, "add", ".")
	put(t, src, "vault", "working")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	check := func(what, want string) {
		t.Helper()
		_, data := prepare(t, src)
		if b, err := os.ReadFile(receive(t, data) + "/vault"); err != nil || string(b) != want {
			t.Error(what, string(b), err)
		}
	}
	check("no configuration", "working")
	gitIn(t, src, "config", "filter.crypt.v2.smudge", "false")
	check("smudge only", "working")
	gitIn(t, src, "config", "filter.crypt.v2.clean", "")
	check("empty clean", "working")
	for _, key := range []string{"clean", "process"} {
		gitIn(t, src, "config", "filter.crypt.v2."+key, "false")
		check(key, "index")
		gitIn(t, src, "config", "--unset", "filter.crypt.v2."+key)
	}
	// Git LFS and others install themselves for the whole computer.
	system := t.TempDir() + "/gitconfig"
	if err := os.WriteFile(system, []byte("[filter \"crypt.v2\"]\n\tclean = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("GIT_CONFIG_NOSYSTEM") // restored by Setenv above
	t.Setenv("GIT_CONFIG_SYSTEM", system)
	check("system configuration", "index")
}

func TestFileModeFollowsGit(t *testing.T) {
	src := repo(t)
	put(t, src, "run", "script")
	put(t, src, "held", "index")
	put(t, src, ".gitattributes", "held filter=sops\n")
	past := time.Now().Add(-time.Minute)
	if err := os.Chtimes(src+"/held", past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(src+"/run", 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, src, "add", ".")
	gitIn(t, src, "commit", "-qm", "modes")
	gitIn(t, src, "config", "filter.sops.clean", "cat")
	gitIn(t, src, "config", "core.filemode", "false")
	for name, mode := range map[string]os.FileMode{"file": 0o700, "run": 0o600, "held": 0o700} {
		if err := os.Chmod(src+"/"+name, mode); err != nil {
			t.Fatal(err)
		}
	}
	if status := gitIn(t, src, "status", "--porcelain"); status != "" {
		t.Fatal("laptop should be clean", status)
	}
	check := func(t *testing.T) {
		t.Helper()
		r, data := prepare(t, src)
		if len(r.Changes) != 0 || len(r.Left) != 1 || r.Left[0].Edited {
			t.Error("reported an ignored mode change", r)
		}
		if status := gitIn(t, receive(t, data), "status", "--porcelain"); status != "" {
			t.Error("copy should be clean", status)
		}
	}
	t.Run("local", check)
	gitIn(t, src, "config", "core.filemode", "true")
	t.Run("environment override", func(t *testing.T) {
		t.Setenv("GIT_CONFIG_COUNT", "1")
		t.Setenv("GIT_CONFIG_KEY_0", "core.filemode")
		t.Setenv("GIT_CONFIG_VALUE_0", "false")
		check(t)
	})
}

func TestEditedHeldFiles(t *testing.T) {
	src := repo(t)
	gitIn(t, src, "config", "filter.sops.clean", "cat")
	put(t, src, ".gitattributes", "*.enc filter=sops\n*.bin filter=lfs\n")
	names := []string{"same.enc", "text.enc", "size.enc", "mode.enc", "late.enc", "same.bin", "text.bin", "same.flag", "text.flag"}
	for _, name := range names {
		put(t, src, name, "version https://git-lfs.github.com/spec/v1\n")
	}
	// A file written with the index in the same tick counts as edited.
	past := time.Now().Add(-time.Minute)
	for _, name := range names {
		if err := os.Chtimes(src+"/"+name, past, past); err != nil {
			t.Fatal(err)
		}
	}
	// Written after the index, so an equal size and time prove nothing.
	late := time.Now().Add(time.Hour)
	if err := os.Chtimes(src+"/late.enc", late, late); err != nil {
		t.Fatal(err)
	}
	gitIn(t, src, "add", ".")
	gitIn(t, src, "update-index", "--assume-unchanged", "same.flag", "text.flag")
	for _, ext := range []string{"enc", "bin", "flag"} {
		put(t, src, "text."+ext, "edit")
	}
	// Only the size differs from the stat data in the index.
	put(t, src, "size.enc", "shorter")
	if err := os.Chtimes(src+"/size.enc", past, past); err != nil {
		t.Fatal(err)
	}
	os.Chmod(src+"/mode.enc", 0o700)
	r, _ := prepare(t, src)
	if len(r.Left) != len(names) {
		t.Error(r.Left)
	}
	for _, x := range r.Left {
		if got := strings.Contains(x.Reason, "any edits stay here"); got != x.Edited || got == strings.HasPrefix(x.Path, "same") {
			t.Error(x.Path, x.Reason)
		}
	}
}

func TestSensitiveNamesCanBeIncluded(t *testing.T) {
	src := repo(t)
	put(t, src, ".gitignore", "ignored.key\nsecrets/\n")
	names := []string{"design-tokens.json", "reset-password.html", "ignored.key", ".env"}
	for _, name := range append(names, "secrets/a") {
		put(t, src, name, "value")
	}
	put(t, src, "big.key", "")
	if err := os.Truncate(src+"/big.key", maxFile+1); err != nil {
		t.Fatal(err)
	}
	r, _ := prepare(t, src)
	for _, x := range r.Left {
		if want := x.Path != "secrets/" && x.Path != "big.key"; x.Include != want {
			t.Error(x)
		}
	}
	prepare(t, src, names...)
}

func TestUntrackedDirectoryExceptions(t *testing.T) {
	for _, kind := range []string{"repository", "plain"} {
		t.Run(kind, func(t *testing.T) {
			src := t.TempDir()
			if kind == "repository" {
				gitIn(t, src, "init", "-q", "-b", "main")
			}
			put(t, src, ".gitignore", "uploads/*\n!uploads/.gitkeep\nconfig/*\n!config/new/\nignored/\n")
			for _, name := range []string{"uploads/.gitkeep", "config/new/app.yml"} {
				put(t, src, name, "KEEP")
			}
			for _, name := range []string{"uploads/image", "config/old/db", "ignored/deep/file"} {
				put(t, src, name, "PRIVATE")
			}
			r, data := prepare(t, src)
			if bytes.Count(data, []byte("KEEP")) != 2 || bytes.Contains(data, []byte("PRIVATE")) || r.UntrackedCount != 3 {
				t.Error(r)
			}
			if len(r.Left) != 3 || !strings.Contains(fmt.Sprint(r.Left), "ignored/ ") || strings.Contains(fmt.Sprint(r.Left), "deep") {
				t.Error(r.Left)
			}
		})
	}
}

func TestNonUTF8Path(t *testing.T) {
	src := repo(t)
	name := "sub/bad\xff.tmp"
	if err := os.Mkdir(src+"/sub", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, name), []byte("PRIVATE"), 0600); err != nil {
		if errors.Is(err, syscall.EILSEQ) || errors.Is(err, syscall.EINVAL) {
			t.Skip("the filesystem refuses non-UTF-8 names")
		}
		t.Fatal(err)
	}
	if _, in, err := Prepare(t.Context(), src, "shop", "", nil); err == nil {
		in.Close()
		t.Error("accepted a non-UTF-8 name")
	} else if !strings.Contains(err.Error(), fmt.Sprintf("%q", name)) || !strings.Contains(err.Error(), "Rename") {
		t.Error(err)
	}
	put(t, src, ".gitignore", "*.tmp\n")
	r, data := prepare(t, src)
	if len(r.Left) != 1 || r.Left[0].Path != name || bytes.Contains(data, []byte("PRIVATE")) {
		t.Error(r)
	}
	gitIn(t, src, "add", "-f", "--", name)
	if _, _, err := Prepare(t.Context(), src, "shop", "", nil); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", name)) || !strings.Contains(err.Error(), "git mv") {
		t.Errorf("tracked non-UTF-8 name: %v", err)
	}
}

func TestPlainEmptyFolders(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(src+"/logs/empty", 0700); err != nil {
		t.Fatal(err)
	}
	put(t, src, "logs/info", "keep")
	r, _ := prepare(t, src)
	if r.Files != 1 || len(r.Left) != 1 || r.Left[0].Path != "logs/empty/" || !strings.Contains(r.Left[0].Reason, "empty") {
		t.Error(r)
	}
}

func TestIncludedFilesStayIgnored(t *testing.T) {
	src := repo(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home+"/.config")
	put(t, home, ".config/git/ignore", "/global.txt\n")
	put(t, src, ".gitignore", "from-project\n")
	put(t, src, ".git/info/exclude", "/.env\n/private/\n/file\n")
	const special = "private/a*b?[3]\\ "
	for _, name := range []string{".env", special, "global.txt", "from-project", "new.txt", "sub/.env"} {
		put(t, src, name, "content")
	}
	_, data := prepare(t, src, ".env", special, "global.txt", "from-project", "file", "new.txt")
	dst := receive(t, data)
	for _, name := range []string{".env", special, "global.txt", "from-project"} {
		if _, err := os.Stat(filepath.Join(dst, name)); err != nil {
			t.Error(err)
		}
		gitIn(t, dst, "check-ignore", "-q", "--", name)
	}
	put(t, dst, "private/abx3", "ordinary")
	put(t, dst, "sub/.env", "ordinary")
	gitIn(t, dst, "add", "-A")
	if got := gitIn(t, dst, "diff", "--cached", "--name-only"); got != ".gitignore\nnew.txt\nprivate/abx3\nsub/.env\n" {
		t.Error("unexpected paths staged on the box")
	}
	if got := gitIn(t, src, "check-ignore", ".env"); got != ".env\n" {
		t.Error("source ignore changed")
	}
}

func TestIncludedIgnoreCannotAddPatterns(t *testing.T) {
	src := repo(t)
	put(t, src, "ignored/file\n*", "content")
	_, in, err := Prepare(t.Context(), src, "shop", "", []string{"ignored/file\n*"})
	if err == nil {
		in.Close()
		t.Fatal("accepted a newline in a local exclude pattern")
	}
}

func TestBringOmittedGitState(t *testing.T) {
	src := repo(t)
	for _, ref := range []string{"refs/notes/commits", "refs/notes/test", "refs/extra/saved", "refs/remotes/origin/main"} {
		gitIn(t, src, "update-ref", ref, "HEAD")
	}
	for _, key := range []string{"user.name", "user.email"} {
		gitIn(t, src, "config", key, "invented-identity")
		r, data := prepare(t, src)
		raw, _ := json.Marshal(r)
		if !bytes.Contains(raw, []byte(`"notes":2`)) || !bytes.Contains(raw, []byte(`"other_refs":1`)) ||
			!bytes.Contains(raw, []byte(`"local_identity":true`)) || r.RemoteRefs != 1 {
			t.Error("missing Git state in review")
		}
		if bytes.Contains(raw, []byte("invented-identity")) || bytes.Contains(data, []byte("invented-identity")) {
			t.Error("local identity in report or transfer")
		}
		gitIn(t, src, "config", "--unset", key)
	}
}
