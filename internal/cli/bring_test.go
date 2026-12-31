package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/bring"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/system"
)

func TestBringReview(t *testing.T) {
	isolate(t)
	register(t, config.Starter{Box: "lab", Provider: config.ProviderVM, Keys: []string{labKey}})
	src := t.TempDir()
	for i := range 23 {
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("new%02d", i)), []byte("PRIVATE"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".env", "token.json", "a\nb", "tail\x1b[2J"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("PRIVATE"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin = r
	defer func() { os.Stdin = old; r.Close() }()
	fmt.Fprintln(w, "yes")
	w.Close()
	code, out, msg := run("bring", "lab", src)
	if code != 2 || strings.Contains(out, "new22") || !strings.Contains(out, "--dry-run") || !strings.Contains(msg, "--yes") {
		t.Fatal(code, out, msg)
	}
	if strings.ContainsAny(out, "\x1b") || !strings.Contains(out, `"a\nb"`) {
		t.Fatal("raw control character", out)
	}
	buf := make([]byte, 4)
	if _, err := r.Read(buf); err != nil || string(buf) != "yes\n" {
		t.Fatal("read piped input")
	}
	code, out, msg = run("bring", "--dry-run", "lab", src)
	if code != 0 || !strings.Contains(out, "--json") || !strings.Contains(out, ".env") || strings.Contains(out, "PRIVATE") {
		t.Fatal(code, out, msg)
	}
	code, out, msg = run("bring", "lab", "--include", ".env", src, "--include", "token.json", "--dry-run", "--json", "--name", "shop")
	var result bringResult
	if code != 0 || json.Unmarshal([]byte(out), &result) != nil || result.Copied || result.Destination != "~/projects/shop" || len(result.Untracked) != 27 || len(result.Left) != 0 || strings.Contains(out, "PRIVATE") {
		t.Fatal(code, out, msg)
	}
	if _, err := os.Stat(lastBoxPath()); !os.IsNotExist(err) {
		t.Error("review wrote to registry")
	}
	if code, _, _ := run("bring"); code != 2 {
		t.Error(code)
	}
}

func TestBringOverSSH(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux receiver")
	}
	cfg := setUpBox(t)
	stub := stubSSH(t)
	stub.write("scp", "#!/bin/sh\necho \"$*\" >> \"$KB_SSH_STUB/uploads\"\n", 0o755)
	stub.write("session", `#!/bin/sh
case "$1" in
  'uname -m') uname -m ;;
  'mktemp -d') echo /tmp/tmp.abc ;;
  *__bring*)
    printf '%s' "$1" > "$KB_SSH_STUB/script"
    cat > "$KB_SSH_STUB/data"
    echo received ;;
  *) exit 97 ;;
esac
`, 0o755)
	src := t.TempDir()
	if err := os.WriteFile(src+"/.env", []byte("PRIVATE"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, msg bytes.Buffer
	o := options{name: "shop", project: src, include: []string{".env"}}
	ask := func(answer string) int {
		msg.Reset()
		out.Reset()
		return cmdBring(t.Context(), cfg, o, prompt.New(strings.NewReader(answer), &msg, true), &out, &msg)
	}
	if code := ask("no\n"); code == 0 || strings.Count(msg.String(), "Copy this project") != 1 {
		t.Fatal(code, msg.String())
	}
	if _, err := os.Stat(stub.dir + "/uploads"); !os.IsNotExist(err) {
		t.Error("uploaded before confirmation")
	}
	if code := ask("yes\n"); code != 0 || !strings.Contains(out.String(), "Next:\nkeelbox attach lab") || !strings.Contains(out.String(), "cd ~/projects/shop && claude") || strings.Contains(out.String()+msg.String(), "PRIVATE") {
		t.Fatal(code, out.String(), msg.String())
	}
	if strings.Count(out.String()+msg.String(), bringWarningText) != 1 || strings.Count(msg.String(), "Not sent") != 1 || strings.Count(msg.String(), ".env") != 1 {
		t.Error(out.String(), msg.String())
	}
	uploads, _ := os.ReadFile(stub.dir + "/uploads")
	script, _ := os.ReadFile(stub.dir + "/script")
	if strings.Count(string(uploads), "\n") != 1 || !strings.Contains(string(uploads), "StrictHostKeyChecking=yes") || !strings.Contains(string(script), "/var/lib/keelbox/stage/bring.") || !strings.Contains(string(script), "__bring lab agent projects") || strings.Contains(string(script)+string(uploads), "PRIVATE") {
		t.Fatalf("%s %s", uploads, script)
	}
	for line := range strings.SplitSeq(string(script), "\n") {
		if strings.Contains(line, "__bring") {
			break
		}
		if (strings.Contains(line, "sudo ") || strings.HasPrefix(line, "rm")) && !strings.Contains(line, "</dev/null") {
			t.Error("can read stdin", line)
		}
	}
	o.yes = true
	cfg.Agents = []string{config.AgentCodex}
	if code := ask(""); code != 0 || !strings.Contains(out.String(), bringWarningText) ||
		!strings.HasSuffix(out.String(), "keelbox attach lab\ncd ~/projects/shop && codex\n") {
		t.Error(code, out.String())
	}
	o.json = true
	for _, tc := range []struct {
		agents []string
		start  string
	}{
		{[]string{config.AgentCodex, config.AgentClaudeCode}, "cd ~/projects/shop && codex"},
		{[]string{config.AgentClaudeCode}, "cd ~/projects/shop && claude"},
		{[]string{}, "cd ~/projects/shop"},
	} {
		cfg.Agents = tc.agents
		var result bringResult
		if code := ask(""); code != 0 || json.Unmarshal(out.Bytes(), &result) != nil || !strings.Contains(out.String(), bringWarningText) ||
			!result.Copied || !slices.Equal(result.Next, []string{"keelbox attach lab", tc.start}) || strings.Contains(out.String(), "PRIVATE") {
			t.Errorf("agents %v: %d %s %s", tc.agents, code, out.String(), msg.String())
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(home+"/projects", 0o700); err != nil {
		t.Fatal(err)
	}
	stream, err := os.Open(stub.dir + "/data")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if code := receiveProject(t.Context(), "projects", stream); code != 0 {
		t.Fatal(code)
	}
	if data, err := os.ReadFile(home + "/projects/shop/.env"); err != nil || string(data) != "PRIVATE" {
		t.Fatal(err)
	}
}

func TestBringReceiveErrors(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux binary")
	}
	cfg := setUpBox(t)
	stub := stubSSH(t)
	stub.write("scp", "#!/bin/sh\nexit 0\n", 0o755)
	stub.write("session", `#!/bin/sh
case "$1" in
  'uname -m') uname -m ;;
  'mktemp -d') echo /tmp/tmp.abc ;;
  df*) echo 'Filesystem Available'; echo '/dev/vda1 0' ;;
  *__bring*) cat >/dev/null; case "$KB_RECEIVE_STATUS" in
      255) echo "Connection reset by peer" >&2 ;;
      1) echo "install: PRIVATE: No space left on device" >&2 ;;
      *) echo PRIVATE >&2 ;;
    esac; exit "$KB_RECEIVE_STATUS" ;;
  *) exit 97 ;;
esac
`, 0o755)
	o := options{project: t.TempDir(), yes: true, json: true}
	for status, want := range map[int]string{
		0: "missing project receipt", 1: "/dev/vda1", 255: "Lost the connection to lab. Check the destination with keelbox ssh lab",
		bringExists: "--name", bringSpace: "df -h -- projects", bringConfig: "keelbox doctor lab",
		bringFailed: "verify", 44: "another copy", 45: "projects directory", 46: "git -C",
		47: "retry with keelbox bring lab",
	} {
		t.Setenv("KB_RECEIVE_STATUS", fmt.Sprint(status))
		var out, msg bytes.Buffer
		wantCode := 1
		if status == 44 {
			wantCode = 44
		}
		if code := cmdBring(t.Context(), cfg, o, noPrompt(), &out, &msg); code != wantCode || !strings.Contains(msg.String(), want) || strings.Contains(msg.String(), "PRIVATE") || out.Len() != 0 {
			t.Fatal(code, out.String(), msg.String())
		}
		if status == 1 && !strings.Contains(msg.String(), "df -h /var/lib/keelbox/stage") {
			t.Fatal(msg.String())
		}
	}
}

const bringWarningText = "The agent can read and send on every file and the full commit history."

func TestBringFirstReview(t *testing.T) {
	cfg := setUpBox(t)
	src := t.TempDir()
	t.Chdir(src)
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.org"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	write := func(name, value string) {
		if err := os.WriteFile(name, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	for _, name := range []string{"one", "two", "gone", "flagged", "token.yml", "old.key"} {
		write(name, "v1")
	}
	git("add", ".")
	git("commit", "-qm", "initial")
	git("rm", "old.key")
	git("commit", "-qm", "remove")
	git("branch", "elsewhere")
	git("tag", "release")
	git("remote", "add", "origin", "git@github.com:me/shop.git")
	git("update-index", "--assume-unchanged", "flagged")
	write("one", "v2")
	git("add", "one")
	write("one", "v3")
	write("two", "v2")
	os.Remove("gone")
	write(".gitignore", "*.tmp\ncache/\n.env\n")
	os.Mkdir("cache", 0700)
	for i := range 80 {
		write(fmt.Sprintf("%02d.tmp", i), "discarded")
		write(fmt.Sprintf("cache/%02d", i), "discarded")
	}
	write("new", "v1")
	write(".env", "PRIVATE")
	write("z.key", "PRIVATE")
	write("x\u009b\u202ey", "file")
	var out, msg bytes.Buffer
	o := options{dryRun: true, name: "shop"}
	runReview := func() string {
		out.Reset()
		msg.Reset()
		if code := cmdBring(t.Context(), cfg, o, noPrompt(), &out, &msg); code != 0 {
			t.Fatal(code, msg.String())
		}
		return out.String()
	}
	screen := runReview()
	if msg.Len() != 0 {
		t.Errorf("progress without a terminal: %s", msg.String())
	}
	onTerminal(t, true)
	runReview()
	if strings.Count(msg.String(), "Packing") != 1 || strings.Count(msg.String(), "\n") != 1 {
		t.Errorf("want one packing line on a terminal: %q", msg.String())
	}
	if strings.Count(screen, "\n") > 40 || !strings.Contains(screen, `"old.key" (sensitive name, only in older commits)`) || strings.Contains(screen, "cache/00") || strings.Contains(screen, "PRIVATE") {
		t.Error(screen)
	}
	for _, label := range []string{"~/projects/shop", "2 commits", "one", "two", "gone", "token.yml", "new", "Not sent", ".env", "To send it: keelbox bring lab --include .env", "z.key", "cache/", "1 tag", "1 other branch", "Remotes", "origin", "assume-unchanged", "flagged", "--json", bringWarningText} {
		if !strings.Contains(screen, label) {
			t.Errorf("missing %q in %s", label, screen)
		}
	}
	if !strings.Contains(screen, "80 entries") {
		t.Errorf("missing ignored directory count: %s", screen)
	}
	if strings.Index(screen, "Not sent") > strings.Index(screen, "z.key") || strings.Index(screen, "z.key") > strings.Index(screen, "cache/") {
		t.Error(screen)
	}
	o.json = true
	raw := runReview()
	if msg.Len() != 0 {
		t.Errorf("progress with JSON: %s", msg.String())
	}
	if !json.Valid([]byte(raw)) || strings.ContainsAny(raw, "\u009b\u202e") {
		t.Error("bad JSON escaping")
	}
	for _, v := range []string{bringWarningText, "one", "two", "gone", "old.key", "z.key", "79.tmp", "assume-unchanged", "flagged", `\u009b\u202e`} {
		if !strings.Contains(raw, v) {
			t.Errorf("JSON missing %q", v)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if code := cmdBring(ctx, cfg, o, noPrompt(), &out, &msg); code != 130 {
		t.Error(code)
	}
}

func TestBringReceiverChecksAppliedConfig(t *testing.T) {
	x := system.NewFake()
	lastApplied(t, x, laptopA)
	for _, args := range [][3]string{{"other", "agent", "projects"}, {"acme", "admin", "projects"}, {"acme", "agent", "other"}} {
		if code := bringAsRoot(x, args[0], args[1], args[2]); code != bringConfig {
			t.Error(args, code)
		}
	}
	// Only a match gets as far as the account switch, which needs a real UID.
	if code := bringAsRoot(x, "acme", "agent", "projects"); code != bringStart {
		t.Error(code)
	}
	t.Setenv("HOME", t.TempDir())
	if code := receiveProject(t.Context(), "projects", strings.NewReader(`{"Name":"shop"}`)); code != bringMissing {
		t.Error(code)
	}
}

// The terminal signals both the child and keelbox. The child can exit
// before the parent's signal handler has cancelled its context.
func TestBringInterruptedChild(t *testing.T) {
	cfg := setUpBox(t)
	src := t.TempDir()
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if err := os.WriteFile(dir+"/git", []byte("#!/bin/sh\nkill -INT $$\nexit 130\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var out, msg bytes.Buffer
	if code := cmdBring(t.Context(), cfg, options{project: src, dryRun: true}, noPrompt(), &out, &msg); code != 130 {
		t.Fatal(code, msg.String())
	}
}

func TestBringNamesOldHistoryFaults(t *testing.T) {
	cfg := setUpBox(t)
	r := bringResult{Box: cfg.Box}
	cmd := exec.Command("sh", "-c", "exit 46")
	var msg bytes.Buffer
	if code := bringError(cmd.Run(), r, "lab", options{project: "./my shop"}, &msg); code != 1 {
		t.Error(code)
	}
	for _, want := range []string{"history", "git -C './my shop' fsck", "without .git", "keelbox bring lab"} {
		if !strings.Contains(msg.String(), want) {
			t.Errorf("missing %q in %s", want, msg.String())
		}
	}
	if strings.Contains(msg.String(), "space") || strings.Contains(msg.String(), "permissions") {
		t.Error(msg.String())
	}
}

func TestBringReceiverReportsBadHistory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux receiver")
	}
	src := t.TempDir()
	sh := func(script string) {
		t.Helper()
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = src
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v", out, err)
		}
	}
	sh(`git init -q -b main
echo a >file
git add file
blob=$(git rev-parse :file)
tree=$(printf '100644 blob %s\t.git\n' "$blob" | git mktree)
git update-ref HEAD "$(git -c user.name=Test -c user.email=test@example.org commit-tree "$tree" -m bad)"`)
	_, in, err := bring.Prepare(t.Context(), src, "shop", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(home+"/projects", 0o700); err != nil {
		t.Fatal(err)
	}
	if code := receiveProject(t.Context(), "projects", in); code != 46 {
		t.Error(code)
	}
}

func bringScreen(t *testing.T, src string) string {
	t.Helper()
	cfg := setUpBox(t)
	var out, msg bytes.Buffer
	if code := cmdBring(t.Context(), cfg, options{dryRun: true, name: "shop", project: src}, noPrompt(), &out, &msg); code != 0 {
		t.Fatal(code, msg.String())
	}
	return out.String()
}

func bringFixture(t *testing.T, script string) string {
	t.Helper()
	src := t.TempDir()
	cmd := exec.Command("sh", "-ec", script)
	cmd.Dir = src
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	return src
}

func TestBringGroupsFilteredFiles(t *testing.T) {
	src := bringFixture(t, `git init -q -b main
git config filter.sops.clean cat
git config filter.other.clean cat
echo '*.enc filter=sops
*.oth filter=other
*.bin filter=lfs' >.gitattributes
for n in $(seq 20); do echo v1 >"$n.enc"; echo 'version https://git-lfs.github.com/spec/v1' >"$n.bin"; done
echo v1 >only.oth
touch -d '1 minute ago' ./*.enc ./*.bin ./*.oth
git add .
echo edited >7.enc
echo edited >8.bin`)
	screen := bringScreen(t, src)
	for _, want := range []string{
		`20 files, including "1.enc" (Git filter sops, only the index version goes)`,
		`    "7.enc" (edited, any edits stay here)`,
		"To send it: keelbox bring lab --include 7.enc " + src + " --name shop",
		`"only.oth" (Git filter other, only the index version goes)`,
		`20 files, including "1.bin" (Git LFS object, only the index version goes)`,
		`    "8.bin" (edited, any edits stay here)`,
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("missing %q in %s", want, screen)
		}
	}
	for _, bad := range []string{"2.enc", "2.bin", "--include 8.bin"} {
		if strings.Contains(screen, bad) {
			t.Errorf("unexpected %q in %s", bad, screen)
		}
	}
}

func TestBringNamesEveryNewFilteredFile(t *testing.T) {
	src := bringFixture(t, `git init -q -b main
git config filter.sops.clean cat
echo '*.enc filter=sops' >.gitattributes
for n in 1 2 3 4 5 6 7 8; do echo PRIVATE >"$n.enc"; done`)
	screen := bringScreen(t, src)
	sending, left, _ := strings.Cut(screen, "Not sent")
	for i := 1; i <= 8; i++ {
		name := fmt.Sprintf("%d.enc", i)
		if strings.Contains(sending, name) || !strings.Contains(left, fmt.Sprintf("%q (Git filter sops, working file may contain plaintext)", name)) ||
			!strings.Contains(left, "--include "+name+" ") {
			t.Fatalf("missing warning for %s in %s", name, screen)
		}
	}
}

func TestBringSingularAndHints(t *testing.T) {
	src := bringFixture(t, `git init -q -b main
for n in 1 2 3 4 5 6 7; do echo v1 >"c$n"; done
git add .
for n in 1 2 3 4 5 6 7; do echo new >"n$n"; done
for n in 1 2 3 4 5 6; do echo old >"$n.tmp"; done
echo '*.tmp' >>.git/info/exclude
echo x >design-tokens.json
echo x >reset-password.html
for n in 1 2 3 4; do git remote add "r$n" "git@example.org:me/$n.git"; done`)
	screen := bringScreen(t, src)
	for _, want := range []string{"1 more changed file\n", "1 more file\n", "1 more excluded file\n", "1 more remote setting\n", "--include design-tokens.json", "--include reset-password.html"} {
		if !strings.Contains(screen, want) {
			t.Errorf("missing %q in %s", want, screen)
		}
	}
}

func TestBringNamesSensitiveFilesBeyondReviewLimit(t *testing.T) {
	src := bringFixture(t, `git init -q -b main
for n in 1 2 3 4 5 6 7 8; do
  echo v1 >"change$n"
  echo v1 >"new$n"
  echo v1 >"$n.tmp"
done
echo '*.tmp' >.git/info/exclude
echo v1 >tracked.agekey
git add change* tracked.agekey`)
	names := []string{"terraform.tfstate.backup", "z.agekey", ".s3cfg", ".boto", ".my.cnf", ".psql_history", "z_history", ".mcp.json", ".yarnrc.yml", "shop-firebase-adminsdk-abc.json"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(src, name), []byte("PRIVATE"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	screen := bringScreen(t, src)
	sending, left, _ := strings.Cut(screen, "Not sent")
	if !strings.Contains(sending, `"tracked.agekey" (staged, sensitive name, tracked by Git)`) || strings.Contains(screen, "PRIVATE") {
		t.Error(screen)
	}
	for _, name := range names {
		if !strings.Contains(left, fmt.Sprintf("%q (", name)) || !strings.Contains(left, "--include "+name+" ") {
			t.Error("missing sensitive exclusion", name)
		}
	}
}

func TestBringSaysFolderIsBelowHomeRepository(t *testing.T) {
	home := bringFixture(t, "git init -q -b main; mkdir shop; echo a >shop/file")
	cfg := setUpBox(t)
	t.Setenv("HOME", home)
	var out, msg bytes.Buffer
	if code := cmdBring(t.Context(), cfg, options{dryRun: true, project: home + "/shop"}, noPrompt(), &out, &msg); code != 0 {
		t.Fatal(code, msg.String())
	}
	if !strings.Contains(out.String(), "Only this folder goes") || !strings.Contains(out.String(), "ignore rules") {
		t.Error(out.String())
	}
}

func TestBringNextNamesAnyConfiguredAgent(t *testing.T) {
	for _, tc := range []struct{ agents, want string }{
		{"claude-code,codex", "cd ~/projects/shop && claude"},
		{"codex,claude-code", "cd ~/projects/shop && codex"},
		{"antigravity", "cd ~/projects/shop && agy"},
		{"opencode", "cd ~/projects/shop && opencode"},
		{"", "cd ~/projects/shop"},
	} {
		var agents []string
		if tc.agents != "" {
			agents = strings.Split(tc.agents, ",")
		}
		if got := bringNext("acme", "~/projects/shop", agents); got[0] != "keelbox attach acme" || got[1] != tc.want {
			t.Errorf("%q: %q", tc.agents, got)
		}
	}
}

func TestBringReceiverSIGTERM(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("Linux receiver runs as the agent")
	}
	if os.Getenv("KB_RECEIVER_TEST") == "1" {
		if code := Main([]string{"__receive", "projects"}, io.Discard, io.Discard); code != bringFailed {
			t.Fatal(code)
		}
		return
	}
	home := t.TempDir()
	parent := filepath.Join(home, "projects")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBringReceiverSIGTERM$")
	cmd.Env = append(os.Environ(), "HOME="+home, "KB_RECEIVER_TEST=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(in, `{"Name":"stall","Format":"sha1","Pack":1000000}PACK`); err != nil {
		t.Fatal(err)
	}
	for {
		if dirs, _ := filepath.Glob(parent + "/.keelbox-bring-*/project/.git/objects"); len(dirs) == 1 {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("receiver did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("receiver did not exit cleanly on first SIGTERM: %v (%v)", err, ctx.Err())
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatalf("abandoned attempt: %v %v", entries, err)
	}
}

func TestBringCountsUncommittedFiles(t *testing.T) {
	src := bringFixture(t, `git init -q -b main
for n in 1 2 3 4 5 6 7 8 9; do echo v1 >"c$n"; done
git add .
git -c user.name=test -c user.email=t@example.org commit -qm first
echo v2 > c1
git add c1
echo v3 > c1
echo v1 > c10`)
	if screen := bringScreen(t, src); !strings.Contains(screen, "Sending 10 files, 2 with uncommitted changes") {
		t.Error(screen)
	}
	if err := os.Remove(filepath.Join(src, "c2")); err != nil {
		t.Fatal(err)
	}
	if screen := bringScreen(t, src); !strings.Contains(screen, "Sending 9 files, 2 with uncommitted changes, plus 1 other Git change") {
		t.Error(screen)
	}
}

func TestBringCheckoutWarnings(t *testing.T) {
	src := bringFixture(t, `git init -q -b main
git config core.ignorecase true
git config core.autocrlf true
mkdir Lib
printf 'text\n' > Lib/file
printf 'binary\0' > image
git add .
printf 'binary\0\r\n' > image
printf 'new\r\n' > untracked`)
	if got := bringScreen(t, src); strings.Contains(got, "core.autocrlf") || strings.Contains(got, "core.ignorecase") {
		t.Error(got)
	}
	putSetting(t, src, "Lib/file", "text\r\n")
	if err := os.Rename(src+"/Lib", src+"/lib"); err != nil {
		t.Fatal(err)
	}
	putSetting(t, src, "lib/extra", "another")
	got := bringScreen(t, src)
	for _, want := range []string{"core.autocrlf=true", "CRLF", "core.ignorecase=true", `"Lib"`, `"lib"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.autocrlf")
	for _, value := range []string{"input", "false"} {
		t.Setenv("GIT_CONFIG_VALUE_0", value)
		if got := bringScreen(t, src); strings.Contains(got, "core.autocrlf") {
			t.Error(got)
		}
	}
}

func TestBringSensitiveSourceReview(t *testing.T) {
	src := bringFixture(t, `git init -q -b main
for n in 1 2 3 4 5 6 7 8; do echo source >"0$n"; done
mkdir -p internal/secrets src/credentials
touch secrets.sh passwords.md .env.md internal/secrets/store.go src/credentials/index.ts
touch tracked-token.py
git add tracked-token.py`)
	screen := bringScreen(t, src)
	sending, left, _ := strings.Cut(screen, "Not sent")
	for _, name := range []string{"secrets.sh", "passwords.md", ".env.md", "internal/secrets/store.go", "src/credentials/index.ts"} {
		if !strings.Contains(sending, fmt.Sprintf("%q (untracked, sensitive name)", name)) || strings.Contains(left, name) {
			t.Errorf("missing untracked warning for %q", name)
		}
	}
	if !strings.Contains(sending, `"tracked-token.py" (staged, sensitive name, tracked by Git)`) {
		t.Error("missing tracked source warning")
	}
}

func TestBringLocalReceiver(t *testing.T) {
	isolate(t)
	cfg := labBox(t, "192.0.2.10", 22)
	cfg.Target.Provider = config.ProviderLocal
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	stub := `#!/bin/sh
[ "$1" = -n ] && [ "$2" = -- ] && [ "$3" = "$KB_SELF" ] &&
[ "$4" = __bring ] && [ "$5" = lab ] && [ "$6" = agent ] && [ "$7" = projects ] || exit 99
cat >/dev/null
exit "$KB_STATUS"
`
	if err := os.WriteFile(bin+"/sudo", []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KB_SELF", self)
	o := options{project: t.TempDir(), yes: true}
	for status, want := range map[int]string{
		0: "Copied to", bringConfig: "applied box", bringStart: "start the receiver as the agent",
		1: "sudo -v && keelbox bring lab", 126: "Nothing copied", 127: "Nothing copied",
	} {
		t.Setenv("KB_STATUS", fmt.Sprint(status))
		var out, msg bytes.Buffer
		code := cmdBring(t.Context(), cfg, o, noPrompt(), &out, &msg)
		if (code == 0) != (status == 0) || !strings.Contains(out.String()+msg.String(), want) || strings.Contains(msg.String(), "Check the destination") {
			t.Errorf("wrong local result for exit %d", status)
		}
	}
}

func TestBringReviewWithPrompt(t *testing.T) {
	isolate(t)
	cfg := labBox(t, "192.0.2.10", 22)
	for _, json := range []bool{false, true} {
		var terminal, stdout, stderr bytes.Buffer
		p := prompt.New(strings.NewReader("no\n"), &terminal, true)
		o := options{project: t.TempDir(), json: json}
		code := cmdBring(t.Context(), cfg, o, p, &stdout, &stderr)
		before, _, asked := strings.Cut(terminal.String(), "Copy this project")
		if code != 1 || !asked || !strings.Contains(before, "Destination") || !strings.Contains(before, bringWarningText) || stdout.Len() != 0 {
			t.Errorf("review missing before prompt (JSON %t)", json)
		}
	}
}

func TestBringGitReview(t *testing.T) {
	src := bringFixture(t, `git init -q -b main
git config user.name invented-identity
git config user.email invented-email
echo edit >file
git add file
git -c user.name=Test -c user.email=test@example.org commit -qm first
git update-ref refs/notes/commits HEAD
git update-ref refs/extra/saved HEAD
echo /.env >.git/info/exclude
touch .env`)
	cfg := setUpBox(t)
	var out, msg bytes.Buffer
	o := options{dryRun: true, project: src, include: []string{".env"}}
	if code := cmdBring(t.Context(), cfg, o, noPrompt(), &out, &msg); code != 0 {
		t.Fatal(code)
	}
	screen := out.String()
	for _, want := range []string{"1 notes ref", "1 other ref", "git config user.name", "git config user.email", ".git/info/exclude", ".env"} {
		if !strings.Contains(screen, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(screen, "invented-") || strings.Count(screen, "git config user.name") != 1 || strings.Contains(screen, "0 tags") {
		t.Error("unexpected identity in review")
	}
}
