package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/provider"
)

func TestShellWords(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"ls", "-la", "/tmp"}, "ls -la /tmp"},
		{[]string{"ls", "my dir"}, "ls 'my dir'"},
		{[]string{"echo", "it's", "$HOME"}, `echo 'it'\''s' '$HOME'`},
		{[]string{"sh", "-c", "cd x && make"}, "sh -c 'cd x && make'"},
		{[]string{""}, "''"},
		{[]string{"ls", "/e*"}, "ls '/e*'"},
		{[]string{"rm", "-rf", "x"}, "rm -rf x"},
		{[]string{"echo", "a\nb"}, "echo 'a\nb'"},
		{[]string{"echo", "café"}, "echo 'café'"},
	} {
		if got := shellWords(c.in); got != c.want {
			t.Errorf("%q: %s, want %s", c.in, got, c.want)
		}
	}
	// What sh makes of the quoted words is the words themselves.
	out, err := exec.Command("sh", "-c", shellWords(append([]string{"printf", "%s|"}, quotingCases...))).Output()
	if err != nil || string(out) != quotingWant() {
		t.Errorf("sh read the words as %q, %v; want %q", out, err, quotingWant())
	}
}

// quotingCases are words a shell changes when they reach it unquoted:
// spaces, quotes, $, command substitution, globs that match (/e* is /etc on
// any box), a newline, a leading -, an empty word and words outside ASCII.
var quotingCases = []string{
	"a  b", "it's", `say "hi"`, "$HOME", "${HOME}", "`id`", "$(id)", "/e*", "*", "[a]", "{a,b}", "~",
	"-n", "--", "-rf /", "", "line one\nline two", "ends\n", "tab\there", `back\slash`,
	"a;b", "a&&b", "a|b", "#c", "!x", "café ☃", "日本語",
}

// quotingWant is what printf '%s|' prints for quotingCases.
func quotingWant() string { return strings.Join(quotingCases, "|") + "|" }

// On this machine as the box: the command gets its words as given, its
// input, and keelbox exits with its code.
func TestRunOnBoxHere(t *testing.T) {
	cfg, _ := fakeVendors(t)
	var out, errb bytes.Buffer
	o := options{hasRemote: true, remote: []string{"sh", "-c", `printf '%s|' "$0" "$1"; exit 7`, "a b", "c'd"}}
	if code := runOnBox(context.Background(), cfg, o, "kbtest", &out, &errb); code != 7 || out.String() != "a b|c'd|" {
		t.Errorf("%d %q %q", code, out.String(), errb.String())
	}
	out.Reset()
	o.remote = append([]string{"printf", "%s|"}, quotingCases...)
	if code := runOnBox(context.Background(), cfg, o, "kbtest", &out, &errb); code != 0 || out.String() != quotingWant() {
		t.Errorf("words: %d %q, want %q", code, out.String(), quotingWant())
	}
	o.remote = nil
	if code := runOnBox(context.Background(), cfg, o, "kbtest", &out, &errb); code != 2 || !strings.Contains(errb.String(), "keelbox ssh lab -- uptime") {
		t.Errorf("no command: %d %s", code, errb.String())
	}
}

// Over SSH: no terminal (-T), the command's own exit code, and 255 with
// what to check when ssh did not log in. A host key not pinned is refused
// without a question.
func TestRunOnBoxOverSSH(t *testing.T) {
	cfg, _ := fakeVendors(t)
	cfg.Target.Provider = config.ProviderSSH
	cfg.Target.SSH.Host, cfg.Target.SSH.Port = "192.0.2.10", 22
	bin := t.TempDir()
	// A fake ssh: it fails like ssh itself when FAIL is set; otherwise it
	// runs LocalCommand, as ssh does once logged in, then the command.
	script := `#!/bin/sh
[ -n "$FAIL" ] && { echo "ssh: connect to host: Connection refused" >&2; exit 255; }
tty=no
while [ $# -gt 0 ]; do
  case "$1" in
    -o) case "$2" in LocalCommand=*) sh -c "${2#LocalCommand=}";; esac; shift 2;;
    -T) tty=T; shift;;
    -p|-i) shift 2;;
    --) shift; break;;
    *) shift;;
  esac
done
[ "$tty" = T ] || exit 99
exec sh -c "$1"
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	runAs := func(admin bool, args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := runOnBox(context.Background(), cfg, options{hasRemote: true, remote: args, admin: admin}, "kbtest", &out, &errb)
		return code, out.String(), errb.String()
	}
	run := func(args ...string) (int, string, string) { return runAs(false, args...) }
	if code, _, e := run("true"); code != exitNoConnection || !strings.Contains(e, "no pinned host key for lab at 192.0.2.10") || !strings.Contains(e, "keelbox ssh lab") {
		t.Errorf("not pinned: %d %s", code, e)
	}
	s := provider.FromConfig(cfg)
	s.Host, s.Port = "192.0.2.10", 22
	if err := s.Pin([]provider.HostKey{{Type: "ssh-ed25519", Blob: "AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"}}); err != nil {
		t.Fatal(err)
	}
	if code, out, e := run("sh", "-c", "echo hi; exit 255"); code != 255 || out != "hi\n" || e != "" {
		t.Errorf("the command's own 255: %d %q %q", code, out, e)
	}
	if code, out, _ := run("echo", "a  b"); code != 0 || out != "a  b\n" {
		t.Errorf("words: %d %q", code, out)
	}
	if code, out, _ := run(append([]string{"printf", "%s|"}, quotingCases...)...); code != 0 || out != quotingWant() {
		t.Errorf("words: %d %q, want %q", code, out, quotingWant())
	}
	// Longer than the system lets one command be: ssh never starts, and
	// keelbox says how to pass it, with --admin kept. On Linux one argument
	// may be at most 128 KiB, a smaller limit than the whole command's.
	sizes := []int{2 << 20}
	if runtime.GOOS == "linux" {
		sizes = append(sizes, 140_000)
	}
	for _, n := range sizes {
		if code, out, e := run("printf", "%s", strings.Repeat("x", n)); code != exitNoConnection || out != "" || !strings.Contains(e, "too long") || !strings.Contains(e, "keelbox ssh lab -- sh < script.sh") {
			t.Errorf("too long, %d bytes: %d %q %s", n, code, out, e)
		}
		if code, _, e := runAs(true, "printf", "%s", strings.Repeat("x", n)); code != exitNoConnection || !strings.Contains(e, "keelbox ssh lab --admin -- sh < script.sh") {
			t.Errorf("too long as the admin, %d bytes: %d %s", n, code, e)
		}
	}
	t.Setenv("FAIL", "1")
	if code, _, e := run("true"); code != exitNoConnection || !strings.Contains(e, "could not log in to lab as kbtest at 192.0.2.10; the command did not run") {
		t.Errorf("no connection: %d %s", code, e)
	}
	if code, _, e := runAs(true, "true"); code != exitNoConnection || !strings.HasSuffix(strings.TrimSpace(e), "Check on a terminal: keelbox ssh lab --admin") {
		t.Errorf("no connection as the admin: %d %s", code, e)
	}
}

// useFakeSudo puts the test binary on PATH as sudo, standing in for sudo
// -iu USER -- CMD, and makes keelbox run as someone other than kbtest, so
// that shell.local goes through it. It returns the directory on PATH.
func useFakeSudo(t *testing.T) string {
	t.Helper()
	t.Setenv("USER", "someone-else")
	bin := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, "sudo")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv(fakeSudoEnv, "1")
	return bin
}

// On this machine as another account, through sudo -i: sudo escapes the
// command for the login shell, which expanded $NAME and joined lines in the
// words before viaSudoLogin. The fake sudo escapes as sudo and sudo-rs do.
func TestRunOnBoxHereThroughSudo(t *testing.T) {
	cfg, _ := fakeVendors(t)
	bin := useFakeSudo(t)
	var out, errb bytes.Buffer
	o := options{hasRemote: true, remote: append([]string{"printf", "%s|"}, quotingCases...)}
	if code := runOnBox(context.Background(), cfg, o, "kbtest", &out, &errb); code != 0 || out.String() != quotingWant() {
		t.Errorf("words: %d %q %q, want %q", code, out.String(), errb.String(), quotingWant())
	}
	out.Reset()
	c := (&shell{user: "kbtest"}).local(context.Background(), shellWords([]string{"sh", "-c", "cat; exit 7"}))
	c.Stdin, c.Stdout = strings.NewReader("in\n"), &out
	if err := c.Run(); commandExit(context.Background(), err) != 7 || out.String() != "in\n" {
		t.Errorf("stdin and exit code: %v %q", err, out.String())
	}

	// Longer than the system lets one command be: keelbox says so and how
	// to pass it, with --admin kept, and nothing runs. On Linux 100,000
	// bytes are within the whole command's limit but, as base64, over one
	// argument's 128 KiB.
	sizes := []int{2 << 20}
	if runtime.GOOS == "linux" {
		sizes = append(sizes, 100_000)
	}
	for _, n := range sizes {
		for _, admin := range []bool{false, true} {
			out.Reset()
			errb.Reset()
			o := options{hasRemote: true, remote: []string{"printf", "%s", strings.Repeat("x", n)}, admin: admin}
			want := "keelbox ssh lab -- sh < script.sh"
			if admin {
				want = "keelbox ssh lab --admin -- sh < script.sh"
			}
			if code := runOnBox(context.Background(), cfg, o, "kbtest", &out, &errb); code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "too long") || !strings.Contains(errb.String(), want) {
				t.Errorf("too long, %d bytes, admin %v: %d %q %q", n, admin, code, out.String(), errb.String())
			}
		}
	}

	// Ctrl-C before the command starts is Ctrl-C, not a failure to start.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	errb.Reset()
	if code := runOnBox(ctx, cfg, options{hasRemote: true, remote: []string{"true"}}, "kbtest", &out, &errb); code != exitInterrupted || strings.Contains(errb.String(), "could not start") {
		t.Errorf("cancelled: %d %q", code, errb.String())
	}

	// A decoder that fails: the command did not run, so not exit 0.
	if err := os.WriteFile(filepath.Join(bin, "base64"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	o.remote = []string{"echo", "ran"}
	if code := runOnBox(context.Background(), cfg, o, "kbtest", &out, &errb); code != 126 || out.Len() != 0 {
		t.Errorf("failed decoder: %d %q, want 126 and nothing run", code, out.String())
	}
}

// fakeSudoEnv makes the test binary stand in for sudo -iu USER -- CMD...
const fakeSudoEnv = "KEELBOX_TEST_FAKE_SUDO"

// sudoUnescaped are the bytes sudo -i leaves as they are.
const sudoUnescaped = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-$"

// fakeSudo does what sudo -i does with a command: it joins the words with
// a space, puts a backslash before every byte but letters, digits, _, - and
// $, and hands the result to the login shell's -c.
func fakeSudo(args []string) int {
	if len(args) < 4 || args[0] != "-iu" || args[2] != "--" {
		fmt.Fprintf(os.Stderr, "fake sudo: unexpected arguments %q\n", args)
		return 125
	}
	var b strings.Builder
	for i, w := range args[3:] {
		if i > 0 {
			b.WriteByte(' ')
		}
		for j := 0; j < len(w); j++ {
			if c := w[j]; !strings.ContainsRune(sudoUnescaped, rune(c)) {
				b.WriteByte('\\')
			}
			b.WriteByte(w[j])
		}
	}
	c := exec.Command("sh", "-c", b.String())
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		return 126
	}
	return 0
}

// What follows -- is the box's: --help there is not keelbox's help.
func TestSSHDashDashIsTheBoxs(t *testing.T) {
	isolate(t)
	var out, errb bytes.Buffer
	Main([]string{"ssh", "nobox", "--", "ls", "--help"}, &out, &errb)
	if strings.Contains(out.String(), "Examples:") {
		t.Errorf("keelbox's help for a flag after --:\n%s", out.String())
	}
}

// Under an agent CLI, a question without a terminal ends with the command
// for the owner, not the flag that skips it.
func TestOrOwnerUnderAnAgent(t *testing.T) {
	if got := orOwner("without a terminal: keelbox park acme --yes", "keelbox park acme"); got != "without a terminal: keelbox park acme --yes" {
		t.Errorf("script: %s", got)
	}
	t.Setenv("CLAUDECODE", "1")
	if got := orOwner("without a terminal: keelbox park acme --yes", "keelbox park acme"); strings.Contains(got, "--yes") || !strings.HasSuffix(got, "ask them to run it on their terminal: keelbox park acme") {
		t.Errorf("agent: %s", got)
	}
}

// Under an agent with no terminal, ssh --admin refuses: root is the owner's.
func TestAdminRefusedUnderAnAgent(t *testing.T) {
	cfg, _ := fakeVendors(t)
	t.Setenv("CODEX_THREAD_ID", "x")
	var out bytes.Buffer
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return false }
	defer func() { stdinIsTerminal = old }()
	o := options{admin: true, hasRemote: true, remote: []string{"true"}}
	if code := cmdShell(context.Background(), cfg, o, &out, &out); code != 2 || !strings.Contains(out.String(), "ask them to run it: keelbox ssh lab --admin") {
		t.Errorf("%d %s", code, out.String())
	}
}
