package modules

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/doctorrun"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

func doctorRow(t *testing.T, fs []engine.Finding, mod, check string, level engine.Level, want ...string) {
	t.Helper()
	for _, f := range fs {
		if f.Module != mod || f.Check != check {
			continue
		}
		if f.Level != level {
			t.Errorf("want %s, got %+v", level, f)
		}
		for _, w := range want {
			if !strings.Contains(f.Detail, w) {
				t.Errorf("%+v lacks %q", f, w)
			}
		}
		return
	}
	t.Errorf("no %s/%s finding", mod, check)
}

func TestDoctorEffectiveSudo(t *testing.T) {
	for _, tc := range []struct{ mode, path, who, command string }{
		{"auto", "/etc/sudoers.d/zz-oops", "agent", "NOPASSWD: ALL"},
		{"manual", "/etc/sudoers", "%build", "/usr/bin/id"},
		{"auto", "/etc/sudoers.d/50-team", "ALL", "/usr/bin/true"},
		{"auto", agentSudoers, "agent", "/usr/bin/less"},
	} {
		t.Run(tc.who+tc.path, func(t *testing.T) {
			s := newSim(t)
			e := applied(t, s, tc.mode)
			s.groups["build"] = []string{"agent"}
			body := tc.who + " ALL=(root) " + tc.command + "\n"
			s.AddFile(tc.path, body, 0o440)
			s.AddFile("/etc/sudoers.d/ignore", "# agent ALL=(ALL) ALL\notheragent ALL=(ALL) ALL\n", 0o440)
			fs := engine.Doctor(t.Context(), e, All())
			doctorRow(t, fs, "permissions", "agent-sudo", engine.LevelFail, strings.TrimPrefix(tc.command, "NOPASSWD: "), "keelbox ssh testbox --admin", "sudo visudo -f "+tc.path, "users.agent.permissions: full")
			for _, f := range fs {
				if strings.Contains(f.Detail, "the agent has no sudo") || strings.Contains(f.Detail, "/etc/sudoers.d/ignore") || strings.Contains(f.Detail, adminSudoers) {
					t.Errorf("misleading finding: %+v", f)
				}
			}
			if _, err := engine.Apply(t.Context(), e, All()); err != nil || s.content(tc.path) != body {
				t.Fatalf("apply changed another rule or failed: %v", err)
			}
			delete(s.Files, tc.path)
			if fs := engine.Doctor(t.Context(), e, All()); engine.Failed(fs) {
				t.Errorf("still failing after removing the rule: %+v", fs)
			}
		})
	}
}

func TestDoctorSudoAnswers(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, config.PermissionsManual)
	// Both releases report the bad line but still enforce the grant.
	answer := func(stdout, stderr string) engine.Finding {
		s.On("sudo -n -l -U agent", system.Result{Stdout: stdout, Stderr: stderr})
		return verifyAgentSudo(t.Context(), e)
	}
	const badLine = "\ngarbage here\n            ^\n"
	for _, tc := range []struct{ release, stdout, stderr string }{
		{"24.04", "Matching Defaults entries for agent on kb-sudo-24:\n    env_reset\n\nUser agent may run the following commands on kb-sudo-24:\n    (ALL) NOPASSWD: ALL\n",
			"/etc/sudoers.d/zz-bad:2:13: syntax error" + badLine},
		{"26.04", "User agent may run the following commands on kb-sudo-26:\n    (ALL) NOPASSWD: ALL\n",
			"/etc/sudoers.d/zz-bad:2:13: expecting '=' but found" + badLine},
	} {
		want := answer(tc.stdout, "")
		if got := answer(tc.stdout, tc.stderr); got != want || got.Level != engine.LevelFail || !strings.Contains(got.Detail, "any command (ALL)") {
			t.Errorf("Ubuntu %s: %+v, without the diagnostic: %+v", tc.release, got, want)
		}
	}
	const denied26 = "User agent is not allowed to run sudo on kb-sudo-26.\n"
	const unknownSetting = "/etc/sudoers.d/zz-def:1:17: unknown setting: 'requiretty'\nDefaults:agent !requiretty\n                ^\n"
	const skipped = "the agent has no sudo now, but sudo skips a line it cannot read"
	const fix = ". Run keelbox ssh testbox --admin, then sudo visudo -c"
	if got := answer(denied26, unknownSetting); got.Level != engine.LevelWarn || got.Detail != skipped+" at /etc/sudoers.d/zz-def:1"+fix {
		t.Errorf("Ubuntu 26.04 denial: %+v", got)
	}
	if got := answer(denied26, "syntax error\n"+unknownSetting); got.Level != engine.LevelWarn || got.Detail != skipped+fix {
		t.Errorf("only the first diagnostic may supply a location: %+v", got)
	}

	e.Cfg.Users.Agent.Name = "builder"
	const denied = "User builder is not allowed to run sudo on box.example.\n"
	const header = "User builder may run the following commands on box:\n"
	const listed = "Matching Defaults entries for builder on box:\n    env_reset\n\n" + header + "    (ALL : ALL) NOPASSWD: /bin/foo private-argument, /bin/bar\n    (root) /bin/other\n"
	for _, tc := range []struct {
		name   string
		result system.Result
		level  engine.Level
		want   string
	}{
		{"denied", system.Result{Stdout: denied}, engine.LevelOK, "the agent has no sudo"},
		{"denied on stderr", system.Result{Stderr: denied}, engine.LevelOK, "the agent has no sudo"},
		{"defaults", system.Result{Stdout: listed}, engine.LevelFail, "/bin/foo, /bin/bar, /bin/other"},
		{"list on stderr", system.Result{Stderr: listed}, engine.LevelFail, "/bin/foo, /bin/bar, /bin/other"},
		{"wrong account", system.Result{Stdout: strings.Replace(denied, "builder", "agent", 1)}, engine.LevelFail, "could not check"},
		{"empty", system.Result{}, engine.LevelFail, "could not check"},
		{"unknown", system.Result{Stdout: "no access"}, engine.LevelFail, "could not check"},
		{"error", system.Result{ExitCode: 1, Stderr: "policy error"}, engine.LevelFail, "could not check"},
		{"error with denial", system.Result{ExitCode: 1, Stdout: denied}, engine.LevelFail, "could not check"},
		{"unknown with diagnostic", system.Result{Stdout: "no access", Stderr: unknownSetting}, engine.LevelFail, "could not check"},
		{"unrecognised list", system.Result{Stdout: header + "    ???"}, engine.LevelFail, "could not check"},
		{"truncated", system.Result{Stdout: header}, engine.LevelFail, "could not check"},
		{"extra output", system.Result{Stdout: denied + "    (ALL) ALL"}, engine.LevelFail, "could not check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.On("sudo -n -l -U builder", tc.result)
			s.Calls = nil
			f := verifyAgentSudo(t.Context(), e)
			if len(s.Calls) == 0 {
				t.Fatal("sudo was not called")
			}
			c := s.Calls[0]
			if c.String() != "sudo -n -l -U builder" || !slices.Contains(c.Env, "LC_ALL=C") {
				t.Fatalf("sudo command: %+v", c)
			}
			if f.Level != tc.level || !strings.Contains(f.Detail, tc.want) || strings.Contains(f.Detail, "private-argument") || strings.Contains(f.Detail, "env_reset") {
				t.Errorf("%+v", f)
			}
		})
	}
}

func TestDoctorSudoFileHints(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	s.groups["build"] = []string{"agent"}
	s.AddFile("/etc/sudoers", "# agent ALL=(ALL) ALL\nroot, agent ALL = (root) /bin/true\n", 0o440)
	s.AddFile("/etc/sudoers.d/10-shared", "%build ALL=(root) /usr/bin/id\n", 0o440)
	s.AddFile("/etc/sudoers.d/20-team", "ALL ALL=(root) /bin/false\n", 0o440)
	s.AddFile("/etc/sudoers.d/backup.old", "agent ALL=(root) ALL\n", 0o440)
	s.AddFile("/etc/sudoers.d/other", "# %build ALL=(root) ALL\nsomeone ALL=(ALL) ALL\n", 0o440)
	f := verifyAgentSudo(t.Context(), e)
	if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "sudo visudo -f /etc/sudoers or sudo visudo -f /etc/sudoers.d/10-shared or sudo visudo -f /etc/sudoers.d/20-team") || strings.Contains(f.Detail, "backup.old") || strings.Contains(f.Detail, "/other") {
		t.Errorf("rule files: %+v", f)
	}
}

func TestDoctorSudoGroup(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	s.groups["sudo"] = append(s.groups["sudo"], "agent")
	fs := engine.Doctor(t.Context(), e, All())
	doctorRow(t, fs, "host", "agent-not-sudo", engine.LevelFail, "agent is in the sudo group", "keelbox apply testbox")
	doctorRow(t, fs, "permissions", "agent-sudo", engine.LevelFail, "/etc/sudoers", "keelbox apply testbox")
	// Group membership alone fails, even if the group grants no rights.
	delete(s.Files, "/etc/sudoers")
	fs = engine.Doctor(t.Context(), e, All())
	if !engine.Failed(fs) {
		t.Fatal("sudo membership alone must fail doctor")
	}
	doctorRow(t, fs, "host", "agent-not-sudo", engine.LevelFail, "keelbox apply testbox")
	if _, err := engine.Apply(t.Context(), e, All()); err != nil || engine.Failed(engine.Doctor(t.Context(), e, All())) {
		t.Errorf("group membership not repaired: %v", err)
	}
}

func TestScheduledDoctorAlertsOnSudo(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	const file = "/etc/sudoers.d/zz-oops"
	s.AddFile(file, "agent ALL=(root) /usr/bin/id\n", 0o440)
	for _, present := range []bool{true, false} {
		if !present {
			delete(s.Files, file)
		}
		fs := engine.Doctor(t.Context(), e, All())
		ts, err := doctorrun.Record(s, fs, time.Second, time.Now(), doctorrun.Options{Box: e.Cfg.Box})
		if err != nil || len(ts) != 1 || ts[0].Check != "permissions/agent-sudo" || ts[0].Failed != present || present && !strings.Contains(ts[0].Detail, "sudo visudo -f "+file) {
			t.Fatalf("transitions: %+v, %v", ts, err)
		}
	}
}
