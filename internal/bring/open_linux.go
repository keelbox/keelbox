package bring

import (
	"os"
	"path/filepath"
	"syscall"
)

// Root.OpenFile resolves in-root symlinks even with O_NOFOLLOW. Open the
// last component directly, relative to a directory pinned inside the root.
func openNoFollow(root *os.Root, name string) (*os.File, error) {
	dir, err := root.Open(filepath.Dir(name))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := syscall.Openat(int(dir.Fd()), filepath.Base(name), syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, &os.PathError{Op: "openat", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}
