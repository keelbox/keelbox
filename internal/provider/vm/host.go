package vm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/keelbox/keelbox/internal/config"
)

// Host is what a VM needs to know of the Mac it would run on.
type Host struct {
	OS, Arch       string
	MacOS          int // major version
	Virtualisation bool
	CPUs           int
	MemoryGiB      int
	FreeGiB        int // on the disk that holds the VMs
}

// Size is what a VM gets of its Mac.
type Size struct {
	CPUs, MemoryGiB, DiskGiB int
}

// The least a box works in, and what keelbox leaves for macOS.
const (
	MinCPUs      = config.MinVMCPUs
	MinMemoryGiB = config.MinVMMemoryGiB
	macMemoryGiB = 4
	// setupGiB is about what the image, the tools and one project take.
	setupGiB = 20
)

// ThisHost reads the computer keelbox runs on; dir is where VMs would live.
func ThisHost(ctx context.Context, dir string) Host {
	h := Host{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU()}
	if h.OS != "darwin" {
		return h
	}
	read := func(name string, args ...string) string {
		out, _ := exec.CommandContext(ctx, name, args...).Output()
		return strings.TrimSpace(string(out))
	}
	major, _, _ := strings.Cut(read("/usr/bin/sw_vers", "-productVersion"), ".")
	h.MacOS, _ = strconv.Atoi(major)
	h.Virtualisation = read("/usr/sbin/sysctl", "-n", "kern.hv_support") == "1"
	mem, _ := strconv.ParseInt(read("/usr/sbin/sysctl", "-n", "hw.memsize"), 10, 64)
	h.MemoryGiB = int(mem >> 30)
	var st syscall.Statfs_t
	if syscall.Statfs(existing(dir), &st) == nil {
		h.FreeGiB = int(uint64(st.Bavail) * uint64(st.Bsize) >> 30) //nolint:gosec,unconvert // the types differ between systems
	}
	return h
}

// Unsupported says why the host cannot run a box in a VM, or "".
func (h Host) Unsupported() string {
	switch {
	case h.OS != "darwin" || h.Arch != "arm64":
		return "it needs a Mac with Apple silicon"
	case h.MacOS < 13:
		return "it needs macOS 13 or later; update macOS in System Settings, General, Software Update"
	case !h.Virtualisation:
		return "macOS reports no hardware virtualisation (sysctl kern.hv_support), as inside another VM"
	case h.MemoryGiB < MinMemoryGiB+macMemoryGiB:
		return fmt.Sprintf("it needs a Mac with %d GB of memory or more", MinMemoryGiB+macMemoryGiB)
	}
	return ""
}

// Suggested is the size keelbox proposes: half the Mac's cores and a
// quarter of its memory, within what suits a few agents.
func (h Host) Suggested() Size {
	return Size{CPUs: min(max(h.CPUs/2, MinCPUs), 4), MemoryGiB: min(max(h.MemoryGiB/4, MinMemoryGiB), 8), DiskGiB: 64}
}

// MaxMemoryGiB is the most memory a VM gets on this Mac.
func (h Host) MaxMemoryGiB() int { return h.MemoryGiB - macMemoryGiB }

// Fits returns why the Mac cannot give a VM this size, or nil.
func (h Host) Fits(s Size) error {
	switch {
	case s.CPUs > h.CPUs:
		return fmt.Errorf("%d CPUs is more than this Mac has; use %d to %d", s.CPUs, MinCPUs, h.CPUs)
	case s.MemoryGiB > h.MaxMemoryGiB():
		return fmt.Errorf("%d GB of memory leaves too little for macOS on a Mac with %d GB; use %d to %d", s.MemoryGiB, h.MemoryGiB, MinMemoryGiB, h.MaxMemoryGiB())
	}
	return nil
}

// Room returns why there is too little disk to set a box up, or nil.
func (h Host) Room() error {
	if h.FreeGiB < setupGiB {
		return fmt.Errorf("this Mac has %d GB of disk free, and setting a box up takes about %d GB; free some space and run the command again", h.FreeGiB, setupGiB)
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
