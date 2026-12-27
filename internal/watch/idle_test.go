package watch

import (
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/snapshot"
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
		if got := st.idleDue(step.policy, step.boot, night.Add(time.Duration(step.minute)*time.Minute), step.quiet); got != step.want {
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
	quiet := func() bool { return idleVM(t.Context(), b.e, Observed{TmuxUp: true}, usage, night) }
	if !quiet() {
		t.Fatal("an empty detached shell should allow shutdown")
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
