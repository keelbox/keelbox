package modules

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/agentlimits"
	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/doctorrun"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/watch"
)

func TestScheduledDoctorUnits(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	if !s.units[doctorrun.Timer] {
		t.Errorf("%s not enabled and running", doctorrun.Timer)
	}
	for unit, wants := range map[string][]string{
		doctorrun.Service: {"ExecCondition=/usr/local/bin/keelbox has-command doctor-run", "ExecStart=/usr/local/bin/keelbox doctor-run --local /etc/keelbox/keelbox.yaml", "TimeoutStartSec=5min"},
		doctorrun.Timer:   {"OnCalendar=hourly", "OnBootSec=5min", "RandomizedDelaySec=5min"},
	} {
		for _, want := range wants {
			if c := s.content(unitDir + unit); !strings.Contains(c, want) {
				t.Errorf("%s lacks %q:\n%s", unit, want, c)
			}
		}
	}

	finding := func() engine.Finding {
		for _, f := range engine.Doctor(ctx, e, All()) {
			if f.Module == "doctor" && f.Check == "last-run" {
				return f
			}
		}
		t.Fatal("no doctor/last-run finding")
		return engine.Finding{}
	}
	// A laptop's doctor records nothing.
	if f := finding(); f.Level != engine.LevelOK {
		t.Errorf("before the first run: %+v", f)
	}
	if _, found := doctorrun.ReadLast(e.X); found {
		t.Error("keelbox doctor wrote the scheduled run's state")
	}
	write := func(l doctorrun.Last) {
		b, _ := json.Marshal(l)
		s.Files[doctorrun.LastPath] = &system.FakeFile{Data: b, Mode: 0o644, Owner: "root", Group: "root"}
	}
	for name, c := range map[string]struct {
		last doctorrun.Last
		want engine.Level
	}{
		"recent": {doctorrun.Last{Time: time.Now().Add(-time.Hour), Seconds: 8}, engine.LevelOK},
		"stale":  {doctorrun.Last{Time: time.Now().Add(-26 * time.Hour), Seconds: 8}, engine.LevelWarn},
		"slow":   {doctorrun.Last{Time: time.Now().Add(-time.Hour), Seconds: 90}, engine.LevelWarn},
	} {
		write(c.last)
		if f := finding(); f.Level != c.want {
			t.Errorf("%s: %+v", name, f)
		}
	}

	e.Cfg = testConfig(t, "doctor: {schedule: \"off\"}\n")
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	for _, unit := range []string{doctorrun.Timer, doctorrun.Service} {
		if st, _ := e.X.Stat(unitDir + unit); st.Exists {
			t.Errorf("doctor.schedule: off left %s", unit)
		}
	}
	if fs := (Doctor{}).Verify(ctx, e); len(fs) != 0 {
		t.Errorf("doctor with the schedule off: %+v", fs)
	}
}

func TestDoctorSSHOverride(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	const override = "/etc/ssh/sshd_config.d/00-oops.conf"
	s.AddFile("/etc/ssh/sshd_config.d/00-a.conf", "# PasswordAuthentication yes\nMatch User other\n  PasswordAuthentication yes\n", 0o644)
	s.AddFile("/etc/ssh/sshd_config.d/00-b.conf.bak", "PasswordAuthentication yes\n", 0o644)
	s.AddFile("/etc/ssh/sshd_config.d/50-cloud-init.conf", "PasswordAuthentication yes\n", 0o644)
	s.AddFile(override, "  PassWordAuthentication = yes # first\nPermitRootLogin yes\nChallengeResponseAuthentication yes\n", 0o644)
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	fs := engine.Doctor(t.Context(), e, All())
	doctorRow(t, fs, "host", "ssh-password-auth", engine.LevelFail, "SSH password authentication is on", "keelbox ssh testbox --admin", "sudoedit "+override, "sudo sshd -t && sudo systemctl reload ssh")
	doctorRow(t, fs, "host", "ssh-root-login", engine.LevelFail, "SSH permits root login", override)
	doctorRow(t, fs, "host", "ssh-kbd-interactive", engine.LevelFail, "SSH keyboard-interactive authentication is on", "sudoedit "+override)
	s.AddFile(override, "X11Forwarding yes\n", 0o644)
	fs = engine.Doctor(t.Context(), e, All())
	doctorRow(t, fs, "host", "ssh-x11", engine.LevelWarn, "SSH X11 forwarding is on", "sudoedit "+override, "sudo sshd -t && sudo systemctl reload ssh")
	if engine.Failed(fs) {
		t.Fatal("X11 forwarding alone failed doctor")
	}
	delete(s.Files, override)
	if engine.Failed(engine.Doctor(t.Context(), e, All())) {
		t.Fatal("later file should not win")
	}

	// A matching block overrides the global value. Only an earlier
	// matching block can win over keelbox's Match User agent.
	s.AddFile("/etc/ssh/sshd_config.d/00-global.conf", "AllowAgentForwarding yes\n", 0o644)
	const agentConfig = "sshd -T -C user=agent,host=localhost,addr=127.0.0.1"
	s.OK(agentConfig, "allowagentforwarding yes\n")
	for _, match := range []string{"Match all", "Match User agent"} {
		s.AddFile(override, match+"\n  AllowAgentForwarding yes\n", 0o644)
		doctorRow(t, SSHDChecks(t.Context(), e), "host", "ssh-agent-forwarding", engine.LevelFail, "SSH agent forwarding is on for agent", "sudoedit "+override)
	}
	s.Fail(agentConfig)
	doctorRow(t, SSHDChecks(t.Context(), e), "host", "ssh-agent-forwarding", engine.LevelFail, "could not check SSH agent forwarding for agent", "keelbox ssh testbox --admin, then sudo sshd -t")
}

func TestDoctorFirewall(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	s.ufw["enable"] = false
	checkFault := func(reason string) {
		t.Helper()
		fs := engine.Doctor(t.Context(), e, All())
		doctorRow(t, fs, "host", "firewall-active", engine.LevelFail, reason, "keelbox apply testbox")
		for _, f := range fs {
			if (f.Check == "firewall" || f.Check == "access-check") && f.Level == engine.LevelWarn {
				t.Errorf("duplicate firewall warning: %s", f.Detail)
			}
		}
	}
	checkFault("ufw is inactive")
	s.OK("ufw status verbose", "Status: active\nDefault: allow (incoming), allow (outgoing)\n")
	checkFault("does not deny incoming traffic by default")
	// A restricted outgoing policy needs a warning, never a wider rule.
	s.OK("ufw status verbose", "Status: active\nDefault: deny (incoming), deny (outgoing)\n")
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "host", "firewall", engine.LevelWarn, "UFW restricts outgoing traffic", "host.firewall.enabled: false")
	s.Fail("ufw status verbose")
	checkFault("could not read the firewall policy")
}

// Exercise all modules before setup and after a range of failures. Catch
// rows which merely name the broken setting or omit the box in the fix.
func TestDoctorWarningsAndFailuresEndWithAFix(t *testing.T) {
	fix := regexp.MustCompile(`(keelbox (apply|backup|doctor|resize|reboot|ssh|login|attach|notify test) testbox( --admin)?(, then [^\n]+| -- [^\n]+| [a-z-]+)?|on testbox, run sudo systemctl enable --now ssh.socket)$`)
	check := func(e *engine.Env) {
		t.Helper()
		e.SSHConnection = overPublic
		fs := engine.Doctor(t.Context(), e, All())
		if !engine.Failed(fs) {
			t.Fatal("expected failures on the broken box")
		}
		for _, f := range fs {
			if f.Level != engine.LevelOK && !fix.MatchString(strings.TrimSuffix(f.Detail, ".")) {
				t.Errorf("%s %s/%s lacks a fix: %s", f.Level, f.Module, f.Check, f.Detail)
			}
		}
	}
	check(simEnv(t, newSim(t), testConfig(t, backupYAML+notifyConfig)))
	s, e := backupSim(t, "")
	clear(s.units)
	s.ufw["enable"] = false
	s.groups["sudo"] = []string{"agent"}
	s.AddFile("/etc/ssh/sshd_config.d/00-oops.conf", "PasswordAuthentication yes\n", 0o644)
	s.AddFile(ClaudeManagedFile, "{", 0o644)
	s.AddFile("/etc/sudoers.d/extra", "agent ALL=(ALL) ALL\n", 0o440)
	delete(s.Files, backup.CredentialsPath)
	delete(s.Files, PrimerPath)
	s.Fail("iptables -w 10 -S")
	s.Fail("(as agent) docker")
	s.OK("(as agent) docker -H unix:///var/run/docker.sock", "ok")
	s.Fail("ss -Hltnp")
	check(e)
}

func TestDoctorUsesPlainCountsAndTime(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	s.AddFile(watch.AptCheck, "", 0755)
	s.On(watch.AptCheck, system.Result{Stderr: "45;45"})
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "host", "security-updates", engine.LevelWarn, "45 security updates waiting")
	f := throttling(e, agentlimits.Counters{HighEvents: 1})
	if strings.Contains(f.Detail, "slice") || !strings.Contains(f.Detail, "since") || !strings.Contains(f.Detail, "slow-down mark once") {
		t.Error(f.Detail)
	}
}
