package agentlimits

import (
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/system"
)

func TestReadAndUsage(t *testing.T) {
	x := system.NewFake()
	dir := Dir(1001)
	x.AddFile(dir+"/cpu.max", "300000 100000\n", 0o644)
	x.AddFile(dir+"/cpu.weight", "50\n", 0o644)
	x.AddFile(dir+"/io.weight", "default 50\n", 0o644)
	x.AddFile(dir+"/memory.high", "max\n", 0o644)
	x.AddFile(dir+"/memory.max", "4294967296\n", 0o644)
	x.AddFile(dir+"/memory.swap.max", "536870912\n", 0o644)
	x.AddFile(dir+"/memory.current", "1073741824\n", 0o644)
	x.AddFile(dir+"/cpu.stat", "usage_usec 240000000\nnr_periods 10\nnr_throttled 4\nthrottled_usec 5\n", 0o644)
	x.AddFile(dir+"/memory.events", "high 0\nmax 0\noom_kill 1\n", 0o644)
	c, found, err := ReadAs(t.Context(), x, x, 1001)
	if err != nil || !found || c.QuotaPercent != 300 || c.CPUWeight != 50 || c.IOWeight != 50 || c.MemoryHigh != -1 || c.MemoryMax != 4<<30 ||
		c.MemorySwapMax != 512<<20 || c.Throttled != 4 || c.OOMKills != 1 {
		t.Fatalf("%+v %v", c, found)
	}
	if _, found, err := ReadAs(t.Context(), x, x, 1002); err != nil || found {
		t.Error("found a slice that is not there")
	}
	t0 := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	first := Usage(c, nil, t0, 4)
	if first.CPUPercent != 0 || first.LastOOMKill != nil {
		t.Errorf("first: %+v", first)
	}
	// Two minutes later: 240 s more CPU over 4 CPUs is half of all of it.
	c.UsageUsec += 240_000_000
	c.Throttled += 3
	next := Usage(c, first, t0.Add(2*time.Minute), 4)
	if next.CPUPercent != 50 || next.LastThrottled == nil || !next.LastThrottled.Equal(t0.Add(2*time.Minute)) || next.LastOOMKill != nil {
		t.Errorf("next: %+v", next)
	}
	// After a reboot the counters start again: no share, last times kept.
	c.UsageUsec, c.Throttled = 10, 0
	after := Usage(c, next, t0.Add(4*time.Minute), 4)
	if after.CPUPercent != 0 || after.LastThrottled == nil {
		t.Errorf("after reboot: %+v", after)
	}
	if Size(2900000000) != "2.7 GB" || Size(512<<20) != "512 MB" || Size(-1) != "no limit" {
		t.Error("Size")
	}
}

func TestWorkingSet(t *testing.T) {
	x := system.NewFake()
	for _, tc := range []struct {
		stat string
		want int64
	}{
		{"file 600\nshmem 200\n", 600},
		{"file 600\nshmem 0\n", 400},
		{"file 600\n", 1000},
		{"file 600\nshmem invalid\n", 1000},
		{"file 100\nshmem 200\n", 1000},
		{"file 1100\nshmem 0\n", 1000},
	} {
		x.AddFile(Dir(1001)+"/memory.stat", tc.stat, 0o444)
		if got := WorkingSet(x, 1001, 1000); got != tc.want {
			t.Errorf("with %q, got %d, want %d", tc.stat, got, tc.want)
		}
	}
}

func TestSystemdSliceWhenRootRefusesTheTree(t *testing.T) {
	x := system.NewFake()
	x.Files["/sys/fs/cgroup"] = &system.FakeFile{Dir: true, Owner: "nobody", Mode: 0o755}
	x.OK("systemctl show", "ActiveState=active\nCPUQuotaPerSecUSec=infinity\nCPUWeight=[not set]\nMemoryCurrent=0\nMemoryMax=infinity\nMemorySwapMax=infinity\n")
	c, found, err := ReadSlice(t.Context(), x, 1001)
	if err != nil || !found || !c.Systemd || !c.HasMemoryMax || c.MemoryMax != -1 || !c.HasMemorySwapMax || c.MemorySwapMax != -1 ||
		!c.HasCPUQuota || c.QuotaPercent != 0 || c.Memory != 0 || c.CPUWeight != 0 {
		t.Fatalf("unset or unlimited values: %+v, %v", c, err)
	}
	x.OK("systemctl show", "ActiveState=active\nCPUQuotaPerSecUSec=1min 2s 500ms\nMemoryCurrent=[not set]\nMemoryMax=4096\nMemorySwapMax=0\n")
	c, found, err = ReadSlice(t.Context(), x, 1001)
	if err != nil || !found || !c.HasCPUQuota || c.QuotaPercent != 6250 || c.Memory != -1 || c.HasMemoryMax || c.HasMemorySwapMax || c.MemoryMax != -1 || c.MemorySwapMax != -1 {
		t.Errorf("active without a memory controller: %+v, %v", c, err)
	}
	x.OK("systemctl show", "ActiveState=active\nCPUQuotaPerSecUSec=1s 500ms\nCPUWeight=50\nIOWeight=20\nCPUUsageNSec=1234000\nMemoryCurrent=999\nMemoryMax=4096\nMemorySwapMax=0\n")
	c, found, err = ReadSlice(t.Context(), x, 1001)
	if err != nil || !found || c.QuotaPercent != 150 || c.CPUWeight != 50 || c.IOWeight != 20 || c.UsageUsec != 1234 ||
		c.MemoryMax != 4096 || c.MemorySwapMax != 0 || !c.HasMemorySwapMax || c.Memory != 999 {
		t.Fatalf("systemd values: %+v, %v", c, err)
	}
	x.OK("systemctl show", "ActiveState=inactive\nMemoryMax=infinity\n")
	if _, found, err := ReadSlice(t.Context(), x, 1001); found || err != nil {
		t.Fatalf("inactive slice: found %v, %v", found, err)
	}
	x.OK("systemctl show", "ActiveState=active\nMemoryCurrent=0\nMemoryMax=[not set]\n")
	if _, found, err := ReadSlice(t.Context(), x, 1001); found || err == nil {
		t.Fatalf("unreadable limit: found %v, %v", found, err)
	}
}
