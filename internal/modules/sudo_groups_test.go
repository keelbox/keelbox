package modules

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

const agentGroupPS = "ps -ww -u agent -o cgroup:128,supgid"

func groupRows(groups ...string) string {
	out := "CGROUP         SUPGID\n"
	for _, g := range groups {
		out += "0::/user.slice   " + g + "\n"
	}
	return out
}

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
			s.OK(agentGroupPS, groupRows("27,1002", "1002,990", "27,1002"))
			if f := verifyAgentSudo(t.Context(), e); f.Level != engine.LevelOK {
				t.Fatalf("the process and account memberships still agree: %+v", f)
			}
			s.Calls = nil
			e.Adopt = true
			if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), "keelbox reboot testbox") {
				t.Fatalf("did not stop for retained groups: %v", err)
			}
			for _, g := range []string{"sudo", "docker"} {
				if !s.Ran("gpasswd -d agent "+g) || contains(s.userGroups("agent"), g) {
					t.Fatalf("apply did not remove %s", g)
				}
			}
			for _, fs := range [][]engine.Finding{AfterApplyChecks(t.Context(), e), engine.Doctor(t.Context(), e, All())} {
				doctorRow(t, fs, "permissions", "agent-sudo", engine.LevelFail, "docker, sudo", "keelbox reboot testbox")
			}
			s.OK(agentGroupPS, groupRows("1002"))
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
	s.OK(agentGroupPS, groupRows("1002", "1010,1002"))
	if _, err := s.Run(t.Context(), system.C("gpasswd", "-d", "agent", "build")); err != nil {
		t.Fatal(err)
	}
	for _, fs := range [][]engine.Finding{engine.Doctor(t.Context(), e, All()), AfterApplyChecks(t.Context(), e)} {
		doctorRow(t, fs, "permissions", "agent-sudo", engine.LevelFail, "build", "keelbox reboot testbox")
	}
	delete(s.Files, policy)
	s.AddFile("/etc/sudoers-rs", "User_Alias TEAM = admin, \\\n   %build\nTEAM ALL=(root) /usr/bin/id\n", 0o440)
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelFail, "build")
	s.OK(agentGroupPS, groupRows("1002"))
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelOK)
}

func TestDoctorSudoersGroupForms(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	s.gids["build"], s.groups["build"] = 1010, nil
	s.OK(agentGroupPS, groupRows("1010"))
	for _, rule := range []string{
		"User_Alias A = admin, %build : B = root\nA ALL=(root) ALL",
		"User_Alias A = admin : B = %build\nB ALL=(root) ALL",
		`"%build" ALL=(root) ALL`,
		"%#1010 ALL=(root) ALL",
		"User_Alias A = admin, %#1010\nA ALL=(root) ALL",
	} {
		s.AddFile("/etc/sudoers", rule+"\n", 0o440)
		f := verifyAgentSudo(t.Context(), e)
		if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "hold the group build, which the account does not have") {
			t.Errorf("%s: %+v", rule, f)
		}
	}
	// A numeric rule can still match after the group entry has gone.
	delete(s.groups, "build")
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelFail, "1010")
}

func TestDoctorUnreadableSudoers(t *testing.T) {
	for _, path := range []string{"/etc/sudoers", "/etc/sudoers-rs", "/etc/sudoers.d", "/etc/sudoers.d/50-team"} {
		s := newSim(t)
		e := applied(t, s, "auto")
		s.OK(agentGroupPS, groupRows("1010"))
		s.Files[path] = &system.FakeFile{Target: path}
		f := verifyAgentSudo(t.Context(), e)
		if f.Level != engine.LevelWarn || !f.Flaky || !strings.Contains(f.Detail, "could not read "+path) ||
			!strings.Contains(f.Detail, "keelbox ssh testbox --admin, then sudo namei -l "+path) || strings.Contains(f.Detail, "Retry") || strings.Contains(f.Detail, "running processes") {
			t.Errorf("unreadable %s: %+v", path, f)
		}
	}
}

type unreadablePolicy struct {
	system.Executor
	path string
}

func (x unreadablePolicy) ReadFile(path string) ([]byte, error) {
	if path == x.path {
		return nil, fs.ErrPermission
	}
	return x.Executor.ReadFile(path)
}

func TestDoctorSudoersFileTypes(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	const path = "/etc/sudoers.d/50-team"
	e.X = unreadablePolicy{e.X, path}
	s.Files["/etc/team"] = &system.FakeFile{Dir: true}
	for _, entry := range []*system.FakeFile{{Dir: true}, {Target: "/etc/team"}, {Special: true}} {
		s.Files[path] = entry
		if f := verifyAgentSudo(t.Context(), e); f.Level != engine.LevelOK {
			t.Errorf("non-regular entry %+v: %+v", entry, f)
		}
	}
	s.AddFile("/etc/team", "", 0o440)
	s.Files[path] = &system.FakeFile{Target: "/etc/team"}
	f := verifyAgentSudo(t.Context(), e)
	if f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "sudo namei -l "+path) || strings.Contains(f.Detail, "Retry") {
		t.Errorf("unreadable regular file: %+v", f)
	}
	s.Fail(agentGroupPS)
	f = verifyAgentSudo(t.Context(), e)
	if f.Level != engine.LevelWarn || !strings.Contains(f.Detail, path) || !strings.Contains(f.Detail, "Retry with keelbox doctor testbox") {
		t.Errorf("both checks incomplete: %+v", f)
	}
}

func TestDoctorIgnoresUnrelatedProcessGroups(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	e.Cfg = testConfig(t, "runtime:\n  docker: false\n")
	s.gids["build"], s.groups["build"] = 1010, nil
	s.AddFile("/etc/sudoers", "# %build ALL=(root) ALL\nadmin ALL=(%build) /usr/bin/id\nUser_Alias A = admin # comment, %build\n@include /etc/team.sudoers\n", 0o440)
	s.AddFile("/etc/team.sudoers", "%build ALL=(root) ALL\n", 0o440)
	s.AddFile("/etc/sudoers.d/backup.old", "%build ALL=(root) ALL\n", 0o440)
	s.AddFile("/etc/sudoers.d/backup~", "%build ALL=(root) ALL\n", 0o440)
	s.gids["bad@group"], s.groups["bad@group"] = 1011, nil
	s.AddFile("/etc/sudoers.d/other", "%bad@group ALL=(root) ALL\n", 0o440)
	s.OK(agentGroupPS, groupRows("-", "1002,1010,1011,100027,200000"))
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelOK)
	s.OK(agentGroupPS, groupRows("1002,990"))
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelFail, "docker", "keelbox reboot testbox")
	s.groups["docker"] = []string{"agent"}
	if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), "gpasswd -d agent docker") || !contains(s.userGroups("agent"), "docker") {
		t.Fatalf("unmanaged Docker membership changed or missed: %v", err)
	}
	e.Cfg = testConfig(t, permissionsYAML("full"))
	s.Calls = nil
	s.OK(agentGroupPS, groupRows("27"))
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "permissions", "agent-sudo", engine.LevelWarn, "full")
	AfterApplyChecks(t.Context(), e)
	if s.Ran(agentGroupPS) {
		t.Fatal("checked process groups in full mode")
	}
}

func TestDoctorSystemDockerCgroups(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "manual")
	id := strings.Repeat("a1", 32)
	scope := "/system.slice/docker-" + id + ".scope"
	dir := "/docker/" + id
	for _, path := range []string{scope, dir, scope + "/init.scope", dir + "/child"} {
		s.OK(agentGroupPS, groupRows("1002")+"0::"+path+" 27,123\n")
		if f := verifyAgentSudo(t.Context(), e); f.Level != engine.LevelOK {
			t.Errorf("system Docker %s: %+v", path, f)
		}
	}
	for _, path := range []string{
		"/user.slice/user-1002.slice/user@1002.service/app.slice/docker-" + id + ".scope",
		"/user.slice" + dir, "/user.slice" + scope, "/user.slice/my job", "/system.slice/job.service" + dir,
		scope + "-other", dir + "f", "/system.slice/docker-abc.scope",
	} {
		s.OK(agentGroupPS, groupRows()+"0::"+scope+" 990\n0::"+path+" 1002,100027,100028,100029,27\n")
		f := verifyAgentSudo(t.Context(), e)
		if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "group sudo") || strings.Contains(f.Detail, "docker") {
			t.Errorf("host process %s: %+v", path, f)
		}
	}
}

func TestDoctorProcessGroupAnswers(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	e.Cfg.Users.Agent.Name = "builder"
	const ps = "ps -ww -u builder -o cgroup:128,supgid"
	s.OK("/usr/bin/sudo -n", "User builder is not allowed to run sudo on acme.\n")
	s.OK("id -G builder", "1002\n")
	for _, tc := range []struct {
		name string
		ps   system.Result
		want engine.Level
	}{
		{"idle", system.Result{ExitCode: 1, Stdout: groupRows()}, engine.LevelOK},
		{"no groups", system.Result{Stdout: groupRows("-")}, engine.LevelOK},
		{"cannot start", system.Result{ExitCode: -1}, engine.LevelWarn},
		{"failed", system.Result{ExitCode: 1, Stderr: "private-argument"}, engine.LevelWarn},
		{"empty", system.Result{}, engine.LevelWarn},
		{"heading only", system.Result{Stdout: groupRows()}, engine.LevelWarn},
		{"missing column", system.Result{Stdout: groupRows() + "0::/user.slice\n"}, engine.LevelWarn},
		{"unreadable cgroup", system.Result{Stdout: groupRows() + "? -\n"}, engine.LevelWarn},
		{"error only", system.Result{ExitCode: -1, Stdout: groupRows("-")}, engine.LevelWarn},
		{"stderr only", system.Result{Stdout: groupRows("-"), Stderr: "private-argument"}, engine.LevelWarn},
		{"idle with stderr", system.Result{ExitCode: 1, Stdout: groupRows(), Stderr: "private-argument"}, engine.LevelWarn},
		{"exit 1 with rows", system.Result{ExitCode: 1, Stdout: groupRows("27")}, engine.LevelFail},
		{"unreadable", system.Result{Stdout: groupRows("private-argument")}, engine.LevelWarn},
		{"partial", system.Result{Stdout: groupRows("private-argument", "27")}, engine.LevelFail},
		{"interrupted", system.Result{ExitCode: -1, Stdout: groupRows("27"), Stderr: "private-argument"}, engine.LevelFail},
	} {
		s.On(ps, tc.ps)
		f := verifyAgentSudo(t.Context(), e)
		if f.Level != tc.want || f.Flaky != (tc.want == engine.LevelWarn) || strings.Contains(f.Detail, "private-argument") || tc.want != engine.LevelOK && !strings.Contains(f.Detail, "could not check the groups") {
			t.Errorf("%s: %+v", tc.name, f)
		}
	}
	s.OK(ps, groupRows("27"))
	s.On("/usr/bin/sudo -n", system.Result{ExitCode: -1})
	f := verifyAgentSudo(t.Context(), e)
	if f.Level != engine.LevelFail || f.Flaky || !strings.Contains(f.Detail, "sudo -l failed") ||
		!strings.Contains(f.Detail, "Group=") || !strings.Contains(f.Detail, "SupplementaryGroups=") || !strings.Contains(f.Detail, "User=builder") || !strings.HasSuffix(f.Detail, "keelbox reboot testbox") {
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
	for _, tc := range []struct {
		cmd    string
		result system.Result
	}{
		{"id -G agent", system.Result{ExitCode: 1}},
		{"id -G agent", system.Result{}},
		{"id -G agent", system.Result{Stdout: "1002 invalid"}},
		{"getent group", system.Result{ExitCode: 1}},
		{"getent group", system.Result{}},
		{"getent group", system.Result{Stdout: "agent:x:1002:\nmalformed\n"}},
	} {
		s := newSim(t)
		e := applied(t, s, "auto")
		s.OK(agentGroupPS, groupRows("27"))
		s.On(tc.cmd, tc.result)
		f := verifyAgentSudo(t.Context(), e)
		if f.Level != engine.LevelWarn || !f.Flaky || !strings.Contains(f.Detail, "running processes") || !strings.HasSuffix(f.Detail, "keelbox doctor testbox") {
			t.Errorf("%s %+v: %+v", tc.cmd, tc.result, f)
		}
	}
}

func TestContainerUIDOverlap(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	s.groups["root"] = nil
	s.gids["root"] = 0
	id := strings.Repeat("a", 64)
	for _, path := range []string{
		"/kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod123.slice/cri-containerd-" + id + ".scope",
		"/kubepods/burstable/pod123/" + id,
		"/system.slice/k3s.service/kubepods/besteffort/pod123/" + id,
		"/system.slice/cri-containerd-" + id + ".scope",
		"/system.slice/containerd.service/k8s.io/" + id,
		"/containerd/" + id,
		"/machine.slice/libpod-" + id + ".scope",
		"/system.slice/libpod-" + id + ".scope",
	} {
		s.OK(agentGroupPS, groupRows("1002")+"0::"+path+" 0,1002\n")
		if _, err := engine.Apply(t.Context(), e, All()); err != nil {
			t.Errorf("%s: %v", path, err)
		}
		s.OK(agentGroupPS, groupRows()+"0::/user.slice"+path+" 0,1002\n")
		if f := verifyAgentSudo(t.Context(), e); f.Level != engine.LevelFail {
			t.Errorf("ignored user slice: %s", path)
		}
	}
}
