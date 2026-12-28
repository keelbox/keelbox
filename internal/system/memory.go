package system

import (
	"context"
	"strconv"
	"strings"
	"time"
)

// ContainerProbe succeeds in any container and prints "lxc" in LXC,
// LXD, Incus and Proxmox containers.
var ContainerProbe = Cmd{Name: "systemd-detect-virt", Args: []string{"--container"}, Timeout: 10 * time.Second}

// Memory describes the box's memory in bytes.
type Memory struct {
	RAM, Available, Swap int64
	Container            bool
}

// ReadMemory uses the smaller of MemTotal and the container's own limit.
// Without lxcfs, /proc/meminfo can describe the host.
func ReadMemory(ctx context.Context, x Executor) Memory {
	var m Memory
	data, _ := x.ReadFile("/proc/meminfo")
	for line := range strings.SplitSeq(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		n, _ := strconv.ParseInt(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			m.RAM = n << 10
		case "MemAvailable:":
			m.Available = n << 10
		case "SwapTotal:":
			m.Swap = n << 10
		}
	}
	m.Container = Succeeds(ctx, x, ContainerProbe)
	if m.Container {
		// Root's path check refuses the cgroup tree in an unprivileged
		// container. This fixed file is at the container's cgroup root,
		// which is never delegated, so no account can redirect the read.
		out, err := Output(ctx, x, C("cat", "/sys/fs/cgroup/memory.max"))
		if limit, parseErr := strconv.ParseInt(out, 10, 64); err == nil && parseErr == nil && limit > 0 && limit < m.RAM {
			m.RAM = limit
			m.Available = 0 // the host's MemAvailable tells us nothing about the container
		}
	}
	return m
}
