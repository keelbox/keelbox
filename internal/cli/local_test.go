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
	x.OK("sshd -T", "passwordauthentication yes\nkbdinteractiveauthentication no\npermitrootlogin no\npermitemptypasswords no\npubkeyauthentication yes\nauthenticationmethods publickey\nx11forwarding no\nallowagentforwarding no\n")
	var out bytes.Buffer
	if code := Apply(t.Context(), e, []engine.Module{appliedHost{}}, "", &out, &out); code != 0 || strings.Contains(out.String(), "box matches the config") || !strings.Contains(out.String(), "warning: SSH password authentication is on") || !strings.Contains(out.String(), "sudoedit "+file) {
		t.Fatalf("exit %d: %s", code, out.String())
	}
}
