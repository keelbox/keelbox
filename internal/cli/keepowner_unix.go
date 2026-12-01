//go:build unix

package cli

import (
	"os"
	"syscall"
)

// keepOwner gives f the owner and group of fi, where this process may: a
// config edited under sudo stays its owner's.
func keepOwner(f *os.File, fi os.FileInfo) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		_ = f.Chown(int(st.Uid), int(st.Gid))
	}
}
