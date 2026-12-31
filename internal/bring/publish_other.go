//go:build !linux

package bring

import (
	"os"
	"syscall"
)

// Only Ubuntu boxes receive projects.
func publish(*os.File, string, string) error { return syscall.ENOSYS }
