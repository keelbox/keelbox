//go:build e2e

package e2e

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/agentlimits"
)

// liveResizeChecks changes the running LXD VM's balloon. Stop the timer
// so only the two manual watch runs observe the new size.
func liveResizeChecks(t *testing.T, host, box, cfg string) {
	t.Helper()
	number := func(command string) int64 {
		t.Helper()
		out := must(t, host, "agent", command)
		n, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
		if err != nil || n <= 0 {
			t.Fatalf("%s: %q", command, out)
		}
		return n
	}
	ram := func() int64 { return number(`awk '/^MemTotal:/ {print $2}' /proc/meminfo`) << 10 }
	ceiling := func() int64 { return number("cat /sys/fs/cgroup/user.slice/user-$(id -u).slice/memory.max") }
	const tick = "sudo systemctl start keelbox-watch.service"
	const start = "sudo systemctl start keelbox-watch.timer"
	original := strings.TrimSpace(lxc(t, "config", "get", box, "limits.memory"))
	defer func() {
		if t.Failed() {
			lxc(t, "config", "set", box, "limits.memory", original)
			must(t, host, "admin", start)
		}
	}()
	for _, size := range []string{"1536MiB", original} {
		must(t, host, "admin", "sudo systemctl stop keelbox-watch.timer && "+tick)
		before, old := ram(), ceiling()
		lxc(t, "config", "set", box, "limits.memory", size)
		// Wait for the guest's MemTotal to settle, not for a timer.
		var current int64
		for deadline := time.Now().Add(time.Minute); ; {
			time.Sleep(time.Second)
			n := ram()
			if current == n && (size == original && n > before+256<<20 || size != original && n < before-256<<20) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("MemTotal did not settle at %s: %d -> %d", size, before, n)
			}
			current = n
		}
		want := current / 100 * 90
		// The stopped timer fails its own check, but the heartbeat is fresh.
		checkPending := func() {
			t.Helper()
			out, err := kb(t, "doctor", cfg)
			if err == nil || !strings.Contains(out, "keelbox-watch.timer is inactive, so run keelbox apply "+box) ||
				strings.Contains(out, "FAIL  agent-limits") || !strings.Contains(out, "warn  agent-limits") ||
				!strings.Contains(out, "memory ceiling "+agentlimits.Size(old)+", want "+agentlimits.Size(want)) || !strings.Contains(out, "two matching size readings") {
				t.Fatalf("doctor during resize to %s: %v\n%s", size, err, out)
			}
		}
		checkPending()
		must(t, host, "admin", tick)
		if got := ceiling(); got != old {
			t.Fatalf("first watch run changed memory.max from %d to %d", old, got)
		}
		checkPending()
		must(t, host, "agent", "keelbox status", "of "+agentlimits.Size(old)+" memory limit")
		must(t, host, "admin", tick)
		got := ceiling()
		if got < want-64<<10 || got > want+64<<10 {
			t.Fatalf("second watch run: memory.max %d, want 90%% of %d", got, current)
		}
		must(t, host, "agent", "cat /etc/keelbox/AGENTS.md", agentlimits.Size(current)+" memory",
			"90% of the box's memory ("+agentlimits.Size(want)+" when this was written)")
		must(t, host, "agent", "keelbox status", "of "+agentlimits.Size(got)+" memory limit")
		must(t, host, "admin", start)
		if out, err := kb(t, "doctor", cfg); err != nil || !strings.Contains(out, "memory ceiling "+agentlimits.Size(got)) || strings.Contains(out, "update /etc/keelbox/AGENTS.md") {
			t.Fatalf("doctor after resize to %s: %v\n%s", size, err, out)
		}
		logf(t, "PASS live resize to %s: the second watch run changed memory.max from %d to %d and updated the primer", size, old, got)
	}

	// The default drop-in has no quota, so an earlier one still applies.
	const first = "/etc/systemd/system/user-.slice.d/10-users.conf"
	defer must(t, host, "admin", "sudo rm -f "+first+" && sudo systemctl daemon-reload")
	must(t, host, "admin", "sudo mkdir -p /etc/systemd/system/user-.slice.d && printf '%s\\n' '[Slice]' 'CPUQuota=150%' | sudo tee "+first+" && sudo systemctl daemon-reload")
	if out, err := kb(t, "apply", cfg); err != nil || strings.Contains(out, "Deferred host/agent-limits") {
		t.Fatalf("apply with the owner's quota: %v\n%s", err, out)
	}
	must(t, host, "agent", `awk '{print 100 * $1 / $2}' /sys/fs/cgroup/user.slice/user-$(id -u).slice/cpu.max`, "150")
	if out, err := kb(t, "doctor", cfg); err != nil || strings.Contains(out, "warn  agent-limits") || !strings.Contains(out, "CPU 150%") {
		t.Fatalf("doctor with the owner's quota: %v\n%s", err, out)
	}

	// A later drop-in takes precedence even after apply reloads systemd.
	path := "/etc/systemd/system/user-" + strconv.FormatInt(number("id -u"), 10) + ".slice.d/90-mine.conf"
	defer must(t, host, "admin", "sudo rm -f "+path+" && sudo systemctl daemon-reload")
	must(t, host, "admin", "printf '[Slice]\\nMemoryMax=1G\\n' | sudo tee "+path+" && sudo systemctl daemon-reload")
	if out, err := kb(t, "apply", cfg); err != nil || ceiling() != 1<<30 {
		t.Fatalf("apply with the owner's ceiling: %v\n%s", err, out)
	}
	if out, err := kb(t, "doctor", cfg); err != nil || !strings.Contains(out, "warn  agent-limits") || !strings.Contains(out, path+" sets MemoryMax") {
		t.Fatalf("doctor with the owner's ceiling: %v\n%s", err, out)
	}
}
