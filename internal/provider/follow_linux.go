package provider

import "syscall"

// ownGroup puts ssh in a process group of its own, out of reach of
// the terminal's Ctrl-C, and ends it with keelbox if keelbox is killed.
func ownGroup() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
}
