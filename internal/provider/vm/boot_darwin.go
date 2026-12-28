package vm

import "syscall"

func bootSession() (string, error) {
	return syscall.Sysctl("kern.bootsessionuuid")
}
