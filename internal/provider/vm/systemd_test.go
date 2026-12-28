package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnitQuoting(t *testing.T) {
	r := &Record{Box: "blue", ID: "0123456789ab"}
	unit := r.unitText(`/a $HOME/%n/"keelbox"`, `/a $HOME/%n/"blue".yaml`)
	for _, want := range []string{
		`ExecStart="/a $HOME/%%n/\"keelbox\"" start "/a $$HOME/%%n/\"blue\".yaml"`,
		`ExecStop="/a $HOME/%%n/\"keelbox\"" __vm-poweroff blue`,
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("missing %s in:\n%s", want, unit)
		}
	}
}

func TestHomebrewLoginUpgrade(t *testing.T) {
	prefix := t.TempDir()
	keg := func(version string) string {
		t.Helper()
		path := filepath.Join(prefix, "Cellar/keelbox", version, "bin/keelbox")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(version), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	old, next := keg("1"), keg("2")
	link := filepath.Join(prefix, "opt/keelbox")
	if err := os.Mkdir(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	pointTo := func(exe string) {
		t.Helper()
		if err := os.Symlink(filepath.Dir(filepath.Dir(exe)), link); err != nil {
			t.Fatal(err)
		}
	}
	pointTo(old)
	r := &Record{Box: "blue", ID: "0123456789ab"}
	unit := r.unitText(old, filepath.Join(prefix, "blue.yaml"))
	// Running a different keg explicitly must not select the linked copy.
	if !strings.Contains(r.unitText(next, "blue.yaml"), next) {
		t.Fatal("used a link pointing at a different executable")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	pointTo(next)
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(link, "bin/keelbox")
	for _, cmd := range []string{"ExecStart", "ExecStop"} {
		if !strings.Contains(unit, cmd+"=\""+stable+"\" ") || !sameDir(stable, next) {
			t.Errorf("%s no longer reaches the installed version:\n%s", cmd, unit)
		}
	}
}

func TestConcurrentLoginPortReservations(t *testing.T) {
	v := New(filepath.Join(t.TempDir(), "vm"), "", nil)
	if err := os.Mkdir(v.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// All four login services need a replacement. None has bound its
	// new port yet, so only the saved records distinguish their choices.
	const count = 4
	start := make(chan struct{})
	done := make(chan error, count)
	for i := range count {
		r := &Record{Box: fmt.Sprintf("box%d", i), ID: fmt.Sprintf("%012x", i), Created: true, Port: 47000 + i}
		if err := v.save(r); err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			done <- v.reservePort(r)
		}()
	}
	close(start)
	for range count {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	owners := map[int]string{}
	for i := range count {
		r, err := v.Load(fmt.Sprintf("box%d", i))
		if err != nil || r == nil {
			t.Fatalf("load box%d: %v", i, err)
		}
		if other := owners[r.Port]; other != "" || r.Port < v.FirstPort {
			t.Errorf("%s and %s reserved port %d", other, r.Box, r.Port)
		}
		owners[r.Port] = r.Box
	}
}
