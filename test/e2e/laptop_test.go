//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// kbIn runs the keelbox CLI with env added, stdin as its input, and
// returns its stdout and exit code; stderr goes to the transcript.
func kbIn(t *testing.T, env []string, stdin string, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, keelbox, args...)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = strings.NewReader(stdin)
	var errb strings.Builder
	cmd.Stderr = &errb
	out, err := cmd.Output()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("keelbox %s: %v", strings.Join(args, " "), err)
	}
	logf(t, "keelbox %s: exit %d; stderr: %s", strings.Join(args, " "), code, strings.TrimSpace(errb.String()))
	return string(out), code
}

// quotingCases are words a shell changes when they reach it unquoted:
// spaces, quotes, $, command substitution, globs that match (/e* is /etc on
// any box), a newline, a leading -, an empty word and words outside ASCII.
// internal/cli's tests hold the same list.
var quotingCases = []string{
	"a  b", "it's", `say "hi"`, "$HOME", "${HOME}", "`id`", "$(id)", "/e*", "*", "[a]", "{a,b}", "~",
	"-n", "--", "-rf /", "", "line one\nline two", "ends\n", "tab\there", `back\slash`,
	"a;b", "a&&b", "a|b", "#c", "!x", "café ☃", "日本語",
}

// quotingWant is what printf '%s|' prints for quotingCases.
func quotingWant() string { return strings.Join(quotingCases, "|") + "|" }

// TestLaptopCommands: keelbox ssh BOX -- CMD and keelbox skills over real
// SSH: the command's own exit code and words, input passed through, 255
// when ssh does not log in, and a skill copied as the agent without the
// files that may hold a secret.
func TestLaptopCommands(t *testing.T) {
	ensureKey(t)
	build(t)
	cfg, host := minimalBox(t, "", "")

	if out, code := kbIn(t, nil, "", "ssh", cfg, "--", "sh", "-c", "echo on-box; exit 7"); code != 7 || out != "on-box\n" {
		t.Fatalf("exit code: %d %q", code, out)
	}
	if out, code := kbIn(t, nil, "", "ssh", cfg, "--", "printf", "%s|", "a b", "c'd", "$HOME"); code != 0 || out != "a b|c'd|$HOME|" {
		t.Fatalf("words: %d %q", code, out)
	}
	if out, code := kbIn(t, nil, "from the laptop\n", "ssh", cfg, "--", "cat"); code != 0 || out != "from the laptop\n" {
		t.Fatalf("stdin: %d %q", code, out)
	}
	if out, code := kbIn(t, nil, "", "ssh", cfg, "--", "id", "-un"); code != 0 || out != "agent\n" {
		t.Fatalf("as the agent: %d %q", code, out)
	}
	// --admin gives root, so without a terminal it refuses before connecting
	// and nothing runs on the box.
	if out, code := kbIn(t, nil, "", "ssh", cfg, "--admin", "--", "sh", "-c", "echo ran-as-admin"); code != 2 || strings.Contains(out, "ran-as-admin") {
		t.Fatalf("--admin without a terminal: %d %q, want exit 2 and nothing run", code, out)
	}
	logf(t, "PASS ssh --: exit code, words, stdin, agent, and --admin refused without a terminal")

	// Words a shell changes when they reach it unquoted arrive as given:
	// over SSH from here, and on the box itself, where keelbox reaches the
	// agent through sudo -i.
	words := append([]string{"ssh", cfg, "--", "printf", "%s|"}, quotingCases...)
	if out, code := kbIn(t, nil, "", words...); code != 0 || out != quotingWant() {
		t.Fatalf("words over SSH: %d %q, want %q", code, out, quotingWant())
	}
	pub, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	local := fmt.Sprintf("version: 1\nbox: %s\ntarget:\n  provider: local\nusers:\n  admin:\n    ssh_authorized_keys: [%q]\n  agent:\n    ssh_authorized_keys: [%q]\n",
		strings.TrimSuffix(filepath.Base(cfg), ".yaml"), strings.TrimSpace(string(pub)), strings.TrimSpace(string(pub)))
	sshInput(t, host, "admin", local, "cat > /tmp/kb-local.yaml")
	sshInput(t, host, "admin", strings.Join(quotingCases, "\x00")+"\x00", "cat > /tmp/kb-words")
	if out, err := sshRun(t, host, "admin", nil, "xargs -0 -a /tmp/kb-words keelbox ssh /tmp/kb-local.yaml -- printf '%s|' 2>/tmp/kb-err"); err != nil || out != quotingWant() {
		errOut, _ := sshRun(t, host, "admin", nil, "cat /tmp/kb-err")
		t.Fatalf("words on the box: %v %q, want %q; stderr: %s", err, out, quotingWant(), errOut)
	}
	must(t, host, "admin", "keelbox ssh /tmp/kb-local.yaml -- id -un 2>/dev/null; keelbox ssh /tmp/kb-local.yaml -- sh -c 'exit 9' 2>/dev/null; echo code=$?", "agent\ncode=9")
	logf(t, "PASS ssh --: quoting cases as given over SSH and on the box through sudo -i")

	// A port nothing listens on: ssh does not log in, and keelbox says so.
	data, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(workDir, "unreachable.yaml")
	if err := os.WriteFile(bad, []byte(strings.Replace(string(data), "  ssh:\n", "  ssh:\n    port: 2\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, code := kbIn(t, nil, "", "ssh", bad, "--", "true"); code != 255 {
		t.Fatalf("no login: exit %d, want 255", code)
	}
	logf(t, "PASS ssh --: 255 when ssh does not log in")

	home := t.TempDir()
	skill := filepath.Join(home, ".claude/skills/demo")
	for rel, body := range map[string]string{"SKILL.md": "---\nname: demo\ndescription: A demo.\n---\nBody.\n", "scripts/run.sh": "#!/bin/sh\necho ran\n", ".env": "SECRET=1\n"} {
		p := filepath.Join(skill, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"HOME=" + home}
	if out, code := kbIn(t, env, "", "skills", cfg, "--skill", "demo"); code != 2 {
		t.Fatalf("incomplete skill without asking: %d %s", code, out)
	}
	if out, code := kbIn(t, env, "", "skills", cfg, "--skill", "demo", "--partial"); code != 0 || !strings.Contains(out, "copied demo") {
		t.Fatalf("skills: %d %s", code, out)
	}
	if out, code := kbIn(t, nil, "", "ssh", cfg, "--", "sh", "-c", "stat -c %U .claude/skills/demo/SKILL.md; .claude/skills/demo/scripts/run.sh; test ! -e .claude/skills/demo/.env && echo no-env"); code != 0 || out != "agent\nran\nno-env\n" {
		t.Fatalf("on the box: %d %q", code, out)
	}
	if out, _ := kbIn(t, env, "", "skills", cfg, "--skill", "demo", "--partial"); !strings.Contains(out, "demo is already on") {
		t.Fatalf("second copy: %s", out)
	}
	logf(t, "PASS skills: copied as the agent, script runs, .env left out, second run sees it")

	// keelbox reboot: asks without a terminal, then the box comes back
	// with the agent's sessions, and the logbook says why.
	probe, _ := sshRun(t, host, "admin", nil, "for s in $(loginctl list-sessions --no-legend | awk '{print $1}'); do loginctl show-session $s -p Name -p Class -p Type -p State -p IdleHint | tr '\\n' ' '; echo; done")
	logf(t, "logind sessions during an SSH command:\n%s", probe)
	must(t, host, "agent", "tmux new-session -d -s before-reboot -c /tmp && echo made", "made")
	// A stand-in for Claude Code in the session: it notes its arguments and
	// writes Claude Code's own note on its process, as claude does.
	const fakeID = "11111111-2222-3333-4444-555555555555"
	must(t, host, "agent", `mkdir -p ~/.local/bin && cat > ~/.local/bin/claude <<'FAKE'
#!/bin/bash
echo "$*" >> ~/claude-args
mkdir -p ~/.claude/sessions
printf '{"pid":%d,"sessionId":"`+fakeID+`","status":"idle"}' $$ > ~/.claude/sessions/$$.json
exec -a claude sleep 86400
FAKE
chmod +x ~/.local/bin/claude && tmux send-keys -t before-reboot '~/.local/bin/claude --model opus' Enter && sleep 2 && cat ~/claude-args`, "--model opus")
	if out, code := kbIn(t, nil, "", "reboot", cfg); code != 2 {
		t.Fatalf("reboot without a terminal or --yes: exit %d %q", code, out)
	}
	before := bootIDOf(t, host)
	out, code := kbIn(t, nil, "", "reboot", cfg, "--yes")
	if code != 0 || !strings.Contains(out, "reboots in 5 seconds") || !strings.Contains(out, "is back after") {
		t.Fatalf("reboot: exit %d\n%s", code, out)
	}
	if id := bootIDOf(t, host); id == "" || id == before {
		t.Fatalf("boot id %q, was %q", id, before)
	}
	// The session comes back, and the watch run types the command that
	// opens the conversation into its pane.
	deadline := time.Now().Add(5 * time.Minute)
	for {
		got, _ := sshRun(t, host, "agent", nil, "tmux has-session -t before-reboot 2>/dev/null && echo back; cat ~/claude-args")
		if strings.Contains(got, "back") && strings.Contains(got, "--resume "+fakeID) {
			break
		}
		if time.Now().After(deadline) {
			d, _ := sshRun(t, host, "admin", nil, "sudo -u agent tmux ls; sudo -u agent tmux capture-pane -p -t before-reboot; sudo cat /home/agent/claude-args /var/lib/keelbox/watch/resume.json; "+
				"sudo ls -l /home/agent/.tmux/resurrect/; sudo journalctl -b --no-pager -u keelbox-watch.service -n 20; sudo journalctl -b --no-pager _UID=1001 -n 40")
			t.Fatalf("the session before-reboot, or its conversation, did not come back after keelbox reboot:\n%s", d)
		}
		time.Sleep(5 * time.Second)
	}
	must(t, host, "admin", "sudo test -e /var/lib/keelbox/watch/resume.json || echo gone", "gone")
	must(t, host, "admin", `sudo grep '"step":"reboot"' /var/lib/keelbox/logbook.jsonl`, "rebooted: asked with keelbox reboot")
	logf(t, "PASS reboot: --yes needed without a terminal; back with a new boot, the session restored with its conversation, in the logbook")
}
