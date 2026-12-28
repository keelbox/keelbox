package vm

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestStoppedInstance(t *testing.T) {
	dir := t.TempDir()
	put := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(stopped, known bool) {
		t.Helper()
		if s, k := stoppedInstance(dir); s != stopped || k != known {
			t.Errorf("stopped=%v known=%v, want %v %v", s, k, stopped, known)
		}
	}
	boot, err := bootSession()
	if err != nil {
		t.Fatal(err)
	}
	put("lima.yaml", "vmType: vz")
	put("boot-session.tmp", boot)
	check(true, true)
	put("vz.pid", strconv.Itoa(os.Getpid()))
	check(false, true)
	put("ha.pid", strconv.Itoa(os.Getpid()))
	check(false, true)
	put("boot-session.tmp", "00000000-0000-0000-0000-000000000000")
	check(true, true) // both PIDs reused after a reboot
	put("boot-session.tmp", "not a boot ID")
	check(false, false)
	put("boot-session.tmp", boot)
	put("ha.pid", "unreadable")
	check(false, true) // the driver is still running
	put("vz.pid", "2147483647")
	check(false, false)
	put("ha.pid", "2147483647") // no such PID
	put("vz.pid", strconv.Itoa(os.Getpid()))
	check(false, true)
	put("vz.pid", "2147483647")
	check(true, true)
	if _, err := os.Stat(filepath.Join(dir, "vz.pid")); err != nil {
		t.Errorf("removed a dead process's file: %v", err)
	}
	put("qemu.pid", strconv.Itoa(os.Getpid())) // the driver on Linux
	check(false, true)
}
