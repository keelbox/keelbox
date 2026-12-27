package vm

import (
	"context"
	"os"
	"path/filepath"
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
  "-M none -netdev help") echo "socket user" ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if !qemuHas(t.Context(), exe, "-accel", "kvm") || !qemuHas(t.Context(), exe, "-netdev", "socket") {
		t.Fatal("could not probe QEMU without a default board")
	}
	if qemuHas(t.Context(), exe, "-netdev", "kvm") {
		t.Fatal("accepted an absent backend")
	}
}
