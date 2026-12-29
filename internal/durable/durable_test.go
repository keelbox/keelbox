package durable

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// record replaces fsync for one test with one that notes what was flushed
// and what path held at that moment.
func record(t *testing.T, path string) *[]string {
	t.Helper()
	var calls []string
	old := fsync
	fsync = func(f *os.File) error {
		now, _ := os.ReadFile(path)
		what := "file"
		if fi, err := f.Stat(); err == nil && fi.IsDir() {
			what = "dir"
		}
		calls = append(calls, fmt.Sprintf("%s %s, path holds %q", what, filepath.Base(f.Name()), now))
		return old(f)
	}
	t.Cleanup(func() { fsync = old })
	return &calls
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

// The new data is flushed while path still holds the old, and the
// directory after the rename; nothing else is left in the directory.
func TestWriteFileFlushesTheDataThenTheName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keelbox")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := record(t, path)
	if err := WriteFile(path, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Errorf("content: %q", got)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o755 {
		t.Errorf("mode: %v", fi.Mode())
	}
	if len(*calls) != 2 || !strings.HasPrefix((*calls)[0], "file .keelbox.new-") || !strings.HasSuffix((*calls)[0], `path holds "old"`) ||
		(*calls)[1] != fmt.Sprintf("dir %s, path holds %q", filepath.Base(dir), "new") {
		t.Errorf("flushes: %q", *calls)
	}
	if names := entries(t, dir); len(names) != 1 || names[0] != "keelbox" {
		t.Errorf("left in the directory: %q", names)
	}
}

// A write that fails leaves the old file as it was, and no temporary file.
func TestWriteFailureKeepsTheOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	if err := Write(path, 0o600, func(f *os.File) error { _, _ = f.WriteString("half"); return boom }); !errors.Is(err, boom) {
		t.Fatalf("err: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "old" {
		t.Errorf("content: %q", got)
	}
	if names := entries(t, dir); len(names) != 1 {
		t.Errorf("left in the directory: %q", names)
	}
	// A failed flush is a failed write: the file is not renamed.
	old := fsync
	fsync = func(*os.File) error { return syscall.EIO }
	defer func() { fsync = old }()
	if err := WriteFile(path, []byte("new"), 0o600); !errors.Is(err, syscall.EIO) {
		t.Fatalf("failed flush: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "old" {
		t.Errorf("after a failed flush: %q", got)
	}
}

// WriteFile makes a file that was not there, with the mode asked for
// whatever the umask.
func TestWriteFileNewFile(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	for name, mode := range map[string]fs.FileMode{"secret": 0o600, "binary": 0o755} {
		path := filepath.Join(t.TempDir(), name)
		if err := WriteFile(path, []byte("s\n"), mode); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s under umask 077: %v %v", name, fi, err)
		}
	}
	if err := WriteFile(filepath.Join(t.TempDir(), "missing", "f"), nil, 0o600); err == nil {
		t.Error("a missing directory: no error")
	}
}

// Rename flushes the file before the rename and the directory after.
func TestRenameFlushesBothSides(t *testing.T) {
	dir := t.TempDir()
	staged, path := filepath.Join(dir, ".keelbox-1.2.3"), filepath.Join(dir, "keelbox")
	for p, s := range map[string]string{staged: "new", path: "old"} {
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	calls := record(t, path)
	if err := Rename(staged, path); err != nil {
		t.Fatal(err)
	}
	want := []string{`file .keelbox-1.2.3, path holds "old"`, fmt.Sprintf("dir %s, path holds %q", filepath.Base(dir), "new")}
	if strings.Join(*calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("flushes: %q, want %q", *calls, want)
	}
	if err := Rename(staged, path); err == nil {
		t.Error("a missing file: no error")
	}
}

// A file system that cannot flush a directory is not an error; any other
// failure is.
func TestSyncDirUnsupported(t *testing.T) {
	old := fsync
	defer func() { fsync = old }()
	for err, want := range map[error]error{syscall.EINVAL: nil, syscall.ENOTSUP: nil, syscall.EIO: syscall.EIO} {
		fsync = func(*os.File) error { return &os.PathError{Op: "sync", Path: "d", Err: err} }
		if got := SyncDir(t.TempDir()); !errors.Is(got, want) || (want == nil) != (got == nil) {
			t.Errorf("%v: %v", err, got)
		}
	}
}

// A directory flush that fails after the rename says the file is written
// but not confirmed; one that cannot open the directory for reading is not
// an error.
func TestAfterTheRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	old := fsync
	defer func() { fsync = old }()
	fsync = func(f *os.File) error {
		if fi, err := f.Stat(); err == nil && fi.IsDir() {
			return syscall.EIO
		}
		return old(f)
	}
	err := WriteFile(path, []byte("new"), 0o600)
	if !errors.Is(err, syscall.EIO) || !strings.Contains(err.Error(), path+" written, but not confirmed on the disk") {
		t.Errorf("err: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Errorf("content: %q", got)
	}
	fsync = old

	if os.Geteuid() == 0 {
		t.Skip("root opens any directory")
	}
	shut := filepath.Join(dir, "shut")
	if err := os.Mkdir(shut, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shut, 0o300); err != nil { // write and search, no read
		t.Fatal(err)
	}
	defer os.Chmod(shut, 0o700) //nolint:errcheck // so the temporary directory can be removed
	if err := WriteFile(filepath.Join(shut, "f"), []byte("x"), 0o600); err != nil {
		t.Errorf("a directory it cannot read: %v", err)
	}
}

// Umasked takes the umask off, as creating a file does.
func TestUmasked(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	if got := Umasked(0o644); got != 0o600 {
		t.Errorf("0644 under 077: %o", got)
	}
	if got := Umasked(0o600); got != 0o600 {
		t.Errorf("0600 under 077: %o", got)
	}
	syscall.Umask(0o022)
	if got := Umasked(0o666); got != 0o644 {
		t.Errorf("0666 under 022: %o", got)
	}
}

func TestCreateFileDoesNotReplace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "box")
	calls := record(t, path)
	if err := CreateFile(path, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || !strings.HasSuffix((*calls)[0], `path holds ""`) || !strings.HasSuffix((*calls)[1], `path holds "one"`) {
		t.Fatal(*calls)
	}
	if err := CreateFile(path, []byte("two"), 0600); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "one" || len(entries(t, dir)) != 1 {
		t.Fatalf("file: %q", got)
	}
}

func TestCreateDirect(t *testing.T) {
	file := filepath.Join(t.TempDir(), "box")
	calls := record(t, file)
	if err := CreateDirect(file, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || (*calls)[0] != `file box, path holds "first"` || !strings.HasPrefix((*calls)[1], "dir ") {
		t.Fatalf("flushes: %q", *calls)
	}
	if err := CreateDirect(file, []byte("next"), 0600); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file); string(got) != "first" {
		t.Fatalf("replaced existing file: %q", got)
	}
	fsync = func(*os.File) error { return syscall.EIO }
	if err := CreateDirect(file+"2", nil, 0600); !errors.Is(err, syscall.EIO) {
		t.Fatal(err)
	}
	if _, err := os.Stat(file + "2"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed export left a file")
	}
}
