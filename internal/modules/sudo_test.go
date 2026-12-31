package modules

import (
	"context"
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
			if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), "sudo visudo -f "+tc.path) || s.content(tc.path) != body {
				t.Fatalf("apply changed or missed another rule: %v", err)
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
		s.On("/usr/bin/sudo -n -l -U agent", system.Result{Stdout: stdout, Stderr: stderr})
		return verifyAgentSudo(t.Context(), e)
	}
	const badLine = "\ngarbage here\n            ^\n"
	for _, tc := range []struct{ release, stdout, stderr string }{
		{"24.04", "Matching Defaults entries for agent on acme:\n    env_reset\n\nUser agent may run the following commands on acme:\n    (ALL) NOPASSWD: ALL\n",
			"/etc/sudoers.d/zz-bad:2:13: syntax error" + badLine},
		{"26.04", "User agent may run the following commands on acme:\n    (ALL) NOPASSWD: ALL\n",
			"/etc/sudoers.d/zz-bad:2:13: expecting '=' but found" + badLine},
	} {
		want := answer(tc.stdout, "")
		if got := answer(tc.stdout, tc.stderr); got != want || got.Level != engine.LevelFail || !strings.Contains(got.Detail, "any command (ALL)") {
			t.Errorf("Ubuntu %s: %+v, without the diagnostic: %+v", tc.release, got, want)
		}
	}
	const denied26 = "User agent is not allowed to run sudo on acme.\n"
	const unknownSetting = "/etc/sudoers.d/zz-def:1:17: unknown setting: 'requiretty'\nDefaults:agent !requiretty\n                ^\n"
	const skipped = "every sudo doctor checked refuses the agent, but sudo skips a line"
	const fix = ". Run keelbox ssh testbox --admin, then sudo visudo -c"
	if got := answer(denied26, unknownSetting); got.Level != engine.LevelWarn || got.Detail != skipped+" at /etc/sudoers.d/zz-def:1"+fix {
		t.Errorf("Ubuntu 26.04 denial: %+v", got)
	}
	if got := answer(denied26, "syntax error\n"+unknownSetting); got.Level != engine.LevelWarn || got.Detail != "every sudo doctor checked refuses the agent, but sudo printed a message"+fix {
		t.Errorf("only the first diagnostic may supply a location: %+v", got)
	}
	if got := answer(denied26, "/etc/sudoers-copy:1:2: private-argument\n"); got.Level != engine.LevelWarn || got.Detail != "every sudo doctor checked refuses the agent, but sudo printed a message"+fix {
		t.Errorf("unrelated location: %+v", got)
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
		{"denied beside host warning", system.Result{Stderr: "sudo: unable to resolve host acme: Temporary failure in name resolution\n" + denied}, engine.LevelOK, "the agent has no sudo"},
		{"defaults", system.Result{Stdout: listed}, engine.LevelFail, "/bin/foo, /bin/bar, /bin/other"},
		{"list on stderr", system.Result{Stderr: listed}, engine.LevelFail, "/bin/foo, /bin/bar, /bin/other"},
		{"wrong account", system.Result{Stdout: strings.Replace(denied, "builder", "agent", 1)}, engine.LevelFail, "could not check"},
		{"empty", system.Result{}, engine.LevelFail, "could not check"},
		{"unknown", system.Result{Stdout: "no access"}, engine.LevelFail, "could not check"},
		{"error", system.Result{ExitCode: 1, Stderr: "policy error"}, engine.LevelFail, "could not check"},
		{"error with denial", system.Result{ExitCode: 1, Stdout: denied}, engine.LevelFail, "could not check"},
		{"unknown with diagnostic", system.Result{Stdout: "no access", Stderr: unknownSetting}, engine.LevelFail, "could not check"},
		{"unrecognised list", system.Result{Stdout: header + "    ???"}, engine.LevelFail, "sudo lists a rule for builder"},
		{"truncated", system.Result{Stdout: header}, engine.LevelFail, "could not check"},
		{"extra output", system.Result{Stdout: denied + "    (ALL) ALL"}, engine.LevelFail, "could not check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.On("/usr/bin/sudo -n -l -U builder", tc.result)
			s.Calls = nil
			f := verifyAgentSudo(t.Context(), e)
			if len(s.Calls) == 0 {
				t.Fatal("sudo was not called")
			}
			c := s.Calls[0]
			if c.String() != "/usr/bin/sudo -n -l -U builder" || c.User != "" || c.Timeout != 15*time.Second || !slices.Contains(c.Env, "LC_ALL=C.UTF-8") {
				t.Fatalf("sudo command: %+v", c)
			}
			if f.Level != tc.level || f.Flaky || !strings.Contains(f.Detail, tc.want) || strings.Contains(f.Detail, "private-argument") || strings.Contains(f.Detail, "env_reset") {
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
	if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "sudo gpasswd -d agent build, or edit the rule with sudo visudo -f /etc/sudoers or sudo visudo -f /etc/sudoers.d/10-shared or sudo visudo -f /etc/sudoers.d/20-team") || !strings.HasSuffix(f.Detail, "keelbox reboot testbox") || strings.Contains(f.Detail, "backup.old") || strings.Contains(f.Detail, "/other") {
		t.Errorf("rule files: %+v", f)
	}

	// gpasswd cannot remove a primary group, even when its name differs
	// from the account's. Without an answer from id, offer only the edit.
	s.AddFile("/etc/sudoers.d/10-shared", "%agent ALL=(root) /usr/bin/id\n", 0o440)
	checkEdit := func() {
		t.Helper()
		f := verifyAgentSudo(t.Context(), e)
		if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "sudo visudo -f /etc/sudoers.d/10-shared") || strings.Contains(f.Detail, "gpasswd") || strings.Contains(f.Detail, "reboot") {
			t.Errorf("primary group: %+v", f)
		}
	}
	checkEdit()
	s.AddFile("/etc/sudoers.d/10-shared", "%build ALL=(root) /usr/bin/id\n", 0o440)
	s.OK("id -gn agent", "build\n")
	checkEdit()
	s.Fail("id -gn agent")
	checkEdit()
}

func TestDoctorSudoNumericAndUnknownSubjects(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	s.gids["build"], s.groups["build"] = 1010, []string{"agent"}
	s.OK("/usr/bin/sudo -n", "User agent may run the following commands on testbox:\n    (root) /usr/bin/id\n")
	const path = "/etc/sudoers.d/50-team"
	const rule = " ALL=(root) /usr/bin/id\n"
	s.AddFile("/etc/sudoers.d/ignore", "# agent"+rule+"#comment, agent"+rule+"#1010"+rule+"%#9999"+rule, 0o440)
	for _, who := range []string{"%#1010", "#1002", "User_Alias TEAM = #1002\nTEAM"} {
		s.AddFile(path, who+rule, 0o440)
		f := verifyAgentSudo(t.Context(), e)
		if f.Level != engine.LevelFail || !strings.HasSuffix(f.Detail, "sudo visudo -f "+path) || strings.Contains(f.Detail, "/ignore") || strings.Contains(f.Detail, "gpasswd") {
			t.Errorf("%s: %+v", who, f)
		}
	}
	for _, who := range []string{"+builders", "%:builders"} {
		s.AddFile(path, who+rule, 0o440)
		f := verifyAgentSudo(t.Context(), e)
		if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "could not identify the file") ||
			!strings.Contains(f.Detail, "sudo grep -rnsE '=|^[@#]include' /etc/sudoers /etc/sudoers-rs /etc/sudoers.d") || !strings.Contains(f.Detail, "sudo visudo -f FILE") ||
			strings.Contains(f.Detail, "visudo -f /etc/sudoers") {
			t.Errorf("%s: %+v", who, f)
		}
	}
}

func TestDoctorSudoGroup(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	s.groups["sudo"] = append(s.groups["sudo"], "agent")
	fs := engine.Doctor(t.Context(), e, All())
	doctorRow(t, fs, "permissions", "agent-groups", engine.LevelFail, "agent is in the sudo group", "sudo gpasswd -d agent sudo")
	doctorRow(t, fs, "permissions", "agent-sudo", engine.LevelFail, "/etc/sudoers", "keelbox apply testbox", "keelbox reboot testbox")
	if f := verifyAgentSudo(t.Context(), e); strings.Contains(f.Detail, "visudo") || !strings.Contains(f.Detail, "gpasswd -d agent sudo") {
		t.Errorf("keep the shared sudo rule: %+v", f)
	}
	// Group membership alone fails, even if the group grants no rights.
	delete(s.Files, "/etc/sudoers")
	fs = engine.Doctor(t.Context(), e, All())
	if !engine.Failed(fs) {
		t.Fatal("sudo membership alone must fail doctor")
	}
	doctorRow(t, fs, "permissions", "agent-groups", engine.LevelFail, "gpasswd -d agent sudo")
	e.Adopt = true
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

func TestScheduledDoctorRetriesSudoTimeout(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	s.On("/usr/bin/sudo -n", system.Result{ExitCode: -1})
	for i := range 2 {
		fs := engine.Doctor(t.Context(), e, All())
		doctorRow(t, fs, "permissions", "agent-sudo", engine.LevelFail, "could not check")
		ts, err := doctorrun.Record(s, fs, time.Second, time.Now(), doctorrun.Options{Box: e.Cfg.Box})
		if err != nil || len(ts) != i || i == 1 && (ts[0].Check != "permissions/agent-sudo" || !ts[0].Failed) {
			t.Fatalf("after %d consecutive timeouts: %+v, %v", i+1, ts, err)
		}
	}
}

func TestApplyNeedsAdoptForUnmarkedAgentSudoers(t *testing.T) {
	for _, mode := range []string{"auto", "manual"} {
		t.Run(mode, func(t *testing.T) {
			s := newSim(t)
			e := applied(t, s, mode)
			s.AddFile(agentSudoers, "agent ALL=(ALL:ALL) NOPASSWD:ALL\n", 0o440)
			fs := engine.Doctor(t.Context(), e, All())
			doctorRow(t, fs, "permissions", "agent-sudo", engine.LevelFail, "sudo visudo -f "+agentSudoers)
			if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), "sudo visudo -f "+agentSudoers) || !s.has(agentSudoers) {
				t.Fatalf("changed local grant or missed fix: %v", err)
			}
			e.Adopt = true
			if _, err := engine.Apply(t.Context(), e, All()); err != nil || s.has(agentSudoers) {
				t.Fatalf("apply left the unmarked file or failed: %v", err)
			}
			doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelOK)
		})
	}
}

// These are the listings from stock Ubuntu 24.04 (sudo 1.9.15p5) and 26.04
// (sudo-rs 0.2.13 and sudo.ws 1.9.17p2). Only the host name has changed.
func TestUbuntuSudoListings(t *testing.T) {
	const denied = "User agent is not allowed to run sudo on acme.\n"
	const resolve = "sudo: unable to resolve host acme: Temporary failure in name resolution\n"
	const defaults = `    env_reset, mail_badpass, secure_path=/usr/local/sbin\:/usr/local/bin\:/usr/sbin\:/usr/bin\:/sbin\:/bin\:/snap/bin, use_pty

`
	const listing = "Matching Defaults entries for agent on acme:\n" + defaults + "User agent may run the following commands on acme:\n    (root) NOPASSWD: sha256:"
	const digest24 = "bc5945feb8bd26203ebfafea5ce1878bb2e32cb8fb50ab7ae395cfb1e1aaaef1"
	const digest26 = "3efccc187bafa75ff1e37d246270ab3e7aa559f242c7a52bf3ec2a1b5450bdbd"
	const diagnostic = "/etc/sudoers.d/zz-t:1:28: digest specifications are not supported\nagent ALL=(root) NOPASSWD: sha256:" + digest26 + " /usr/bin/bash\n                           ^~~~~~\n"
	const classic = "/usr/bin/sudo.ws"
	const plain = "/usr/bin/sudo"
	for _, release := range []string{"24.04", "26.04"} {
		t.Run(release, func(t *testing.T) {
			s := newSim(t)
			e := applied(t, s, "auto")
			bin, digest := plain, digest24
			if release == "26.04" {
				bin, digest = classic, digest26
				s.AddFile(classic, "", 0o755)
				s.AddFile("/usr/lib/cargo/bin/sudo", "", 0o755)
				s.Files[plain] = &system.FakeFile{Target: "/etc/alternatives/sudo"}
				s.Files["/etc/alternatives/sudo"] = &system.FakeFile{Target: "/usr/lib/cargo/bin/sudo"}
				s.Files["/usr/bin/sudo-rs"] = &system.FakeFile{Target: "../lib/cargo/bin/sudo"}
				s.OK(plain+" -n", denied)
			}
			s.On(bin+" -n", system.Result{Stdout: denied, Stderr: resolve})
			s.Calls = nil
			f := sudoPolicy(t.Context(), e, nil)
			want := []string{plain}
			if bin != plain {
				want = append(want, bin)
			}
			var got []string
			for _, c := range s.Calls {
				got = append(got, c.Name)
			}
			if f.Level != engine.LevelOK || !slices.Equal(got, want) {
				t.Fatalf("stock: %+v, calls %q", f, got)
			}

			s.AddFile("/etc/sudoers.d/zz-t", "agent ALL=(root) NOPASSWD: sha256:"+digest+" /usr/bin/bash\n", 0o440)
			if bin != plain {
				s.On(plain+" -n", system.Result{Stdout: denied, Stderr: diagnostic})
			}
			s.On(bin+" -n", system.Result{Stdout: listing + digest + " /usr/bin/bash\n", Stderr: resolve})
			f = verifyAgentSudo(t.Context(), e)
			if f.Level != engine.LevelFail || f.Flaky || !strings.Contains(f.Detail, strings.TrimPrefix(bin, "/usr/bin/")+" lists a rule for agent") ||
				!strings.Contains(f.Detail, "/usr/bin/bash") || !strings.Contains(f.Detail, "sudo visudo -f /etc/sudoers.d/zz-t") ||
				strings.Contains(f.Detail, "sha256") || strings.Contains(f.Detail, digest) || strings.Contains(f.Detail, "env_reset") || strings.Contains(f.Detail, "refuses") {
				t.Fatalf("digest rule: %+v", f)
			}
			if bin == plain {
				return
			}

			// With separate policies the denial from sudo-rs is silent.
			delete(s.Files, "/etc/sudoers.d/zz-t")
			e.Cfg.Users.Agent.Name = "agent2"
			s.AddFile("/etc/sudoers-rs", "root ALL=(ALL) ALL\n", 0o440)
			s.AddFile("/etc/sudoers", "agent2 ALL=(ALL) NOPASSWD: ALL\n", 0o440)
			s.OK(plain+" -n", "User agent2 is not allowed to run sudo on acme.\n")
			s.On(classic+" -n", system.Result{Stdout: "Matching Defaults entries for agent2 on acme:\n" + defaults + "User agent2 may run the following commands on acme:\n    (ALL) NOPASSWD: ALL\n", Stderr: resolve})
			f = verifyAgentSudo(t.Context(), e)
			if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "sudo.ws lists a rule for agent2") || !strings.HasSuffix(f.Detail, "sudo visudo -f /etc/sudoers") {
				t.Fatalf("separate sudoers-rs: %+v", f)
			}
		})
	}
}

func TestSudoRuleSyntax(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "manual")
	s.AddFile("/etc/sudoers-rs", "agent ALL=(root) /usr/bin/id\n", 0o440)
	const header = "User agent may run the following commands on acme:\n    "
	for _, tc := range []struct{ rule, command string }{
		{"(root) CWD=/tmp /usr/bin/make private-argument", "/usr/bin/make"},
		{"(root) TIMEOUT=5m NOPASSWD: ALL", "any command (ALL)"},
		{"sha256:abc /usr/bin/id private-argument", "/usr/bin/id"},
		{"(root) ^/usr/bin/.*$ /private-argument", ""},
		{"list", "list"},
		{"(root) UNKNOWN=private-argument /usr/bin/id", ""},
		{`(root) /usr/bin/id name\, /private-argument`, "/usr/bin/id"},
		{"(root) /usr/bin/id\n        /private-argument", "/usr/bin/id"},
	} {
		s.OK("/usr/bin/sudo -n", header+tc.rule+"\n")
		f := verifyAgentSudo(t.Context(), e)
		want := "sudo lists a rule for agent"
		if tc.command != "" {
			want += " covering " + tc.command
		}
		if f.Level != engine.LevelFail || f.Flaky || !strings.HasPrefix(f.Detail, want+". ") ||
			!strings.HasSuffix(f.Detail, "sudo visudo -f /etc/sudoers-rs") || strings.Contains(f.Detail, "private-argument") {
			t.Errorf("%s: %+v", tc.rule, f)
		}
	}
}

func TestSudoRequiresEveryAnswer(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "manual")
	const denied = "User agent is not allowed to run sudo on acme.\n"
	const allowed = "User agent may run the following commands on acme:\n    (root) /usr/bin/id\n"
	const resolve = "sudo: unable to resolve host acme: Temporary failure in name resolution\n"
	const diag = "/etc/sudoers-rs:2:10: syntax error\nprivate-argument\n"
	const plain, classic, rust, cargo = "/usr/bin/sudo", "/usr/bin/sudo.ws", "/usr/bin/sudo-rs", "/usr/lib/cargo/bin/sudo"
	check := func(level engine.Level, flaky bool, want ...string) {
		t.Helper()
		f := sudoPolicy(t.Context(), e, nil)
		if f.Level != level || f.Flaky != flaky || strings.Contains(f.Detail, "private-argument") || level == engine.LevelFail && strings.Contains(f.Detail, "refuses") {
			t.Errorf("want %s, flaky %t: %+v", level, flaky, f)
		}
		for _, w := range want {
			if !strings.Contains(f.Detail, w) {
				t.Errorf("missing %q: %+v", w, f)
			}
		}
	}

	delete(s.Files, plain)
	check(engine.LevelFail, false, "could not check", "keelbox doctor testbox")
	s.AddFile(cargo, "", 0o755)
	s.OK(cargo+" -n", allowed)
	check(engine.LevelFail, false, cargo+" lists a rule")
	s.AddFile(rust, "", 0o755)
	s.OK(cargo+" -n", denied)
	s.OK(rust+" -n", allowed)
	check(engine.LevelFail, false, rust+" lists a rule")
	s.On(rust+" -n", system.Result{Stdout: denied, Stderr: resolve + diag})
	check(engine.LevelWarn, false, "every sudo doctor checked refuses the agent", rust+" skips a line at /etc/sudoers-rs:2", "sudo visudo -c")
	s.Files["/usr/bin/visudo-rs"] = &system.FakeFile{Target: "../lib/cargo/bin/visudo"}
	check(engine.LevelWarn, false, "sudo visudo -c")
	s.AddFile("/usr/lib/cargo/bin/visudo", "", 0o644)
	check(engine.LevelWarn, false, "sudo visudo -c")
	s.AddFile("/usr/lib/cargo/bin/visudo", "", 0o755)
	s.On(rust+" -n", system.Result{Stdout: denied, Stderr: resolve + "private-argument\n"})
	check(engine.LevelWarn, false, rust+" printed a message", "sudo visudo-rs -c")
	s.OK(rust+" -n", denied)
	s.OK(cargo+" -n", "unexpected answer")
	check(engine.LevelFail, false, cargo+" -l output", "sudo visudo-rs -c")
	s.OK(cargo+" -n", denied)
	s.Files[classic] = &system.FakeFile{Target: classic}
	check(engine.LevelFail, false, "could not check", classic, "sudo visudo.ws -c")
	s.Files[classic] = &system.FakeFile{Target: "/home/agent/sudo"}
	s.Calls = nil
	check(engine.LevelFail, false, "could not check", classic)
	if s.Ran(classic + " -n") {
		t.Error("followed a link into the agent's home as root")
	}
	s.AddFile(classic, "", 0o755)
	s.On(classic+" -n", system.Result{Stdout: denied, Stderr: diag})
	check(engine.LevelWarn, false, classic+" skips a line", "then sudo visudo.ws -c")
	s.On(classic+" -n", system.Result{Stdout: denied, Stderr: "private-argument\n"})
	check(engine.LevelWarn, false, classic+" printed a message", "then sudo visudo.ws -c")
	s.OK(classic+" -n", "unexpected answer")
	check(engine.LevelFail, false, "could not check", classic, "then sudo visudo.ws -c")
	s.On(classic+" -n", system.Result{ExitCode: -1})
	check(engine.LevelFail, true, "could not check", classic, "then sudo visudo.ws -c")
	s.OnFunc(classic+" -n", func(system.Cmd) (system.Result, error) {
		return system.Result{}, context.DeadlineExceeded
	})
	check(engine.LevelFail, true, "could not check", classic)
	s.OK(rust+" -n", "unexpected answer")
	check(engine.LevelFail, false, "could not check", classic, rust, "sudo visudo.ws -c", "sudo visudo-rs -c")
	s.AddFile(plain, "", 0o755)
	s.OK(plain+" -n", allowed)
	s.OK(cargo+" -n", allowed)
	s.Calls = nil
	check(engine.LevelFail, false, "sudo lists a rule", classic, rust, cargo+" lists a rule", "sudo visudo -f")
	for _, bin := range []string{plain, classic, rust, cargo} {
		if !s.Ran(bin + " -n -l -U agent") {
			t.Errorf("missed %s after a grant", bin)
		}
	}

	// Two hard links also name one file.
	s.Files[classic], s.Files[rust], s.Files[cargo] = s.Files[plain], s.Files[plain], s.Files[plain]
	s.Calls = nil
	s.OK(plain+" -n", denied)
	check(engine.LevelOK, false)
	if len(s.Calls) != 1 {
		t.Errorf("duplicate commands: %+v", s.Calls)
	}
}
