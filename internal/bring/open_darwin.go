package bring

import (
	"os"
	"path/filepath"
	"syscall"
)

func openNoFollow(root *os.Root, name string) (*os.File, error) {
	// Darwin's O_NOFOLLOW_ANY applies to parent components too.
	const noFollowAny = 0x20000000
	return os.OpenFile(filepath.Join(root.Name(), name), os.O_RDONLY|noFollowAny|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
}
