package bring

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// renameat2(RENAME_NOREPLACE) is not exposed by the frozen syscall
// package. These are the two Linux architectures keelbox ships for.
func publish(parent *os.File, from, to string) error {
	var number uintptr
	switch runtime.GOARCH {
	case "amd64":
		number = 316
	case "arm64":
		number = 276
	default:
		return syscall.ENOSYS
	}
	old, err := syscall.BytePtrFromString(from)
	if err != nil {
		return err
	}
	next, err := syscall.BytePtrFromString(to)
	if err != nil {
		return err
	}
	const noReplace = 1
	// Both NUL-terminated strings live for the duration of the syscall.
	_, _, errno := syscall.Syscall6(number, parent.Fd(), uintptr(unsafe.Pointer(old)), parent.Fd(), uintptr(unsafe.Pointer(next)), noReplace, 0) //nolint:gosec // G103: renameat2 takes two char pointers.
	runtime.KeepAlive(parent)
	if errno != 0 {
		return errno
	}
	return nil
}
