package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/ui"
)

// A look during a restart is not a failure; a service that restarts while
// it is watched, or never runs, is.
func TestRCStaysUp(t *testing.T) {
	oldW, oldS, oldP := rcWait, rcSettle, rcPoll
	t.Cleanup(func() { rcWait, rcSettle, rcPoll = oldW, oldS, oldP })
	rcWait, rcSettle, rcPoll = 200*time.Millisecond, 10*time.Millisecond, 5*time.Millisecond
	script := func(states ...[3]string) func() (string, string, string) {
		i := 0
		return func() (string, string, string) {
			s := states[min(i, len(states)-1)]
			i++
			return s[0], s[1], s[2]
		}
	}
	restarting := [3]string{"activating", "auto-restart", "1"}
	up := [3]string{"active", "running", "1"}
	ctx := context.Background()
	if !rcStaysUp(ctx, script(restarting, restarting, up, up)) {
		t.Error("a service that comes up after a restart window read as down")
	}
	if rcStaysUp(ctx, script([3]string{"failed", "failed", "6"})) {
		t.Error("a failed service read as running")
	}
	flapping := 0
	if rcStaysUp(ctx, func() (string, string, string) {
		flapping++
		return "active", "running", string(rune('0' + flapping%10))
	}) {
		t.Error("a service restarting while watched read as running")
	}
}

// The first run on the user's terminal (ADR 0073). The box behind the
// stand-in ssh has a signed-in Claude Code, a Remote Control unit that
// stays up only once Claude Code has both answers, and stand-ins for the
// check of the two answers (python3) and for the interrupt (pkill). Each
// writes what it was asked to box.log. The terminal run is the real one,
// relay included (ADR 0113), in a process group of its own as on a box.

const (
	rcServer      = "remote-control --spawn same-dir --remote-control-session-name-prefix lab"
	rcJournal     = "--user -u keelbox-claude-remote-control.service -n 5 -o cat --no-pager"
	rcTakesOver   = "A few seconds after both answers, keelbox ends this copy by itself. If it does not, press Ctrl-C when it says Connected."
	rcWaitsForYou = "When it says Connected, press Ctrl-C: keelbox is waiting for that, and nothing more happens until you do."
	rcOnlyTheCopy = `Claude Code's own "Press Ctrl+C to stop" means only the copy on this terminal.`
	rcStarting    = "starting Claude Code Remote Control as a service"
	rcIsRunning   = "Claude Code Remote Control running as a service on lab, without this terminal"

	// In what Claude Code does: the user answers y to both questions, which
	// Claude Code records; then a wait, of five seconds at most, for the
	// interrupt, for a look by keelbox that got the answer named, or for the
	// terminal to end with the text named.
	rcUserAnswers = `echo 0 > "$d/check.new"; mv "$d/check.new" "$d/check"; touch "$d/answered"` + "\n"
	rcInterrupted = `n=0; while [ ! -f "$d/interrupted" ] && [ $n -lt 500 ]; do sleep 0.01; n=$((n+1)); done` + "\n"
	rcOnScreen    = `n=0; while ! grep -q '%s$' "$d/terminal" && [ $n -lt 500 ]; do sleep 0.01; n=$((n+1)); done` + "\n"
	rcLookGot     = `n=0; while ! grep -q '^python3 projects %d$' "$d/box.log" && [ $n -lt 500 ]; do sleep 0.01; n=$((n+1)); done` + "\n"
)

// rcBox sets up that box: the answers as the check reports them (its exit
// code), and what happens on the terminal once the server has it. The
// timings are a few milliseconds, but for connect, the time left to Claude
// Code to connect once both answers are in. What the terminal shows of the
// server goes to the file terminal.
func rcBox(t *testing.T, check int, connect time.Duration, onTerminal string) (*config.Config, *shell, *sshStub) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	cfg := setUpBox(t)
	if err := os.Mkdir(filepath.Join(os.Getenv("HOME"), "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldW, oldS, oldP, oldA, oldC := rcWait, rcSettle, rcPoll, rcAsk, rcConnect
	t.Cleanup(func() { rcWait, rcSettle, rcPoll, rcAsk, rcConnect = oldW, oldS, oldP, oldA, oldC })
	rcWait, rcSettle, rcPoll, rcAsk, rcConnect = 80*time.Millisecond, time.Millisecond, 5*time.Millisecond, 2*time.Millisecond, connect
	stub := stubSSH(t)
	stub.write("check", strconv.Itoa(check), 0o644)
	terminal, err := os.Create(filepath.Join(stub.dir, "terminal"))
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = terminal, terminal
	t.Cleanup(func() { os.Stdout, os.Stderr = stdout, stderr; terminal.Close() })
	const head = "#!/bin/sh\nd=\"$KB_SSH_STUB\"\n"
	// The unit runs from the first restart on, or from the one up-from
	// names, once Claude Code has both answers.
	stub.write("bin/systemctl", head+`echo "systemctl $*" >> "$d/box.log"
case " $* " in
  *" stop "*) rm -f "$d/unit-up" ;;
  *" restart "*)
    if [ -f "$d/answered" ] && [ "$(grep -c '^systemctl .* restart ' "$d/box.log")" -ge "$(cat "$d/up-from" 2>/dev/null || echo 1)" ]; then
      touch "$d/unit-up"
    else
      rm -f "$d/unit-up"
    fi ;;
  *" is-active "*) [ -f "$d/unit-up" ]; exit $? ;;
  *" show -p WorkingDirectory "*) echo "$HOME/work" ;;
  *" show "*)
    if [ -f "$d/unit-up" ]; then
      restarts=0
      if [ -f "$d/restarting" ]; then restarts=$(grep -c '^systemctl .* show ' "$d/box.log"); fi
      printf 'ActiveState=active\nSubState=running\nNRestarts=%s\n' "$restarts"
    else
      printf 'ActiveState=activating\nSubState=auto-restart\nNRestarts=1\n'
    fi ;;
esac
exit 0
`, 0o755)
	// The check: the directory it was given is its last argument. The relay
	// is run as it is.
	stub.write("bin/python3", head+`case "$3" in *openpty*) exec '`+python+`' "$@" ;; esac
for dir in "$@"; do :; done
code=$(cat "$d/check")
echo "python3 $dir $code" >> "$d/box.log"
exit "$code"
`, 0o755)
	// The interrupt reaches the server only while it has the terminal.
	stub.write("bin/pkill", head+`echo "pkill $*" >> "$d/box.log"
[ -f "$d/serving" ] || exit 1
touch "$d/interrupted"
`, 0o755)
	stub.write("bin/claude", head+`[ "$1" = auth ] && exit 0
echo "claude $*" >> "$d/box.log"
touch "$d/serving"
`+onTerminal+`rm -f "$d/serving"
exit 130
`, 0o755)
	stub.write("bin/journalctl", head+`echo "journalctl $*" >> "$d/box.log"
echo "Error: from the journal"
`, 0o755)
	stub.write("session", head+`PATH="$d/bin:$PATH" exec '`+python+`' -I -c 'import os, sys; os.setpgid(0, 0); os.execvp("sh", ["sh", "-c", sys.argv[1]])' "$1"
`, 0o755)
	sh, err := boxShell(context.Background(), cfg, options{}, "agent", io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, sh, stub
}

// asked is what the box was asked to do with tool, in order.
func (s *sshStub) asked(tool string) []string {
	b, _ := os.ReadFile(filepath.Join(s.dir, "box.log"))
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(l, tool+" "); ok {
			out = append(out, rest)
		}
	}
	return out
}

// shown is what the server's runs left on the terminal.
func (s *sshStub) shown() string {
	b, _ := os.ReadFile(filepath.Join(s.dir, "terminal"))
	return string(b)
}

// The check is real Python, run here against a home of the test's own: it
// answers for the two keys and the directory asked about, by exit code, and
// prints nothing.
func TestRCAnsweredReadsTwoFlags(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	const both = `{"remoteDialogSeen": true, "oauthAccount": {"emailAddress": "you@example.com"}, "projects": {"%s/projects": {"hasTrustDialogAccepted": true}}}`
	for name, c := range map[string]struct {
		file string // "" is no file
		dir  string
		want int
	}{
		"both yes":                         {both, "projects", 0},
		"no file yet":                      {"", "projects", 1},
		"neither":                          {`{"projects": {}}`, "projects", 1},
		"trusted, Remote Control not yet":  {`{"projects": {"%s/projects": {"hasTrustDialogAccepted": true}}}`, "projects", 1},
		"Remote Control yes, no trust yet": {`{"remoteDialogSeen": true, "projects": {"%s/projects": {"hasTrustDialogAccepted": false}}}`, "projects", 1},
		"another directory is trusted":     {both, "work/api", 1},
		"a yes that is not true":           {`{"remoteDialogSeen": "true", "projects": {"%s/projects": {"hasTrustDialogAccepted": 1}}}`, "projects", 1},
		"not JSON":                         {`{"remoteDialogSeen": tr`, "projects", 2},
		"not an object":                    {`[true]`, "projects", 2},
		"projects is not an object":        {`{"remoteDialogSeen": true, "projects": []}`, "projects", 2},
	} {
		home := t.TempDir()
		if c.file != "" {
			if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(strings.ReplaceAll(c.file, "%s", home)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("sh", "-c", rcAnswered(c.dir))
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.CombinedOutput()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if code != c.want || len(out) != 0 {
			t.Errorf("%s: exit %d, want %d; printed %q", name, code, c.want, out)
		}
	}
	// The directory is the one the box resolves: a home reached through a
	// link is the same directory.
	home := t.TempDir()
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(home, link); err != nil {
		t.Skip("no symlinks:", err)
	}
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(strings.ReplaceAll(both, "%s", resolved)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", rcAnswered("projects"))
	cmd.Env = append(os.Environ(), "HOME="+link)
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Errorf("a home behind a link: %v %q", err, out)
	}
	// No ', since rcAnswered puts it in single quotes.
	if strings.Contains(rcAnsweredPy, "'") {
		t.Errorf("the check does not survive its way to the box: %q", rcAnswered("projects"))
	}
}

// Both answers already recorded: there is nothing to ask, so the server
// never gets the terminal and keelbox goes on to the service.
func TestRemoteControlSkipsTheTerminalWhenBothAnswersAreIn(t *testing.T) {
	cfg, sh, stub := rcBox(t, 0, 0, rcUserAnswers+rcInterrupted)
	stub.write("answered", "", 0o644)
	stub.write("up-from", "2", 0o644) // the start before the look at the answers did not stay up
	var buf bytes.Buffer
	if !remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("not running:\n%s", buf.String())
	}
	if ran := stub.asked("claude"); len(ran) != 0 {
		t.Errorf("the server ran on the terminal: %q", ran)
	}
	if sent := stub.asked("pkill"); len(sent) != 0 {
		t.Errorf("an interrupt was sent: %q", sent)
	}
	if got, want := buf.String(), "remote       both answers are in: "+rcStarting+"\nremote       "+rcIsRunning; !strings.HasPrefix(got, want) || strings.Contains(got, "Answer y to both") {
		t.Errorf("output:\n%s", got)
	}
	if dirs := stub.asked("python3"); len(dirs) != 1 || dirs[0] != "projects 0" {
		t.Errorf("the check was asked about %q", dirs)
	}

	// With both answers in and a service that still does not run, the
	// answers are not what is missing, and no terminal run would add them.
	cfg, sh, stub = rcBox(t, 0, 0, "")
	buf.Reset()
	if remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("running:\n%s", buf.String())
	}
	if want := "keelbox: Claude Code Remote Control is not running, though both first-run answers are recorded. Its errors: keelbox ssh lab, then journalctl --user -u keelbox-claude-remote-control.service. Later: keelbox login lab claude-code\n"; !strings.HasSuffix(buf.String(), want) ||
		strings.Contains(buf.String(), "still needs both answers") || len(stub.asked("claude")) != 0 {
		t.Errorf("output:\n%s\nsessions %q", buf.String(), stub.asked("claude"))
	}
	// Claude Code's own reason is on the terminal, from the service's log.
	if read := stub.asked("journalctl"); len(read) != 1 || read[0] != rcJournal || stub.shown() != "Error: from the journal\n" ||
		!strings.Contains(buf.String(), "did not stay up; the last lines of its log:\n") {
		t.Errorf("journalctl %q, on the terminal %q, output:\n%s", read, stub.shown(), buf.String())
	}
}

// The user answers y to both while the server has the terminal: keelbox
// sees the box record them, interrupts the server once, as the agent, and
// starts the service. It says beforehand that it will.
func TestRemoteControlEndsTheTerminalRunOnceBothAnswersAreIn(t *testing.T) {
	cfg, sh, stub := rcBox(t, 1, 0, rcUserAnswers+rcInterrupted)
	st := ui.Style{Colour: true, Live: true, UTF8: true, Width: 200}
	var buf bytes.Buffer
	if !remoteControlLogin(context.Background(), cfg, sh, nil, signInView{st: st}, &buf, &buf) {
		t.Fatalf("not running:\n%s", buf.String())
	}
	if ran := stub.asked("claude"); len(ran) != 1 || ran[0] != rcServer {
		t.Errorf("on the terminal: %q", ran)
	}
	if _, err := os.Stat(filepath.Join(stub.dir, "interrupted")); err != nil {
		t.Error("the server on the terminal was never interrupted")
	}
	want := fmt.Sprintf("-INT -u %d -f ^([^ ]*/)?claude remote-control ", os.Getuid())
	if sent := stub.asked("pkill"); len(sent) != 1 || sent[0] != want {
		t.Errorf("interrupts: %q, want one %q", sent, want)
	}
	// The interrupt comes before the service is started again.
	b, _ := os.ReadFile(filepath.Join(stub.dir, "box.log"))
	log := string(b)
	if i, j := strings.Index(log, "\npkill "), strings.LastIndex(log, "\nsystemctl --user restart "); i < 0 || j < i {
		t.Errorf("the box was asked:\n%s", log)
	}
	// With the answers known to be missing, the service is not started
	// before the questions only to be watched failing: one start, after.
	if n := strings.Count(log, "\nsystemctl --user restart "); n != 1 {
		t.Errorf("the service was started %d times, want once, after the answers:\n%s", n, log)
	}
	out := buf.String()
	for _, want := range []string{
		"  " + st.BoldAccent(ui.Hang(rcTakesOver, 70, 2)) + "\n", // in the accent colour, under the heading
		rcOnlyTheCopy,
		"Both answers are in: " + rcStarting + "\n",
		rcIsRunning,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "keelbox is waiting for that") {
		t.Errorf("the user is told keelbox waits for Ctrl-C:\n%s", out)
	}
	// Without a terminal's styling: the same words, on one line.
	cfg, sh, _ = rcBox(t, 1, 0, rcUserAnswers+rcInterrupted)
	buf.Reset()
	if !remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) ||
		!strings.Contains(buf.String(), "Answer yes to both: - Trust ~/projects? It starts on No: answer yes. keelbox made this folder on lab for Remote Control sessions. - Enable Remote Control? "+rcTakesOver+" keelbox then runs Remote Control as a service, so it keeps working after you close this terminal. "+rcOnlyTheCopy+"\n") ||
		!strings.Contains(buf.String(), "remote       both answers are in: "+rcStarting+"\n") {
		t.Errorf("plain output:\n%s", buf.String())
	}
}

// The interrupt waits for Claude Code to connect. A run that ends in that
// time, by the user's own Ctrl-C, gets none, and nothing is left waiting.
func TestRemoteControlSendsNoInterruptBeforeTheWait(t *testing.T) {
	cfg, sh, stub := rcBox(t, 1, 30*time.Second, rcUserAnswers+fmt.Sprintf(rcLookGot, 0))
	var buf bytes.Buffer
	if !remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("not running:\n%s", buf.String())
	}
	if sent := stub.asked("pkill"); len(sent) != 0 {
		t.Errorf("an interrupt was sent: %q", sent)
	}
	if !strings.Contains(buf.String(), "remote       both answers are in: "+rcStarting+"\n") {
		t.Errorf("output:\n%s", buf.String())
	}
}

// Claude Code ends the run by itself, as 2.1.358 did a moment after the
// second answer with an "Error:" that says nothing. With both answers in,
// what it wrote on stderr after them is not shown, and keelbox says that
// they are in; without them, or when that cannot be told, it is.
func TestRemoteControlRunClaudeCodeEnds(t *testing.T) {
	const asks = `echo "Enable Remote Control? (y/n)"` + "\n"
	for name, c := range map[string]struct {
		check      int
		onTerminal string
		shown      string
		answered   bool
	}{
		"both answers and an empty error": {1, asks + rcUserAnswers + `echo "Error: " >&2` + "\n", "Enable Remote Control? (y/n)\n", true},
		"an error and no answers":         {1, `echo "Error: Remote Control is off for your account." >&2` + "\n", "Error: Remote Control is off for your account.\r\n", false},
		"an error before both answers":    {1, `printf 'Warning: first' >&2` + "\n" + fmt.Sprintf(rcOnScreen, "first") + rcUserAnswers + `echo "Error: " >&2` + "\n", "Warning: first", true},
		"an error and a check that stops telling": {1, `echo 2 > "$d/check.new"; mv "$d/check.new" "$d/check"; echo "Error: no reason" >&2` + "\n",
			"Error: no reason\r\n", false},
		"a check that never tells": {2, `echo "Error: no reason" >&2` + "\n", "Error: no reason\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, sh, stub := rcBox(t, c.check, 30*time.Second, c.onTerminal)
			var buf bytes.Buffer
			if ok := remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf); ok != c.answered {
				t.Fatalf("running: %v\n%s", ok, buf.String())
			}
			if got := stub.shown(); got != c.shown {
				t.Errorf("on the terminal: %q, want %q", got, c.shown)
			}
			if got := strings.Contains(buf.String(), "both answers are in: "+rcStarting+"\n"); got != c.answered {
				t.Errorf("output:\n%s", buf.String())
			}
			if sent, ran := stub.asked("pkill"), stub.asked("claude"); len(sent) != 0 || len(ran) != 1 || ran[0] != rcServer {
				t.Errorf("interrupts %q, on the terminal %q", sent, ran)
			}
		})
	}
}

// A question on stderr is on the terminal while Claude Code waits for its
// answer, without the end of a line, and stderr is still a terminal to it.
func TestRemoteControlShowsAQuestionOnStderr(t *testing.T) {
	cfg, sh, stub := rcBox(t, 1, 0, `[ -t 2 ] && echo "tty yes" >> "$d/box.log"
printf 'Trust ~/projects? ' >&2
`+fmt.Sprintf(rcOnScreen, "Trust ~/projects? ")+`[ $n -lt 500 ] && echo "question seen" >> "$d/box.log"
`+rcUserAnswers+rcInterrupted)
	var buf bytes.Buffer
	if !remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("not running:\n%s", buf.String())
	}
	if len(stub.asked("question")) != 1 || len(stub.asked("tty")) != 1 {
		t.Errorf("the question was seen: %q, stderr is a terminal: %q; on the terminal %q", stub.asked("question"), stub.asked("tty"), stub.shown())
	}
}

// A check that cannot tell promises nothing: the user is told to press
// Ctrl-C, as before, and no interrupt is ever sent, also when the check
// stops answering part way and answers again later.
func TestRemoteControlLeavesCtrlCWhenTheCheckCannotTell(t *testing.T) {
	// From the start (no python3, a file it cannot parse): no watch at all.
	cfg, sh, stub := rcBox(t, 2, 0, `touch "$d/answered"; sleep 0.05`+"\n")
	var buf bytes.Buffer
	if !remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("not running:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), rcWaitsForYou) || !strings.Contains(buf.String(), rcOnlyTheCopy) || strings.Contains(buf.String(), "by itself") ||
		!strings.Contains(buf.String(), "remote       "+rcStarting+"\n") {
		t.Errorf("output:\n%s", buf.String())
	}
	// The answers are looked at before the run, after it, and never during it.
	if sent, checks, ran := stub.asked("pkill"), stub.asked("python3"), stub.asked("claude"); len(sent) != 0 || len(checks) != 2 || len(ran) != 1 {
		t.Errorf("interrupts %q, checks %q, on the terminal %q", sent, checks, ran)
	}

	// Part way: the watch stops there, and a later yes is not acted on.
	cannotTell := `echo 2 > "$d/check.new"; mv "$d/check.new" "$d/check"` + "\n"
	cfg, sh, stub = rcBox(t, 1, 0, cannotTell+fmt.Sprintf(rcLookGot, 2)+rcUserAnswers+"sleep 0.2\n")
	buf.Reset()
	if !remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("not running:\n%s", buf.String())
	}
	if sent := stub.asked("pkill"); len(sent) != 0 {
		t.Errorf("an interrupt was sent: %q", sent)
	}
	// The words before the run always say what to do if keelbox does not
	// end it. The look after the run got the yes.
	if !strings.Contains(buf.String(), "If it does not, press Ctrl-C when it says Connected.") || !strings.Contains(buf.String(), "remote       both answers are in: "+rcStarting+"\n") {
		t.Errorf("output:\n%s", buf.String())
	}
}

// The user presses Ctrl-C, which interrupts everything on the box's
// terminal: the relay outlives the server, so what Claude Code then says is
// shown, but not when both answers are in.
func TestRemoteControlCtrlC(t *testing.T) {
	const ctrlC = `trap 'echo "Error: stopped" >&2; rm -f "$d/serving"; exit 130' INT; kill -INT 0; sleep 5` + "\n"
	cfg, sh, stub := rcBox(t, 1, 30*time.Second, ctrlC)
	var buf bytes.Buffer
	if remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("running:\n%s", buf.String())
	}
	if got := stub.shown(); got != "Error: stopped\r\n" || strings.Contains(buf.String(), "both answers are in") {
		t.Errorf("on the terminal: %q, output:\n%s", got, buf.String())
	}
	cfg, sh, stub = rcBox(t, 1, 30*time.Second, rcUserAnswers+ctrlC)
	buf.Reset()
	if !remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("not running:\n%s", buf.String())
	}
	if got := stub.shown(); got != "" || !strings.Contains(buf.String(), "both answers are in: "+rcStarting+"\n") {
		t.Errorf("on the terminal: %q, output:\n%s", got, buf.String())
	}
}

// The user presses Ctrl-C, or answers no and Claude Code exits, before both
// answers are in: no interrupt, the watch ends with the run, and the rest is
// as it was.
func TestRemoteControlRunTheUserEnds(t *testing.T) {
	// Two looks that got a no: the one before the run, and one during it.
	twoLooks := `n=0; while [ "$(grep -c '^python3 projects 1$' "$d/box.log")" -lt 2 ] && [ $n -lt 500 ]; do sleep 0.01; n=$((n+1)); done` + "\n"
	cfg, sh, stub := rcBox(t, 1, 0, twoLooks)
	var buf bytes.Buffer
	if remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("running:\n%s", buf.String())
	}
	if sent, ran := stub.asked("pkill"), stub.asked("claude"); len(sent) != 0 || len(ran) != 1 {
		t.Errorf("interrupts %q, on the terminal %q", sent, ran)
	}
	if !strings.Contains(buf.String(), "remote       "+rcStarting+"\n") ||
		!strings.HasSuffix(buf.String(), "keelbox: Claude Code Remote Control is not running: Claude Code still needs both answers: yes to enable Remote Control, and yes to trust ~/projects, a question that starts on No. Later: keelbox login lab claude-code\n") {
		t.Errorf("output:\n%s", buf.String())
	}
	// Nothing asks the box anything once the command has returned.
	checks := len(stub.asked("python3"))
	if checks < 3 { // before the run, at least once during it, and for the message
		t.Errorf("the answers were looked at %d times", checks)
	}
	time.Sleep(40 * time.Millisecond)
	if later := len(stub.asked("python3")); later != checks {
		t.Errorf("the watch went on after the run: %d looks, then %d", checks, later)
	}
}

// Turning Remote Control on after the sign-in changes only its switch: the
// file reads as if up had been told yes at the start.
func TestEnableRemoteControl(t *testing.T) {
	render := func(rc bool) string {
		out, err := config.Starter{Box: "lab", Provider: config.ProviderLocal, Agents: []string{config.AgentClaudeCode}, RemoteControl: rc,
			Keys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKey you@laptop"}}.Render()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	path := filepath.Join(t.TempDir(), "lab.yaml")
	if err := os.WriteFile(path, []byte(render(false)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := enableRemoteControl(path)
	if err != nil || !cfg.RemoteControl() {
		t.Fatalf("%v %v", cfg, err)
	}
	if b, _ := os.ReadFile(path); string(b) != render(true) {
		t.Errorf("got:\n%s\nwant:\n%s", b, render(true))
	}
	// Already on, or edited beyond recognition: no change, an error.
	if _, err := enableRemoteControl(path); err == nil {
		t.Error("changed a config with no remote_control switch off")
	}
}

// The answers cannot be read just after the terminal run. By the time the
// service fails they are in, so show its log instead of asking again.
func TestRemoteControlRechecksAnswersOnFailure(t *testing.T) {
	cfg, sh, stub := rcBox(t, 1, 0, "echo 2 > \"$d/check\"\n")
	stub.write("bin/systemctl", `#!/bin/sh
case " $* " in
  *" show "*) echo 0 > "$KB_SSH_STUB/check" ;;
  *) exit 1 ;;
esac
`, 0o755)
	var buf bytes.Buffer
	if remoteControlLogin(t.Context(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatal("service reported running")
	}
	if got := stub.shown(); got != "Error: from the journal\n" || strings.Contains(buf.String(), "still needs both answers") {
		t.Errorf("on the terminal: %q, output:\n%s", got, buf.String())
	}
}

func TestRemoteControlKeepsInstalledDirectory(t *testing.T) {
	cfg, sh, stub := rcBox(t, 0, 0, "")
	cfg.KeepOnBox = true
	cfg.Agents = []string{config.AgentClaudeCode}
	cfg.Sessions.RemoteControl.Enabled = new(true)
	stub.write("answered", "", 0600)
	var buf bytes.Buffer
	if !remoteControlLogin(t.Context(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatal(buf.String())
	}
	if dirs := stub.asked("python3"); len(dirs) == 0 || dirs[0] != "work 0" || cfg.Sessions.RemoteControl.Directory != "" {
		t.Errorf("directory checks: %q", dirs)
	}
}
