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

func TestLinuxToolsTimeout(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if got := linuxTools(ctx, "amd64"); got != ProbeTimeout {
		t.Errorf("timeout: %q", got)
	}
	if got := passtProblem(ctx, "/usr/bin/passt", "amd64"); got != ProbeTimeout {
		t.Errorf("launcher timeout: %q", got)
	}
	exe := filepath.Join(t.TempDir(), "passt")
	script := `#!/bin/sh
case "$1" in
  --version) echo "passt 2024_12_11.09478d5" ;;
  --help) exec sleep 5 ;;
esac
`
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	help, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	if got := passtProblem(help, exe, "amd64"); got != ProbeTimeout {
		t.Errorf("passt --help timeout: %q", got)
	}
}

func TestPasstPrerequisites(t *testing.T) {
	for _, tc := range []struct{ arch, ubuntu, fedora string }{
		{"amd64", "qemu-system-x86 ovmf", "qemu-system-x86 edk2-ovmf"},
		{"arm64", "qemu-system-arm qemu-efi-aarch64", "qemu-system-aarch64 edk2-aarch64"},
	} {
		got := installVMTools(tc.arch)
		if !strings.Contains(got, "On Ubuntu 26.04, run sudo apt install "+tc.ubuntu+" qemu-utils passt openssh-client") ||
			!strings.Contains(got, "On Fedora 44, run sudo dnf install "+tc.fedora+" qemu-img passt openssh-clients") {
			t.Errorf("%s: %s", tc.arch, got)
		}
	}
	exe := filepath.Join(t.TempDir(), "passt")
	for _, tc := range []struct{ version, want string }{
		{"unknown version", `printed "passt unknown version"`},
		{"0.0~git20240220.1e6f92b-1", "too old"},
		{"2024_11_27.c0fbc7e", "too old"},
		{"0.0~git20241210.1234567-1", "too old"},
		{"0^20241210.g4f2c8e7-2.fc41.x86_64", "too old"},
		{"2024_12_11.09478d5", ""},
		{"20241211.09478d5", ""},
		{"0.0~git20250217.a1e48a0-1", ""},
		{"0.0~git20260120.386b5f5-1ubuntu0.1", ""},
		{"0^20250121.g4f2c8e7-2.fc41.x86_64", ""},
		{"0^20260120.g386b5f5-1.fc44", ""},
		{"2026_12_23.4f22a85", ""},
		{"2026_13_23.4f22a85", `printed "passt 2026_13_23.4f22a85"`},
		{"unknown version 2026_12_23.4f22a85", `printed "passt unknown version 2026_12_23.4f22a85"`},
		{"a\033b\tc\rd" + strings.Repeat("x", 200), `printed "passt abcd` + strings.Repeat("x", 110) + `"`},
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
		if tc.want == "" {
			if why != "" {
				t.Errorf("rejected passt %q: %s", tc.version, why)
			}
			continue
		}
		if !strings.Contains(why, tc.want+". keelbox needs a dated passt build from 2024-12-11 or later") ||
			strings.Contains(why, "Ubuntu 24.04's package is too old") != strings.HasPrefix(tc.want, "printed") || strings.Contains(why, "Copyright") {
			t.Errorf("passt %q: %q", tc.version, why)
		}
	}
}

func TestPasstStartup(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "passt")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$0.args"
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
	want := []string{"-1", "-F", "3", "-4", "--no-map-gw", "-a", "192.168.105.15", "-n", "24", "-g", linuxGateway,
		"-D", "192.0.2.1", "--search", "none", "-t", "127.0.0.1/48200:22", "-u", "none"}
	if got := string(args); got != strings.Join(want, "\n")+"\n" {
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
