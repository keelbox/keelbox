package cli

import (
	"bytes"
	"strings"
	"testing"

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
