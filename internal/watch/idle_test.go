package watch

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
)

func TestIdleWindow(t *testing.T) {
	const policy = "012345abcdef 4 1"
	var st State
	for _, step := range []struct {
		minute       int
		policy, boot string
		quiet, want  bool
	}{
		{0, policy, "a", true, false},
		{2, policy, "a", true, false},
		{4, policy, "a", false, false},
		{6, policy, "a", true, false},
		{8, policy, "b", true, false},
		{10, policy, "b", true, false},
		{16, policy, "b", true, false},
		{18, policy + "2", "b", true, false},
		{20, policy + "2", "b", true, false},
		{22, policy + "2", "b", true, true},
		{24, "", "b", true, false},
		{26, policy, "b", true, false},
		{28, policy, "", true, false},
		{30, "012345abcdef -1 1", "b", true, false},
	} {
		busy := ""
		if !step.quiet {
			busy = "in use"
		}
		if got := st.idleDue(step.policy, step.boot, night.Add(time.Duration(step.minute)*time.Minute), busy); got != step.want {
			t.Errorf("minute %d: due %v", step.minute, got)
		}
	}
}

func TestVMIdleNeedsMatchingBootMark(t *testing.T) {
	_, x := env(t, "")
	x.AddFile(idlePath, "012345abcdef 30 2", 0600)
	for _, id := range []string{"", "123456abcdef", "012345abcdef"} {
		x.AddFile(vmMark, id+"\n", 0644)
		if (idlePolicy(x) != "") != (id == "012345abcdef") {
			t.Fatalf("mark %q", id)
		}
	}
}

const (
	idlePS    = "ps -eo pid=,ppid=,uid=,ruid=,cgroup:48=,comm="
	paneShell = "4 3 1001 1001 0::/user.slice/user-1001.slice/user@1001.service bash"
	idleProcs = `1 0 0 0 0::/init.scope systemd
2 0 0 0 - kthreadd
11 2 0 0 - kworker/0:0
12 1 0 0 0::/user.slice/user-1001.slice/user@1001.service (sd-pam)
3 1 1001 1001 0::/user.slice/user-1001.slice/user@1001.service tmux: server
5 1 1001 1001 0::/user.slice/user-1001.slice/user@1001.service rootlesskit
6 5 1001 1001 0::/user.slice/user-1001.slice/user@1001.service exe
7 5 1001 1001 0::/user.slice/user-1001.slice/user@1001.service slirp4netns
8 6 1001 1001 0::/user.slice/user-1001.slice/user@1001.service dockerd
9 8 1001 1001 0::/user.slice/user-1001.slice/user@1001.service containerd
10 1 0 0 0::/system.slice/other.service worker
` + paneShell
)

func idleBox(t *testing.T, extra string) *box {
	t.Helper()
	b := newBox(t, extra)
	b.AddUser(b.e.Cfg.Users.Admin.Name, 1000)
	b.AddFile(vmMark, "012345abcdef", 0644)
	b.AddFile(idlePath, "012345abcdef 2 1", 0600)
	b.AddFile("/proc/sys/kernel/random/boot_id", "boot", 0444)
	b.AddFile("/sys/fs/cgroup/user.slice/user-1001.slice/cpu.stat", "usage_usec 100", 0444)
	b.OK("nproc", "2")
	b.OK("loginctl list-sessions", "")
	b.OK("journalctl ", "")
	b.OK("systemctl show -p ActiveState --value ", "inactive")
	b.OK("lslocks ", "")
	b.OK("docker --host", "")
	b.OK("(as agent) docker --host", "")
	b.OK("(as agent) tmux list-panes", "4 1600000000")
	b.OK("(as agent) tmux list-clients", "")
	b.OK("(as agent) tmux list-windows", "")
	b.OK("(as agent) find ", "")
	b.OK(idlePS, idleProcs)
	b.OK("readlink /proc/6/exe", "/usr/bin/rootlesskit")
	return b
}

func TestVMIdleChecks(t *testing.T) {
	b := idleBox(t, "")
	usage := &snapshot.AgentUsage{CPUs: 2}
	quiet := func() bool {
		return vmActivity(t.Context(), b.e, Observed{TmuxUp: true}, usage, night.Add(-2*time.Minute), night) == ""
	}
	if !quiet() {
		t.Fatal("an empty detached shell should allow shutdown")
	}
	b.OK("readlink /proc/6/exe", "/home/agent/exe")
	if quiet() {
		t.Fatal("wrong executable")
	}
	b.Fail("readlink /proc/6/exe")
	if quiet() {
		t.Fatal("unverified executable")
	}
	b.OK(idlePS, paneShell)
	b.OK("(as agent) tmux list-panes", "4 "+strconv.FormatInt(night.Add(-time.Minute).Unix(), 10))
	if quiet() {
		t.Fatal("recent output")
	}
	b.OK("(as agent) tmux list-panes", "4 "+strconv.FormatInt(night.Add(-3*time.Minute).Unix(), 10))
	if !quiet() {
		t.Fatal("output before the previous sample should not add five minutes")
	}
	usage.CPUPercent = 25
	if quiet() {
		t.Fatal("busy CPU")
	}
	usage.CPUPercent = 0
	b.OK(idlePS, paneShell+"\n5 4 1001 1001 0::/ codex")
	if quiet() {
		t.Fatal("agent waiting for a reply")
	}
	b.OK(idlePS, paneShell+"\n6 1 1001 1001 0::/ bash")
	if quiet() {
		t.Fatal("background shell")
	}
	b.OK(idlePS, paneShell)
	b.OK("(as agent) docker --host", "a12345")
	if quiet() {
		t.Fatal("container is running")
	}
	b.OK("(as agent) docker --host", "")
	if !quiet() {
		t.Fatal("idle again")
	}
	b.OK("(as agent) tmux list-clients", "/dev/pts/1")
	if quiet() {
		t.Fatal("attached tmux client")
	}
	b.OK("(as agent) tmux list-clients", "")
	b.OK("loginctl list-sessions", "5 1000 admin")
	b.OK("loginctl show-session", "user")
	if quiet() {
		t.Fatal("quiet SSH session")
	}
	b.Fail("loginctl list-sessions")
	if quiet() {
		t.Fatal("unknown login state")
	}
}

func TestVMIdleProcessOwnership(t *testing.T) {
	b := idleBox(t, "")
	check := func(want string) {
		t.Helper()
		got := vmProcessActivity(t.Context(), b.e, map[string]bool{"4": true})
		if !strings.Contains(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	for _, tc := range []struct{ row, want string }{
		{"11 4 0 0 0::/ sudo", "sudo (PID 11)"},
		{"12 4 2000 2000 0::/system.slice/job.service worker", "worker (PID 12)"},
		{"13 4 1001 1001 0::/ gpg-agent", "gpg-agent (PID 13)"},
		{"14 1 0 1001 0::/ setuid", "setuid (PID 14)"},
		{"15 1 0 0 0::/user.slice/user-1000.slice/session-3.scope job", "job (PID 15)"},
		{"16 1 0 0 0::/user.slice/user-1001.slice/user@1001.service job", "job (PID 16)"},
		{"17 1 1000 0 0::/ worker", "worker (PID 17)"},
		{"18 1 1000", "unknown process"},
		{"19 ? 0 0 0::/ worker", "unknown process"},
	} {
		b.OK(idlePS, tc.row+"\n"+paneShell)
		check(tc.want)
	}
	b.OK(idlePS, "3 1 1001 1001 0::/ tmux: server")
	check("shell unavailable")
	b.OK(idlePS, "4 3 1001 1001 - bash")
	check("groups unavailable")
	b.Fail(idlePS)
	check("process list unavailable")
}

func TestIdleChecksExistingDockerWhenUnmanaged(t *testing.T) {
	b := idleBox(t, "runtime: {docker: false}\n")
	b.OK(idlePS, paneShell)
	check := func(want string) {
		t.Helper()
		got := vmActivity(t.Context(), b.e, Observed{TmuxUp: true}, &snapshot.AgentUsage{CPUs: 2}, night.Add(-2*time.Minute), night)
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	check("")
	b.AddFile("/run/docker.sock", "", 0660)
	b.OK("docker --host", "running")
	check("a container is running")
	b.Fail("docker --host")
	check("Docker status unavailable")
	b.OK("docker --host", "")
	check("")
	b.AddFile("/run/user/1001/docker.sock", "", 0600)
	b.OK("(as agent) docker --host", "running")
	check("a container is running")
}

func TestIdleStatus(t *testing.T) {
	_, x := env(t, "")
	id := "012345abcdef"
	x.AddFile(vmMark, id, 0644)
	x.AddFile("/proc/sys/kernel/random/boot_id", "boot", 0444)
	check := func(want string) {
		t.Helper()
		if got, err := VMIdleStatus(x, id); err != nil || !strings.Contains(got, want) {
			t.Fatalf("got %q %v, want %s", got, err, want)
		}
	}
	check("off")
	if _, err := VMIdleStatus(x, "112345abcdef"); err == nil {
		t.Fatal("wrong guest")
	}
	policy := id + " 10 123"
	x.AddFile(idlePath, policy, 0600)
	check("first watch")
	var st State
	for i, reason := range []string{"a login is open", "", ""} {
		st.idleDue(policy, "boot", night.Add(time.Duration(2*i)*time.Minute), reason)
		if err := writeState(x, st); err != nil {
			t.Fatal(err)
		}
		check([]string{"a login is open", "quiet for 0 minutes", "quiet for 2 minutes"}[i])
	}
	x.AddFile(idlePath, policy+"4", 0600)
	check("first watch")
}

const idleOff = "systemd-run --quiet --no-block --property=After=keelbox-watch.service systemctl poweroff"

func TestWatchOnlyPowersOffAfterQuietSamples(t *testing.T) {
	b := idleBox(t, "")
	b.OK(idleOff, "")
	// A container seen only by the final check must reset the interval
	// just as one seen on the first check does.
	for i := range 6 {
		calls := 0
		b.OnFunc("(as agent) docker --host", func(system.Cmd) (system.Result, error) {
			calls++
			if i == 1 || i == 3 && calls == 2 {
				return system.Result{Stdout: "running"}, nil
			}
			return system.Result{}, nil
		})
		if err := Run(t.Context(), b.e, nil, night.Add(time.Duration(i)*2*time.Minute), nil); err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			st, _ := ReadState(b.Fake)
			if st.Idle == nil || st.Idle.Busy != "a container is running" || !st.Idle.Since.IsZero() {
				t.Errorf("final check did not reset the interval: %+v", st.Idle)
			}
		}
		if b.Ran(idleOff) != (i == 5) {
			st, _ := ReadState(b.Fake)
			t.Fatalf("sample %d: idle %+v", i, st.Idle)
		}
	}
	if r := records(t, b, logbook.KindPower); len(r) != 1 || r[0].Changes[0].Step != "idle-shutdown" || !strings.Contains(r[0].Changes[0].Detail, "2 minutes") {
		t.Errorf("idle shutdown logbook: %+v", r)
	}
}

func TestIdleShortLoginsBetweenChecks(t *testing.T) {
	b := idleBox(t, "")
	b.AddFile(idlePath, "012345abcdef 6 1", 0600)
	b.OK(idleOff, "")
	// Each SSH command ends before the next sample. Only logind saw it.
	for i := range 5 {
		now := night.Add(time.Duration(i) * 2 * time.Minute)
		b.OnFunc("journalctl ", func(c system.Cmd) (system.Result, error) {
			if !strings.Contains(c.String(), "_SYSTEMD_UNIT=systemd-logind.service") || !strings.Contains(c.String(), "MESSAGE_ID=8d45620c1a4348dbb17410da57c60c66") {
				t.Fatalf("not logind session starts: %s", c)
			}
			since := "--since @" + strconv.FormatInt(now.Add(-2*time.Minute).Unix(), 10)
			if i > 0 && strings.Contains(c.String(), since) {
				return system.Result{Stdout: "New session of user agent"}, nil
			}
			return system.Result{}, nil
		})
		if err := Run(t.Context(), b.e, nil, now, nil); err != nil {
			t.Fatal(err)
		}
		st, _ := ReadState(b.Fake)
		if i > 0 && (st.Idle == nil || !strings.Contains(st.Idle.Busy, "login") || !st.Idle.Since.IsZero()) {
			t.Errorf("sample %d missed a login: %+v", i, st.Idle)
		}
	}
	if b.Ran(idleOff) {
		t.Fatal("powered off during repeated SSH commands")
	}
}

func TestVMIdleActivity(t *testing.T) {
	b := idleBox(t, "sessions: {remote_control: {enabled: true}}\n")
	b.e.Cfg.Backup.Repository = "s3:https://example.org/test"
	obs := Observed{TmuxUp: true, RC: unitState{Active: "active", Sub: "running"}}
	check := func(want string) {
		t.Helper()
		got := vmActivity(t.Context(), b.e, obs, &snapshot.AgentUsage{CPUs: 2}, night.Add(-2*time.Minute), night)
		if !strings.Contains(got, want) || want == "" && got != "" {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	check("Remote Control")
	obs.RC.Active = "inactive"
	const state = "systemctl show -p ActiveState --value "
	b.OK(state+backup.Unit, "failed")
	b.OK(idlePS, paneShell+"\n5 1 1001 1001 0::/ gpg-agent")
	check("")
	b.OK(idlePS, paneShell+"\n5 1 1001 1001 0::/ python3")
	check("python3")
	b.OK(idlePS, paneShell)
	for _, unit := range []string{"keelbox-install.service", "apt-daily.service", "apt-daily-upgrade.service", backup.Unit} {
		b.OK(state+unit, "activating")
		check(unit)
		b.Fail(state + unit)
		check(unit)
		b.OK(state+unit, "inactive")
	}
	for _, path := range []string{"/var/lib/dpkg/lock", "/var/lib/dpkg/lock-frontend"} {
		b.OK("lslocks ", "/run/other.lock\n"+path)
		check("dpkg")
	}
	b.Fail("lslocks ")
	check("dpkg")
	b.OK("lslocks ", "")
	b.Fail("journalctl ")
	check("login")
	b.OK("journalctl ", "")
	b.AddFile("/home/agent/.codex/sessions/chat.jsonl", "", 0644)
	b.Fail("(as agent) find /home/agent/.codex/sessions")
	check("unavailable")
	b.OK("(as agent) find /home/agent/.codex/sessions", "")
	b.AddFile("/home/agent/.claude/sessions/4242.json", "", 0644)
	b.Fail("(as agent) find /home/agent/.claude/sessions")
	check("unavailable")
}

func TestIdleFailedPoweroff(t *testing.T) {
	b := idleBox(t, "")
	b.Fail(idleOff)
	if err := Run(t.Context(), b.e, nil, night, nil); err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), b.e, nil, night.Add(2*time.Minute), nil); err == nil || len(records(t, b, logbook.KindPower)) != 0 {
		t.Fatalf("failed shutdown reported as successful: %v", err)
	}
}
