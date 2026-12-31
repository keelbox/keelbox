package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/logbook"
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

func TestLocalSSHAfterSudo(t *testing.T) {
	const conn = "203.0.113.5 50000 192.0.2.10 22"
	for _, tt := range []struct {
		parent, peer string
		unknown      bool
	}{
		{"1 0 sshd", "", true},
		{"1 0 sshd-session", "", true},
		{"1 1001 sshd", "", false},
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
		{"1 0 sshd", conn, false},
		{"0 0 bash", "", false},
		{"9 0 bash", "", true},
		{"9 0 bash", conn, false},
		{"bad 0 bash", "", true},
	} {
		t.Setenv("SSH_CONNECTION", tt.peer)
		t.Setenv("KEELBOX_SSH_CONNECTION", "")
		e, _ := gateEnv(t)
		e.X.(*system.Fake).OK("ps -eo pid=,ppid=,uid=,comm=", fmt.Sprintf("%d 13 0 keelbox\n13 12 0 sudo\n12 11 1000 bash\n11 %s\n", os.Getpid(), tt.parent))
		setSSHSession(t.Context(), e)
		if e.SSHConnection != "" || e.LocalSSHConnection != tt.peer || e.SSHClientUnknown != tt.unknown {
			t.Errorf("Wrong SSH admission facts for %+v. Got %q, %q and %t.", tt, e.SSHConnection, e.LocalSSHConnection, e.SSHClientUnknown)
		}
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
	x.AddFile("/etc/default/ufw", "IPV6=yes\n", 0o644)
	x.OK("ufw status verbose", "Status: inactive\n")
	x.OK("ufw show added", "(None)\n")
	return e, x
}

func TestUpLocalUnknownClientOpen(t *testing.T) {
	home := isolate(t)
	e, _ := localFirewallEnv(t)
	e.SSHClientUnknown = true
	report := collectImpact(t.Context(), e, []engine.Module{modules.Host{}})
	r := &fakeRunner{report: &report, signed: true}
	code, out := upWith(t, r, nil, "up", "acme", "--provider", "local", "--ssh-key", laptopKey(t, home), "--yes")
	if code != 0 || len(r.calls) == 0 || r.calls[0] != "apply acme as admin" || strings.Contains(out, "yours is unknown") {
		t.Fatalf("An open SSH rule should allow unattended setup. Got exit %d, calls %v and %s.", code, r.calls, out)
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
