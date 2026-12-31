package vm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/system"
)

// Host is what a VM needs to know of the computer it would run on.
type Host struct {
	OS, Arch       string
	MacOS          int // major version
	Virtualisation bool
	Problem        string
	CPUs           int
	MemoryGiB      int
	FreeGiB        int // on the disk that holds the VMs
}

// Size is what a VM gets of its host.
type Size struct {
	CPUs, MemoryGiB, DiskGiB int
}

func (s Size) String() string {
	return fmt.Sprintf("%d CPUs, %d GB of memory and up to %d GB of disk", s.CPUs, s.MemoryGiB, s.DiskGiB)
}

// The least a box works in, and what keelbox leaves for the host.
const (
	MinCPUs       = config.MinVMCPUs
	MinMemoryGiB  = config.MinVMMemoryGiB
	hostMemoryGiB = 4
	// setupGiB is about what the image, the tools and one project take.
	setupGiB = 20
)

// ThisHost reads the computer keelbox runs on; dir is where VMs would live.
func ThisHost(ctx context.Context, dir string) Host {
	h := Host{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU()}
	switch h.OS {
	case "linux":
		data, _ := os.ReadFile("/proc/meminfo")
		var kib int64
		_, _ = fmt.Sscanf(string(data), "MemTotal: %d kB", &kib)
		// Linux reports usable RAM after the kernel's reservations.
		h.MemoryGiB = int((kib + (1 << 20) - 1) >> 20)
		h.Problem = linuxProblem(ctx, h.Arch)
		h.Virtualisation = h.Problem == ""
	case "darwin":
		read := func(name string, args ...string) string {
			out, _ := system.ParsedCommand(ctx, name, args...).Output()
			return strings.TrimSpace(string(out))
		}
		major, _, _ := strings.Cut(read("/usr/bin/sw_vers", "-productVersion"), ".")
		h.MacOS, _ = strconv.Atoi(major)
		h.Virtualisation = read("/usr/sbin/sysctl", "-n", "kern.hv_support") == "1"
		mem, _ := strconv.ParseInt(read("/usr/sbin/sysctl", "-n", "hw.memsize"), 10, 64)
		h.MemoryGiB = int(mem >> 30)
	}
	var st syscall.Statfs_t
	if syscall.Statfs(existing(dir), &st) == nil {
		h.FreeGiB = int(uint64(st.Bavail) * uint64(st.Bsize) >> 30) //nolint:gosec,unconvert // the types differ between systems
	}
	return h
}

// Unsupported says why the host cannot run a box in a VM, or "".
func (h Host) Unsupported() string {
	switch {
	case h.OS == "linux":
		switch {
		case h.Arch != "amd64" && h.Arch != "arm64":
			return "use native amd64 or arm64 Linux with KVM"
		case h.Problem != "":
			return h.Problem
		case !h.Virtualisation:
			return "Linux needs KVM access at /dev/kvm"
		case h.CPUs < MinCPUs:
			return "give the Linux host at least two CPUs"
		}
	case h.OS != "darwin" || h.Arch != "arm64":
		return "use a Mac with Apple silicon or native amd64 or arm64 Linux with KVM"
	case h.MacOS < 13:
		return "the VM needs macOS 13 or later. Update macOS in System Settings, General, Software Update"
	case !h.Virtualisation:
		return "macOS reports no hardware virtualisation (sysctl kern.hv_support), as inside another VM. Use a Mac that is not a VM itself"
	}
	if h.MemoryGiB < MinMemoryGiB+hostMemoryGiB {
		return fmt.Sprintf("use a computer with %d GB of memory or more for the VM", MinMemoryGiB+hostMemoryGiB)
	}
	return ""
}

// Suggested is the size keelbox proposes: half the host's cores and a
// quarter of its memory, within what suits a few agents.
func (h Host) Suggested() Size {
	return Size{CPUs: min(max(h.CPUs/2, MinCPUs), 4), MemoryGiB: min(max(h.MemoryGiB/4, MinMemoryGiB), 8), DiskGiB: 64}
}

// MaxMemoryGiB leaves space for the host.
func (h Host) MaxMemoryGiB() int { return h.MemoryGiB - hostMemoryGiB }

// Fits returns why a box cannot run in a VM of this size on this computer, or
// nil.
func (h Host) Fits(s Size) error {
	switch most := h.MaxMemoryGiB(); {
	case s.CPUs < MinCPUs || s.CPUs > h.CPUs:
		return fmt.Errorf("a VM here gets %d to %d CPUs, not %d", MinCPUs, h.CPUs, s.CPUs)
	case s.MemoryGiB < MinMemoryGiB || s.MemoryGiB > most:
		return fmt.Errorf("a VM here gets %d to %d GB of memory, not %d: the host keeps %d", MinMemoryGiB, most, s.MemoryGiB, hostMemoryGiB)
	case s.DiskGiB < config.MinVMDiskGiB:
		return fmt.Errorf("a VM's disk is %d GB or more, not %d", config.MinVMDiskGiB, s.DiskGiB)
	}
	return nil
}

// Room returns why there is too little disk to set a box up, or nil.
func (h Host) Room() error {
	if h.FreeGiB < setupGiB {
		return fmt.Errorf("this computer has %d GB of disk free, and setting a box up takes about %d GB; free some space and run the command again", h.FreeGiB, setupGiB)
	}
	return nil
}

// existing is dir, or the nearest directory above it that is there.
func existing(dir string) string {
	for {
		if _, err := os.Stat(dir); err == nil || dir == filepath.Dir(dir) {
			return dir
		}
		dir = filepath.Dir(dir)
	}
}
