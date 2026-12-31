package modules

import (
	"bytes"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/agentlimits"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/events"
	"github.com/keelbox/keelbox/internal/logbook"
	snap "github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/watch"
)

func (s *sim) resize(ram, swap int64, cpus int) {
	s.AddFile("/proc/meminfo", fmt.Sprintf("MemTotal: %d kB\nSwapTotal: %d kB\n", ram>>10, swap>>10), 0o444)
	s.OK("nproc", fmt.Sprint(cpus))
}

// Match the CLI's post-apply size recording without running a real box.
func applyResizeBox(t *testing.T, e *engine.Env) (engine.Applied, error) {
	t.Helper()
	host := snap.ReadHost(t.Context(), e.X)
	res, err := engine.Apply(t.Context(), e, All())
	if err == nil {
		err = watch.RecordSize(t.Context(), e, host)
	}
	return res, err
}

func resizeBox(t *testing.T, extra string) (*sim, *engine.Env, string) {
	t.Helper()
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, extra))
	s.resize(4<<30, 2<<30, 4)
	if _, err := applyResizeBox(t, e); err != nil {
		t.Fatal(err)
	}
	if err := logbook.Append(s, logbook.Record{Time: time.Now(), Box: e.Cfg.Box, Release: e.M.Release, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	uid := e.AgentUser().UID
	seedSlice(s, uid, "max", "max", "0")
	s.AddFile(agentlimits.Dir(uid)+"/memory.high", "max\n", 0o644)
	s.reloadAgentSlice()
	s.Calls = nil
	return s, e, agentlimits.Dir(uid)
}

func TestApplyAfterLiveResize(t *testing.T) {
	s, e, dir := resizeBox(t, "")
	for _, ram := range []int64{2 << 30, 8 << 30} {
		old := s.content(dir + "/memory.max")
		s.resize(ram, 2<<30, 4)
		want := fmt.Sprint(ram * 90 / 100 &^ 4095)
		st, err := agentSliceStep(false).Check(t.Context(), e)
		if err != nil || st.OK || s.content(dir+"/memory.max") != old {
			t.Errorf("check after resize: %+v, %v", st, err)
		}
		f := verifyAgentLimits(t.Context(), e)[0]
		if f.Level != engine.LevelWarn || strings.Contains(f.Detail, "keelbox apply") ||
			!strings.Contains(f.Detail, agentlimits.Size(ram*90/100)) || s.Ran("systemctl daemon-reload") {
			t.Errorf("doctor before the first watch run: %+v", f)
		}
		res, err := applyResizeBox(t, e)
		if err != nil || !s.Ran("systemctl daemon-reload") || strings.TrimSpace(s.content(dir+"/memory.max")) != want {
			t.Fatalf("apply: %v %v, memory.max %s, want %s", res.Changes, err, s.content(dir+"/memory.max"), want)
		}
		if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelOK {
			t.Errorf("after apply: %+v", f)
		}
		s.Calls = nil
		if res, err := applyResizeBox(t, e); err != nil || len(res.Changes) != 0 || s.Ran("systemctl daemon-reload") {
			t.Fatalf("second apply: %v %v", res.Changes, err)
		}
	}
}

func TestAgentSliceLiveDrift(t *testing.T) {
	s, e, dir := resizeBox(t, limitsYAML)
	for _, tc := range []struct{ file, wrong, description string }{
		{"cpu.max", "200000 100000", "CPU quota 200%, want 300%"},
		{"memory.swap.max", "1073741824", "swap ceiling 1.0 GB, want 1.4 GB"},
		{"memory.swap.max", "max", "no swap ceiling, want 1.4 GB"},
		{"memory.max", "max", "no memory ceiling, want 2.8 GB"},
		{"memory.max", fmt.Sprint(2600 << 20), "memory ceiling 2.5 GB, want 2.8 GB"},
		{"memory.swap.max", fmt.Sprint(1440 << 20), "swap ceiling 1440 MiB, want 1433 MiB"},
	} {
		s.AddFile(dir+"/"+tc.file, tc.wrong+"\n", 0o644)
		f := verifyAgentLimits(t.Context(), e)[0]
		if f.Level != engine.LevelFail || !strings.Contains(f.Detail, tc.description) {
			t.Errorf("%s: %+v", tc.file, f)
		}
		change, err := engine.ApplyStep(t.Context(), e, "host", agentSliceStep(false))
		if err != nil || change == nil || strings.TrimSpace(s.content(dir+"/"+tc.file)) == tc.wrong {
			t.Fatalf("%s: %v, %v", tc.file, change, err)
		}
	}
}

func TestAgentSliceOwnerLimits(t *testing.T) {
	s, e, dir := resizeBox(t, limitsYAML)
	uid := e.AgentUser().UID
	ours := fmt.Sprintf(agentSliceDropIn, uid)
	first := fmt.Sprintf("/etc/systemd/system.control/user-%d.slice.d/50-CPUQuota.conf", uid)
	last := strings.Replace(ours, "50-keelbox-limits", "90-mine", 1)
	const owner = "[Slice]\nMemoryMax=1073741824\nMemorySwapMax=0\n# CPUQuota=50%\n"
	s.AddFile(first, "[Slice]\nCPUQuota=100%\n", 0o644)
	s.AddFile(last, owner, 0o644)
	s.sliceDropIns = []string{first, ours, last}
	s.reloadAgentSlice()
	// Only the stale quota needs a reload. The re-check must accept
	// both of the owner's later settings.
	s.AddFile(dir+"/cpu.max", "100000 100000\n", 0o644)
	if _, err := applyResizeBox(t, e); err != nil || s.content(dir+"/cpu.max") != "300000 100000\n" {
		t.Fatalf("apply with an earlier quota and later ceilings: %v, %s", err, s.content(dir+"/cpu.max"))
	}
	s.Calls = nil
	if res, err := applyResizeBox(t, e); err != nil || len(res.Changes) != 0 || s.Ran("systemctl daemon-reload") || s.content(last) != owner {
		t.Errorf("apply touched the owner's limits: %v, %v", res.Changes, err)
	}
	f := verifyAgentLimits(t.Context(), e)[0]
	if f.Level != engine.LevelWarn || !strings.Contains(f.Detail, last) || !strings.Contains(f.Detail, "MemoryMax") ||
		!strings.Contains(f.Detail, "MemorySwapMax") || !strings.HasSuffix(f.Detail, "remove MemorySwapMax with keelbox ssh testbox --admin, then sudoedit "+last+", then sudo systemctl daemon-reload") ||
		strings.Contains(f.Detail, "keelbox apply") {
		t.Errorf("doctor: %+v", f)
	}
	s.resize(2<<30, 2<<30, 4)
	watchTick(t, e)
	watchTick(t, e)
	if ev := resizeEvents(t, s, 1)[0]; ev.Fields["ceiling"] != "1.0 GB" {
		t.Errorf("resize reported a ceiling that is not in force: %v", ev.Fields)
	}
	s.AddFile(last, "[Slice]\nCPUQuota = 100%\nMemoryMax=1073741824\nMemorySwapMax=0\n", 0o644)
	s.AddFile(dir+"/cpu.max", "100000 100000\n", 0o644)
	if st, err := agentSliceStep(false).Check(t.Context(), e); err != nil || !st.OK {
		t.Errorf("owner's CPU quota: %+v, %v", st, err)
	}
}

func TestDoctorChecksOnlyTheAppSliceMark(t *testing.T) {
	s, e, dir := resizeBox(t, "  agent:\n    limits: {memory: 80%}\n")
	uid := e.AgentUser().UID
	ours := fmt.Sprintf(agentSliceDropIn, uid)
	owner := strings.Replace(ours, "50-keelbox-limits", "90-mine", 1)
	s.sliceDropIns = []string{ours, owner}
	s.AddFile(owner, "[Slice]\nMemoryHigh=1500M\n", 0o644)
	s.AddFile(dir+"/memory.high", fmt.Sprint(1500<<20), 0o644)
	app := agentlimits.AppDir(uid) + "/memory.high"
	s.AddFile(app, s.sliceHigh["app.slice"], 0o644)
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelOK {
		t.Errorf("owner's account mark: %+v", f)
	}
	s.AddFile(dir+"/memory.high", s.sliceHigh["app.slice"], 0o644)
	for _, wrong := range []string{fmt.Sprint(1500 << 20), "max"} {
		s.AddFile(app, wrong, 0o644)
		if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelFail || !strings.Contains(f.Detail, "slow-down mark") {
			t.Errorf("account mark hid app.slice memory.high=%s: %+v", wrong, f)
		}
	}
}

func TestAgentSliceMissingControls(t *testing.T) {
	for _, name := range []string{"memory.max", "memory.swap.max", "cpu.max"} {
		t.Run(name, func(t *testing.T) {
			s, e, dir := resizeBox(t, limitsYAML)
			delete(s.Files, dir+"/"+name)
			if res, err := applyResizeBox(t, e); err != nil || len(res.Changes) != 0 || s.Ran("systemctl daemon-reload") {
				t.Errorf("tried to restore a missing control: %v, %v", res.Changes, err)
			}
			f := verifyAgentLimits(t.Context(), e)[0]
			if name == "memory.max" {
				if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "no memory ceiling") {
					t.Errorf("doctor: %+v", f)
				}
				delete(s.Files, dir+"/memory.current")
				s.resize(2<<30, 2<<30, 4)
				watchTick(t, e)
				watchTick(t, e)
				if ev := resizeEvents(t, s, 1)[0]; !strings.Contains(ev.Fields["detail"], "no memory ceiling") {
					t.Errorf("resize without a memory controller: %v", ev.Fields)
				}
			} else if f.Level != engine.LevelOK {
				t.Errorf("doctor: %+v", f)
			}
		})
	}
}

func TestDoctorWithoutMemoryControllerInContainer(t *testing.T) {
	s, e, dir := resizeBox(t, "")
	s.Files["/sys/fs/cgroup"] = &system.FakeFile{Dir: true, Owner: "nobody", Mode: 0o755}
	delete(s.Files, dir+"/memory.current") // systemd still shows the configured limits
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelFail || !strings.Contains(f.Detail, "memory controller") {
		t.Errorf("configured ceiling without a controller: %+v", f)
	}
	s.resize(2<<30, 2<<30, 4)
	watchTick(t, e)
	watchTick(t, e)
	if ev := resizeEvents(t, s, 1)[0]; ev.Fields["ceiling"] != "" || !strings.Contains(ev.Fields["detail"], "no memory ceiling") {
		t.Errorf("resize without a controller: %+v", ev.Fields)
	}
}

// A boot into another kernel changes MemTotal a little. systemd reads
// the percentage again, but the work marks and swap limit stay in bytes.
func TestResizeTolerance(t *testing.T) {
	for _, cfg := range []string{limitsYAML, "  agent:\n    limits: {memory: 4000M}\n"} {
		s, e, _ := resizeBox(t, cfg)
		s.resize(4<<30-128<<20, 2<<30, 4)
		watchTick(t, e)
		watchTick(t, e)
		resizeEvents(t, s, 0)
		if st, err := agentSliceStep(false).Check(t.Context(), e); err != nil || !st.OK {
			t.Errorf("small change before reload: %+v, %v", st, err)
		}
		s.reloadAgentSlice()
		if res, err := applyResizeBox(t, e); err != nil || len(res.Changes) != 0 {
			t.Fatalf("small RAM change: %v, %v", res.Changes, err)
		}
		for _, f := range engine.Doctor(t.Context(), e, All()) {
			if f.Level != engine.LevelOK && (strings.Contains(f.Check, "limits") || strings.HasPrefix(f.Check, "agent-memory") || f.Check == "primer") {
				t.Errorf("small RAM change: %+v", f)
			}
		}
	}
}

func TestResizeThreshold(t *testing.T) {
	for _, tc := range []struct{ start, delta int64 }{{1024, 64}, {1024, -64}, {5000, 250}, {5000, -250}} {
		s, e, dir := resizeBox(t, "")
		s.resize(tc.start<<20, 2<<30, 4)
		if _, err := applyResizeBox(t, e); err != nil {
			t.Fatal(err)
		}
		old := s.content(dir + "/memory.max")
		s.AddFile(dir+"/memory.current", "0", 0o444)
		inside := tc.delta - 1
		if tc.delta < 0 {
			inside = tc.delta + 1
		}
		s.resize((tc.start+inside)<<20, 2<<30, 4)
		if res, err := applyResizeBox(t, e); err != nil || len(res.Changes) != 0 {
			t.Errorf("below %d MiB threshold: %v, %v", tc.delta, res.Changes, err)
		}
		s.resize((tc.start+tc.delta)<<20, 2<<30, 4)
		if st, err := agentSliceStep(false).Check(t.Context(), e); err != nil || st.OK {
			t.Errorf("at %d MiB threshold: %+v, %v", tc.delta, st, err)
		}
		watchTick(t, e)
		watchTick(t, e)
		resizeEvents(t, s, 1)
		if s.content(dir+"/memory.max") == old {
			t.Error("the live ceiling did not follow the size")
		}
	}
}

func watchTick(t *testing.T, e *engine.Env) {
	t.Helper()
	st, _ := watch.ReadState(e.X)
	now := st.Heartbeat.Add(2 * time.Minute)
	if st.Heartbeat.IsZero() {
		now = time.Now().UTC()
	}
	if err := watch.Run(t.Context(), e, nil, now, WatchMaintenance); err != nil {
		t.Fatal(err)
	}
}

func resizeEvents(t *testing.T, s *sim, want int) []events.Event {
	t.Helper()
	q, err := events.Pending(s)
	if err != nil {
		t.Fatal(err)
	}
	var got []events.Event
	for _, entry := range q {
		if entry.Event.Kind == "box-resized" {
			got = append(got, entry.Event)
		}
	}
	if len(got) != want {
		t.Fatalf("got %d resize events, want %d: %+v", len(got), want, got)
	}
	return got
}

func TestWatchResize(t *testing.T) {
	s, e, dir := resizeBox(t, limitsYAML)
	// The watch run must leave unrelated drift and the config alone.
	untouched := []string{ConfigPath, loginsDropIn, agentOOMDropIns[0], "/home/agent/.claude/CLAUDE.md"}
	for _, path := range untouched {
		s.Files[path].Data = []byte("leave me")
	}
	old := s.content(dir + "/memory.max")
	s.resize(2<<30, 1<<30, 2)
	watchTick(t, e)
	if s.Ran("systemctl daemon-reload") || s.content(dir+"/memory.max") != old || !strings.Contains(s.content(PrimerPath), "4.0 GB memory") {
		t.Fatal("first reading changed the box")
	}
	resizeEvents(t, s, 0)
	watchTick(t, e)
	want := int64(2<<30) * 70 / 100 &^ 4095
	if !s.Ran("systemctl daemon-reload") || strings.TrimSpace(s.content(dir+"/memory.max")) != fmt.Sprint(want) ||
		s.content(dir+"/cpu.max") != "150000 100000\n" || strings.TrimSpace(s.content(dir+"/memory.swap.max")) != fmt.Sprint(int64(1<<30)/100*70&^4095) {
		t.Fatalf("second run: %s %s %s", s.content(dir+"/memory.max"), s.content(dir+"/cpu.max"), s.content(dir+"/memory.swap.max"))
	}
	for _, sl := range agentWorkSlices {
		high := fmt.Sprint(int64(2<<30) / 100 * 63 &^ 4095)
		if s.sliceHigh[sl] != high || !strings.Contains(s.content(workSliceDropIn(sl)), "MemoryHigh="+high) {
			t.Errorf("mark on %s: %s, want %s", sl, s.sliceHigh[sl], high)
		}
	}
	for _, path := range untouched {
		if s.content(path) != "leave me" {
			t.Errorf("changed %s", path)
		}
	}
	if !strings.Contains(s.content(PrimerPath), "70% of the box's memory (1.4 GB when this was written)") || !strings.Contains(s.content(PrimerPath), "2 CPUs and 2.0 GB") {
		t.Fatalf("primer: %.600s", s.content(PrimerPath))
	}
	status, _, err := snap.Read(s)
	if err != nil || status.AgentUsage == nil || status.AgentUsage.MemoryMax != want {
		t.Fatalf("snapshot after resize: %+v, %v", status.AgentUsage, err)
	}
	s.Calls = nil
	watchTick(t, e)
	ev := resizeEvents(t, s, 1)[0]
	if ev.Source != events.SourceWatch || ev.Level != events.Warn || ev.Fields["old_size"] != "4 CPUs and 4.0 GB RAM" ||
		ev.Fields["new_size"] != "2 CPUs and 2.0 GB RAM" || ev.Fields["ceiling"] != "1.4 GB" || s.Ran("systemctl daemon-reload") {
		t.Errorf("third run: %+v", ev)
	}
	recs, err := logbook.Read(s)
	if err != nil || len(recs) != 2 || recs[1].Kind != logbook.KindWatch || recs[1].Changes[0].Detail != ev.Fields["detail"] {
		t.Errorf("logbook: %+v %v", recs, err)
	}
	// CPUs alone count, even with unchanged memory.
	s.resize(2<<30, 1<<30, 6)
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "CPU quota 150%, want 450%") {
		t.Errorf("doctor after a CPU change: %+v", f)
	}
	watchTick(t, e)
	watchTick(t, e)
	if s.content(dir+"/cpu.max") != "450000 100000\n" || !strings.Contains(s.content(PrimerPath), "6 CPUs") {
		t.Error("CPU quota or primer did not follow the CPUs")
	}
	resizeEvents(t, s, 2)
}

func TestWatchResizeWaitsForTheBalloon(t *testing.T) {
	s, e, dir := resizeBox(t, "")
	old := s.content(dir + "/memory.max")
	for _, mb := range []int64{4000, 4000, 3000, 2700, 2450, 4096, 3100, 2870, 2048} {
		s.resize(mb<<20, 2<<30, 4)
		watchTick(t, e)
	}
	if s.Ran("systemctl daemon-reload") || s.content(dir+"/memory.max") != old {
		t.Fatal("followed an unsettled or small change")
	}
	resizeEvents(t, s, 0)
	watchTick(t, e)
	if s.content(dir+"/memory.max") == old {
		t.Fatal("ignored the settled size")
	}
	resizeEvents(t, s, 1)
}

func TestWatchPostponesLowerCeilingOnce(t *testing.T) {
	s, e, dir := resizeBox(t, "")
	before := s.content(PrimerPath)
	s.resize(2<<30, 2<<30, 4)
	s.AddFile(dir+"/memory.current", fmt.Sprint(1900<<20), 0o644)
	// Discounting all file memory would leave 1400 MiB. With shmem,
	// 1700 MiB fits under the ceiling but leaves less than a tenth free.
	s.AddFile(dir+"/memory.stat", fmt.Sprintf("file %d\nshmem %d\n", 500<<20, 300<<20), 0o444)
	for range 4 {
		watchTick(t, e)
	}
	f := verifyAgentLimits(t.Context(), e)[0]
	if f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "Check again in two minutes with keelbox doctor testbox") || !strings.Contains(f.Detail, "stop") || strings.Contains(f.Detail, "Run keelbox apply") {
		t.Errorf("doctor during a hold: %+v", f)
	}
	if s.Ran("systemctl daemon-reload") || s.content(PrimerPath) != before {
		t.Fatal("lowered the ceiling or promised one that is not in force")
	}
	ev := resizeEvents(t, s, 1)[0]
	if !strings.Contains(ev.Fields["detail"], "try again") || !strings.Contains(ev.Fields["detail"], "stop") || ev.Fields["ceiling"] != "1.8 GB" {
		t.Errorf("postponement: %+v", ev)
	}
	s.AddFile(dir+"/memory.stat", fmt.Sprintf("file %d\nshmem 0\n", 500<<20), 0o444)
	watchTick(t, e)
	if !s.Ran("systemctl daemon-reload") || !strings.Contains(s.content(PrimerPath), "1.8 GB when this was written") {
		t.Fatal("did not retry when the work fitted")
	}
	watchTick(t, e)
	resizeEvents(t, s, 1)
}

func TestWatchOnlyWaitsForALowerKeelboxCeiling(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mb      int64
		cpus    int
		ceiling string
	}{
		{"growth", 4352, 4, "3.0 GB"},
		{"CPU only", 4096, 2, "2.9 GB"},
		{"owner", 2048, 4, "3.0 GB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, e, dir := resizeBox(t, limitsYAML)
			switch tc.name {
			case "CPU only":
				// A previous reload resolved the percentage near the top of the tolerance.
				s.systemdRAM = 4240 << 20
			case "owner":
				ours := fmt.Sprintf(agentSliceDropIn, e.AgentUser().UID)
				last := strings.Replace(ours, "50-keelbox-limits", "90-mine", 1)
				s.AddFile(last, "[Slice]\nMemoryMax=3G\n", 0o644)
				s.sliceDropIns = []string{ours, last}
			}
			s.reloadAgentSlice()
			s.AddFile(dir+"/memory.current", fmt.Sprint(2800<<20), 0o444)
			s.resize(tc.mb<<20, 2<<30, tc.cpus)
			watchTick(t, e)
			watchTick(t, e)
			ev := resizeEvents(t, s, 1)[0]
			if st, _ := watch.ReadState(s); st.SizeHeld || !st.Size.Matches(tc.cpus, tc.mb<<20) ||
				ev.Fields["ceiling"] != tc.ceiling || strings.Contains(ev.Fields["detail"], "try again") {
				t.Errorf("unnecessary hold or wrong live ceiling: %v, %+v", st.Size, ev.Fields)
			}
			if !strings.Contains(s.content(PrimerPath), fmt.Sprintf("%s and %s", plural(tc.cpus, "CPU", "CPUs"), agentlimits.Size(tc.mb<<20))) ||
				s.sliceHigh["app.slice"] != fmt.Sprint((tc.mb<<20)/100*63&^4095) {
				t.Error("primer or slow-down mark left behind")
			}
		})
	}
}

// Without an answer about the drop-ins, assume the ceiling is keelbox's.
func TestWatchWaitsWhenTheOwnerIsUnknown(t *testing.T) {
	s, e, dir := resizeBox(t, "")
	s.sliceDropIns = []string{"/unreadable.conf"}
	s.resize(2<<30, 2<<30, 4)
	s.AddFile(dir+"/memory.current", fmt.Sprint(1900<<20), 0o644)
	watchTick(t, e)
	watchTick(t, e)
	if st, _ := watch.ReadState(s); !st.SizeHeld || s.Ran("systemctl daemon-reload") {
		t.Fatal("lowered the ceiling under running work")
	}
}

func TestDoctorPendingResize(t *testing.T) {
	s, e, dir := resizeBox(t, limitsYAML)
	s.AddFile(agentlimits.AppDir(e.AgentUser().UID)+"/memory.high", s.sliceHigh["app.slice"], 0o644)
	watchTick(t, e)
	s.resize(2<<30, 1<<30, 2)
	checkPending := func() {
		t.Helper()
		f := verifyAgentLimits(t.Context(), e)[0]
		if f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "Check again in two minutes with keelbox doctor testbox") || !strings.Contains(f.Detail, "2.8 GB, want 1.4 GB") || strings.Contains(f.Detail, "keelbox apply") {
			t.Errorf("doctor during resize: %+v", f)
		}
	}
	checkPending()
	watchTick(t, e)
	checkPending()
	for _, change := range []struct{ file, value string }{
		{"memory.max", "max"}, {"memory.max", "536870912"}, {"cpu.max", "100000 100000"}, {"cpu.weight", "100"}, {"memory.swap.max", "max"},
	} {
		path := dir + "/" + change.file
		old := s.content(path)
		s.AddFile(path, change.value, 0o644)
		if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelFail {
			t.Errorf("a pending resize hid %s=%s: %+v", change.file, change.value, f)
		}
		s.AddFile(path, old, 0o644)
	}
	// The balloon is still settling between watch runs.
	s.resize(3<<30, 1<<30, 2)
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelWarn {
		t.Errorf("doctor while the size settles: %+v", f)
	}
}

func TestDoctorResizeWithStaleWatch(t *testing.T) {
	s, e, _ := resizeBox(t, "")
	s.resize(2<<30, 2<<30, 4)
	if err := watch.Run(t.Context(), e, nil, time.Now().Add(-watch.StaleAfter-time.Minute), WatchMaintenance); err != nil {
		t.Fatal(err)
	}
	f := verifyAgentLimits(t.Context(), e)[0]
	if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "memory ceiling 3.6 GB, want 1.8 GB") || !strings.Contains(f.Detail, "keelbox apply testbox") {
		t.Errorf("doctor after the watch run stopped: %+v", f)
	}
	s.AddFile("/proc/stat", fmt.Sprintf("btime %d\n", time.Now().Add(-time.Minute).Unix()), 0o444)
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "Check again in two minutes with keelbox doctor testbox") {
		t.Errorf("resize awaiting the first watch run since boot: %+v", f)
	}
}

func TestWatchResizeFailureRetries(t *testing.T) {
	s, e, dir := resizeBox(t, "")
	var log bytes.Buffer
	e.Log = &log
	s.resize(8<<30, 2<<30, 4)
	s.Fail("systemctl daemon-reload")
	for range 4 {
		watchTick(t, e)
	}
	status, _, err := snap.Read(s)
	recs, _ := logbook.Read(s)
	last := logbook.Last(recs, logbook.KindWatch)
	if err != nil || status.Host == nil || status.Host.Memory != 8<<30 || last == nil || last.Result != logbook.ResultFailed || !strings.Contains(log.String(), "watch-run: resize") {
		t.Fatalf("watch after failed reload: %+v %v %v\n%s", status.Host, err, last, log.String())
	}
	if len(last.Changes) != 1 || !strings.Contains(last.Changes[0].Detail, "intended memory ceiling was 7.2 GB") {
		t.Fatalf("failed reload must distinguish the target from the live ceiling: %+v", last)
	}
	if len(recs) != 2 || strings.Count(log.String(), "watch-run: resize:") != 3 {
		t.Errorf("want one failure record and three journal entries, got %d records\n%s", len(recs), log.String())
	}
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "retry") {
		t.Errorf("doctor while retrying: %+v", f)
	}
	resizeEvents(t, s, 0)
	s.OnFunc("systemctl daemon-reload", s.run)
	watchTick(t, e)
	resizeEvents(t, s, 1)
	if s.content(dir+"/memory.max") != fmt.Sprintln(int64(8<<30)*90/100&^4095) {
		t.Fatal("failed reload was not retried")
	}
	s.Fail("systemctl daemon-reload")
	s.resize(6<<30, 2<<30, 4)
	for range 3 {
		watchTick(t, e)
	}
	if recs, err := logbook.Read(s); err != nil || len(recs) != 4 || recs[3].Result != logbook.ResultFailed {
		t.Errorf("the next resize needs its own failure record: %v, %v", recs, err)
	}
}

type refuseWrite struct {
	system.Executor
	prefix string
}

func (x refuseWrite) WriteFile(path string, b []byte, mode fs.FileMode, owner, group string) error {
	if strings.HasPrefix(path, x.prefix) {
		return fs.ErrPermission
	}
	return x.Executor.WriteFile(path, b, mode, owner, group)
}

func TestWatchResizeEventFailure(t *testing.T) {
	s, e, _ := resizeBox(t, "")
	var log bytes.Buffer
	e.Log = &log
	e.X = refuseWrite{s, events.QueueDir + "/"}
	s.resize(8<<30, 2<<30, 4)
	for range 4 {
		watchTick(t, e)
	}
	st, _ := watch.ReadState(s)
	recs, err := logbook.Read(s)
	if err != nil || len(recs) != 2 || st.Size.RAM != 8<<30 || st.PendingSize != nil || strings.Count(log.String(), "event box-resized") != 1 {
		t.Errorf("repeated a resize after a failed event write: size %v, records %d, %v\n%s", st.Size, len(recs), err, log.String())
	}
}

func TestWatchResizeWithoutRecordedSize(t *testing.T) {
	s, e, dir := resizeBox(t, "")
	delete(s.Files, watch.StatePath)
	old := s.content(dir + "/memory.max")
	s.resize(2<<30, 2<<30, 4)
	watchTick(t, e)
	if s.content(dir+"/memory.max") != old || s.Ran("systemctl daemon-reload") {
		t.Fatal("first watch run guessed the previous size")
	}
	resizeEvents(t, s, 0)
	if _, err := applyResizeBox(t, e); err != nil || s.content(dir+"/memory.max") == old {
		t.Fatalf("apply on an older box: %v", err)
	}
	watchTick(t, e)
	watchTick(t, e)
	resizeEvents(t, s, 0)
}

func TestWatchResizeFixedOrNone(t *testing.T) {
	for _, limit := range []string{"3G", "2G", "none"} {
		s, e, dir := resizeBox(t, "  agent:\n    limits: {memory: "+limit+"}\n")
		before := s.content(dir + "/memory.max")
		s.resize(2<<30, 2<<30, 4)
		watchTick(t, e)
		watchTick(t, e)
		ev := resizeEvents(t, s, 1)[0]
		if !strings.Contains(s.content(PrimerPath), "2.0 GB memory") {
			t.Errorf("%s primer: %.600s", limit, s.content(PrimerPath))
		}
		if limit == "none" {
			if s.Ran("systemctl daemon-reload") || s.content(dir+"/memory.max") != "max\n" || strings.Contains(s.content(PrimerPath), "The box config sets a shared ceiling of") {
				t.Error("added a limit with memory: none")
			}
			continue
		}
		if s.content(dir+"/memory.max") != before || s.content(dir+"/memory.swap.max") != fmt.Sprintln(2<<30) {
			t.Fatal("fixed ceiling changed or swap share stayed put")
		}
		if d := ev.Fields["detail"]; !strings.Contains(d, "no longer limits") || !strings.Contains(d, "memory: 90%") || !strings.Contains(d, "keelbox apply testbox") {
			t.Errorf("fixed ceiling at or above RAM: %s", d)
		}
		f := verifyAgentLimits(t.Context(), e)[0]
		if f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "no longer limits") || !strings.Contains(f.Detail, "memory: 90%") || !strings.Contains(f.Detail, "keelbox apply testbox") {
			t.Errorf("fixed limit above RAM: %+v", f)
		}
	}
}

func TestWatchResizeMissingParts(t *testing.T) {
	t.Run("no agent", func(t *testing.T) {
		s, e, _ := resizeBox(t, "")
		delete(s.Users, "agent")
		s.resize(2<<30, 2<<30, 4)
		watchTick(t, e)
		watchTick(t, e)
		resizeEvents(t, s, 0)
		if s.Ran("systemctl daemon-reload") {
			t.Fatal("reload without an account")
		}
	})
	t.Run("no slice or primer", func(t *testing.T) {
		s, e, dir := resizeBox(t, "")
		delete(s.Files, PrimerPath)
		for p := range s.Files {
			if strings.HasPrefix(p, dir+"/") {
				delete(s.Files, p)
			}
		}
		s.resize(2<<30, 2<<30, 4)
		watchTick(t, e)
		watchTick(t, e)
		if ev := resizeEvents(t, s, 1)[0]; ev.Fields["ceiling"] != "" || strings.Contains(ev.Fields["detail"], "1.8 GB") {
			t.Errorf("reported an unseen ceiling: %+v", ev.Fields)
		}
		if s.Ran("systemctl daemon-reload") || !strings.Contains(s.content(PrimerPath), "1.8 GB when this was written") {
			t.Fatal("a missing slice needs no reload and the primer should still follow the box")
		}
	})
	t.Run("disabled primer", func(t *testing.T) {
		s, e, _ := resizeBox(t, "primer:\n  enabled: false\n")
		s.resize(2<<30, 2<<30, 4)
		watchTick(t, e)
		watchTick(t, e)
		if !s.Ran("systemctl daemon-reload") || s.has(PrimerPath) {
			t.Fatal("disabled primer affected the resize")
		}
	})
}

func TestEarlierAgentSliceLimits(t *testing.T) {
	const inherited = "/etc/systemd/system/user-.slice.d/10-users.conf"
	for _, tc := range []struct{ name, cfg, file, setting, control, want string }{
		{"inherited quota", "", inherited, "CPUQuota=150%", "cpu.max", "150000 100000"},
		{"set-property", "", "", "CPUQuota=150%", "cpu.max", "150000 100000"},
		{"inherited ceiling", "  agent:\n    limits: {cpu: 75%, memory: none}\n", inherited, "MemoryMax=2G", "memory.max", "2147483648"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, e, dir := resizeBox(t, tc.cfg)
			uid := e.AgentUser().UID
			path := tc.file
			if path == "" {
				path = fmt.Sprintf("/etc/systemd/system.control/user-%d.slice.d/50-CPUQuota.conf", uid)
			}
			s.AddFile(path, "[Slice]\n"+tc.setting+"\n", 0o644)
			s.sliceDropIns = []string{path, fmt.Sprintf(agentSliceDropIn, uid)}
			s.reloadAgentSlice()
			res, err := applyResizeBox(t, e)
			if err != nil || len(res.Changes)+len(res.Deferred)+len(res.Failed) != 0 || s.Ran("systemctl daemon-reload") || s.content(dir+"/"+tc.control) != tc.want+"\n" {
				t.Errorf("apply with %s: %+v, %v", tc.setting, res, err)
			}
			if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelOK {
				t.Errorf("doctor with %s: %+v", tc.setting, f)
			}
		})
	}
}

func TestSliceSettingsOnlyInSliceSection(t *testing.T) {
	s, e, dir := resizeBox(t, "")
	ours := fmt.Sprintf(agentSliceDropIn, e.AgentUser().UID)
	last := strings.Replace(ours, "50-keelbox-limits", "90-mine", 1)
	s.sliceDropIns = []string{ours, last}
	s.AddFile(last, "[Slice]\nTasksMax=4000\n[Unit]\nMemoryMax=1G\n", 0o644)
	s.AddFile(dir+"/memory.max", "1073741824\n", 0o644)
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelFail || strings.Contains(f.Detail, last) {
		t.Errorf("a setting outside [Slice] hid drift: %+v", f)
	}
}

func TestContainerCeilingUsesGuestRAM(t *testing.T) {
	s, e, dir := resizeBox(t, "")
	s.lxc, s.systemdRAM = true, 32<<30
	s.reloadAgentSlice()
	path := fmt.Sprintf(agentSliceDropIn, e.AgentUser().UID)
	check := func(ram int64) {
		t.Helper()
		want := ram / 100 * 90
		if !strings.Contains(s.content(path), fmt.Sprintf("MemoryMax=%d\n", want)) || s.content(dir+"/memory.max") != fmt.Sprintln(want&^4095) {
			t.Errorf("memory.max %s, drop-in:\n%s", s.content(dir+"/memory.max"), s.content(path))
		}
	}
	if res, err := applyResizeBox(t, e); err != nil || len(res.Deferred) != 0 {
		t.Fatalf("apply in container: %+v, %v", res, err)
	}
	check(4 << 30)
	s.resize(4000<<20, 2<<30, 4)
	if res, err := applyResizeBox(t, e); err != nil || len(res.Changes) != 0 {
		t.Errorf("small change rewrote a byte limit: %+v, %v", res.Changes, err)
	}
	check(4 << 30)
	s.resize(2<<30, 2<<30, 4)
	watchTick(t, e)
	watchTick(t, e)
	check(2 << 30)
	delete(s.Files, "/proc/meminfo")
	if res, err := engine.Apply(t.Context(), e, []engine.Module{Host{}}); err != nil || len(res.Deferred) != 1 {
		t.Errorf("unknown guest RAM: %+v, %v", res, err)
	}
	check(2 << 30)
}

func TestContainerWithoutLXCFS(t *testing.T) {
	s, e, dir := resizeBox(t, "  agent:\n    limits: {memory: 90%}\n")
	s.lxc = true
	s.Files["/sys/fs/cgroup"] = &system.FakeFile{Dir: true, Owner: "nobody", Mode: 0o755}
	const readLimit = "cat /sys/fs/cgroup/memory.max"
	s.OK(readLimit, fmt.Sprintln(1536<<20))
	check := func(ram int64) {
		t.Helper()
		want := ram / 100 * 90
		if st, _ := watch.ReadState(s); st.Size == nil || st.Size.RAM != ram || s.content(dir+"/memory.max") != fmt.Sprintln(want&^4095) ||
			s.sliceHigh["app.slice"] != fmt.Sprint(ram/100*81&^4095) || !strings.Contains(s.content(PrimerPath), agentlimits.Size(want)+" when this was written") {
			t.Errorf("want %d bytes of RAM, got size %v, ceiling %s, mark %s", ram, st.Size, s.content(dir+"/memory.max"), s.sliceHigh["app.slice"])
		}
		if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelOK || !strings.Contains(f.Detail, agentlimits.Size(want)) {
			t.Errorf("doctor: %+v", f)
		}
	}
	if _, err := applyResizeBox(t, e); err != nil {
		t.Fatal(err)
	}
	check(1536 << 20)
	// Only memory.max changes. MemTotal still describes the host.
	s.OK(readLimit, fmt.Sprintln(2<<30))
	watchTick(t, e)
	watchTick(t, e)
	check(2 << 30)
	if ev := resizeEvents(t, s, 1)[0]; ev.Fields["old_size"] != "4 CPUs and 1.5 GB RAM" || ev.Fields["new_size"] != "4 CPUs and 2.0 GB RAM" {
		t.Errorf("resize: %+v", ev.Fields)
	}
}

func TestResizeWithRefusedCgroup(t *testing.T) {
	s, e, dir := resizeBox(t, limitsYAML)
	s.lxc = true
	s.Files["/sys/fs/cgroup"] = &system.FakeFile{Dir: true, Owner: "nobody", Mode: 0o755}
	if _, err := s.ReadFile(dir + "/memory.max"); err == nil {
		t.Fatal("root could read the cgroup")
	}
	if _, err := applyResizeBox(t, e); err != nil {
		t.Fatal(err)
	}
	s.Calls = nil
	s.resize(2<<30, 2<<30, 2)
	s.AddFile(dir+"/memory.current", fmt.Sprint(1800<<20), 0o444)
	s.AddFile(dir+"/memory.stat", "file 0\nshmem 0\n", 0o444)
	watchTick(t, e)
	watchTick(t, e)
	if st, _ := watch.ReadState(s); !st.SizeHeld || s.Ran("systemctl daemon-reload") {
		t.Errorf("ignored current memory: %+v", st)
	}
	s.AddFile(dir+"/memory.stat", fmt.Sprintf("file %d\nshmem 0\n", 700<<20), 0o444)
	watchTick(t, e)
	if !s.Ran("systemctl daemon-reload") || s.content(dir+"/memory.max") != fmt.Sprintln(int64(2<<30)/100*70&^4095) {
		t.Error("did not discount the agent's reclaimable cache and lower the ceiling")
	}
	// The agent's own view must not supply doctor with a figure.
	s.AddFile(agentlimits.AppDir(e.AgentUser().UID)+"/memory.high", "1", 0o444)
	f := verifyAgentLimits(t.Context(), e)[0]
	if f.Level != engine.LevelOK || !strings.Contains(f.Detail, "CPU 150%") || !strings.Contains(f.Detail, "memory ceiling 1.4 GB") || !strings.Contains(f.Detail, "weight 50") {
		t.Errorf("doctor after resize: %+v", f)
	}
	s.AddFile(dir+"/memory.max", "max\n", 0o644)
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelFail || !strings.Contains(f.Detail, "no memory ceiling") {
		t.Errorf("unlimited slice: %+v", f)
	}
	if _, err := applyResizeBox(t, e); err != nil || s.content(dir+"/memory.max") == "max\n" {
		t.Errorf("apply ignored stale systemd limits: %v", err)
	}
}

func TestResizeWithoutEitherReading(t *testing.T) {
	s, e, _ := resizeBox(t, "")
	s.Files["/sys/fs/cgroup"] = &system.FakeFile{Dir: true, Owner: "nobody", Mode: 0o755}
	s.Fail("systemctl show")
	s.OK("systemctl show -p LoadState -p ActiveState "+localSSHUnit, "LoadState=not-found\nActiveState=inactive\n")
	s.OK("systemctl show -p Listen", "ActiveState=active\nListen=[::]:22 (Stream)\n")
	s.resize(2<<30, 2<<30, 4)
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelWarn || strings.Contains(f.Detail, "nothing runs") {
		t.Errorf("doctor guessed the slice was absent: %+v", f)
	}
	if _, err := applyResizeBox(t, e); err != nil {
		t.Fatal(err)
	}
	watchTick(t, e)
	if s.Ran("systemctl daemon-reload") {
		t.Fatal("reloaded before confirmation")
	}
	watchTick(t, e)
	ev := resizeEvents(t, s, 1)[0]
	if !s.Ran("systemctl daemon-reload") || ev.Fields["ceiling"] != "" || strings.Contains(ev.Fields["detail"], "1.8 GB") {
		t.Errorf("resize without a reading: %+v", ev.Fields)
	}
	s.Calls = nil
	watchTick(t, e)
	if s.Ran("systemctl daemon-reload") {
		t.Fatal("repeated a blind reload")
	}
}

func TestSwapChangeIsFileDrift(t *testing.T) {
	s, e, _ := resizeBox(t, "")
	for _, swap := range []int64{0, 1 << 30, 2 << 30} {
		s.resize(4<<30, swap, 4)
		drift := false
		for _, f := range engine.Doctor(t.Context(), e, []engine.Module{Host{}}) {
			if f.Check == "agent-limits" {
				if f.Level == engine.LevelFail {
					t.Errorf("swap %d: %+v", swap, f)
				}
				drift = drift || f.Level == engine.LevelWarn && strings.Contains(f.Detail, "50-keelbox-limits.conf")
			}
		}
		if !drift {
			t.Errorf("no drop-in warning for swap %d", swap)
		}
		if _, err := applyResizeBox(t, e); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBalloonMovesDuringReload(t *testing.T) {
	s, e, _ := resizeBox(t, "")
	s.resize(1813<<20, 2<<30, 4)
	s.systemdRAM = 1854 << 20
	res, err := applyResizeBox(t, e)
	if err != nil || len(res.Deferred)+len(res.Failed) != 0 || !s.Ran("systemctl daemon-reload") {
		t.Fatalf("percentage resolved while RAM was moving: %+v, %v", res, err)
	}
}

func TestWatchReadingsWithinThreshold(t *testing.T) {
	s, e, _ := resizeBox(t, "")
	s.resize(2000<<20, 2<<30, 4)
	watchTick(t, e)
	s.resize(2050<<20, 2<<30, 4)
	watchTick(t, e)
	if st, _ := watch.ReadState(s); st.Size.RAM != 2050<<20 || !s.Ran("systemctl daemon-reload") {
		t.Errorf("did not follow two matching readings: %+v", st)
	}
	resizeEvents(t, s, 1)
}

func TestApplyReloadFailure(t *testing.T) {
	for _, swap := range []int64{2 << 30, 0} {
		s, e, _ := resizeBox(t, "")
		s.resize(2<<30, swap, 4) // reload only, then a file change as well
		s.Fail("systemctl daemon-reload")
		if _, err := applyResizeBox(t, e); err == nil || !strings.Contains(err.Error(), "host/agent-limits") {
			t.Errorf("failed daemon-reload with %d swap did not stop apply: %v", swap, err)
		}
	}
}

func TestApplyReloadThatLeavesLimitsUnchanged(t *testing.T) {
	s, e, _ := resizeBox(t, "")
	s.resize(2<<30, 0, 4) // rewrite the drop-in to remove the swap limit
	s.OK("systemctl daemon-reload", "")
	delete(s.Files, unitDir+watch.Timer)
	res, err := applyResizeBox(t, e)
	if err != nil || len(res.Failed) != 0 || len(res.Deferred) != 1 || !strings.Contains(res.Deferred[0].Detail, "memory ceiling") || !s.has(unitDir+watch.Timer) {
		t.Fatalf("stale limit stopped apply or went unreported: %+v, %v", res, err)
	}
	s.Calls = nil
	watchTick(t, e)
	watchTick(t, e)
	if st, _ := watch.ReadState(s); st.Size.RAM != 2<<30 || s.Ran("systemctl daemon-reload") {
		t.Errorf("watch repeated apply's reload: %+v", st)
	}
	for _, c := range res.Changes {
		if c.Step == "agent-limits" && strings.Contains(c.Detail, "50-keelbox-limits.conf") {
			return
		}
	}
	t.Errorf("drop-in rewrite missing from changes: %+v", res.Changes)
}

func TestWatchReloadThatLeavesLimitsUnchanged(t *testing.T) {
	s, e, _ := resizeBox(t, limitsYAML)
	s.resize(2<<30, 2<<30, 4)
	s.OK("systemctl daemon-reload", "")
	watchTick(t, e)
	watchTick(t, e)
	if st, _ := watch.ReadState(s); !s.Ran("systemctl daemon-reload") || st.SizeFailed || st.Size.RAM != 2<<30 || st.PendingSize != nil ||
		!strings.Contains(s.content(PrimerPath), "2.0 GB memory") || s.sliceHigh["app.slice"] != fmt.Sprint(int64(2<<30)/100*63&^4095) {
		t.Fatalf("watch stopped after an ineffective reload: %+v", st)
	}
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelFail || !strings.Contains(f.Detail, "memory ceiling 2.8 GB, want 1.4 GB") {
		t.Errorf("doctor missed the live mismatch: %+v", f)
	}
	s.Calls = nil
	watchTick(t, e)
	watchTick(t, e)
	if ev := resizeEvents(t, s, 1)[0]; ev.Fields["ceiling"] != "2.8 GB" || s.Ran("systemctl daemon-reload") {
		t.Errorf("wrong ceiling or repeated reload: %+v", ev.Fields)
	}
}

func TestDoctorDistinguishesFileDriftFromLiveDrift(t *testing.T) {
	s, e, dir := resizeBox(t, limitsYAML)
	s.AddFile(agentlimits.AppDir(e.AgentUser().UID)+"/memory.high", s.sliceHigh["app.slice"], 0o644)
	e.Cfg = testConfig(t, "  agent:\n    limits: {cpu: 60%, memory: 80%, cpu_weight: 40}\n")
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelOK {
		t.Errorf("the limits in the file are still in force: %+v", f)
	}
	s.AddFile(dir+"/memory.max", "max\n", 0o644)
	if f := verifyAgentLimits(t.Context(), e)[0]; f.Level != engine.LevelFail || !strings.Contains(f.Detail, "no memory ceiling") {
		t.Errorf("file drift hid a missing live limit: %+v", f)
	}
}

func TestAgentLimitsWriteFailureStopsApply(t *testing.T) {
	s, e, _ := resizeBox(t, "")
	path := fmt.Sprintf(agentSliceDropIn, e.AgentUser().UID)
	s.resize(4<<30, 0, 4)
	e.X = refuseWrite{s, path}
	if _, err := applyResizeBox(t, e); err == nil || !strings.Contains(err.Error(), "host/agent-limits") {
		t.Fatalf("writing the drop-in should fail apply: %v", err)
	}
}
