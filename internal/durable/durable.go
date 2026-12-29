// Package durable replaces files so that a power cut leaves the old file
// or the new one, whole. A file renamed into place before its data is on
// the disk can come back after a restart under its new name with nothing
// in it: on ext4 a new file's data can be written many seconds after its
// name. An empty executable run by a shell prints nothing and exits 0.
//
// Except for CreateDirect, each write goes to a temporary file in the
// same directory. We flush the file, publish it and flush the directory
// so that the name itself is on the disk too.
package durable

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// fsync flushes a file or a directory; tests record the calls.
var fsync = func(f *os.File) error { return f.Sync() }

// TempPrefix starts the name of Write's temporary file for path, in path's
// directory. One is left there only when the process is stopped mid-write.
func TempPrefix(path string) string { return "." + filepath.Base(path) + ".new-" }

// WriteFile replaces path with data, with mode perm. The directory must
// exist.
func WriteFile(path string, data []byte, perm fs.FileMode) error {
	return Write(path, perm, func(f *os.File) error {
		_, err := f.Write(data)
		return err
	})
}

// CreateFile publishes a complete file only if path is still unused.
// A hard link, unlike a rename, fails if another writer got there first.
func CreateFile(path string, data []byte, perm fs.FileMode) error {
	return write(path, perm, func(f *os.File) error {
		_, err := f.Write(data)
		return err
	}, os.Link)
}

// CreateDirect writes a new file on media that may lack hard links.
// The name is visible while writing. Only use this for exports.
func CreateDirect(path string, data []byte, perm fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = fsync(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = SyncDir(filepath.Dir(path))
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// Write is WriteFile for content that fill writes to the temporary file,
// which fill may also give an owner. The mode is set before fill runs.
func Write(path string, perm fs.FileMode, fill func(*os.File) error) error {
	return write(path, perm, fill, os.Rename)
}

func write(path string, perm fs.FileMode, fill func(*os.File) error, publish func(string, string) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), TempPrefix(path)+"*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // nothing to remove once it is renamed
	err = tmp.Chmod(perm)
	if err == nil {
		err = fill(tmp)
	}
	if err == nil {
		err = fsync(tmp)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := publish(tmp.Name(), path); err != nil {
		return err
	}
	return confirm(path)
}

// Rename renames a file that is already complete, such as a download that
// has been checked, over newpath: its data is flushed first, and then
// newpath's directory.
func Rename(oldpath, newpath string) error {
	f, err := os.Open(oldpath)
	if err != nil {
		return err
	}
	err = fsync(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(oldpath, newpath); err != nil {
		return err
	}
	return confirm(newpath)
}

// confirm flushes path's directory after the rename. The new file is in
// place by then, so a failure says so rather than that the write failed.
func confirm(path string) error {
	if err := SyncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("%s written, but not confirmed on the disk: %w", path, err)
	}
	return nil
}

// Umasked is perm less the process's umask: the mode os.WriteFile and
// os.CreateTemp give a new file. WriteFile sets the mode it is given
// exactly, so a caller that used to create the file with one of those
// passes Umasked(perm) to keep the mode it had.
func Umasked(perm fs.FileMode) fs.FileMode {
	return perm &^ umask()
}

// umask reads the umask from /proc/self/status where Linux shows it (4.7
// and later); elsewhere it sets it and puts it back, as nothing else here
// reads or changes it.
func umask() fs.FileMode {
	if data, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			if v, ok := strings.CutPrefix(l, "Umask:"); ok {
				if m, err := strconv.ParseUint(strings.TrimSpace(v), 8, 32); err == nil {
					return fs.FileMode(m)
				}
			}
		}
	}
	m := syscall.Umask(0)
	syscall.Umask(m)
	return fs.FileMode(m & 0o777) //nolint:gosec // G115: a umask, 0 to 0777
}

// SyncDir flushes the names in dir. Two answers are not errors here, as
// neither says anything about the disk: a file system that cannot flush a
// directory (EINVAL, ENOTSUP), and a directory this process may write in but
// not open for reading (EACCES, EPERM). A failure to flush (EIO) is one.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if errors.Is(err, fs.ErrPermission) {
		return nil
	}
	if err != nil {
		return err
	}
	err = fsync(d)
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
		return nil
	}
	return err
}
