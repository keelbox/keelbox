package watch

import (
	"strconv"
	"strings"
	"testing"
	"time"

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

func TestVMIdleChecks(t *testing.T) {
	b := newBox(t, "")
	b.OK("loginctl list-sessions", "")
	b.OK("docker --host", "")
	b.OK("(as agent) docker --host", "")
	b.OK("(as agent) tmux list-panes", "4 1600000000")
	b.OK("(as agent) tmux list-clients", "")
	b.OK("(as agent) tmux list-windows", "")
	b.OK("(as agent) find ", "")
	b.OK("ps -u", "1 systemd\n2 (sd-pam)\n3 tmux: server\n4 bash\n5 dockerd\n")
	usage := &snapshot.AgentUsage{CPUs: 2}
	quiet := func() bool {
		return vmActivity(t.Context(), b.e, Observed{TmuxUp: true}, usage, night.Add(-2*time.Minute), night) == ""
	}
	if !quiet() {
		t.Fatal("an empty detached shell should allow shutdown")
	}
	b.OK("ps -u", "4 bash\n7 exe")
	b.OK("readlink /proc/7/exe", "/usr/bin/rootlesskit")
	if !quiet() {
		t.Fatal("RootlessKit re-exec should not prevent shutdown")
	}
	b.OK("readlink /proc/7/exe", "/home/agent/exe")
	if quiet() {
		t.Fatal("wrong executable")
	}
	b.Fail("readlink /proc/7/exe")
	if quiet() {
		t.Fatal("unverified executable")
	}
	b.OK("ps -u", "4 bash")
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
	b.OK("ps -u", "4 bash\n5 codex\n")
	if quiet() {
		t.Fatal("agent waiting for a reply")
	}
	b.OK("ps -u", "4 bash\n6 bash")
	if quiet() {
		t.Fatal("background shell")
	}
	b.OK("ps -u", "4 bash")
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

func TestIdleChecksExistingDockerWhenUnmanaged(t *testing.T) {
	b := newBox(t, "runtime: {docker: false}\n")
	b.OK("loginctl list-sessions", "")
	b.OK("(as agent) tmux list-panes", "4 1600000000")
	b.OK("(as agent) tmux list-clients", "")
	b.OK("(as agent) find ", "")
	b.OK("ps -u", "4 bash")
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

func TestWatchOnlyPowersOffAfterQuietSamples(t *testing.T) {
	b := newBox(t, "")
	b.AddFile(vmMark, "012345abcdef", 0644)
	b.AddFile(idlePath, "012345abcdef 2 1", 0600)
	b.AddFile("/proc/sys/kernel/random/boot_id", "boot", 0444)
	b.AddFile("/sys/fs/cgroup/user.slice/user-1001.slice/cpu.stat", "usage_usec 100", 0444)
	b.OK("nproc", "2")
	b.OK("loginctl list-sessions", "")
	b.OK("docker --host", "")
	b.OK("(as agent) docker --host", "")
	b.OK("(as agent) tmux list-panes", "4 1600000000")
	b.OK("(as agent) tmux list-clients", "")
	b.OK("(as agent) find ", "")
	b.OK("ps -u", "1 systemd\n2 (sd-pam)\n3 tmux: server\n4 bash\n5 dockerd\n6 exe\n")
	b.OK("readlink /proc/6/exe", "/usr/bin/rootlesskit")
	const off = "systemctl --no-block poweroff"
	b.OK(off, "")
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
		if err := Run(t.Context(), b.e, nil, night.Add(time.Duration(i)*2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			st, _ := ReadState(b.Fake)
			if st.Idle == nil || st.Idle.Busy != "a container is running" || !st.Idle.Since.IsZero() {
				t.Errorf("final check did not reset the interval: %+v", st.Idle)
			}
		}
		if b.Ran(off) != (i == 5) {
			st, _ := ReadState(b.Fake)
			t.Fatalf("sample %d: idle %+v", i, st.Idle)
		}
	}
}
