package vm

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestQEMUNetwork(t *testing.T) {
	const netdev = "user,id=net0,net=192.168.5.0/24,dhcpstart=192.168.5.15,hostfwd=tcp:127.0.0.1:48209-:22"
	for _, machine := range []string{"q35", "virt"} {
		args := []string{"-machine", machine + ",accel=kvm", "-netdev", netdev}
		if i, p, err := qemuNetwork(args); err != nil || i != 3 || p != "48209" {
			t.Errorf("%s: %d %q %v", machine, i, p, err)
		}
	}
	for _, s := range []string{
		"-machine virt,accel=tcg -netdev " + netdev,
		"-machine virt,accel=kvm -M virt,accel=tcg -netdev " + netdev,
		"-machine virt,accel=kvm -netdev " + netdev + " --netdev user",
		"-machine virt,accel=kvm -accel tcg -netdev " + netdev,
		"-machine q35,accel=kvm -netdev " + strings.Replace(netdev, "127.0.0.1", "0.0.0.0", 1),
		"-machine q35,accel=kvm -netdev " + netdev + ",hostfwd=tcp::9000-:9000",
		"-machine q35,accel=kvm -netdev " + netdev + " -netdev user",
		"-machine q35,accel=kvm -netdev " + netdev + " -nic user",
		"-machine q35,accel=kvm -netdev",
		"-machine q35,accel=kvm",
	} {
		if _, _, err := qemuNetwork(strings.Fields(s)); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
}

func TestLoginWaitsForDNS(t *testing.T) {
	calls := 0
	lookup := func() string {
		calls++
		if calls < 3 {
			return ""
		}
		return "192.0.2.1"
	}
	if !waitForNetwork(t.Context(), lookup, func() bool { return true }, time.Millisecond) || calls != 3 {
		t.Fatal("did not wait for DNS")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if waitForNetwork(ctx, lookup, func() bool { return false }, time.Hour) {
		t.Fatal("waited past cancellation")
	}
}

func TestLoginWaitsForRouteWithStaticDNS(t *testing.T) {
	const notReady = `Iface Destination Gateway Flags RefCnt Use Metric Mask
lo 00000000 00000000 0001 0 0 0 00000000
eth0 00000000 00000000 0001 0 0 0 000000FF
eth0 00000000 00000000 0000 0 0 0 00000000
eth0 00000000 00000000 0201 0 0 0 00000000
`
	calls := 0
	routed := func() bool {
		calls++
		routes := notReady
		if calls >= 3 {
			routes += "eth0 00000000 0100000A 0003 0 0 100 00000000\n"
		}
		return hasDefaultRoute(routes)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if !waitForNetwork(ctx, func() string { return "192.0.2.1" }, routed, time.Millisecond) || calls != 3 {
		t.Fatalf("route checked %d times", calls)
	}
}

func TestQEMUProbesWithoutDefaultMachine(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "qemu-system-aarch64")
	script := `#!/bin/sh
case "$*" in
  "-M none -accel help") echo "tcg kvm" ;;
  "-M none -netdev help") echo "stream user" ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if !qemuHas(t.Context(), exe, "-accel", "kvm") || !qemuHas(t.Context(), exe, "-netdev", "stream") {
		t.Fatal("could not probe QEMU without a default board")
	}
	if qemuHas(t.Context(), exe, "-netdev", "kvm") {
		t.Fatal("accepted an absent backend")
	}
}

func TestPasstPrerequisites(t *testing.T) {
	for arch, packages := range map[string]string{"amd64": "qemu-system-x86 ovmf", "arm64": "qemu-system-arm qemu-efi-aarch64"} {
		if !strings.Contains(installVMTools(arch), "Ubuntu 26.04, run sudo apt install "+packages+" qemu-utils passt openssh-client") {
			t.Errorf("%s: %s", arch, installVMTools(arch))
		}
	}
	exe := filepath.Join(t.TempDir(), "passt")
	for _, tc := range []struct {
		version string
		ok      bool
	}{
		{"unknown version", false},
		{"0.0~git20240220.1e6f92b-1", false},
		{"2024_11_27.c0fbc7e", false},
		{"0.0~git20241210.1234567-1", false},
		{"2024_12_11.09478d5", true},
		{"0.0~git20250217.a1e48a0-1", true},
		{"0.0~git20260120.386b5f5-1ubuntu0.1", true},
		{"2026_12_23.4f22a85", true},
		{"2026_13_23.4f22a85", false},
		{"unknown version 2026_12_23.4f22a85", false},
	} {
		script := `#!/bin/sh
case "$1" in
  --version) echo "passt ` + tc.version + `"; echo Copyright ;;
  --help) echo "--fd --no-map-gw" ;;
  *) exit 1 ;;
esac
`
		if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		why := passtProblem(t.Context(), exe, "amd64")
		if (why == "") != tc.ok || !tc.ok && (!strings.Contains(why, "24.04") || !strings.Contains(why, "26.04")) {
			t.Errorf("passt %s: %q", tc.version, why)
		}
	}
}

func TestPasstStartup(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "passt")
	script := `#!/bin/sh
echo "$@" > "$0.args"
case "$*" in
  *127.0.0.1/48201:22*) echo "address already in use" >&2; exit 1 ;;
  *127.0.0.1/48202:22*) exec sleep 1 ;;
esac
`
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	start := func(ctx context.Context, port string) error {
		return startPasst(ctx, exe, "192.0.2.1", port, os.Stdin)
	}
	if err := start(t.Context(), "48200"); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(exe + ".args")
	if got := string(args); strings.Contains(got, "-e") || strings.Contains(got, "-f") || !strings.Contains(got, "--no-map-gw") || !strings.Contains(got, "-t 127.0.0.1/48200:22 -u none") {
		t.Errorf("passt arguments: %s", got)
	}
	if err := start(t.Context(), "48201"); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("lost bind error: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := start(ctx, "48202"); err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Errorf("startup timeout: %v", err)
	}
}

func TestQEMUReportsFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux launcher")
	}
	t.Chdir(t.TempDir())
	t.Setenv(qemuHelper, "1")
	ok, err := QEMUHelper([]string{"-netdev", "unexpected"})
	msg, _ := os.ReadFile(qemuError)
	if !ok || err == nil || strings.TrimSpace(string(msg)) != err.Error() {
		t.Fatalf("launcher reported %q for %v", msg, err)
	}
}
