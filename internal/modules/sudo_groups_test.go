package modules

import (
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

const agentGroupPS = "ps -ww -u agent -o supgid"

func TestApplyRemovesMembershipButRunningProcessesKeepIt(t *testing.T) {
	for _, mode := range []string{"auto", "manual"} {
		t.Run(mode, func(t *testing.T) {
			s := newSim(t)
			e := applied(t, s, mode)
			// Neither group needs a sudoers rule for the check to apply.
			delete(s.Files, "/etc/sudoers")
			for _, g := range []string{"sudo", "docker"} {
				s.groups[g] = append(s.groups[g], "agent")
			}
			s.OK(agentGroupPS, "SUPGID\n27,1002\n1002,990\n27,1002\n")
			if f := verifyAgentSudo(t.Context(), e); f.Level != engine.LevelOK {
				t.Fatalf("the process and account memberships still agree: %+v", f)
			}
			s.Calls = nil
			if _, err := engine.Apply(t.Context(), e, All()); err != nil {
				t.Fatal(err)
			}
			for _, g := range []string{"sudo", "docker"} {
				if !s.Ran("gpasswd -d agent "+g) || contains(s.userGroups("agent"), g) {
					t.Fatalf("apply did not remove %s", g)
				}
			}
			for _, fs := range [][]engine.Finding{AfterApplyChecks(t.Context(), e), engine.Doctor(t.Context(), e, All())} {
				doctorRow(t, fs, "permissions", "agent-sudo", engine.LevelFail, "docker, sudo", "keelbox reboot testbox")
			}
			s.OK(agentGroupPS, "SUPGID\n1002\n")
			doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelOK)
		})
	}
}

func TestDoctorRetainedSudoersGroups(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "manual")
	const policy = "/etc/sudoers.d/50-team"
	s.gids["build"], s.groups["build"] = 1010, []string{"agent"}
	s.AddFile(policy, "admin, %build ALL=(root) /usr/bin/id\n", 0o440)
	s.OK(agentGroupPS, "SUPGID\n1002\n1010,1002\n")
	if _, err := s.Run(t.Context(), system.C("gpasswd", "-d", "agent", "build")); err != nil {
		t.Fatal(err)
	}
	for _, fs := range [][]engine.Finding{engine.Doctor(t.Context(), e, All()), AfterApplyChecks(t.Context(), e)} {
		doctorRow(t, fs, "permissions", "agent-sudo", engine.LevelFail, "build", "keelbox reboot testbox")
	}
	delete(s.Files, policy)
	s.AddFile("/etc/sudoers-rs", "User_Alias TEAM = admin, \\\n   %build\nTEAM ALL=(root) /usr/bin/id\n", 0o440)
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelFail, "build")
	s.OK(agentGroupPS, "SUPGID\n1002\n")
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelOK)
}

func TestDoctorIgnoresUnrelatedProcessGroups(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	e.Cfg = testConfig(t, "runtime:\n  docker: false\n")
	s.gids["build"], s.groups["build"] = 1010, nil
	s.AddFile("/etc/sudoers", "# %build ALL=(root) ALL\n%docker ALL=(root) ALL\nadmin ALL=(%build) /usr/bin/id\n", 0o440)
	s.AddFile("/etc/sudoers.d/backup.old", "%build ALL=(root) ALL\n", 0o440)
	s.AddFile("/etc/sudoers.d/backup~", "%build ALL=(root) ALL\n", 0o440)
	s.OK(agentGroupPS, "SUPGID\n-\n1002,990,1010,100027,200000\n")
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelOK)
	s.groups["docker"] = []string{"agent"}
	if _, err := engine.Apply(t.Context(), e, All()); err != nil || !contains(s.userGroups("agent"), "docker") {
		t.Fatalf("unmanaged Docker membership changed or apply failed: %v", err)
	}
	e.Cfg = testConfig(t, permissionsYAML("full"))
	s.Calls = nil
	s.OK(agentGroupPS, "SUPGID\n27\n")
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelWarn, "full")
	AfterApplyChecks(t.Context(), e)
	if s.Ran(agentGroupPS) {
		t.Fatal("checked process groups in full mode")
	}
}

func TestDoctorProcessGroupAnswers(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	e.Cfg.Users.Agent.Name = "builder"
	const ps = "ps -ww -u builder -o supgid"
	s.OK("/usr/bin/sudo -n", "User builder is not allowed to run sudo on acme.\n")
	s.OK("id -G builder", "1002\n")
	for _, tc := range []struct {
		name string
		ps   system.Result
		want engine.Level
	}{
		{"idle", system.Result{ExitCode: 1, Stdout: "SUPGID\n"}, engine.LevelOK},
		{"no groups", system.Result{Stdout: "SUPGID\n-\n"}, engine.LevelOK},
		{"cannot start", system.Result{ExitCode: -1}, engine.LevelWarn},
		{"failed", system.Result{ExitCode: 1, Stderr: "private-argument"}, engine.LevelWarn},
		{"empty", system.Result{}, engine.LevelWarn},
		{"unreadable", system.Result{Stdout: "SUPGID\nprivate-argument\n"}, engine.LevelWarn},
		{"partial", system.Result{Stdout: "SUPGID\nprivate-argument\n27\n"}, engine.LevelFail},
		{"interrupted", system.Result{ExitCode: -1, Stdout: "SUPGID\n27\n", Stderr: "private-argument"}, engine.LevelFail},
	} {
		s.On(ps, tc.ps)
		f := verifyAgentSudo(t.Context(), e)
		if f.Level != tc.want || strings.Contains(f.Detail, "private-argument") || tc.want != engine.LevelOK && !strings.Contains(f.Detail, "could not check the groups") {
			t.Errorf("%s: %+v", tc.name, f)
		}
	}
	s.OK(ps, "SUPGID\n27\n")
	s.On("/usr/bin/sudo -n", system.Result{ExitCode: -1})
	f := verifyAgentSudo(t.Context(), e)
	if f.Level != engine.LevelFail || f.Flaky || !strings.Contains(f.Detail, "sudo -l failed") || !strings.HasSuffix(f.Detail, "keelbox reboot testbox") {
		t.Errorf("the retained group must still alert immediately: %+v", f)
	}
	s.OK("/usr/bin/sudo -n", "User builder may run the following commands on acme:\n    (root) /usr/bin/id\n")
	s.Fail(ps)
	f = verifyAgentSudo(t.Context(), e)
	if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "/usr/bin/id") || !strings.Contains(f.Detail, "could not check the groups") {
		t.Errorf("a process warning must preserve a listed grant: %+v", f)
	}
}

func TestDoctorCannotCompareProcessGroups(t *testing.T) {
	for _, cmd := range []string{"id -G agent", "getent group"} {
		t.Run(cmd, func(t *testing.T) {
			s := newSim(t)
			e := applied(t, s, "auto")
			s.OK(agentGroupPS, "SUPGID\n27\n")
			s.Fail(cmd)
			doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelWarn, "running processes", "keelbox doctor testbox")
		})
	}
}
