package vm

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/keelbox/keelbox/internal/system"
)

func qemu(arch string) string { return "/usr/bin/qemu-system-" + machine(arch) }

func installVMTools(arch string) string {
	ubuntu, fedora := "qemu-system-x86 ovmf", "qemu-system-x86 edk2-ovmf"
	if arch == "arm64" {
		ubuntu, fedora = "qemu-system-arm qemu-efi-aarch64", "qemu-system-aarch64 edk2-aarch64"
	}
	return ". On Ubuntu 26.04, run sudo apt install " + ubuntu + " qemu-utils passt openssh-client" +
		". On Fedora 44, run sudo dnf install " + fedora + " qemu-img passt openssh-clients"
}

// --no-map-gw alone leaves direct destinations open. passt rejected
// loopback in f15be719 and 0.0.0.0 for TCP in 3b59b974, then for UDP
// in 1db4f773. The first tag with all three was 2024_12_11.09478d5.
// Accept upstream tags and the package versions from Debian and Fedora.
var passtVersion = regexp.MustCompile(`^passt (?:(?:0\.0~git)?(\d{8}|\d{4}_\d{2}_\d{2})\.|0\^(\d{8})\.g)[0-9a-f]{7,40}(?:[-+~][0-9a-zA-Z._+~-]+)?$`)

func passtProblem(ctx context.Context, exe, arch string) string {
	out, err := system.ParsedCommand(ctx, exe, "--version").CombinedOutput()
	if ctx.Err() != nil {
		return ProbeTimeout
	}
	line, _, _ := strings.Cut(string(out), "\n")
	var date string
	if m := passtVersion.FindStringSubmatch(line); m != nil {
		date = strings.ReplaceAll(cmp.Or(m[1], m[2]), "_", "")
	}
	const need = "keelbox needs a dated passt build from 2024-12-11 or later"
	if _, parseErr := time.Parse("20060102", date); err != nil || parseErr != nil {
		line = strings.Map(func(r rune) rune {
			if !unicode.IsPrint(r) {
				return -1
			}
			return r
		}, line)
		return fmt.Sprintf("passt --version printed %.120q. ", line) + need + ". Ubuntu 24.04's package is too old" + installVMTools(arch)
	}
	if date < "20241211" {
		return line + " is too old. " + need + installVMTools(arch)
	}
	out, err = system.ParsedCommand(ctx, exe, "--help").CombinedOutput()
	if ctx.Err() != nil {
		return ProbeTimeout
	}
	if err != nil || !strings.Contains(string(out), "--no-map-gw") || !strings.Contains(string(out), "--fd") {
		return "update passt to a version with --fd and --no-map-gw" + installVMTools(arch)
	}
	return ""
}

func linuxProblem(ctx context.Context, arch string) string {
	if os.Geteuid() == 0 {
		return "run keelbox as your own user, without sudo"
	}
	dev, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if errors.Is(err, os.ErrPermission) {
		return "no access to /dev/kvm. On Ubuntu, run sudo usermod -aG kvm \"$USER\" and log out and back in"
	}
	if err != nil {
		return "no usable /dev/kvm. Enable hardware virtualisation in the firmware or nested KVM on the outer host"
	}
	_ = dev.Close()
	if problem := linuxTools(ctx, arch); problem != "" {
		return problem
	}
	if os.Getenv(LoginInstanceEnv) != "" {
		// A lingering user manager can start before DHCP. Wait here,
		// never by restarting a service the owner may have stopped.
		ready, stop := context.WithTimeout(ctx, time.Minute)
		defer stop()
		if waitForNetwork(ready, resolver, defaultRoute, time.Second) {
			return ""
		}
		return "passt needs an IPv4 default route and DNS. Connect to the network"
	}
	if resolver() == "" {
		return "passt needs IPv4 DNS. Set a non-loopback nameserver in /etc/resolv.conf or configure systemd-resolved with an IPv4 upstream"
	}
	return ""
}

// ProbeTimeout calls for a retry of the command, not a package change.
const ProbeTimeout = "checking QEMU and passt took too long"

const probeLimit = 20 * time.Second

func linuxTools(ctx context.Context, arch string) (problem string) {
	probe, cancel := context.WithTimeout(ctx, probeLimit)
	defer cancel()
	defer func() {
		if errors.Is(probe.Err(), context.DeadlineExceeded) {
			problem = ProbeTimeout
		}
	}()
	uname, err := system.ParsedCommand(probe, "/usr/bin/uname", "-m").Output()
	if err != nil || strings.TrimSpace(string(uname)) != machine(arch) {
		return "use the native Linux build of keelbox on amd64 or arm64"
	}
	firmware := []string{
		"/usr/share/OVMF/OVMF_CODE_4M.fd",
		"/usr/share/OVMF/OVMF_CODE.fd",
		"/usr/share/edk2/x64/OVMF_CODE.4m.fd",
		"/usr/share/edk2/ovmf/OVMF_CODE_4M.qcow2",
		"/usr/share/edk2/ovmf/OVMF_CODE.fd",
		"/usr/share/qemu/ovmf-x86_64-4m.bin",
		"/usr/share/qemu/ovmf-x86_64.bin",
	}
	if arch == "arm64" {
		firmware = []string{
			"/usr/share/AAVMF/AAVMF_CODE.fd",
			"/usr/share/qemu-efi-aarch64/QEMU_EFI.fd",
			"/usr/share/edk2/aarch64/QEMU_CODE.fd",
			"/usr/share/qemu/aavmf-aarch64-code.bin",
		}
	}
	install := installVMTools(arch)
	for _, path := range []string{qemu(arch), "/usr/bin/qemu-img", "/usr/bin/passt", "/usr/bin/ssh", "/usr/bin/ssh-keygen", "/usr/bin/scp"} {
		if _, err := exec.LookPath(path); err != nil {
			return "missing " + path + install
		}
	}
	if !slices.ContainsFunc(firmware, func(path string) bool { fi, err := os.Stat(path); return err == nil && fi.Mode().IsRegular() }) {
		return "missing UEFI firmware" + install
	}
	if !qemuHas(probe, qemu(arch), "-accel", "kvm") {
		return "QEMU needs KVM support" + install
	}
	if !qemuHas(probe, qemu(arch), "-netdev", "stream") {
		return "QEMU needs the stream network backend, of 7.2 or later" + install
	}
	return passtProblem(probe, "/usr/bin/passt", arch)
}

// Arm QEMU has no default machine. Select none for both feature
// queries, just as Lima does before it starts a VM.
func qemuHas(ctx context.Context, exe, option, feature string) bool {
	out, err := system.ParsedCommand(ctx, exe, "-M", "none", option, "help").Output()
	return err == nil && slices.Contains(strings.Fields(string(out)), feature)
}

// A static nameserver may be present before passt has an interface to use.
func defaultRoute() bool {
	data, _ := os.ReadFile("/proc/net/route")
	return hasDefaultRoute(string(data))
}

func hasDefaultRoute(routes string) bool {
	for line := range strings.Lines(routes) {
		// Linux columns: interface, destination, gateway, flags, refcount,
		// use, metric, mask. Require an up, non-reject route to 0.0.0.0/0.
		f := strings.Fields(line)
		if len(f) < 8 || f[0] == "lo" || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		const up, reject = 0x1, 0x200
		if flags, err := strconv.ParseUint(f[3], 16, 32); err == nil && flags&up != 0 && flags&reject == 0 {
			return true
		}
	}
	return false
}

func waitForNetwork(ctx context.Context, lookup func() string, routed func() bool, interval time.Duration) bool {
	for lookup() == "" || !routed() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(interval):
		}
	}
	return true
}

// passt supplies the guest's DNS by DHCP. Skip local stubs and use the
// upstream server on systems running systemd-resolved.
func resolver() string {
	for _, path := range []string{"/etc/resolv.conf", "/run/systemd/resolve/resolv.conf"} {
		data, _ := os.ReadFile(path)
		for line := range strings.Lines(string(data)) {
			f := strings.Fields(line)
			if len(f) >= 2 && f[0] == "nameserver" {
				if ip, err := netip.ParseAddr(f[1]); err == nil && ip.Is4() && ip.IsGlobalUnicast() {
					return ip.String()
				}
			}
		}
	}
	return ""
}

const qemuHelper = "KEELBOX_VM_QEMU"

// Lima runs QEMU in the instance directory and logs its stderr only
// at debug level. Report launcher failures to Start in that directory.
const qemuError = "keelbox-qemu.err"

// Lima invokes the current executable in place of QEMU, including for
// feature probes. Keep this environment private to the Lima child.
func qemuEnv() ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if strings.ContainsAny(exe, "'\n") {
		return nil, errors.New("move keelbox to a path without quotes or newlines")
	}
	return []string{"QEMU_SYSTEM_" + strings.ToUpper(machine(runtime.GOARCH)) + "='" + exe + "'", qemuHelper + "=1"}, nil
}

var sshForward = regexp.MustCompile(`^user,id=net0,net=[0-9./]+,dhcpstart=[0-9.]+,hostfwd=tcp:127\.0\.0\.1:([0-9]+)-:22$`)

// qemuNetwork accepts one native KVM machine and one loopback SSH forward.
// A change in Lima's command line must not quietly restore SLIRP, whose
// gateway exposes services bound only to the host's loopback.
func qemuNetwork(args []string) (int, string, error) {
	index, port, kvm := -1, "", false
	for i, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		switch strings.TrimLeft(arg, "-") {
		case "machine":
			if kvm || i+1 == len(args) || (args[i+1] != "q35,accel=kvm" && args[i+1] != "virt,accel=kvm") {
				return 0, "", errors.New("expected one KVM machine")
			}
			kvm = true
		case "netdev":
			if index != -1 || i+1 == len(args) {
				return 0, "", errors.New("expected one QEMU network")
			}
			m := sshForward.FindStringSubmatch(args[i+1])
			if m == nil {
				return 0, "", errors.New("expected a loopback SSH forward")
			}
			index, port = i+1, m[1]
		case "M", "accel", "net", "nic":
			return 0, "", fmt.Errorf("unexpected QEMU option %s", arg)
		}
	}
	if !kvm || index == -1 {
		return 0, "", errors.New("expected KVM and a loopback SSH forward")
	}
	return index, port, nil
}

// QEMUHelper runs only in the child Lima launched as QEMU. A connected
// socket ties passt's lifetime to QEMU, including on an interrupted boot.
// Exec keeps the PID and signal handling Lima expects.
func QEMUHelper(args []string) (handled bool, err error) {
	if runtime.GOOS != "linux" || os.Getenv(qemuHelper) != "1" {
		return false, nil
	}
	exe := qemu(runtime.GOARCH)
	run := func() error { return syscall.Exec(exe, append([]string{exe}, args...), os.Environ()) }
	switch strings.Join(args, " ") {
	case "--version", "-M none -accel help", "-M none -netdev help", "-machine help", "-cpu help -machine q35", "-cpu help -machine virt":
		return true, run()
	}
	defer func() {
		if err != nil {
			if f, openErr := os.OpenFile(qemuError, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); openErr == nil {
				fmt.Fprintln(f, err)
				_ = f.Close()
			}
		}
	}()
	i, port, err := qemuNetwork(args)
	if err != nil {
		return true, err
	}
	dns := resolver()
	if dns == "" {
		return true, errors.New("no upstream IPv4 nameserver")
	}
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return true, err
	}
	guest, network := os.NewFile(uintptr(pair[0]), "qemu"), os.NewFile(uintptr(pair[1]), "passt")
	defer guest.Close()
	defer network.Close()
	syscall.CloseOnExec(pair[0])
	syscall.CloseOnExec(pair[1])
	probe, cancelProbe := context.WithTimeout(context.Background(), probeLimit)
	problem := passtProblem(probe, "/usr/bin/passt", runtime.GOARCH)
	cancelProbe()
	if problem != "" {
		return true, errors.New(problem)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := startPasst(ctx, "/usr/bin/passt", dns, port, network); err != nil {
		return true, err
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, guest.Fd(), syscall.F_SETFD, 0); errno != 0 {
		return true, errno
	}
	// Not -netdev socket: QEMU 10.2 watches that one through io_uring, whose
	// late wakeups make it read an empty socket and abort the VM. Fixed
	// upstream in 2f19344d0343, after 10.2.1. stream polls for itself.
	args[i] = "stream,id=net0,server=off,addr.type=fd,addr.str=" + strconv.Itoa(pair[0])
	return true, run()
}

// In daemon mode passt's parent exits successfully only after setting up
// the listeners and forking. Dialling the port could find someone else's
// listener instead. The child still exits when QEMU closes the socket.
func startPasst(ctx context.Context, exe, dns, port string, network *os.File) error {
	cmd := exec.CommandContext(ctx, exe, "-1", "-F", "3",
		"-4", "--no-map-gw", "-a", "192.168.105.15", "-n", "24", "-g", linuxGateway,
		"-D", dns, "--search", "none", "-t", "127.0.0.1/"+port+":22", "-u", "none")
	cmd.ExtraFiles = []*os.File{network}
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return fmt.Errorf("starting passt: %w", ctx.Err())
	}
	if err != nil {
		return fmt.Errorf("starting passt: %w%s", err, lastMessage(string(out)))
	}
	return nil
}
