package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/system"
)

// Sign-in checks run a vendor's status command over ssh and use its exit
// code. These tests are about a check ssh could not run: it is not an
// answer, it is said to be not checked with why, and it stops nothing.

// refusedAs is what keelbox says when the box refuses this computer's key
// for the agent.
const refusedAs = "192.0.2.10 does not accept your SSH key for agent. Check which key logs in: ssh agent@192.0.2.10 true"

// failsAfter is fails from the call after the first n as user.
func (s *sshStub) failsAfter(user string, n, code int, msg string) {
	s.fails(user, code, msg)
	s.write(user+".after", strconv.Itoa(n), 0o644)
}

// works lets user log in again.
func (s *sshStub) works(user string) { _ = os.Remove(filepath.Join(s.dir, user+".code")) }

// forgetCalls starts the record of accounts again.
func (s *sshStub) forgetCalls() { _ = os.Remove(filepath.Join(s.dir, "log")) }

// stopping is a context that already reports Ctrl-C while the commands
// started under it still run to their own end: the interrupt reaches ssh
// too, which exits 255 by itself.
type stopping struct{ context.Context }

func (stopping) Err() error { return context.Canceled }

// doctor's sign-in rows come from exit codes. A check ssh could not run
// gave none: that row says "not checked" with why, and the rows that could
// be checked stay.
func TestDoctorSignInRows(t *testing.T) {
	cfg := setUpBox(t)
	ctx := context.Background()
	stub := stubSSH(t)
	rows := func() string {
		stub.forgetCalls()
		var out bytes.Buffer
		doctorSignIns(ctx, cfg, options{}, false, &out, io.Discard)
		return out.String()
	}
	row := func(level, name, text string) string { return fmt.Sprintf("  %-4s  %-24s %s\n", level, name, text) }

	// The box is off: one row, after one attempt.
	stub.fails("admin", 255, timedOut)
	stub.fails("agent", 255, timedOut)
	if got, want := rows(), "\nsign-in\n"+row("warn", "sign-ins", "not checked: "+offLine+". Retry with keelbox doctor lab"); got != want || stub.calls() != "admin" {
		t.Errorf("the box is off: ssh as %q\ngot  %q\nwant %q", stub.calls(), got, want)
	}

	// The agent's key is refused: the admin's row is read, the agent's
	// three are not checked, and none of them reads "not signed in".
	stub.works("admin")
	stub.vendor("tailscale", 0)
	stub.fails("agent", 255, "agent@192.0.2.10: Permission denied (publickey).")
	want := "\nsign-in\n" + row("ok", "tailscale", "signed in") + row("warn", "claude-code", "not checked: "+refusedAs+". Retry with keelbox doctor lab") +
		row("warn", "codex", "not checked: "+refusedAs+". Retry with keelbox doctor lab") + row("warn", "gh", "not checked: "+refusedAs+". Retry with keelbox doctor lab")
	if got := rows(); got != want {
		t.Errorf("the agent's key is refused:\ngot  %q\nwant %q", got, want)
	}

	// The checks ran. A vendor CLI's own exit code, 255 included, is its
	// answer and not ssh's failure.
	stub.works("agent")
	stub.vendor("claude", 0)
	stub.vendor("codex", 255)
	want = "\nsign-in\n" + row("ok", "tailscale", "signed in") + row("ok", "claude-code", "signed in") +
		row("warn", "codex", "not signed in: keelbox login lab codex") + row("warn", "gh", "not signed in: keelbox login lab gh")
	if got := rows(); got != want {
		t.Errorf("the checks ran:\ngot  %q\nwant %q", got, want)
	}

	// Ctrl-C reaches ssh too, which then exits 255 by itself: that is not
	// a check that could not run.
	stub.fails("admin", 255, "Killed by signal 2.")
	sh, err := boxShell(ctx, cfg, options{}, "admin", io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := sh.succeeds(stopping{ctx}, "true"); ok || err != nil {
		t.Errorf("a check stopped by Ctrl-C: %v %v", ok, err)
	}
	if ok, err := sh.succeeds(ctx, "true"); ok || err == nil {
		t.Errorf("ssh's own failure read as an answer: %v %v", ok, err)
	}
}

// keelbox login BOX tailscale checks that sign-in only, as the admin: an
// agent account this computer cannot log in to is not its concern.
func TestLoginChecksOnlyTheSignInAsked(t *testing.T) {
	cfg := setUpBox(t)
	stub := stubSSH(t)
	stub.vendor("tailscale", 0)
	stub.fails("agent", 255, "agent@192.0.2.10: Permission denied (publickey).")
	var buf bytes.Buffer
	res := signInAll(context.Background(), cfg, options{}, "tailscale", prompt.New(strings.NewReader(""), &buf, true), &buf, &buf)
	if res.err != nil || len(res.left()) != 0 || stub.calls() != "admin" || !strings.Contains(buf.String(), "tailscale    signed in\n") {
		t.Errorf("%+v, ssh as %q\n%s", res, stub.calls(), buf.String())
	}
	if res := signInAll(context.Background(), cfg, options{}, "nope", prompt.New(strings.NewReader(""), &buf, true), &buf, &buf); res.err == nil ||
		!strings.Contains(res.err.Error(), "lab has no nope sign-in; it has: tailscale, claude-code, codex, gh") {
		t.Errorf("a sign-in the box does not have: %+v", res)
	}
}

// Sign-ins that could not be checked are said to be so, with why and the
// command that tries again. They stop neither keelbox login nor keelbox
// up, and are left to do like the ones that are missing.
func TestSignInsNotCheckedDoNotStopTheRun(t *testing.T) {
	cfg := setUpBox(t)
	ctx := context.Background()
	stub := stubSSH(t)
	stub.vendor("tailscale", 0)
	stub.fails("agent", 255, "agent@192.0.2.10: Permission denied (publickey).")

	var buf bytes.Buffer
	res := signInAll(ctx, cfg, options{}, "", prompt.New(strings.NewReader(""), &buf, true), &buf, &buf)
	if res.err != nil || res.interrupted != "" || strings.Join(res.unchecked, " ") != "claude-code codex gh" || strings.Join(res.left(), " ") != "claude-code codex gh" {
		t.Fatalf("%+v\n%s", res, buf.String())
	}
	for _, want := range []string{
		"tailscale    signed in\n",
		"claude-code  not checked: " + refusedAs + ". Then: keelbox login lab claude-code\n",
		"codex        not checked: " + refusedAs + ". Then: keelbox login lab codex\n",
		"gh           not checked: " + refusedAs + ". Then: keelbox login lab gh\n",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, buf.String())
		}
	}
	if strings.Contains(buf.String(), "not signed in") || strings.Contains(buf.String(), "Next, ") {
		t.Errorf("a sign-in that was not checked is offered, or called missing:\n%s", buf.String())
	}

	// keelbox up asks the same question before its sign-in step.
	left, notChecked := realRunner{}.notSignedIn(ctx, cfg, options{})
	if strings.Join(left, " ") != "claude-code codex gh" || len(notChecked) != 3 ||
		notChecked[1] != "the Codex sign-in was not checked: "+refusedAs+". Then: keelbox login lab codex" {
		t.Errorf("left %v, not checked %q", left, notChecked)
	}
	// With everything signed in, nothing is left.
	stub.works("agent")
	for _, cli := range []string{"claude", "codex", "gh"} {
		stub.vendor(cli, 0)
	}
	if left, notChecked := (realRunner{}).notSignedIn(ctx, cfg, options{}); len(left) != 0 || len(notChecked) != 0 {
		t.Errorf("all signed in: left %v, not checked %q", left, notChecked)
	}
}

// A check that fails after the user says "I have signed in", or after a
// sign-in ran, is not "still not signed in": ssh did not run it.
func TestSignInChecksThatCouldNotRunAfterASignIn(t *testing.T) {
	cfg := setUpBox(t)
	ctx := context.Background()
	const reset = "kex_exchange_identification: Connection reset by peer"
	const why = "ssh admin@192.0.2.10: exit status 255: " + reset + ". Check your key logs in: ssh admin@192.0.2.10 true"
	agentsSignedIn := func() *sshStub {
		stub := stubSSH(t)
		for _, cli := range []string{"claude", "codex", "gh"} {
			stub.vendor(cli, 0)
		}
		return stub
	}

	// "I have signed in": the check fails once, then the user skips.
	stub := agentsSignedIn()
	stub.failsAfter("admin", 1, 255, reset)
	var buf bytes.Buffer
	res := signInAll(ctx, cfg, options{}, "", prompt.New(strings.NewReader("2\n3\n"), &buf, true), &buf, &buf)
	if res.err != nil || strings.Join(res.skipped, " ") != "tailscale" || len(res.unchecked) != 0 {
		t.Fatalf("%+v\n%s", res, buf.String())
	}
	if !strings.Contains(buf.String(), "  Tailscale could not be checked on lab: "+why+"\n") || strings.Contains(buf.String(), "still reports not signed in") {
		t.Errorf("I have signed in, check failed:\n%s", buf.String())
	}

	// The sign-in ran (the stand-in lets it end well), and the check after
	// it could not.
	stub = agentsSignedIn()
	stub.write("sessions-end", "0", 0o644)
	stub.failsAfter("admin", 2, 255, reset)
	buf.Reset()
	res = signInAll(ctx, cfg, options{}, "", prompt.New(strings.NewReader("1\n"), &buf, true), &buf, &buf)
	if res.err != nil || strings.Join(res.unchecked, " ") != "tailscale" || len(res.failed) != 0 || len(res.signed) != 0 {
		t.Fatalf("%+v\n%s", res, buf.String())
	}
	if !strings.Contains(buf.String(), "tailscale    not checked: "+why+". Then: keelbox login lab tailscale\n") || strings.Contains(buf.String(), "still reports not signed in") {
		t.Errorf("after the sign-in, check failed:\n%s", buf.String())
	}

	// Remote Control waits for the Claude Code sign-in; a check that did
	// not run is not "waiting for your sign-in".
	stub = stubSSH(t)
	stub.fails("agent", 255, "agent@192.0.2.10: Permission denied (publickey).")
	sh, err := boxShell(ctx, cfg, options{}, "agent", io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if got := remoteControlLine(ctx, cfg, sh); got != "not checked: "+refusedAs {
		t.Errorf("keelbox sessions: %s", got)
	}
	buf.Reset()
	if remoteControlLogin(ctx, cfg, sh, nil, signInView{}, &buf, &buf) || strings.Contains(buf.String(), "waits for the claude-code sign-in") ||
		!strings.Contains(buf.String(), "Claude Code Remote Control not checked: "+refusedAs+". Then: keelbox login lab claude-code\n") {
		t.Errorf("keelbox login:\n%s", buf.String())
	}
}

// Someone who signs in on the box itself tells keelbox nothing. The next
// check that finds the sign-in done, by doctor or login, takes it off the
// list keelbox ls shows; one that is missing or was not checked stays.
func TestSignInsFoundDoneComeOffTheList(t *testing.T) {
	ctx := context.Background()
	for name, check := range map[string]func(*config.Config){
		"doctor": func(cfg *config.Config) {
			doctorSignIns(ctx, cfg, options{configFile: boxConfigPath(cfg.Box)}, false, io.Discard, io.Discard)
		},
		"login": func(cfg *config.Config) {
			signInAll(ctx, cfg, options{configFile: boxConfigPath(cfg.Box)}, "", prompt.New(strings.NewReader(""), io.Discard, true), io.Discard, io.Discard)
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := setUpBox(t)
			writeSignInConfig(t, boxConfigPath(cfg.Box), cfg)
			stub := stubSSH(t)
			left := func() string {
				st, ok := loadUpState(cfg)
				if !ok {
					t.Fatal("no state")
				}
				return strings.Join(st.Left, " ")
			}
			if err := saveUpState(cfg.Box, upState{Via: viaSSH, Stage: stageReady, Left: []string{"tailscale", "claude-code", "codex", "gh", "remote-control"}}); err != nil {
				t.Fatal(err)
			}
			stub.vendor("tailscale", 0)
			stub.fails("agent", 255, "agent@192.0.2.10: Permission denied (publickey).")
			check(cfg)
			if got := left(); got != "claude-code codex gh remote-control" {
				t.Errorf("the agent's three were not checked: left %q", got)
			}
			stub.works("agent")
			stub.vendor("claude", 0)
			stub.vendor("codex", 0)
			stub.vendor("gh", 1)
			check(cfg)
			if got := left(); got != "gh remote-control" {
				t.Errorf("only gh is missing: left %q", got)
			}
		})
	}
}

// A standalone config can name a different server with the same box name.
func TestSignInCheckLeavesOtherBoxAlone(t *testing.T) {
	other := setUpBox(t)
	registered := labBox(t, "192.0.2.20", 22)
	if err := saveUpState(registered.Box, upState{Via: viaSSH, Stage: stageReady, Left: []string{"codex"}}); err != nil {
		t.Fatal(err)
	}
	writeSignInConfig(t, boxConfigPath(registered.Box), registered)
	writeSignInConfig(t, "other.yaml", other)
	stub := stubSSH(t)
	stub.vendor("codex", 0)
	var out bytes.Buffer
	doctorSignIns(t.Context(), other, options{configFile: "other.yaml"}, false, &out, io.Discard)
	if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), "codex signed in") {
		t.Fatalf("Codex not checked: %s", out.String())
	}
	noteSignedIn(other, options{configFile: "other.yaml"}, []string{"codex"})
	noteSignedIn(registered, options{configFile: boxConfigPath(registered.Box), local: true}, []string{"codex"})
	if st, ok := loadUpState(registered); !ok || strings.Join(st.Left, " ") != "codex" {
		t.Fatalf("changed registered sign-ins: %+v", st)
	}
}

func writeSignInConfig(t *testing.T, path string, cfg *config.Config) {
	t.Helper()
	data, err := cfg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Signing in to Claude Code on the box leaves the Remote Control questions
// and the service to check before ls can call the box ready.
func TestDoctorChecksRemoteControlAfterClaudeSignIn(t *testing.T) {
	cfg, _, stub := rcBox(t, 1, 0, "")
	cfg.Sessions.RemoteControl.Enabled = new(true)
	path := boxConfigPath(cfg.Box)
	writeSignInConfig(t, path, cfg)
	if err := saveUpState(cfg.Box, upState{Via: viaSSH, Stage: stageReady, Left: []string{"claude-code"}}); err != nil {
		t.Fatal(err)
	}
	stub.vendor("claude", 0)
	check := func(want string) {
		t.Helper()
		doctorSignIns(t.Context(), cfg, options{configFile: path}, false, io.Discard, io.Discard)
		if st, ok := loadUpState(cfg); !ok || strings.Join(st.Left, " ") != want {
			t.Fatalf("left %v, want %q", st.Left, want)
		}
	}
	check("remote-control")
	stub.write("check", "0", 0o644)
	check("remote-control") // answered, service down
	stub.write("unit-up", "", 0o644)
	stub.write("check", "1", 0o644)
	check("remote-control") // running, questions still open
	stub.write("check", "0", 0o644)
	stub.write("restarting", "", 0o644)
	check("remote-control") // active at each check, but restarting between them
	if err := os.Remove(filepath.Join(stub.dir, "restarting")); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestLocalDoctorUsesInvokingAccountForSignInRecord(t *testing.T) {
	isolate(t)
	t.Setenv("SUDO_USER", "")
	cfg := &config.Config{Box: "lab"}
	cfg.Target.Provider = config.ProviderLocal
	x := system.NewFake()
	x.AddUser("admin", 1001)
	env := &engine.Env{Cfg: cfg, X: x}
	env.Facts.InvokingUser = "admin"
	x.Files[boxesDir()] = &system.FakeFile{Owner: "admin", Dir: true, Mode: 0o700}
	files := x.UserFS("admin")
	path := upStatePath(cfg.Box)
	for name, data := range map[string]string{boxConfigPath(cfg.Box): "box: lab", path: `{"stage":"ready","left":["codex"]}`} {
		if err := files.WriteFile(name, []byte(data), 0o600, "admin", ""); err != nil {
			t.Fatal(err)
		}
	}
	st, save := signInRecord(env)
	if strings.Join(st.Left, " ") != "codex" {
		t.Fatalf("could not read admin's record: %+v", st)
	}
	st.Left = nil
	save(st)
	got, ok := decodeUpState(files.ReadFile(path))
	if !ok || len(got.Left) != 0 || x.Files[path].Owner != "admin" || x.Files[path].Mode != 0o600 {
		t.Fatalf("record after refresh: %+v, file: %+v", got, x.Files[path])
	}
}

func TestSignInRefreshMergesChangesDuringRemoteCheck(t *testing.T) {
	cfg := setUpBox(t)
	cfg.Sessions.RemoteControl.Enabled = new(true)
	o := options{configFile: boxConfigPath(cfg.Box)}
	writeSignInConfig(t, o.configFile, cfg)
	st := upState{Via: viaSSH, Stage: stageReady, Left: []string{"claude-code", "codex"}}
	if err := saveUpState(cfg.Box, st); err != nil {
		t.Fatal(err)
	}
	refreshSignIns(cfg, o, []string{"claude-code"}, func() bool {
		// Another login finishes while doctor checks Remote Control.
		noteSignedIn(cfg, o, []string{"codex"})
		return true
	})
	if got, ok := loadUpState(cfg); !ok || len(got.Left) != 0 {
		t.Fatalf("concurrent sign-in lost: %+v", got)
	}
}

func TestSignInRefreshLeavesBusyBoxAlone(t *testing.T) {
	cfg := setUpBox(t)
	o := options{configFile: boxConfigPath(cfg.Box)}
	writeSignInConfig(t, o.configFile, cfg)
	if err := saveUpState(cfg.Box, upState{Stage: stageReady, Left: []string{"codex"}}); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockBox(cfg.Box, "")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	noteSignedIn(cfg, o, []string{"codex"})
	if got, ok := loadUpState(cfg); !ok || strings.Join(got.Left, " ") != "codex" {
		t.Fatalf("overwrote a busy box's record: %+v", got)
	}
}

// Login can still fail after Claude's status check. Only the final result
// tells us whether to remove Remote Control from the list.
func TestLoginRecordsFinalRemoteControlResult(t *testing.T) {
	for _, tc := range []struct {
		name        string
		answers     int
		wantRunning bool
	}{
		{"unanswered", 1, false},
		{"restart fails", 0, false},
		{"stable", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _, stub := rcBox(t, tc.answers, 0, "")
			cfg.Sessions.RemoteControl.Enabled = new(true)
			o := options{configFile: boxConfigPath(cfg.Box)}
			writeSignInConfig(t, o.configFile, cfg)
			if err := saveUpState(cfg.Box, upState{Via: viaSSH, Stage: stageReady, Left: []string{"remote-control"}}); err != nil {
				t.Fatal(err)
			}
			stub.write("unit-up", "", 0o644)
			if tc.name == "unanswered" {
				// An active unit with no restarts still needs both answers.
				stub.write("bin/systemctl", `#!/bin/sh
case " $* " in
  *" is-active "*) exit 0 ;;
  *" show -p NRestarts --value "*) echo 0 ;;
  *" show "*) printf 'ActiveState=active\nSubState=running\nNRestarts=0\n' ;;
esac
`, 0o755)
			} else if !tc.wantRunning {
				// Between the vendor status check and the service step,
				// the service stops and cannot be restarted.
				stub.write("bin/claude", `#!/bin/sh
d="$KB_SSH_STUB"
if [ -f "$d/checked" ]; then rm -f "$d/unit-up"; fi
touch "$d/checked"
`, 0o755)
			}
			p := prompt.New(strings.NewReader(""), io.Discard, false)
			res := signInAll(t.Context(), cfg, o, config.AgentClaudeCode, p, io.Discard, io.Discard)
			st, ok := loadUpState(cfg)
			if !ok || contains(res.signed, "remote-control") != tc.wantRunning || contains(st.Left, "remote-control") == tc.wantRunning {
				t.Fatalf("result %+v, left %v", res, st.Left)
			}
		})
	}
}

func TestSignInRefreshDuringRecordWrite(t *testing.T) {
	cfg := setUpBox(t)
	o := options{configFile: boxConfigPath(cfg.Box)}
	writeSignInConfig(t, o.configFile, cfg)
	unlock, err := lockBox(cfg.Box, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upStatePath(cfg.Box), nil, 0o600); err != nil {
		unlock()
		t.Fatal(err)
	}
	// The writer has truncated the file and still holds the lock.
	done := make(chan error, 1)
	go func() {
		time.Sleep(50 * time.Millisecond)
		err := saveUpState(cfg.Box, upState{Stage: stageReady, Left: []string{"codex"}})
		unlock()
		done <- err
	}()
	noteSignedIn(cfg, o, []string{"codex"})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if st, ok := loadUpState(cfg); !ok || len(st.Left) != 0 {
		t.Fatalf("missed sign-in while record was being written: %+v", st)
	}
}

// A fresh login can invalidate a working session. The status before it
// must not clear a pending sign-in if the final check fails.
func TestLoginRetryRecordsOnlyFinalStatus(t *testing.T) {
	for _, flag := range []string{"--force", "--api"} {
		t.Run(flag, func(t *testing.T) {
			cfg := setUpBox(t)
			o := options{configFile: boxConfigPath(cfg.Box), force: flag == "--force", api: flag == "--api"}
			writeSignInConfig(t, o.configFile, cfg)
			if err := saveUpState(cfg.Box, upState{Via: viaSSH, Stage: stageReady, Left: []string{"codex"}}); err != nil {
				t.Fatal(err)
			}
			stub := stubSSH(t)
			stub.write("bin/codex", "#!/bin/sh\ntest ! -f \"$KB_SSH_STUB/retried\"\n", 0o755)
			stub.write("session", "#!/bin/sh\ntouch \"$KB_SSH_STUB/retried\"\n", 0o755)
			login := func() loginResult {
				p := prompt.New(strings.NewReader(""), io.Discard, true)
				return signInAll(t.Context(), cfg, o, config.AgentCodex, p, io.Discard, io.Discard)
			}
			res := login()
			if st, ok := loadUpState(cfg); !ok || !contains(res.failed, "codex") || !contains(st.Left, "codex") {
				t.Fatalf("failed retry: %+v, left %v", res, st.Left)
			}
			stub.vendor("codex", 0)
			res = login()
			if st, ok := loadUpState(cfg); !ok || !contains(res.signed, "codex") || len(st.Left) != 0 {
				t.Fatalf("successful retry: %+v, left %v", res, st.Left)
			}
		})
	}
}

func TestOptionalSignIns(t *testing.T) {
	cfg := setUpBox(t)
	cfg.Agents = []string{"opencode", "antigravity"}
	stub := stubSSH(t)
	stub.write("bin/agy", `#!/bin/sh
[ "$*" = "login --status" ] || exit 2
echo private-output
test -f "$KB_SSH_STUB/connected"
`, 0755)
	stub.write("session", `#!/bin/sh
case "$1" in
  *"agy login --no-browser") touch "$KB_SSH_STUB/connected" ;;
  *"opencode auth login") test -f "$KB_SSH_STUB/success" ;;
  *) exit 99 ;;
esac
`, 0755)
	var out bytes.Buffer
	run := func(id string) loginResult {
		stub.forgetCalls()
		return signInAll(context.Background(), cfg, options{}, id, prompt.New(strings.NewReader(""), &out, true), &out, &out)
	}
	if got := run("antigravity"); !contains(got.signed, "antigravity") || stub.calls() != "agent agent agent" {
		t.Fatalf("Antigravity: %+v, %s, %s", got, stub.calls(), out.String())
	}
	if got := run("antigravity"); len(got.left()) > 0 || stub.calls() != "agent" {
		t.Errorf("already signed in: %+v", got)
	}
	if got := run("opencode"); !contains(got.failed, "opencode") || stub.calls() != "agent" {
		t.Errorf("cancelled OpenCode: %+v, %s", got, stub.calls())
	}
	stub.write("success", "", 0600)
	if got := run("opencode"); !contains(got.signed, "opencode") || stub.calls() != "agent" {
		t.Errorf("OpenCode: %+v, %s", got, stub.calls())
	}
	doctorSignIns(context.Background(), cfg, options{}, false, &out, io.Discard)
	if strings.Contains(out.String(), "private-output") || !strings.Contains(out.String(), "opencode auth list") {
		t.Fatal(out.String())
	}
	for _, id := range cfg.Agents {
		if !strings.HasSuffix(apiSignInRefusal(cfg, id, "lab"), "keelbox login lab "+id) {
			t.Errorf("missing --api fix for %s", id)
		}
	}
}
