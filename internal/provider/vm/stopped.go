package vm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// Stopped is for commands that only read. Inspect can fetch Lima and
// limactl list can remove stale PID files. Read the same files as Lima
// 2.3.2's store.Inspect, the host agent's and the driver's, leaving even dead processes' files
// alone. Only fall back to the port when we cannot tell.
func (v *VMs) Stopped(ctx context.Context, r *Record) bool {
	if fi, err := os.Stat(v.limactl()); err == nil && fi.Mode().IsRegular() {
		if stopped, known := stoppedInstance(v.instanceDir(r)); known {
			return stopped
		}
	}
	return !r.Listening(ctx) && ctx.Err() == nil
}

var bootUUID = regexp.MustCompile(`(?i)^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

func stoppedInstance(dir string) (stopped, known bool) {
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return false, false
	}
	if fi, err := os.Lstat(filepath.Join(dir, "lima.yaml")); err != nil || !fi.Mode().IsRegular() {
		return false, false
	}
	// Lima replaces the marker before writing either PID. An earlier
	// boot's PIDs mean nothing, even if the host has reused them. Older
	// versions wrote no marker.
	marker, err := readMarker(filepath.Join(dir, "boot-session.tmp"))
	if err == nil {
		boot, err := bootSession()
		if err != nil || !bootUUID.MatchString(boot) || !bootUUID.MatchString(marker) {
			return false, false
		}
		if !strings.EqualFold(marker, boot) {
			return true, true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, false
	}
	known = true
	for _, file := range []string{"ha.pid", "vz.pid", "qemu.pid"} {
		data, err := readMarker(filepath.Join(dir, file))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		pid, parseErr := strconv.ParseInt(data, 10, 32)
		if err != nil || parseErr != nil || pid <= 0 {
			known = false
			continue
		}
		// Getpgid checks for the process without signalling it. Either
		// live PID is enough, even if the other file is unreadable.
		if _, err := syscall.Getpgid(int(pid)); err == nil {
			return false, true
		} else if !errors.Is(err, syscall.ESRCH) {
			known = false
		}
	}
	return known, known
}

// A PID or boot ID is a short regular file. A pipe would stall ls.
func readMarker(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() > 64 {
		return "", os.ErrInvalid
	}
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}
