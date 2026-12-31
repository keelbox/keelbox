package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/runlock"
)

func TestUninstallConfirmation(t *testing.T) {
	for _, tc := range []struct {
		args     []string
		terminal bool
		answer   string
		code     int
		sent     string
	}{
		{[]string{"--dry-run", "--remove-home"}, false, "", 0, ""},
		{nil, false, "", 2, ""},
		{nil, true, "n\n", exitDeclined, ""},
		{[]string{"--yes"}, false, "", 0, "confirm"},
		{[]string{"--yes", "--remove-home"}, false, "agent\n", 2, ""},
		{[]string{"--yes", "--remove-agent"}, true, "admin\n", exitDeclined, ""},
		{[]string{"--remove-agent", "--remove-home"}, true, "yes\nagent\n", 0, "agent"},
	} {
		o, _, err := parse("uninstall", tc.args, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		q := uninstallRequest{"lab", o.dryRun, o.removeAgent || o.removeHome, o.removeHome}
		var out, reply bytes.Buffer
		p := prompt.New(strings.NewReader(tc.answer), &out, tc.terminal)
		msgs := strings.NewReader(`{"Plan":"Remove\nRestore\nLeave\n","Agent":"agent"}{"Done":true}`)
		_, code, err := uninstallDialog(t.Context(), q, q.retry("lab", "sam"), o.yes, p, &out, "Local\n", nil, msgs, &reply)
		var sent string
		_ = json.Unmarshal(reply.Bytes(), &sent)
		if err != nil || code != tc.code || sent != tc.sent || !strings.HasPrefix(out.String(), "Remove\nRestore\nLeave\nLocal\n") {
			t.Errorf("%v: %d, %v, %q, %q", tc.args, code, err, reply.String(), out.String())
		}
		if again := q.retry("lab", "sam"); code == 2 && !strings.Contains(out.String(), "keelbox uninstall lab") || q.RemoveHome && !strings.HasPrefix(again, "keelbox uninstall lab --remove-home --ssh-user sam") {
			t.Errorf("%v: no way on in %q", tc.args, out.String())
		}
	}
}

func TestUninstallLaptop(t *testing.T) {
	isolate(t)
	var boxes []*config.Config
	for _, name := range []string{"west", "east"} {
		s := config.StarterFor(name, "ssh")
		s.SSHHost = name + ".example"
		cfg, err := config.Load(register(t, s))
		if err != nil {
			t.Fatal(err)
		}
		boxes = append(boxes, cfg)
	}
	if _, err := writeSSHConfig(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(userSSHConfig()), 0700); err != nil {
		t.Fatal(err)
	}
	personal := "Include ~/.ssh/other\nHost mybox\n  User mine\n"
	include := sshConfigInclude() + "\n"
	if err := os.WriteFile(userSSHConfig(), []byte(include+personal), 0640); err != nil {
		t.Fatal(err)
	}
	kh := provider.DefaultKnownHosts()
	if err := os.WriteFile(kh, []byte("west.example ssh-ed25519 aaa\neast.example ssh-ed25519 bbb\nunrelated ssh-ed25519 ccc\n"), 0600); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for i, cfg := range boxes {
		source := boxConfigPath(cfg.Box)
		l, err := planLaptopRemoval(cfg, source)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(read(sshConfigPath()), "Host "+cfg.Box+".keelbox") || read(userSSHConfig()) != include+personal || !strings.Contains(read(kh), cfg.Target.SSH.Host) {
			t.Fatal("planning changed the laptop")
		}
		if err := l.finish(); err != nil {
			t.Fatal(err)
		}
		if i == 1 {
			include = ""
		}
		if read(sshConfigPath()) != sshConfigText() || read(userSSHConfig()) != include+personal || strings.Contains(read(kh), cfg.Target.SSH.Host) || !strings.Contains(read(kh), "unrelated") || read(source+".uninstalled") == "" {
			t.Fatalf("wrong cleanup: %s, %s, %s", read(sshConfigPath()), read(userSSHConfig()), read(kh))
		}
	}
}

func TestUninstallResumesLaptopWithoutSSH(t *testing.T) {
	isolate(t)
	cfg, err := config.Load(register(t, config.StarterFor("lab", "ssh")))
	if err != nil {
		t.Fatal(err)
	}
	source := boxConfigPath("lab")
	if err := os.Rename(source, source+".uninstalling"); err != nil {
		t.Fatal(err)
	}
	pin := cfg.Target.SSH.Host + " ssh-ed25519 abc\n"
	if err := os.WriteFile(knownHosts(cfg), []byte(pin), 0600); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--dry-run", "--yes"} {
		var out bytes.Buffer
		if code := runCommand([]string{"uninstall", "lab", flag}, &out, &out); code != 0 || !strings.Contains(out.String(), "On this computer") {
			t.Fatalf("retry: %d %s", code, out.String())
		}
		got, err := os.ReadFile(knownHosts(cfg))
		if err != nil || (len(got) == 0) != (flag == "--yes") {
			t.Fatalf("pins: %q, %v", got, err)
		}
	}
	if _, err := os.Stat(source + ".uninstalled"); err != nil {
		t.Fatal(err)
	}
}

func TestUninstallPreservesSharedPinsAndEditedAliases(t *testing.T) {
	isolate(t)
	for _, name := range []string{"one", "two"} {
		s := config.StarterFor(name, "ssh")
		s.SSHHost = "example.test"
		register(t, s)
	}
	cfg, err := config.Load(boxConfigPath("one"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		knownHosts(cfg): "example.test ssh-ed25519 abc\n",
		sshConfigPath(): sshConfigText() + "# my aliases\n",
	}
	for name, data := range files {
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := planLaptopRemoval(cfg, boxConfigPath("one"))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.finish(); err != nil || !strings.Contains(l.summary, "edited") {
		t.Fatal(err, l.summary)
	}
	for name, data := range files {
		if got, err := os.ReadFile(name); err != nil || string(got) != data {
			t.Fatalf("changed %s: %q %v", name, got, err)
		}
	}
}

func TestUninstallBoxRequiresMatchingConfirmationAndLogin(t *testing.T) {
	for _, tc := range []struct {
		dry, remove, probe bool
		reply              string
	}{
		{true, false, false, ""},
		{false, false, false, ""},
		{false, true, false, "\"confirm\""},
		{false, false, true, "\"confirm\" false"},
		{false, true, true, "\"agent\" false"},
	} {
		x := newKeyBox(t, laptopA)
		x.AddFile("/etc/os-release", "ID=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=noble", 0644)
		x.OK("dpkg --print-architecture", "amd64")
		var out bytes.Buffer
		q := uninstallRequest{Box: "acme", DryRun: tc.dry, RemoveAgent: tc.remove}
		err := uninstallBox(t.Context(), x, x.lock, q, "192.0.2.1 23000 192.0.2.2 22", "admin", strings.NewReader(tc.reply), &out, io.Discard)
		if !strings.Contains(out.String(), "Remove") || strings.Contains(out.String(), `"Check":true`) != tc.probe || (err != nil) != tc.probe || len(x.UserWrites) != 0 {
			t.Fatalf("%+v: %v %s", tc, err, out.String())
		}
		if tc.dry {
			if _, err := os.Stat(x.lock); !os.IsNotExist(err) {
				t.Fatalf("dry run took lock: %v", err)
			}
		}
	}
}

func TestUninstallLocalNeedsAnotherAdminConsole(t *testing.T) {
	x := newKeyBox(t, laptopA)
	x.AddFile("/etc/os-release", "ID=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=noble", 0644)
	x.OK("dpkg --print-architecture", "amd64")
	cfg, err := config.Parse(x.Files["/etc/keelbox/keelbox.yaml"].Data, "t")
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEnv(t.Context(), x, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	x.OK("loginctl list-sessions", "1 1001 admin\n2 1002 agent\n3 1001 admin\n")
	x.OK("loginctl show-session self", "1")
	x.OK("loginctl show-session 3", "Name=admin\nState=active\nType=tty\nRemote=yes")
	x.OK("sudo -n -l -U admin /bin/sh", "")
	if err := consoleLogin(t.Context(), e); err == nil || !strings.Contains(err.Error(), "keelbox init acme.yaml --box acme --provider ssh") || !strings.Contains(err.Error(), "keelbox ssh acme.yaml --admin") || !strings.Contains(err.Error(), "keelbox uninstall acme.yaml") {
		t.Fatal("accepted current, remote or agent session")
	}
	x.OK("loginctl show-session 3", "Name=admin\nState=online\nType=tty\nRemote=no")
	if err := consoleLogin(t.Context(), e); err != nil {
		t.Fatal(err)
	}
}

func TestUninstallRefusals(t *testing.T) {
	isolate(t)
	// If a refusal goes missing, nothing may reach this machine.
	for _, name := range []string{"sudo", "ssh"} {
		stub(t, name, "exit 1\n")
	}
	cloud := config.StarterFor("cloud", "hetzner")
	register(t, cloud)
	register(t, config.StarterFor("lab", "ssh"))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"cloud", "--yes"}, "keelbox destroy cloud"},
		{[]string{"lab", "--yes", "--ssh-user", "agent"}, "Use a separate sudo account"},
		{[]string{"lab", "--yes", "--ssh-user", "-oProxyCommand=x"}, "Use a separate sudo account"},
	} {
		var out bytes.Buffer
		if code := runCommand(append([]string{"uninstall"}, tc.args...), &out, &out); code != 2 || !strings.Contains(out.String(), tc.want) {
			t.Errorf("%v: %d %s", tc.args, code, out.String())
		}
	}
	for _, box := range []string{"cloud", "lab"} {
		if !isRegistered(box) {
			t.Errorf("%s is no longer registered", box)
		}
	}
}

// uninstallOnBox runs the box's side as admin over SSH.
func uninstallOnBox(t *testing.T, x *keyBox, q uninstallRequest, connection, login, reply string) (string, error) {
	t.Helper()
	x.AddFile("/etc/os-release", "ID=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=noble", 0644)
	x.OK("dpkg --print-architecture", "amd64")
	var out bytes.Buffer
	err := uninstallBox(t.Context(), x, x.lock, q, connection, login, strings.NewReader(reply), &out, io.Discard)
	return out.String(), err
}

const overSSH = "192.0.2.1 23000 192.0.2.2 22"

func TestUninstallChecksBoxName(t *testing.T) {
	out, err := uninstallOnBox(t, newKeyBox(t, laptopA), uninstallRequest{Box: "other", DryRun: true}, overSSH, "admin", "")
	if err == nil || !strings.Contains(err.Error(), "box acme, not other") || !strings.Contains(err.Error(), "target.ssh.host") || out != "" {
		t.Fatalf("%v %s", err, out)
	}
}

func TestUninstallHoldsApplyLock(t *testing.T) {
	old := uninstallLockWait
	defer func() { uninstallLockWait = old }()
	uninstallLockWait = 0
	x := newKeyBox(t, laptopA)
	held, err := runlock.Apply(x.lock, 0)
	if err != nil {
		t.Fatal(err)
	}
	out, err := uninstallOnBox(t, x, uninstallRequest{Box: "acme"}, overSSH, "admin", "")
	if err == nil || !strings.Contains(err.Error(), "another keelbox run") || out != "" {
		t.Fatalf("ran during an apply: %v %s", err, out)
	}
	held.Unlock()
	if out, err = uninstallOnBox(t, x, uninstallRequest{Box: "acme"}, overSSH, "admin", ""); err != nil || !strings.Contains(out, "Plan") {
		t.Fatalf("%v %s", err, out)
	}
}

// The account that logged in keeps its access, not always the admin.
func TestUninstallKeepsTheLoginInUse(t *testing.T) {
	for login, kept := range map[string]bool{"admin": true, "sam": false} {
		out, err := uninstallOnBox(t, newKeyBox(t, laptopA), uninstallRequest{Box: "acme", DryRun: true}, overSSH, login, "")
		if err != nil || strings.Contains(out, "keep this login working") != kept || strings.Contains(out, "/home/admin/.ssh/authorized_keys (keys block)") == kept {
			t.Errorf("%s: %v %s", login, err, out)
		}
	}
}

// On a local box the box's side itself asks logind for a second console.
func TestUninstallLocalStopsWithoutConsole(t *testing.T) {
	x := newKeyBox(t, laptopA)
	out, err := uninstallOnBox(t, x, uninstallRequest{Box: "acme"}, "", "", `"confirm" true`)
	if err == nil || !strings.Contains(err.Error(), "second console login") || strings.Contains(out, `"Done":true`) {
		t.Fatalf("%v %s", err, out)
	}
	for _, c := range x.Calls {
		if cmd := c.String(); strings.HasPrefix(cmd, "systemctl") && !strings.HasPrefix(cmd, "systemctl show ") {
			t.Fatalf("changed the box without a second login: %s", cmd)
		}
	}
	if len(x.UserWrites) > 0 {
		t.Fatal("changed the box without a second login")
	}
}

func stub(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestUninstallLaptopReportsLogin(t *testing.T) {
	isolate(t)
	for script, want := range map[string]string{"exit 255\n": "false", "echo 0\n": "true", "echo 1000\n": "false"} {
		stub(t, "ssh", script)
		var out, reply bytes.Buffer
		msgs := strings.NewReader(`{"Plan":"p"}{"Check":true}{"Done":true,"Remaining":["/x"]}`)
		s := &provider.SSH{Host: "example.test", Port: 22, User: "admin", KnownHosts: filepath.Join(t.TempDir(), "known_hosts")}
		remaining, code, err := uninstallDialog(t.Context(), uninstallRequest{Box: "lab"}, "again", true, prompt.New(strings.NewReader(""), &out, false), &out, "", s, msgs, &reply)
		if err != nil || code != 0 || reply.String() != "\"confirm\"\n"+want+"\n" || len(remaining) != 1 {
			t.Errorf("%q: %v %d %q", script, err, code, reply.String())
		}
	}
}

// The config on this computer goes only after the box says that nothing of
// keelbox's own remains there.
func TestUninstallArchivesOnlyAfterSuccess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root runs the box's side without sudo")
	}
	for name, tc := range map[string]struct {
		script string
		code   int
		want   string
	}{
		"fails":      {`echo '{"Plan":"p"}'; read a; exit 1`, 1, "keelbox uninstall lab"},
		"cause":      {`echo '{"Error":"another run holds the lock. Wait for it"}'; exit 1`, 1, "keelbox: another run holds the lock. Wait for it. Then run keelbox uninstall lab\n"},
		"late cause": {`echo '{"Plan":"p"}{"Check":true}'; read a; read b; [ "$b" = true ] || exit 9; echo '{"Error":"sshd refuses"}'; exit 1`, 1, "keelbox: sshd refuses. Then run keelbox uninstall lab\n"},
		"cut off":    {`echo '{"Plan":"p"}'; read a; echo '{"Done":true}'; exit 1`, 1, "keelbox uninstall lab"},
		"remaining":  {`echo '{"Plan":"p"}'; read a; echo '{"Done":true,"Remaining":["/etc/x"]}'`, 1, "still partly on lab:\n  /etc/x\nIts config on this computer stays. Check each file, delete it if you no longer need it, then run keelbox uninstall lab"},
		"done":       {`echo '{"Plan":"p"}'; read a; echo '{"Done":true}'`, 0, uninstallGuide},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			source := register(t, config.StarterFor("lab", "local"))
			stub(t, "sudo", tc.script+"\n")
			var out, stderr bytes.Buffer // the box's side writes stderr meanwhile
			code := runCommand([]string{"uninstall", "lab", "--yes"}, &out, &stderr)
			out.Write(stderr.Bytes())
			if code != tc.code || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("%d %s", code, out.String())
			}
			if _, err := os.Stat(source); (err == nil) != (code != 0) {
				t.Fatalf("config: %v", err)
			}
			if _, err := os.Stat(source + ".uninstalled"); (err == nil) != (code == 0) {
				t.Fatalf("archive: %v", err)
			}
			if strings.Contains(out.String(), "Finished") != (code == 0) {
				t.Fatal(out.String())
			}
		})
	}
}

func TestUninstallIgnoresHangup(t *testing.T) {
	// In a process of its own: Go cannot undo signal.Ignore for SIGINT, and
	// every program a later test starts would inherit it.
	if os.Getenv("KEELBOX_TEST_SIGNALS") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestUninstallIgnoresHangup$") //nolint:gosec // G204: this test binary
		cmd.Env = append(os.Environ(), "KEELBOX_TEST_SIGNALS=1")
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "PASS") {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	signals := []os.Signal{syscall.SIGHUP, syscall.SIGPIPE, syscall.SIGINT, syscall.SIGTERM}
	var out bytes.Buffer
	if code := serveUninstall("{}", strings.NewReader(""), &out, &out); code != 1 || !strings.Contains(out.String(), `"Error":"invalid uninstall request`) {
		t.Fatal(code, out.String())
	}
	for _, s := range signals {
		if !signal.Ignored(s) {
			t.Errorf("%v would end the rollback", s)
		}
	}
}

// Everything that could stop the last step here is found before the first.
func TestUninstallChecksLeftoversFirst(t *testing.T) {
	isolate(t)
	source := register(t, config.StarterFor("lab", "ssh"))
	cfg, err := config.Load(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".uninstalling", ".uninstalled"} {
		if err := os.WriteFile(source+suffix, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := planLaptopRemoval(cfg, source); err == nil || !strings.Contains(err.Error(), "mv -i "+source+suffix) {
			t.Errorf("%s: %v", suffix, err)
		}
		if err := os.Remove(source + suffix); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUninstallRemovesNotes(t *testing.T) {
	isolate(t)
	source := register(t, config.StarterFor("lab", "ssh"))
	register(t, config.StarterFor("other", "ssh"))
	cfg, err := config.Load(source)
	if err != nil {
		t.Fatal(err)
	}
	notes := append(boxNotes("lab"), recordPath(cfg), lastBoxPath())
	key := filepath.Join(configDir(), "tailscale.authkey")
	for _, f := range append(notes, upStatePath("other"), key) {
		if err := os.WriteFile(f, []byte("lab\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := planLaptopRemoval(cfg, source)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(l.summary, "Keep the credential "+key) {
		t.Error(l.summary)
	}
	if err := l.finish(); err != nil {
		t.Fatal(err)
	}
	for _, f := range notes {
		if _, err := os.Stat(f); !os.IsNotExist(err) || !strings.Contains(l.summary, "Remove "+f) {
			t.Errorf("%s: %v", f, err)
		}
	}
	for _, f := range []string{upStatePath("other"), key} {
		if _, err := os.Stat(f); err != nil {
			t.Error(err)
		}
	}
	if contains(pendingBoxes(), "lab") {
		t.Error("lab still shows as unfinished")
	}
}

// A busy turn would otherwise add a line for every batch of tools.
func TestEventSkipsToolsWithoutAQuestion(t *testing.T) {
	home := t.TempDir()
	old := eventHome
	defer func() { eventHome = old }()
	eventHome = func() string { return home }
	var stderr bytes.Buffer
	run := func(in string) {
		if code := cmdEvent([]string{"--from", "claude-code"}, strings.NewReader(in), &stderr); code != 0 || stderr.Len() > 0 {
			t.Fatal(code, stderr.String())
		}
	}
	run(`{"hook_event_name":"PostToolBatch","session_id":"s"}`)
	if d, _ := os.ReadDir(home); len(d) > 0 {
		t.Fatal("wrote a line")
	}
	run(`{"hook_event_name":"UserPromptSubmit","session_id":"s"}`)
	if d, _ := os.ReadDir(home); len(d) == 0 {
		t.Fatal("wrote nothing")
	}
}

// Ctrl-C ends the exchange, never the process that may be halfway through
// the SSH settings.
func TestUninstallInterruptLetsTheBoxSideFinish(t *testing.T) {
	isolate(t)
	source := register(t, config.StarterFor("lab", "local"))
	cfg, err := config.Load(source)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stub(t, "sudo", `echo '{"Plan":"p"}'; read a; : > '`+dir+`/started'
if read b; then exit 9; fi
sleep 0.3; : > '`+dir+`/put-back'
echo '{"Error":"keelbox was stopped"}'; exit 1
`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
				cancel()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	var out, stderr bytes.Buffer
	code := cmdUninstall(ctx, cfg, options{configFile: source, yes: true}, prompt.New(strings.NewReader(""), &out, false), &out, &stderr)
	if _, err := os.Stat(filepath.Join(dir, "put-back")); err != nil || code != 1 || !strings.Contains(stderr.String(), "keelbox was stopped. Then run keelbox uninstall lab") {
		t.Fatalf("%v %d %s", err, code, stderr.String())
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatal(err)
	}
}

// On the box, an answer that no longer comes means the owner has gone.
func TestUninstallStopsWhenTheOwnerHasGone(t *testing.T) {
	for _, connection := range []string{overSSH, ""} {
		x := newKeyBox(t, laptopA)
		x.OK("loginctl list-sessions", "1 1001 admin\n3 1001 admin\n")
		x.OK("loginctl show-session self", "1")
		x.OK("loginctl show-session 3", "Name=admin\nState=active\nType=tty\nRemote=no")
		out, err := uninstallOnBox(t, x, uninstallRequest{Box: "acme"}, connection, "admin", `"confirm"`)
		if err == nil || !strings.Contains(err.Error(), "stopped") || !strings.Contains(out, `"Check":true`) || len(x.UserWrites) > 0 {
			t.Errorf("%q: %v %s", connection, err, out)
		}
	}
}

// One command to go on with, as it was typed: the account, a config by its
// path, and what was to be removed.
func TestUninstallRetryKeepsTheRequest(t *testing.T) {
	isolate(t)
	file := filepath.Join(t.TempDir(), "my box.yaml")
	text, err := config.StarterFor("lab", "ssh").Render()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	q := uninstallRequest{Box: "lab", DryRun: true, RemoveAgent: true, RemoveHome: true}
	if got := q.retry(boxRef(cfg, file), "sam"); got != "keelbox uninstall '"+file+"' --remove-home --ssh-user sam --dry-run" {
		t.Error(got)
	}
}

// An agent gets words for its owner, never the flag that skips the question.
func TestUninstallAsksTheOwnerUnderAnAgent(t *testing.T) {
	isolate(t)
	source := register(t, config.StarterFor("lab", "local"))
	stub(t, "sudo", `echo '{"Plan":"p"}'; read a; exit 1`+"\n")
	t.Setenv("CLAUDECODE", "1")
	ask := func(want string, args ...string) {
		t.Helper()
		var out, stderr bytes.Buffer
		code := runCommand(append([]string{"uninstall", "lab"}, args...), &out, &stderr)
		out.Write(stderr.Bytes())
		if code != 2 || strings.Contains(out.String(), "--yes") || !strings.Contains(out.String(), "ask them to run it on their terminal: "+want) {
			t.Errorf("%v: %d %s", args, code, out.String())
		}
	}
	ask("keelbox uninstall lab")
	ask("keelbox uninstall lab --remove-agent", "--remove-agent")
	if err := os.Rename(source, source+".uninstalling"); err != nil {
		t.Fatal(err)
	}
	ask("keelbox uninstall lab")
}

// Ctrl-C goes to every program in the terminal's process group. The ssh that
// carries the box's answers must outlive it, to say how the box's side ended.
func TestUninstallKeepsSSHFromTheTerminalsCtrlC(t *testing.T) {
	cfg := setUpBox(t)
	stub := stubSSH(t)
	stub.write("scp", "#!/bin/sh\nexit 0\n", 0755)
	stub.write("session", `#!/bin/sh
case "$1" in
  "uname -m") echo x86_64 ;;
  "mktemp -d") echo /tmp/stage ;;
  *__uninstall*) ps -o pgid= -p $$ > "$KB_SSH_STUB/pgid"; echo '{"Plan":"p"}'; read a; exit 255 ;;
  *) exit 97 ;;
esac
`, 0755)
	var out, errs bytes.Buffer
	code := cmdUninstall(t.Context(), cfg, options{configFile: "lab.yaml", yes: true, binary: "keelbox"}, noPrompt(), &out, &errs)
	if code != 1 || !strings.Contains(errs.String(), "the connection ended before the box had finished. The box puts back any SSH settings it was changing") || strings.Contains(errs.String(), "EOF") {
		t.Errorf("%d %s", code, errs.String())
	}
	group, err := os.ReadFile(filepath.Join(stub.dir, "pgid"))
	if g, _ := strconv.Atoi(strings.TrimSpace(string(group))); err != nil || g == 0 || g == syscall.Getpgrp() {
		t.Errorf("ssh runs in keelbox's own process group %d: %v", g, err)
	}
}

// A network that drops everything ends no connection for a quarter of an
// hour. The box's side must not wait that long with its access files gone.
func TestUninstallGivesUpOnASilentLaptop(t *testing.T) {
	old := uninstallAnswerWait
	defer func() { uninstallAnswerWait = old }()
	uninstallAnswerWait = 20 * time.Millisecond
	x := newKeyBox(t, laptopA)
	x.AddFile("/etc/os-release", "ID=ubuntu\nVERSION_ID=24.04\nVERSION_CODENAME=noble", 0644)
	x.OK("dpkg --print-architecture", "amd64")
	in, laptop := io.Pipe()
	defer laptop.Close()
	go func() { _, _ = io.WriteString(laptop, `"confirm"`+"\n") }()
	done := make(chan error, 1)
	go func() {
		done <- uninstallBox(t.Context(), x, x.lock, uninstallRequest{Box: "acme"}, overSSH, "admin", in, io.Discard, io.Discard)
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "lost its connection") || len(x.UserWrites) > 0 {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("still waits for the laptop")
	}
}

func TestUninstallAlreadyFinished(t *testing.T) {
	for _, registered := range []bool{true, false} {
		isolate(t)
		s := config.StarterFor("lab", "ssh")
		s.SSHHost = "192.0.2.10"
		source, ref := register(t, s), "lab"
		if !registered {
			ref = filepath.Join(t.TempDir(), "lab.yaml")
			if err := os.Rename(source, ref); err != nil {
				t.Fatal(err)
			}
			source = ref
		}
		cfg, err := loadConfig(source)
		if err != nil {
			t.Fatal(err)
		}
		l, err := planLaptopRemoval(cfg, source)
		if err != nil {
			t.Fatal(err)
		}
		if uninstalled(cfg) {
			t.Fatal("a dry run recorded success")
		}
		if err := l.finish(); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if code := runCommand([]string{"uninstall", ref, "--yes"}, &out, &out); code != 0 || !strings.Contains(out.String(), "already uninstalled from lab") || strings.Contains(out.String(), "keelbox ssh") {
			t.Fatalf("%d: %s", code, out.String())
		}
		cfg.Target.SSH.Host = "192.0.2.11"
		if uninstalled(cfg) {
			t.Fatal("different machine recognised by name alone")
		}
	}
}

func TestApplyAfterTailnetUninstall(t *testing.T) {
	cfg := setUpBox(t)
	if err := saveRecord(cfg, boxRecord{TailnetHost: "100.97.96.95"}); err != nil {
		t.Fatal(err)
	}
	l, err := planLaptopRemoval(cfg, "lab.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.finish(); err != nil {
		t.Fatal(err)
	}
	portAnswers(t, errNoRoute)
	s := sshTarget(cfg, publicAddr(cfg, ""), options{}, io.Discard, io.Discard)
	for _, err := range []error{errors.New("ssh-keyscan 192.0.2.10: exit status 1"), exitStatus(255), errors.New("ssh admin@192.0.2.10: exit status 255: " + timedOut)} {
		got := sshFailure(t.Context(), err, cfg, s, options{configFile: "lab.yaml"}, "apply").Error()
		for _, want := range []string{"UFW", "tailnet-only", "tailscale status", "target.ssh.host", "keelbox apply lab.yaml"} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in %s", want, got)
			}
		}
	}
}
