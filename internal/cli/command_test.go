package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKeelboxCommandNamesTheCopyThatRuns(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	old := selfExe
	t.Cleanup(func() { selfExe = old })
	program := func(parts ...string) string {
		p := filepath.Join(append([]string{home}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(p), 0o755); err != nil { //nolint:gosec // a stand-in program
			t.Fatal(err)
		}
		return p
	}
	installed := program("bin", "keelbox")
	copied := program("test-build", "keelbox")
	spaced := program("test build", "keelbox")
	links := filepath.Join(home, "links")
	if err := os.MkdirAll(links, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(installed, filepath.Join(links, "keelbox")); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, exe, path, want string }{
		{"the installed copy", installed, filepath.Dir(installed), "keelbox"},
		{"a link to this copy", installed, links, "keelbox"},
		{"another copy on PATH", copied, filepath.Dir(installed), "~/test-build/keelbox"},
		{"nothing on PATH", copied, filepath.Join(home, "empty"), "~/test-build/keelbox"},
		{"a path with a space", spaced, filepath.Dir(installed), "'" + spaced + "'"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PATH", tt.path)
			selfExe = func() (string, error) { return tt.exe, nil }
			if got := keelboxCommand(); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}
