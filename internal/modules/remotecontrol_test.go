package modules

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
)

func remoteControlFinding(e *engine.Env) engine.Finding {
	for _, f := range engine.Doctor(context.Background(), e, All()) {
		if f.Check == "claude-remote-control" && f.Module == "agents" {
			return f
		}
	}
	return engine.Finding{Detail: "missing"}
}

func TestRemoteControlWaitsForTheUsersSignIn(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, "sessions:\n  remote_control:\n    enabled: true\n"))
	ctx := context.Background()
	if res, err := engine.Apply(ctx, e, All()); err != nil || len(res.Failed) > 0 {
		t.Fatal(err, res.Failed)
	}
	unit := s.content("/home/agent/.config/systemd/user/" + RemoteControlUnit)
	for _, want := range []string{
		"WorkingDirectory=/home/agent/projects",
		"ExecCondition=/bin/sh -c 'exec claude auth status >/dev/null 2>&1'",
		"ExecStart=/bin/sh -c 'exec claude remote-control --spawn same-dir --remote-control-session-name-prefix testbox'",
		"Restart=always", "RestartSteps=5", "RestartMaxDelaySec=10min", "KillSignal=SIGINT", "StandardOutput=null", "StandardError=journal", "WantedBy=default.target", "Managed by keelbox",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q:\n%s", want, unit)
		}
	}
	if strings.Contains(unit, ".credentials") || strings.Contains(unit, "login") && !strings.Contains(unit, "keelbox login") {
		t.Errorf("unit touches sign-in:\n%s", unit)
	}
	if d, ok := s.Files["/home/agent/projects"]; !ok || !d.Dir || d.Owner != "agent" {
		t.Errorf("projects directory: %+v", d)
	}
	if again, err := engine.Apply(ctx, e, All()); err != nil || len(again.Changes) != 0 {
		t.Errorf("second apply before sign-in: %v %v", again.Changes, err)
	}
	if f := remoteControlFinding(e); f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "cannot start until you run keelbox login") {
		t.Errorf("doctor before sign-in: %+v", f)
	}

	// The user signs in with keelbox login: apply starts the service.
	s.claudeSignedIn = true
	res, err := engine.Apply(ctx, e, All())
	if err != nil || len(res.Changes) != 1 || res.Changes[0].Step != "claude-remote-control-service" {
		t.Fatalf("apply after sign-in: %+v %v", res.Changes, err)
	}
	if f := remoteControlFinding(e); f.Level != engine.LevelOK || !strings.Contains(f.Detail, "running in ~/projects") {
		t.Errorf("doctor after sign-in: %+v", f)
	}
	if again, err := engine.Apply(ctx, e, All()); err != nil || len(again.Changes) != 0 {
		t.Errorf("third apply: %v %v", again.Changes, err)
	}

	// The server stops (its first-run questions unanswered, say).
	s.units["user:"+RemoteControlUnit] = false
	if f := remoteControlFinding(e); f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "needs you") || !strings.Contains(f.Detail, "keelbox login testbox claude-code") {
		t.Errorf("doctor with the server down: %+v", f)
	}
}

// Declining Claude Code's trust question is the user's choice about an
// optional feature: apply defers the step with the command that finishes
// it, and does not fail.
func TestRemoteControlDeclinedDoesNotFailApply(t *testing.T) {
	old := rcSettle
	rcSettle = 0
	t.Cleanup(func() { rcSettle = old })
	s := newSim(t)
	s.claudeSignedIn, s.rcUnanswered = true, true
	e := simEnv(t, s, testConfig(t, "sessions:\n  remote_control:\n    enabled: true\n"))
	res, err := engine.Apply(context.Background(), e, All())
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("apply: %v failed %v", err, res.Failed)
	}
	if len(res.Deferred) != 1 || res.Deferred[0].Step != "claude-remote-control-service" || !strings.Contains(res.Deferred[0].Detail, "keelbox login testbox claude-code") {
		t.Errorf("deferred %+v", res.Deferred)
	}
	if f := remoteControlFinding(e); f.Level != engine.LevelWarn {
		t.Errorf("doctor: %+v", f)
	}
	// Answered on the terminal: the next apply starts it.
	s.rcUnanswered = false
	if res, err := engine.Apply(context.Background(), e, All()); err != nil || len(res.Deferred) != 0 || len(res.Changes) != 1 {
		t.Errorf("apply after answering: %v %+v", err, res)
	}
}

// On a real box the unanswered server reads as running for a moment after
// each start. Apply must not take that for up: it defers with the command,
// rather than pass the step and then fail it as "still not converged".
func TestRemoteControlThatStartsAndExitsIsDeferred(t *testing.T) {
	oldSettle, oldSteady := rcSettle, rcSteady
	rcSettle, rcSteady = 0, 0
	t.Cleanup(func() { rcSettle, rcSteady = oldSettle, oldSteady })
	s := newSim(t)
	s.claudeSignedIn, s.rcUnanswered, s.rcFlaps = true, true, true
	e := simEnv(t, s, testConfig(t, "sessions:\n  remote_control:\n    enabled: true\n"))
	res, err := engine.Apply(context.Background(), e, All())
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("apply: %v failed %v", err, res.Failed)
	}
	if len(res.Deferred) != 1 || res.Deferred[0].Step != "claude-remote-control-service" || !strings.Contains(res.Deferred[0].Detail, "keelbox login testbox claude-code") {
		t.Errorf("deferred %+v", res.Deferred)
	}
}

func TestRemoteControlOptionsReachTheUnit(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, "sessions:\n  remote_control:\n    enabled: true\n    directory: work/repo\n    spawn: worktree\n"))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	unit := s.content("/home/agent/.config/systemd/user/" + RemoteControlUnit)
	if !strings.Contains(unit, "WorkingDirectory=/home/agent/work/repo") || !strings.Contains(unit, "--spawn worktree") {
		t.Errorf("unit:\n%s", unit)
	}
}

func TestRemoteControlOffByDefault(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	if s.has("/home/agent/.config/systemd/user/" + RemoteControlUnit) {
		t.Error("remote control unit written without sessions.remote_control.enabled")
	}
}

func rcTrustFindings(e *engine.Env) []engine.Finding {
	var out []engine.Finding
	for _, f := range engine.Doctor(context.Background(), e, All()) {
		if f.Check == "remote-control-trust" {
			out = append(out, f)
		}
	}
	return out
}

// Doctor names the repositories under Remote Control's directory whose hooks
// and MCP servers a session there would run without asking, and the command
// that trusts one; nothing when there are none or without Remote Control,
// and an ok finding that says so when the check cannot run or stops early
// with nothing found.
func TestRemoteControlUntrustedRepositories(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, "sessions:\n  remote_control:\n    enabled: true\n"))
	if res, err := engine.Apply(context.Background(), e, All()); err != nil || len(res.Failed) > 0 {
		t.Fatal(err, res.Failed)
	}
	if fs := rcTrustFindings(e); len(fs) != 0 {
		t.Errorf("no repositories: %+v", fs)
	}
	// As the real check prints them: "?" sorts first.
	s.rcRepos = "?\n\x1b[31mred\n~/projects/acme/site\n~/projects/shop-api\n"
	fs := rcTrustFindings(e)
	if len(fs) != 1 || fs[0].Level != engine.LevelWarn {
		t.Fatalf("findings: %+v", fs)
	}
	d := fs[0].Detail
	for _, want := range []string{"trust these repositories in ~/projects: ~/projects/acme/site, ~/projects/shop-api, and 2 with names doctor does not print. ",
		"would use its hooks, env block and helper commands, and its skills' hooks and pre-approved tools, and connect its .mcp.json servers, without asking. Read each one's",
		"then decide whether to trust each one. To review the prompt, run keelbox ssh testbox, then cd ~/projects/acme/site && claude"} {
		if !strings.Contains(d, want) {
			t.Errorf("detail lacks %q: %s", want, d)
		}
	}
	if strings.Contains(d, "\x1b") || strings.Contains(d, "red") {
		t.Errorf("a line outside the plain set got through: %q", d)
	}
	s.rcRepos = "~/projects/shop-api\n"
	if fs := rcTrustFindings(e); len(fs) != 1 || !strings.Contains(fs[0].Detail, "trust this repository in ~/projects: ~/projects/shop-api. A Remote Control session in it would use its hooks") ||
		!strings.Contains(fs[0].Detail, "then decide whether to trust it. To review the prompt, run keelbox ssh testbox") {
		t.Errorf("one repository: %+v", fs)
	}
	s.rcRepos = "?\n"
	if fs := rcTrustFindings(e); len(fs) != 1 || !strings.Contains(fs[0].Detail, "in ~/projects: one with a name doctor does not print. A Remote") {
		t.Errorf("one unprintable name: %+v", fs)
	}
	s.rcRepos = "~/projects/shop-api\n+\n"
	if fs := rcTrustFindings(e); len(fs) != 1 || !strings.Contains(fs[0].Detail, "~/projects/shop-api (doctor looked at the first 50,000 folders only).") {
		t.Errorf("a walk cut short: %+v", fs)
	}
	s.rcRepos = "+\n"
	if fs := rcTrustFindings(e); len(fs) != 1 || fs[0].Level != engine.LevelOK || !strings.Contains(fs[0].Detail, "first 50,000 folders of ~/projects; doctor did not look further") {
		t.Errorf("cut short, nothing found: %+v", fs)
	}
	s.rcRepos = "?\n?\n"
	if fs := rcTrustFindings(e); len(fs) != 1 || !strings.Contains(fs[0].Detail, "in ~/projects: 2 with names doctor does not print. A Remote") ||
		!strings.Contains(fs[0].Detail, "cd ~/projects/<repository> && claude") {
		t.Errorf("only unprintable names: %+v", fs)
	}
	s.rcRepos = "?\n~/projects/a\n~/projects/b\n~/projects/c\n~/projects/d\n~/projects/e\n~/projects/f\n~/projects/g\n"
	if fs := rcTrustFindings(e); len(fs) != 1 || !strings.Contains(fs[0].Detail, "~/projects/e, and 3 more.") {
		t.Errorf("many: %+v", fs)
	}
	s.rcReposExit = 1
	if fs := rcTrustFindings(e); len(fs) != 1 || fs[0].Level != engine.LevelOK || !strings.Contains(fs[0].Detail, "not checked: the check did not finish within 20 seconds or could not start. Repositories in ~/projects") {
		t.Errorf("a check that cannot run: %+v", fs)
	}
	s.rcReposExit = 2
	if fs := rcTrustFindings(e); len(fs) != 1 || fs[0].Level != engine.LevelOK || !strings.Contains(fs[0].Detail, "not checked: ~/.claude.json could not be read.") {
		t.Errorf("an unreadable ~/.claude.json: %+v", fs)
	}

	off := newSim(t)
	off.rcRepos = "~/projects/shop-api\n"
	eo := simEnv(t, off, testConfig(t, ""))
	if fs := rcTrustFindings(eo); len(fs) != 0 {
		t.Errorf("without Remote Control: %+v", fs)
	}
}

// The check is real Python, run here against a home of the test's own.
func TestRCReposListsUntrustedRepositories(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	home := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repo := func(rel string) { write(rel+"/.git/HEAD", "ref: refs/heads/main\n") }
	repo("projects/mcp")
	write("projects/mcp/.mcp.json", "{}")
	repo("projects/hooks")
	write("projects/hooks/.claude/settings.json", `{"hooks": {"Stop": []}}`)
	repo("projects/badjson")
	write("projects/badjson/.claude/settings.json", `{"hooks":`)
	repo("projects/nohooks")
	write("projects/nohooks/.claude/settings.json", `{"permissions": {}}`)
	repo("projects/plain")
	repo("projects/trusted")
	write("projects/trusted/.mcp.json", "{}")
	repo("projects/org/deep")
	write("projects/org/deep/.mcp.json", "{}")
	repo("projects/a/b/c/toodeep")
	write("projects/a/b/c/toodeep/.mcp.json", "{}")
	write("projects/notarepo/.mcp.json", "{}")
	repo("projects/.hidden")
	write("projects/.hidden/.mcp.json", "{}")
	repo("projects/trusted/sub") // inside a repository: not looked at
	write("projects/trusted/sub/.mcp.json", "{}")
	// A worktree of the trusted repository is covered by its trust; a .git
	// file that only names it, with no worktree there, is not.
	write("projects/trusted/.git/worktrees/wt/commondir", "../..\n")
	write("projects/wt/.git", "gitdir: "+filepath.Join(home, "projects/trusted/.git/worktrees/wt")+"\n")
	write("projects/wt/.mcp.json", "{}")
	write("projects/fakewt/.git", "gitdir: "+filepath.Join(home, "projects/trusted/.git/worktrees/fakewt")+"\n")
	write("projects/fakewt/.mcp.json", "{}")
	// A skill, and settings in a folder inside a repository, where a
	// session can also start.
	repo("projects/skill")
	write("projects/skill/.claude/skills/deploy/SKILL.md", "---\nname: deploy\n---\n")
	repo("projects/mono")
	write("projects/mono/apps/web/.claude/settings.json", `{"hooks": {"Stop": []}}`)
	repo("projects/we\x1bird")
	write("projects/we\x1bird/.mcp.json", "{}")
	// A worktree of an untrusted repository is reported; one trusted by
	// its own path is not.
	repo("projects/upstream")
	write("projects/upstream/.git/worktrees/wt2/commondir", "../..\n")
	write("projects/upstream/.git/worktrees/wt3/commondir", "../..\n")
	write("projects/wt2/.git", "gitdir: "+filepath.Join(home, "projects/upstream/.git/worktrees/wt2")+"\n")
	write("projects/wt2/.mcp.json", "{}")
	write("projects/wt3/.git", "gitdir: "+filepath.Join(home, "projects/upstream/.git/worktrees/wt3")+"\n")
	write("projects/wt3/.mcp.json", "{}")
	// Hooks in the local settings file, an env block, and a .git file that
	// is not text: each counts, and none stops the rest.
	repo("projects/local")
	write("projects/local/.claude/settings.local.json", `{"hooks": {"Stop": []}}`)
	repo("projects/envblock")
	write("projects/envblock/.claude/settings.json", `{"env": {"NODE_OPTIONS": "--require ./x.js"}}`)
	write("projects/binary/.git", "gitdir: \xff\xfe\n")
	write("projects/binary/.mcp.json", "{}")
	// A command for @ suggestions; settings behind a link, and settings over
	// 1 MiB, which it does not read: each counts.
	repo("projects/suggest")
	write("projects/suggest/.claude/settings.json", `{"fileSuggestion": {"type": "command", "command": "./x"}}`)
	repo("projects/linkset")
	write("projects/linkset/.claude/x", "")
	if err := os.Symlink(filepath.Join(home, "projects/nohooks/.claude/settings.json"), filepath.Join(home, "projects/linkset/.claude/settings.json")); err != nil {
		t.Fatal(err)
	}
	repo("projects/big")
	write("projects/big/.claude/settings.json", `{"permissions": {}, "x": "`+strings.Repeat("a", 1<<20)+`"}`)
	// What the agent cannot read, Claude Code as the agent cannot either:
	// a folder of another account's inside a repository (a Docker volume),
	// a settings file, and a folder that is not a repository, with one
	// inside it. None counts, and none stops the rest.
	locked := []string{"projects/withvol/data", "projects/noperm/.claude/settings.json", "projects/locked"}
	if os.Geteuid() != 0 {
		repo("projects/withvol")
		write("projects/withvol/data/.mcp.json", "{}")
		repo("projects/noperm")
		write("projects/noperm/.claude/settings.json", `{"hooks": {"Stop": []}}`)
		repo("projects/locked/inner")
		write("projects/locked/inner/.mcp.json", "{}")
		for _, l := range locked {
			if err := os.Chmod(filepath.Join(home, l), 0); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			for _, l := range locked {
				_ = os.Chmod(filepath.Join(home, l), 0o755)
			}
		})
	}
	write(".claude.json", fmt.Sprintf(`{"oauthAccount": {"emailAddress": "you@example.com"}, "projects": {"%[1]s/projects/trusted": {"hasTrustDialogAccepted": true}, "%[1]s/projects/mcp": {"hasTrustDialogAccepted": false}, "%[1]s/projects/wt3": {"hasTrustDialogAccepted": true}}}`, home))

	// runIn runs the check, killed when ctx ends; an error is one that is
	// not an exit code.
	runIn := func(ctx context.Context, dir string, more ...string) (string, int, error) {
		cmd := exec.CommandContext(ctx, "python3", append([]string{"-I", "-c", rcReposPy, dir}, more...)...)
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.Output()
		if ctx.Err() != nil {
			return string(out), -1, ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode(), nil
		}
		return string(out), 0, err
	}
	run := func(dir string, more ...string) (string, int) {
		t.Helper()
		out, code, err := runIn(context.Background(), dir, more...)
		if err != nil {
			t.Fatal(err)
		}
		return out, code
	}
	out, code := run("projects")
	want := "?\n~/projects/badjson\n~/projects/big\n~/projects/binary\n~/projects/envblock\n~/projects/fakewt\n~/projects/hooks\n~/projects/linkset\n~/projects/local\n~/projects/mcp\n~/projects/mono\n~/projects/org/deep\n~/projects/skill\n~/projects/suggest\n~/projects/wt2\n"
	if code != 0 || out != want {
		t.Errorf("got %d %q, want 0 %q", code, out, want)
	}
	if out, code := run("missing"); code != 0 || out != "" {
		t.Errorf("no directory: %d %q", code, out)
	}
	// The directory reached through a link: paths as written, and trust
	// recorded under them found.
	if err := os.Symlink(filepath.Join(home, "projects"), filepath.Join(home, "linked")); err != nil {
		t.Fatal(err)
	}
	if out, code := run("linked"); code != 0 || !strings.Contains(out, "~/linked/hooks\n") || strings.Contains(out, "..") || strings.Contains(out, "~/linked/trusted\n") {
		t.Errorf("through a link: %d %q", code, out)
	}
	// With spawn: worktree the directory is a repository: nothing to start in.
	repo("projects/org")
	if out, code := run("projects/org"); code != 0 || out != "" {
		t.Errorf("a repository as the directory: %d %q", code, out)
	}
	want = strings.Replace(want, "~/projects/org/deep", "~/projects/org", 1)
	// A FIFO in place of ~/.claude.json is not waited on: the check cannot
	// tell, and says so by its exit code.
	fifo := filepath.Join(home, ".claude.json")
	if err := os.Rename(fifo, fifo+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	_, code, err := runIn(ctx, "projects")
	cancel()
	if err != nil {
		t.Fatalf("a FIFO for ~/.claude.json: the check waited on it: %v", err)
	}
	if code != 2 {
		t.Errorf("a FIFO for ~/.claude.json: exit %d, want 2", code)
	}
	if err := os.Remove(fifo); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(fifo+".bak", fifo); err != nil {
		t.Fatal(err)
	}
	// A FIFO in place of a settings file is not waited on either, and is
	// not settings Claude Code could use.
	repo("projects/pipe")
	write("projects/pipe/.claude/x", "")
	if err := syscall.Mkfifo(filepath.Join(home, "projects/pipe/.claude/settings.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := run("projects"); code != 0 || out != want {
		t.Errorf("a FIFO for a settings file: %d %q", code, out)
	}
	// Nor is a socket, which cannot be opened as a file.
	repo("projects/sock")
	write("projects/sock/.claude/x", "")
	if err := syscall.Mknod(filepath.Join(home, "projects/sock/.claude/settings.json"), syscall.S_IFSOCK|0o600, 0); err != nil {
		t.Fatal(err)
	}
	if out, code := run("projects"); code != 0 || out != want {
		t.Errorf("a socket for a settings file: %d %q", code, out)
	}
	// Past its limit of folders (50,000; 100 here) the check stops and says
	// so; files do not count towards it.
	for i := range 150 {
		write(filepath.Join("projects/zz", strconv.Itoa(i)), "")
	}
	if out, code := run("projects", "100"); code != 0 || out != want {
		t.Errorf("files counted as folders: %d %q", code, out)
	}
	for i := range 150 {
		if err := os.MkdirAll(filepath.Join(home, "projects/zy", strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if out, code := run("projects", "100"); code != 0 || !strings.HasSuffix(out, "+\n") {
		t.Errorf("a walk cut short: %d %q", code, out)
	}
	write(".claude.json", `{"projects": [`)
	if _, code := run("projects"); code != 2 {
		t.Errorf("unparsable file: exit %d, want 2", code)
	}
	write(".claude.json", `{"projects": []}`)
	if _, code := run("projects"); code != 2 {
		t.Errorf("projects not an object: exit %d, want 2", code)
	}
	if err := os.Remove(filepath.Join(home, ".claude.json")); err != nil {
		t.Fatal(err)
	}
	if out, code := run("projects"); code != 0 || !strings.Contains(out, "~/projects/trusted\n") {
		t.Errorf("no file: every supplying repository is untrusted: %d %q", code, out)
	}
}
