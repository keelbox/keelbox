package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/doctorrun"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/ui"
	"github.com/keelbox/keelbox/internal/watch"
)

func TestApplyRecordsSizeWithoutCountingAChange(t *testing.T) {
	e, _ := gateEnv(t)
	e.Cfg.ApplyDefaults()
	x := e.X.(*system.Fake)
	x.AddUser("agent", 1001)
	x.OK("systemctl", "")
	x.OK("nproc", "2")
	x.AddFile("/proc/meminfo", "MemTotal: 2097152 kB\n", 0o444)
	mods := []engine.Module{modules.Watch{}}
	var out bytes.Buffer
	if code := Apply(t.Context(), e, mods, "", &out, &out); code != 0 {
		t.Fatal(out.String())
	}
	x.OK("nproc", "4")
	out.Reset()
	if Plan(t.Context(), e, mods, options{}, &out) != 0 || !strings.Contains(out.String(), "No changes.") || strings.Contains(out.String(), "  =  ") {
		t.Fatal(out.String())
	}
	if st, _ := watch.ReadState(x); st.Size == nil || st.Size.CPUs != 2 || !st.Heartbeat.IsZero() {
		t.Fatalf("size after plan: %+v", st)
	}
	out.Reset()
	if Apply(t.Context(), e, mods, "", &out, &out) != 0 || !strings.Contains(out.String(), "No changes.") {
		t.Fatal(out.String())
	}
	if st, _ := watch.ReadState(x); st.Size == nil || st.Size.CPUs != 4 || !st.Heartbeat.IsZero() {
		t.Fatalf("size after apply: %+v", st)
	}
}

// resizedDuringApply stands for a hypervisor that resizes the box after
// an earlier module has set the limits.
type resizedDuringApply struct{ x *system.Fake }

func (resizedDuringApply) Name() string                                         { return "resized" }
func (resizedDuringApply) Enabled(*config.Config) bool                          { return true }
func (resizedDuringApply) Verify(context.Context, *engine.Env) []engine.Finding { return nil }
func (m resizedDuringApply) Steps(*engine.Env) []engine.Step {
	m.x.OK("nproc", "1")
	return nil
}

// The watch run compares with the recorded size, so it must be the one the
// limits were set for.
func TestApplyRecordsTheSizeItStartedWith(t *testing.T) {
	e, _ := gateEnv(t)
	e.Cfg.ApplyDefaults()
	x := e.X.(*system.Fake)
	x.AddUser("agent", 1001)
	x.OK("systemctl", "")
	x.OK("nproc", "2")
	x.AddFile("/proc/meminfo", "MemTotal: 2097152 kB\n", 0o444)
	var out bytes.Buffer
	if code := Apply(t.Context(), e, []engine.Module{resizedDuringApply{x}, modules.Watch{}}, "", &out, &out); code != 0 {
		t.Fatal(out.String())
	}
	if st, _ := watch.ReadState(x); st.Size == nil || st.Size.CPUs != 2 {
		t.Fatalf("recorded a size the limits were not set for: %+v", st.Size)
	}
}

// The host's files are in place, so there are no steps left to run.
type appliedHost struct{ modules.Host }

func (appliedHost) Steps(*engine.Env) []engine.Step { return nil }

type sshStateHost struct{ modules.Host }

func (h sshStateHost) Steps(e *engine.Env) []engine.Step {
	return slices.DeleteFunc(h.Host.Steps(e), func(s engine.Step) bool { return s.Name != "public-ssh-state" })
}

func TestPublicSSHReopening(t *testing.T) {
	e, x := localFirewallEnv(t)
	e.SSHConnection = "192.168.1.1 50000 192.168.1.2 22"
	e.Cfg.Users.Agent.Permissions = "full"
	x.AddFile(modules.PublicSSHStatusPath, `{"state":"closed","ports":[22]}`, 0644)
	x.OK("tailscale status --json", `{"BackendState":"Running","Self":{"TailscaleIPs":["100.100.1.1"]}}`)
	x.OK("ufw status verbose", "Status: active\nDefault: deny (incoming), allow (outgoing)\n")
	mods := []engine.Module{sshStateHost{}}
	const fix = " To close it again, run keelbox apply acme from a computer on your tailnet."
	const plan = "This apply reopens SSH to the internet." + fix
	var out bytes.Buffer
	ctx := t.Context()
	if code := Plan(ctx, e, mods, options{}, &out); code != 0 || !strings.Contains(out.String(), plan) {
		t.Fatalf("Plan exited %d. Got %s", code, out.String())
	}
	out.Reset()
	code := PlanImpact(ctx, e, mods, false, &out)
	first, cuts := strings.Index(out.String(), plan), strings.Index(out.String(), "Cuts off")
	if code != 0 || first < 0 || first > cuts || strings.Contains(out.String(), "--adopt") || !firstApplyGate(ctx, e, mods, &out) {
		t.Fatalf("Expected the reopening before the LAN advice with no gate. Got %d and %s", code, out.String())
	}
	out.Reset()
	const result = "SSH is open again to the internet." + fix
	if code := Apply(ctx, e, mods, "", &out, &out); code != 0 || !strings.Contains(out.String(), result) || strings.Contains(out.String(), "stays open") {
		t.Fatalf("Apply exited %d. Got %s", code, out.String())
	}
	out.Reset()
	if code := Apply(ctx, e, mods, "", &out, &out); code != 0 || strings.Contains(out.String(), "open again") {
		t.Fatalf("Repeat apply exited %d. Got %s", code, out.String())
	}
}

func TestApplyWarnsAboutSSHOverride(t *testing.T) {
	e, _ := gateEnv(t)
	e.Cfg.ApplyDefaults()
	x := e.X.(*system.Fake)
	const file = "/etc/ssh/sshd_config.d/00-oops.conf"
	x.AddFile(file, "PasswordAuthentication yes\n", 0o644)
	x.AddFile("/usr/bin/sudo", "", 0o755)
	x.OK("id -nG agent", "agent")
	x.Fail("(as agent) test -w /var/run/docker.sock")
	x.OK("/usr/bin/sudo -n -l -U agent", "User agent is not allowed to run sudo on acme.\n")
	x.OK("ps -ww -u agent -o cgroup:128,supgid", "CGROUP SUPGID\n0::/user.slice -\n")
	x.OK("sshd -T", "passwordauthentication yes\nkbdinteractiveauthentication no\npermitrootlogin no\npermitemptypasswords no\npubkeyauthentication yes\nauthenticationmethods publickey\nx11forwarding no\nallowagentforwarding no\n")
	var out bytes.Buffer
	if code := Apply(t.Context(), e, []engine.Module{appliedHost{}}, "", &out, &out); code != 0 || strings.Contains(out.String(), "box matches the config") || !strings.Contains(out.String(), "warning: SSH password authentication is on") || !strings.Contains(out.String(), "sudoedit "+file) {
		t.Fatalf("exit %d: %s", code, out.String())
	}
}

func TestApplyReportsEffectiveAccess(t *testing.T) {
	const ssh = "passwordauthentication no\nkbdinteractiveauthentication no\npermitrootlogin no\npermitemptypasswords no\npubkeyauthentication yes\nauthenticationmethods publickey\nx11forwarding no\nallowagentforwarding no\n"
	const denied = "User agent is not allowed to run sudo on acme.\n"
	const grant = "User agent may run the following commands on acme:\n    (root) /usr/bin/id\n"
	for _, tc := range []struct{ name, mode, stdout, stderr, warning string }{
		{"rule", "auto", grant, "", "sudo lists a rule for agent"},
		{"diagnostic", "manual", denied, "/etc/sudoers:4:1: syntax error", "every sudo doctor checked refuses the agent"},
		{"unreadable", "manual", "", "", "could not check"},
		{"processes", "manual", denied, "", "Running processes for agent hold the groups docker, sudo, which the account does not have"},
		{"ps failed", "auto", denied, "", "Doctor could not check the groups"},
		{"X11", "auto", denied, "", "SSH X11 forwarding is on"},
		{"denied", "auto", denied, "", ""},
		{"full", "full", grant, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := gateEnv(t)
			e.Cfg.Users.Agent.Permissions = tc.mode
			e.Cfg.ApplyDefaults()
			x := e.X.(*system.Fake)
			x.AddFile("/usr/bin/sudo", "", 0o755)
			x.OK("id -nG agent", "agent")
			x.Fail("(as agent) test -w /var/run/docker.sock")
			x.On("/usr/bin/sudo -n -l -U agent", system.Result{Stdout: tc.stdout, Stderr: tc.stderr})
			const ps = "ps -ww -u agent -o cgroup:128,supgid"
			x.OK(ps, "CGROUP SUPGID\n0::/user.slice -\n")
			switch tc.name {
			case "processes":
				x.OK(ps, "CGROUP SUPGID\n0::/user.slice 27,990,1002\n")
				x.OK("id -G agent", "1002\n")
				x.OK("getent group", "sudo:x:27:admin\ndocker:x:990:\n")
			case "ps failed":
				x.Fail(ps)
			}
			x.OK("sshd -T", ssh)
			if tc.name == "X11" {
				x.OK("sshd -T", strings.Replace(ssh, "x11forwarding no", "x11forwarding yes", 1))
			}
			var out, errOut bytes.Buffer
			code := Apply(t.Context(), e, []engine.Module{appliedHost{}}, "", &out, &errOut)
			failed := tc.name == "rule" || tc.name == "processes" || tc.name == "unreadable"
			records, err := logbook.Read(x)
			if err != nil || len(records) != 1 || (records[0].Result == "failed") != failed || failed && !strings.Contains(records[0].Error, tc.warning) {
				t.Errorf("logbook %+v %v", records, err)
			}
			if (code != 0) != failed || x.Ran("/usr/bin/sudo -n") != (tc.mode != "full") || x.Ran(ps) != (tc.mode != "full") ||
				strings.Contains(out.String(), "The box matches the config") != (tc.warning == "") ||
				!strings.Contains(errOut.String(), tc.warning) || strings.Contains(errOut.String(), "warning: "+tc.warning) != (tc.warning != "" && !failed) ||
				tc.name == "processes" && !strings.HasSuffix(strings.TrimSpace(errOut.String()), "keelbox reboot acme") {
				t.Errorf("exit %d: %s\n%s", code, out.String(), errOut.String())
			}
		})
	}
}

type planModule struct {
	inUse
	name  string
	steps []engine.Step
}

func (m planModule) Name() string                    { return m.name }
func (m planModule) Steps(*engine.Env) []engine.Step { return m.steps }

func TestPlanShowsChangesAndErrors(t *testing.T) {
	e, _ := gateEnv(t)
	ok := engine.Step{Name: "present", Check: func(context.Context, *engine.Env) (engine.Status, error) {
		return engine.Converged(), nil
	}}
	bad := engine.Step{Name: "unreadable", Check: func(context.Context, *engine.Env) (engine.Status, error) {
		return engine.Status{}, errors.New("read failed")
	}}
	mods := []engine.Module{
		planModule{name: "complete", steps: []engine.Step{ok}},
		planModule{name: "mixed", steps: []engine.Step{ok, bad}},
		inUse{},
	}
	for _, verbose := range []bool{false, true} {
		var out bytes.Buffer
		code := Plan(t.Context(), e, mods, options{verbose: verbose}, &out)
		got := out.String()
		if code != 1 || strings.Contains(got, "\ncomplete\n") != verbose || strings.Contains(got, "  =  present") != verbose ||
			!strings.Contains(got, "\nmixed\n") || !strings.Contains(got, "  !  unreadable") || !strings.Contains(got, "check failed: read failed") ||
			!strings.Contains(got, "\nhost\n  +  firewall") || !strings.Contains(got, "1 to change, 2 unchanged, 1 check error.") {
			t.Errorf("verbose %t, exit %d: %s", verbose, code, got)
		}
		out.Reset()
		code = Plan(t.Context(), e, mods, options{verbose: verbose, json: true}, &out)
		var report struct {
			Box   string
			Steps []struct {
				Step, Error, Detail string
				OK                  bool
			}
		}
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || code != 1 || report.Box != "acme" || len(report.Steps) != 4 ||
			!report.Steps[0].OK || report.Steps[1].Step != "present" || report.Steps[2].Error != "read failed" || report.Steps[3].Detail != "ufw: enable" {
			t.Errorf("verbose %t, exit %d, %v: %s", verbose, code, err, out.String())
		}
	}
}

func TestLocalSudoPreservesSSHClient(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "203.0.113.5 50000 192.0.2.10 22")
	for _, cmd := range []string{"plan", "apply"} {
		var out bytes.Buffer
		asRoot(cmd, modules.ConfigPath, options{}, &out, &out)
		args := sudoCalls[len(sudoCalls)-1]
		if !strings.Contains(strings.Join(args, " "), "--preserve-env=SSH_CONNECTION") || strings.Contains(strings.Join(args, " "), "KEELBOX_SSH_CONNECTION") {
			t.Errorf("The local %s must keep the shell connection separate from the remote login. Got %q.", cmd, args)
		}
	}
}

func TestStatusAfterRollback(t *testing.T) {
	e, _ := gateEnv(t)
	e.Cfg.ApplyDefaults()
	x := e.X.(*system.Fake)
	now := time.Now().UTC()
	for i, r := range []logbook.Record{
		{Keelbox: "v0.8.0", Release: "2026.9.1", Result: "ok"},
		{Keelbox: "v0.7.0", Release: "2026.8.1", Result: "ok", Changes: []engine.Change{{Module: "logbook", Step: "keelbox-binary"}}},
		{Keelbox: "v0.9.0", Release: "2026.10.1", Result: "failed"},
	} {
		r.Box, r.Time = "acme", now.Add(time.Duration(i-3)*time.Minute)
		if err := logbook.Append(x, r); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if Status(t.Context(), e, &out) != 0 || !strings.Contains(out.String(), "keelbox    v0.7.0, release 2026.8.1") || !strings.Contains(out.String(), ", failed, 0 changes") {
		t.Errorf("status after rollback and failed upgrade:\n%s", out.String())
	}
	out.Reset()
	var s snapshot.Status
	if StatusJSON(t.Context(), e, &out) != 0 || json.Unmarshal(out.Bytes(), &s) != nil || s.Keelbox != "v0.7.0" || s.Release != "2026.8.1" || s.LastApply == nil || s.LastApply.Result != "failed" {
		t.Errorf("status JSON: %s", out.String())
	}
	// A later failure can also come after the binary has been installed.
	r := logbook.Record{Time: now, Box: "acme", Keelbox: "v0.9.0", Release: "2026.10.1", Result: "failed",
		Changes: []engine.Change{{Module: "logbook", Step: "keelbox-binary"}}}
	if err := logbook.Append(x, r); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if Status(t.Context(), e, &out) != 0 || !strings.Contains(out.String(), "keelbox    v0.9.0, release 2026.8.1") {
		t.Errorf("failed after replacing binary: %s", out.String())
	}
}

func TestStatusDatesScheduledDoctor(t *testing.T) {
	e, _ := gateEnv(t)
	e.Cfg.ApplyDefaults()
	x := e.X.(*system.Fake)
	now := time.Now().UTC()
	r := logbook.Record{Time: now.Add(-time.Minute), Box: "acme", Result: "ok", Changes: []engine.Change{{Step: "firewall"}}}
	if err := logbook.Append(x, r); err != nil {
		t.Fatal(err)
	}
	if err := snapshot.Write(x, snapshot.Status{Host: &snapshot.Host{CPUs: 2, Memory: 4 << 30}}); err != nil {
		t.Fatal(err)
	}
	for _, stale := range []bool{true, false} {
		at := now
		if stale {
			at = now.Add(-time.Hour)
		}
		b, _ := json.Marshal(doctorrun.Last{Time: at, Failures: 1, Warnings: 1})
		x.AddFile(doctorrun.LastPath, string(b), 0644)
		var out bytes.Buffer
		Status(t.Context(), e, &out)
		got := out.String()
		if strings.Contains(got, "older than the last apply") != stale || strings.Contains(got, "keelbox doctor acme") != stale || strings.Contains(got, "1 failure, 1 warning") == stale || !strings.Contains(got, ", 1 change\n") || !strings.Contains(got, "2 CPUs,") || strings.Contains(got, "watchdog") || strings.Contains(got, "watch run") {
			t.Errorf("stale %t: %s", stale, got)
		}
	}
}

type findingsModule struct {
	inUse
	findings []engine.Finding
}

func (m findingsModule) Steps(*engine.Env) []engine.Step                      { return nil }
func (m findingsModule) Verify(context.Context, *engine.Env) []engine.Finding { return m.findings }

func TestDoctorShortRowsAndFailureRecap(t *testing.T) {
	e, _ := gateEnv(t)
	const fix = "ufw is inactive, so run keelbox apply acme"
	fs := []engine.Finding{
		{Module: "host", Check: "firewall-active", Level: engine.LevelFail, Detail: fix},
		{Module: "host", Check: "agent-net", Level: engine.LevelOK, Detail: strings.Repeat("details ", 24) + "end"},
		{Module: "host", Check: "io-weight", Level: engine.LevelOK, Detail: "IO weight has no effect on sda: only the bfq scheduler honours it"},
		{Module: "watch", Check: "boot-marker", Level: engine.LevelOK, Detail: "active"},
		{Module: "watch", Check: "event-queue", Level: engine.LevelOK, Detail: "0 queued"},
		{Module: "agents", Check: "codex", Level: engine.LevelOK, Detail: "codex-cli 0.180.0"},
	}
	var out bytes.Buffer
	report := ui.NewReport(&out, ui.Style{}, false)
	code := Doctor(t.Context(), e, []engine.Module{findingsModule{findings: fs}}, false, report)
	fmt.Fprintln(report, "\nsign-in")
	report.Close()
	got := out.String()
	if code != 1 || strings.Count(got, fix) != 2 || strings.LastIndex(got, fix) < strings.Index(got, "sign-in") || !strings.Contains(got, "5 ok, 0 warnings, 1 failure.") {
		t.Errorf("missing final failure: %s", got)
	}
	for _, word := range []string{"details", "has no effect", "boot-marker", "event-queue", "codex-cli"} {
		if strings.Contains(got, word) {
			t.Errorf("unexpected %s in %s", word, got)
		}
	}
	out.Reset()
	Doctor(t.Context(), e, []engine.Module{findingsModule{findings: fs}}, true, &out)
	for _, f := range fs[1:3] {
		if !strings.Contains(out.String(), f.Detail) {
			t.Errorf("verbose doctor omitted %s details: %s", f.Check, out.String())
		}
	}
}

func TestPlanTotalsAndTerminalRows(t *testing.T) {
	e, _ := gateEnv(t)
	st := ui.Style{Live: true, Colour: true, UTF8: true, Width: 48}
	var out bytes.Buffer
	report := ui.NewReport(&out, st, false)
	change := engine.Step{Name: "admin-sudo-group", Check: func(context.Context, *engine.Env) (engine.Status, error) {
		return engine.Pending("add admin to the sudo group so the owner can manage this machine"), nil
	}}
	code := Plan(t.Context(), e, []engine.Module{planModule{name: "host", steps: []engine.Step{change}}}, options{}, report)
	report.Close()
	got := out.String()
	visible := ui.Strip(got)
	if code != 0 || strings.Count(visible, "1 to change, 0 unchanged") != 2 || strings.Index(visible, "1 to change") > strings.Index(visible, "admin-sudo-group") || !strings.Contains(got, st.Bold("host")) || !strings.Contains(got, st.Accent("+")) || !fits(got, st.Cols()) {
		t.Errorf("plan:\n%s", got)
	}
}

func TestRollbackSummary(t *testing.T) {
	x := system.NewFake()
	started := time.Now().UTC()
	rec := logbook.Record{Time: started.Add(-time.Minute), Box: "lab", Keelbox: "v0.8.0", Result: "ok"}
	var out bytes.Buffer
	if err := logbook.Append(x, rec); err != nil {
		t.Fatal(err)
	}
	rollbackSummary(x, "lab", started, &out)
	if strings.Contains(out.String(), "v0.8.0") || !strings.Contains(out.String(), "keelbox ssh lab -- keelbox version") {
		t.Errorf("used an old record: %s", out.String())
	}
	out.Reset()
	rec.Time, rec.Keelbox = started.Add(time.Second), "v0.7.0"
	if err := logbook.Append(x, rec); err != nil {
		t.Fatal(err)
	}
	rollbackSummary(x, "lab", started, &out)
	if !strings.Contains(out.String(), "lab now runs keelbox v0.7.0.") || !strings.Contains(out.String(), "agent CLIs, projects, containers, volumes and sign-ins") {
		t.Errorf("missing version or limits: %s", out.String())
	}
}

func TestRollbackProgressOverSSH(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux binary")
	}
	cfg := setUpBox(t)
	stub := stubSSH(t)
	stub.write("scp", "#!/bin/sh\nexit 0\n", 0755)
	stub.write("session", `#!/bin/sh
case "$1" in
  'uname -m') uname -m ;;
  'mktemp -d') echo /tmp/tmp.abc ;;
  *rollback*) cat <<'LOG'
keelbox apply: lab (release 2026.8.1, Ubuntu 24.04 amd64)

host
  ok  packages
  change  hostname: set hostname
Applied 1 change in 1s.
lab now runs keelbox v0.7.0.
LOG
;;
  *) exit 97 ;;
esac
`, 0755)
	for _, verbose := range []bool{false, true} {
		var out bytes.Buffer
		o := options{style: ui.Style{Live: true, UTF8: true, Width: 80}, verbose: verbose}
		code, _ := runProvider(t.Context(), "rollback", cfg, o, "", cfg.Target.Provider, &out, &out)
		screen := ui.Screen(out.String())
		if code != 0 || strings.Contains(screen, "ok  packages") != verbose || strings.Contains(screen, "Hardening the server") == verbose || !strings.HasSuffix(screen, "lab now runs keelbox v0.7.0.\n") {
			t.Errorf("rollback %d, verbose %t: %s", code, verbose, screen)
		}
	}
}

func TestLocalSSHAfterSudo(t *testing.T) {
	const conn = "203.0.113.5 50000 192.0.2.10 22"
	for _, tt := range []struct {
		parent, peer string
		unknown      bool
	}{
		{"1 0 sshd", "", true},
		{"1 0 sshd-session", "", true},
		{"1 0 sshd-auth", "", true}, // sudo -i dropped the address
		{"1 0 sshd-session", conn, false},
		{"1 0 sshd-auth", conn, false},
		{"1 0 tailscaled", conn, false},
		{"1 0 dropbear", conn, false},
		{"1 0 tailscaled", "", true},
		{"1 0 dropbear", "", true},
		{"1 1000 tailscaled", conn, true},
		{"1 1000 dropbear", conn, true},
		{"14 1000 tmux: server\n14 1 0 tailscaled", conn, true},
		{"14 1000 zellij\n14 1 0 sshd-session", conn, true},
		{"14 1000 dtach\n14 1 0 login", "", true},
		{"14 1000 dtach\n14 1 0 login", conn, true},
		{"14 1000 abduco\n14 1 0 login", "", true},
		{"1 1000 abduco", conn, true},
		{"1 0 su\n14 1 0 sshd", conn, true}, // unrelated daemon
		{"14 0 su\n14 1 0 sshd-session", conn, false},
		{"14 0 su\n14 1 0 sshd-session", "", true},
		{"14 0 login\n14 1 0 tailscaled", conn, false},
		{"14 0 login\n14 1 0 tailscaled", "", true},
		{"14 0 login\n14 1 0 dropbear", "", true},
		{"14 0 login\n14 1 0 sshd-auth", "", true},
		{"1 1000 zellij", conn, true},
		{"1 1000 zed-remote-serv", conn, true},
		{"1 1000 jetbrains", conn, true},
		{"1 1000 code-tunnel", conn, true},
		{"1 1000 future-editor", conn, true},
		{"1 1000 sshd", conn, true},
		{"14 1000 sshd-session\n14 1 0 sshd-session", conn, false},
		{"1 1001 sshd", "", true},
		{"1 1000 tmux: server", "", true},
		{"1 1000 tmux: server", conn, true}, // the address of an earlier login
		{"1 1000 MainThread", conn, true},
		{"1 0 screen", "", true},
		{"1 1000 SCREEN", "", true},
		{"1 1000 mosh-server", "", true},
		{"1 1000 node", "", true},
		{"1 1000 MainThread", "", true},
		{"1 1000 node-MainThread", "", true},
		{"1 0 login", "", false},
		{"1 0 login", conn, true},
		{"1 0 lxd-agent", conn, true},
		{"1 0 sshd", "127.0.0.1 50000 192.0.2.10 22", true},
		{"1 0 sshd", "::ffff:127.0.0.1 50000 ::1 22", true},
		{"1 0 sshd", conn, false},
		{"1 0 sshd", "invalid 50000 192.0.2.10 22", true},
		{"0 0 bash", "", false},
		{"0 0 bash", conn, true},
		{"11 0 bash", "", true},
		{"11 0 bash", conn, true},
		{"11 0 login", "", true}, // a cycle
		{"9 0 login", "", true},  // a missing parent
		{"9 0 bash", "", true},
		{"9 0 bash", conn, true},
		{"bad 0 bash", "", true},
		{"", "", true},
		{"", conn, true},
	} {
		t.Setenv("SSH_CONNECTION", tt.peer)
		t.Setenv("KEELBOX_SSH_CONNECTION", "")
		e, _ := gateEnv(t)
		if tt.parent != "" { // An empty parent leaves ps to fail.
			e.X.(*system.Fake).OK("ps -eo pid=,ppid=,uid=,comm=", fmt.Sprintf("%d 13 0 keelbox\n13 12 0 sudo\n12 11 1000 bash\n11 %s\n", os.Getpid(), tt.parent))
		}
		setSSHSession(t.Context(), e)
		want := tt.peer
		if tt.unknown {
			want = ""
		}
		if e.SSHConnection != "" || e.LocalSSHConnection != want || e.SSHClientUnknown != tt.unknown {
			t.Errorf("Wrong SSH admission facts for %+v. Got %q, %q and %t.", tt, e.SSHConnection, e.LocalSSHConnection, e.SSHClientUnknown)
		}
	}
}

// A saved rule on an inactive firewall admits only another computer.
// Even --adopt must stop unless the chain shows a local session.
func TestLocalSSHAncestry(t *testing.T) {
	const shell = "50 0 keelbox\n50 40 0 sudo\n40 30 0 sudo\n30 20 1000 bash\n20 "
	const desktop = shell + "10 1000 gnome-terminal-\n10 1 1000 systemd"
	const ssh = shell + "15 1000 sshd-session\n15 10 0 sshd-session\n10 1 0 sshd"
	for _, tt := range []struct {
		name, chain, conn string
		unknown           bool
	}{
		{"zellij", shell + "15 1000 bash\n15 1 1000 zellij", "", true},
		{"dtach", shell + "1 1000 dtach", "", true},
		{"abduco", shell + "1 1000 abduco", "", true},
		// setsid and nohup both exec the command. Its original parent has exited.
		{"setsid nohup", shell + "1 1000 bash", "", true},
		{"stale address", shell + "1 1000 new-server", "192.0.2.5 50000 192.0.2.10 22", true},
		{"systemd unit", "1 0 keelbox", "", true},
		{"cron", "30 0 keelbox\n30 20 0 sh\n20 10 0 CRON\n10 1 0 cron", "", true},
		{"tmux at console", shell + "15 1000 tmux: server\n15 10 1000 bash\n10 1 0 login", "", true},
		{"serial console", shell + "1 0 login", "", false},
		{"ttyd", shell + "10 0 login\n10 1 0 ttyd", "", true},
		{"telnetd", shell + "10 0 login\n10 1 0 telnetd", "", true},
		{"GNOME Terminal", desktop, "", true},
		{"GNOME Terminal with GDM", desktop + "\n11 12 0 gdm-session-wor\n12 1 0 gdm3", "", true},
		{"xrdp", shell + "15 1000 xfce4-terminal\n15 10 1000 xfce4-session\n10 1 0 xrdp-sesman", "", true},
		{"ssh localhost IPv4", ssh, "127.0.0.1 50000 127.0.0.1 22", true},
		{"ssh localhost IPv6", ssh, "::1 50000 ::1 22", true},
		{"user service", shell + "1 1000 systemd", "", true},
		{"root service", "10 0 keelbox\n10 1 0 systemd", "", true},
		{"lxc exec VM", "30 0 keelbox\n30 20 0 sudo\n20 10 0 su\n10 1 0 lxd-agent", "", false},
		{"Incus VM", "20 0 keelbox\n20 10 0 sh\n10 1 0 incus-agent", "", false},
		{"QEMU VM", "20 0 keelbox\n20 10 0 sh\n10 1 0 qemu-ga", "", false},
		{"lxc exec container", "20 0 keelbox\n20 0 0 sh", "", false},
		{"container daemon", "20 0 keelbox\n20 1 0 sh", "", true},
		{"non-root login", shell + "1 1000 login", "", true},
		{"non-root agent", shell + "1 1000 lxd-agent", "", true},
		{"nested guest agent", shell + "10 0 qemu-ga\n10 1 0 sh", "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SSH_CONNECTION", tt.conn)
			e, x := localFirewallEnv(t)
			x.OK("ps -eo pid=,ppid=,uid=,comm=", fmt.Sprintf("%d %s\n1 0 0 systemd\n", os.Getpid(), tt.chain))
			x.OK("ufw show added", "ufw allow from 192.0.2.5 to any port 22 proto tcp\n")
			setSSHSession(t.Context(), e)
			e.Adopt = true
			err := modules.CheckApplyAccess(t.Context(), e)
			if e.LocalSSHConnection != "" || e.SSHClientUnknown != tt.unknown || (err != nil) != tt.unknown || err != nil && !strings.Contains(err.Error(), "yours is unknown") {
				t.Fatalf("Got unknown=%t and %v for this chain:\n%s", e.SSHClientUnknown, err, tt.chain)
			}
		})
	}
}

func localFirewallEnv(t *testing.T) (*engine.Env, *system.Fake) {
	t.Helper()
	e, _ := gateEnv(t)
	e.Cfg.ApplyDefaults()
	x := e.X.(*system.Fake)
	x.OK("sshd -T", "port 22\n")
	x.OK("systemctl show -p ActiveState ssh.socket", "ActiveState=active\n")
	x.OK("systemctl show -p Listen -p ActiveState ssh.socket", "Listen=22 (Stream)\nActiveState=active\n")
	x.OK("ss -Hltunp", `tcp LISTEN 0 128 *:22 *:* users:(("sshd",pid=5,fd=3))`)
	x.AddFile("/etc/default/ufw", "IPV6=yes\n", 0o644)
	x.OK("ufw status verbose", "Status: inactive\n")
	x.OK("ufw show added", "(None)\n")
	return e, x
}

func TestLocalTailscaleSSHReview(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "100.80.1.2 50000 100.101.102.103 22")
	e, x := localFirewallEnv(t)
	x.OK("ufw show added", "ufw deny 22/tcp\n")
	for _, monitor := range []string{"tailscaled", "dropbear", "sshd"} {
		x.OK("ps -eo pid=,ppid=,uid=,comm=", fmt.Sprintf("%d 13 0 keelbox\n13 12 0 sudo\n12 11 1000 bash\n11 1 0 %s\n", os.Getpid(), monitor))
		setSSHSession(t.Context(), e)
		err := modules.CheckApplyAccess(t.Context(), e)
		var consent *modules.AccessConsent
		if monitor == "tailscaled" {
			if !errors.As(err, &consent) || !strings.Contains(err.Error(), "Tailscale SSH bypasses") || !strings.Contains(err.Error(), "before stopping Tailscale") {
				t.Errorf("Review the host's SSH restriction separately from Tailscale SSH: %v", err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "sudo ufw prepend allow from 100.80.1.2") {
			t.Errorf("%s still needs admission through UFW: %v", monitor, err)
		}
	}
}

func TestLocalSSHDetachedPort(t *testing.T) {
	e, x := localFirewallEnv(t)
	t.Setenv("SSH_CONNECTION", "203.0.113.5 50000 192.0.2.10 2222")
	x.OK("ps -eo pid=,ppid=,uid=,comm=", fmt.Sprintf("%d 13 0 keelbox\n13 1 1000 tmux: server\n", os.Getpid()))
	x.OK("ufw status verbose", "Status: active\nDefault: deny (incoming), allow (outgoing)\n")
	x.OK("ufw show added", "ufw allow 22/tcp\nufw allow from 203.0.113.5 to any port 2222 proto tcp comment 'keelbox allow old'\n")
	setSSHSession(t.Context(), e)
	e.Adopt = true
	const reason = `This apply would remove the UFW rule "keelbox allow old" from 203.0.113.5 covering SSH on 2222/tcp.`
	if err := modules.CheckApplyAccess(t.Context(), e); err == nil || !strings.HasPrefix(err.Error(), reason) || !strings.Contains(err.Error(), "yours is unknown") || x.Ran("ss ") {
		t.Fatalf("The inherited port can stop a removal without trusting the stale address or probing again. Got %v.", err)
	}
}

func detachedFirewallEnv(t *testing.T, conn string) (*engine.Env, *system.Fake) {
	t.Helper()
	e, x := localFirewallEnv(t)
	t.Setenv("SSH_CONNECTION", conn)
	x.OK("ps -eo pid=,ppid=,uid=,comm=", fmt.Sprintf("%d 13 0 keelbox\n13 12 0 sudo\n12 11 1000 bash\n11 1 1000 zellij\n", os.Getpid()))
	setSSHSession(t.Context(), e)
	if !e.SSHClientUnknown || e.LocalSSHConnection != "" {
		t.Fatal("The detached shell has no known client.")
	}
	return e, x
}

func TestLocalSSHSecondPort(t *testing.T) {
	const (
		dropbear = `tcp LISTEN 0 128 *:2222 *:* users:(("dropbear",pid=6,fd=3))`
		sshd     = `tcp LISTEN 0 128 *:2222 *:* users:(("sshd",pid=7,fd=3))`
		stale    = "192.0.2.5 50000 192.0.2.10 2222"
	)
	t.Setenv(envDetach, "")
	old := lockPath
	lockPath = filepath.Join(t.TempDir(), "apply.lock")
	t.Cleanup(func() { lockPath = old })
	for _, tt := range []struct {
		name, listener, conn, rules string
		adopt, later, open          bool
	}{
		{"first", dropbear, "", "", false, false, false},
		{"first with adopt", sshd, "", "", true, false, false},
		{"later", dropbear, "", "", false, true, false},
		{"inherited only", "", stale, "", true, true, false},
		{"one address", sshd, stale, "ufw allow from 192.0.2.5 to any port 2222 proto tcp", true, false, false},
		{"refusal first", dropbear, "", "ufw deny from 192.0.2.5 to any port 2222 proto tcp\nufw allow 2222/tcp", true, false, false},
		{"open", sshd, "", "ufw allow 2222/tcp", false, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, x := detachedFirewallEnv(t, tt.conn)
			e.Adopt = tt.adopt
			x.OK("ss -Hltunp", "tcp LISTEN 0 128 *:22 *:* users:((\"sshd\",pid=5,fd=3))\n"+tt.listener)
			if tt.rules != "" {
				x.OK("ufw show added", tt.rules+"\n")
			}
			if tt.later {
				if err := logbook.Append(x, logbook.Record{Result: "ok"}); err != nil {
					t.Fatal(err)
				}
			}
			if tt.open {
				if err := modules.CheckApplyAccess(t.Context(), e); err != nil {
					t.Fatal(err)
				}
				report := collectImpact(t.Context(), e, []engine.Module{modules.Host{}})
				if gated := report.gated(); len(gated) != 0 {
					t.Fatalf("Open SSH should need no consent. Got %+v.", gated)
				}
				return
			}
			var out bytes.Buffer
			code := runLocalCommand(t.Context(), "apply", e, options{}, &out, &out)
			if got := out.String(); code != 1 || !strings.Contains(got, "yours is unknown") || !strings.Contains(got, "2222/tcp") ||
				strings.Contains(got, "ufw prepend") || x.Ran("apt-get") || x.Ran("ufw --force") || x.Ran("ufw allow") {
				t.Fatalf("Expected a refusal before changes. Got exit %d and %s.", code, got)
			}
		})
	}
}

func TestUpLocalUnknownClientOpen(t *testing.T) {
	for _, state := range []string{"fresh", "inactive", "open", "active"} {
		t.Run(state, func(t *testing.T) {
			home := isolate(t)
			e, x := detachedFirewallEnv(t, "")
			switch state {
			case "fresh":
				delete(x.Files, "/etc/default/ufw")
				x.Fail("ufw")
				x.OK("dpkg-query", "")
			case "active":
				x.OK("ufw status verbose", "Status: active\nDefault: deny (incoming), allow (outgoing)\n")
				fallthrough
			case "open":
				x.OK("ufw show added", "ufw allow 22/tcp\n")
			}
			if err := modules.CheckApplyAccess(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			report := collectImpact(t.Context(), e, []engine.Module{modules.Host{}})
			if gated := report.gated(); len(gated) != 0 {
				t.Fatalf("Open SSH should need no consent. Got %+v.", gated)
			}
			r := &fakeRunner{report: &report, signed: true}
			code, out := upWith(t, r, nil, "up", "acme", "--provider", "local", "--ssh-key", laptopKey(t, home), "--yes")
			if code != 0 || len(r.calls) == 0 || r.calls[0] != "apply acme as admin" || strings.Contains(out, "yours is unknown") {
				t.Fatalf("An open SSH rule should allow unattended setup. Got exit %d, calls %v and %s.", code, r.calls, out)
			}
		})
	}
}

func TestLocalFirstApplyRootSecondFactor(t *testing.T) {
	e, x := localFirewallEnv(t)
	e.Cfg.Target.SSH.User = "root"
	x.OK("sshd -T", "port 22\nauthenticationmethods publickey,keyboard-interactive:pam publickey\n")
	var out bytes.Buffer
	if firstApplyGate(t.Context(), e, []engine.Module{modules.Host{}}, &out) ||
		!strings.Contains(out.String(), "* SSH sign-in") || !strings.Contains(out.String(), "keyboard-interactive:pam") {
		t.Fatalf("The first review must include second-factor consent even when root keeps its login. Got %q.", out.String())
	}
}

func TestLocalApplyAccessReview(t *testing.T) {
	t.Setenv(envDetach, "")
	old := lockPath
	lockPath = filepath.Join(t.TempDir(), "apply.lock")
	t.Cleanup(func() { lockPath = old })
	const rule = "ufw allow from 203.0.113.5 to any port 22 proto tcp\n"
	const factor = "port 22\nauthenticationmethods publickey,keyboard-interactive:pam publickey\n"
	for _, tt := range []struct {
		name                             string
		later, restrict, second, refused bool
	}{
		{"first firewall", false, true, false, false},
		{"first with Docker", false, true, true, false},
		{"first hard refusal", false, true, true, true},
		{"later firewall", true, true, false, false},
		{"later second factor", true, false, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, x := localFirewallEnv(t)
			x.OK("dpkg-query", "docker.io ii\n")
			if tt.later {
				if err := logbook.Append(x, logbook.Record{Result: "failed"}); err != nil {
					t.Fatal(err)
				}
			}
			if tt.restrict {
				x.OK("ufw show added", rule)
			}
			if tt.second {
				x.OK("sshd -T", factor)
			}
			if tt.refused {
				e.LocalSSHConnection = "198.51.100.5 50000 192.0.2.10 22"
			}
			var out bytes.Buffer
			code := runLocalCommand(t.Context(), "apply", e, options{}, &out, &out)
			got := out.String()
			if code != 1 || x.Ran("apt-get") || x.Ran("ufw --force") || strings.Contains(got, "keelbox apply:") {
				t.Fatalf("Expected a stop before apply. Got exit %d and %s.", code, got)
			}
			if tt.refused {
				if !strings.Contains(got, "cannot confirm UFW admits SSH") || strings.Contains(got, "--adopt") {
					t.Fatalf("A hard refusal must come first. Got %s.", got)
				}
				return
			}
			plan, adopt := strings.Index(got, "keelbox plan acme --impact"), strings.Index(got, "keelbox apply acme --adopt")
			if plan < 0 || adopt < plan || tt.restrict && !strings.Contains(got, "203.0.113.5") || tt.second && !strings.Contains(got, "second factor") {
				t.Errorf("Expected the plan before consent. Got %s.", got)
			}
			if !tt.later && (!strings.Contains(got, "* SSH access") || strings.Contains(got, "* SSH sign-in") != tt.second || !strings.Contains(got, "docker.io is replaced")) {
				t.Errorf("The first review should list SSH and Docker together. Got %s.", got)
			}
		})
	}
	t.Run("remote first apply", func(t *testing.T) {
		e, x := localFirewallEnv(t)
		e.SSHConnection = "203.0.113.5 50000 192.0.2.10 22"
		x.OK("ufw show added", rule)
		var out bytes.Buffer
		code := runLocalCommand(t.Context(), "apply", e, options{}, &out, &out)
		if got := out.String(); code != 1 || !strings.Contains(got, "UFW blocks SSH") ||
			!strings.Contains(got, "keelbox apply acme --adopt") || strings.Contains(got, "--impact") {
			t.Fatalf("The remote check should still require consent before staging. Got exit %d and %s.", code, got)
		}
	})
}

func TestUpLocalPreservesSSHClient(t *testing.T) {
	// This stand-in prints the arguments and never starts the child.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("SSH_CONNECTION", "203.0.113.5 50000 192.0.2.10 22")
	e, _ := localFirewallEnv(t)
	r := realRunner{}
	plan, err := r.plan(t.Context(), e.Cfg, options{impact: true})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := r.apply(t.Context(), e.Cfg, options{}, &out, &out); code != 0 {
		t.Fatal(out.String())
	}
	for cmd, got := range map[string]string{"plan": string(plan), "apply": out.String()} {
		args := strings.Fields(got)
		if !slices.Contains(args, cmd) || !slices.Contains(args, "--preserve-env=SSH_CONNECTION") || strings.Contains(got, "KEELBOX_SSH_CONNECTION") {
			t.Errorf("Local up should preserve the shell connection for %s. Got %q.", cmd, args)
		}
	}
}

// A login from the machine to itself hides an outside client, even when
// a saved rule admits the machine's own address.
func TestLocalSSHOwnAddress(t *testing.T) {
	for _, tt := range []struct {
		conn    string
		unknown bool
	}{
		{"192.0.2.10 50000 192.0.2.10 22", true},
		{"::ffff:192.0.2.10 50000 192.0.2.10 22", true},
		{"2001:db8::10 50000 2001:db8::10 22", true},
		{"fe80::1%eth0 50000 fe80::1 22", true},
		{"192.0.2.5 50000 192.0.2.10 22", false},
	} {
		t.Run(tt.conn, func(t *testing.T) {
			t.Setenv("SSH_CONNECTION", tt.conn)
			e, x := localFirewallEnv(t)
			x.OK("ps -eo pid=,ppid=,uid=,comm=", fmt.Sprintf("%d 10 0 keelbox\n10 1 0 sshd-session\n", os.Getpid()))
			x.OK("ufw show added", "ufw allow from 192.0.2.0/24 to any port 22 proto tcp\nufw allow from 2001:db8::/64 to any port 22 proto tcp\n")
			setSSHSession(t.Context(), e)
			e.Adopt = true
			err := modules.CheckApplyAccess(t.Context(), e)
			if e.SSHClientUnknown != tt.unknown || (err != nil) != tt.unknown || err != nil && !strings.Contains(err.Error(), "Allowing only your address does not clear this") {
				t.Fatalf("Got unknown=%t and %v.", e.SSHClientUnknown, err)
			}
		})
	}
}

// UFW with IPV6=no drops a link-local client too. No interface has a
// global IPv6 address here, so only the inherited address shows the risk.
func TestLocalSSHUnknownIPv6(t *testing.T) {
	for _, tt := range []struct {
		client, server, ipv6 string
		stop                 bool
	}{
		{"fe80::5", "fe80::10", "no", true},
		{"2001:db8::5", "2001:db8::10", "no", true},
		{"fe80::5", "fe80::10", "yes", false},
		{"192.0.2.5", "192.0.2.10", "no", false},
		{"::1", "::1", "no", false},
	} {
		t.Run(tt.client+" "+tt.ipv6, func(t *testing.T) {
			t.Setenv("SSH_CONNECTION", tt.client+" 50000 "+tt.server+" 22")
			e, x := localFirewallEnv(t)
			x.AddFile("/etc/default/ufw", "IPV6="+tt.ipv6+"\n", 0o644)
			x.OK("ps -eo pid=,ppid=,uid=,comm=", fmt.Sprintf("%d 10 0 keelbox\n10 1 1000 tmux: server\n", os.Getpid()))
			setSSHSession(t.Context(), e)
			e.Adopt = true
			err := modules.CheckApplyAccess(t.Context(), e)
			if !e.SSHClientUnknown || (err != nil) != tt.stop || err != nil && (!strings.Contains(err.Error(), "yours is unknown") || !strings.Contains(err.Error(), "IPV6=yes")) {
				t.Fatalf("Got unknown=%t and %v.", e.SSHClientUnknown, err)
			}
		})
	}
}

func localSessionEnv(t *testing.T, chain, conn string) (*engine.Env, *system.Fake) {
	t.Helper()
	t.Setenv("SSH_CONNECTION", conn)
	e, x := localFirewallEnv(t)
	x.OK("ps -eo pid=,ppid=,uid=,comm=", fmt.Sprintf("%d %s\n1 0 0 systemd\n", os.Getpid(), chain))
	setSSHSession(t.Context(), e)
	return e, x
}

func TestLocalSSHUntrustedAddress(t *testing.T) {
	const shell = "50 0 keelbox\n50 40 0 sudo\n40 30 0 sudo\n30 20 1000 bash\n20 "
	const monitor = shell + "10 1000 sshd-session\n10 1 0 sshd-session"
	const detached = shell + "1 1000 future-editor"
	for _, tt := range []struct{ name, chain, client, server, port string }{
		{"ssh localhost IPv4", monitor, "127.0.0.1", "127.0.0.1", "22"},
		{"ssh localhost IPv6", monitor, "::1", "::1", "22"},
		{"stale client", detached, "203.0.113.5", "192.0.2.10", "22"},
		{"stale client on second port", detached, "203.0.113.5", "192.0.2.10", "2222"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			conn := tt.client + " 50000 " + tt.server + " " + tt.port
			e, x := localSessionEnv(t, tt.chain, conn)
			if !e.SSHClientUnknown || e.LocalSSHConnection != "" || strconv.Itoa(e.InheritedSSHPort) != tt.port {
				t.Fatalf("Expected an unknown client that keeps only the port. Got %t, %q and %d.", e.SSHClientUnknown, e.LocalSSHConnection, e.InheritedSSHPort)
			}
			e.Adopt = true
			if tt.client == "::1" {
				x.AddFile("/etc/default/ufw", "IPV6=no\n", 0o644)
			}
			if tt.port == "2222" {
				if err := modules.CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "yours is unknown") {
					t.Fatalf("Opening port 22 leaves the inherited port unprotected. Got %v.", err)
				}
			}
			rule := "ufw allow from 192.0.2.5 to any port " + tt.port + " proto tcp\n"
			// Even a rule for the inherited address says nothing about the current client.
			for _, extra := range []string{"", "ufw allow from " + tt.client + " to any port " + tt.port + " proto tcp\n"} {
				x.OK("ufw show added", extra+rule)
				err := modules.CheckApplyAccess(t.Context(), e)
				if err == nil || !strings.Contains(err.Error(), "yours is unknown") ||
					strings.Contains(err.Error(), tt.client) || strings.Contains(err.Error(), "prepend allow from") {
					t.Fatalf("Expected a stop without advice to allow one address. Got %v.", err)
				}
			}
			x.OK("ufw show added", rule+"ufw allow "+tt.port+"/tcp\n")
			if err := modules.CheckApplyAccess(t.Context(), e); err != nil {
				t.Fatalf("An open rule on the inherited port should allow setup. Got %v.", err)
			}
		})
	}
}
