package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/system"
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
	if Plan(t.Context(), e, mods, &out) != 0 || !strings.Contains(out.String(), "No changes.") {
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

func TestApplyWarnsAboutSSHOverride(t *testing.T) {
	e, _ := gateEnv(t)
	e.Cfg.ApplyDefaults()
	x := e.X.(*system.Fake)
	const file = "/etc/ssh/sshd_config.d/00-oops.conf"
	x.AddFile(file, "PasswordAuthentication yes\n", 0o644)
	x.AddFile("/usr/bin/sudo", "", 0o755)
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
			if code != 0 || x.Ran("/usr/bin/sudo -n") != (tc.mode != "full") || x.Ran(ps) != (tc.mode != "full") ||
				strings.Contains(out.String(), "The box matches the config") != (tc.warning == "") ||
				strings.Contains(errOut.String(), "warning: "+tc.warning) != (tc.warning != "") ||
				tc.name == "processes" && !strings.HasSuffix(strings.TrimSpace(errOut.String()), "keelbox reboot acme") {
				t.Errorf("exit %d: %s\n%s", code, out.String(), errOut.String())
			}
		})
	}
}
