//go:build !linux

package provider

import "syscall"

// ownGroup puts ssh in a process group of its own, out of reach of
// the terminal's Ctrl-C. Killed with keelbox, it ends at its next write.
func ownGroup() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
