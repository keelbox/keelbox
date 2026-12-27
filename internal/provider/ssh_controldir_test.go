package provider

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A long temporary directory, like macOS's /var/folders/.../T/, must not
// push ssh's control socket path past the Unix socket limit.
func TestControlDirFitsSocketLimit(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("x", 60))
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{long, t.TempDir()} {
		dir, err := controlDir(base)
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		if n := len(dir) + 1 + 40 + 17; n >= sunPathMax {
			t.Errorf("base %s: temporary socket path %d bytes, limit %d", base, n, sunPathMax)
		}
		if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("base %s: %v, mode %v", base, err, fi.Mode())
		}
	}
	// the macOS case: base itself long, so /tmp is used
	dir, err := controlDir("/var/folders/1f/kjqs91_97f38__jxdlj4mlkh0000gn/T")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if !strings.HasPrefix(dir, "/tmp/keelbox-ssh-") {
		t.Errorf("long base: got %s, want under /tmp", dir)
	}
}

func TestControlDirFallback(t *testing.T) {
	t.Chdir(t.TempDir()) // Use relative paths to control the base length.
	// With 10 random digits and OpenSSH's temporary suffix, a 22-byte
	// base leaves exactly one byte for the terminating NUL.
	fits := strings.Repeat("x", 22)
	for _, tc := range []struct{ base, wantParent string }{
		{fits, fits},
		{fits + "x", "/tmp"},
		{strings.Repeat("x", 35), "/tmp"},
	} {
		if err := os.Mkdir(tc.base, 0o700); err != nil {
			t.Fatal(err)
		}
		dir, err := controlDir(tc.base)
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		if got := filepath.Dir(dir); got != tc.wantParent {
			t.Errorf("base length %d: got parent %q, want %q", len(tc.base), got, tc.wantParent)
		}
	}
}
