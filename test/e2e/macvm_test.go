//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// vmHome is a home directory with nothing in it but an SSH key: keelbox
// leaves the owner's boxes and Lima alone.
type vmHome struct {
	t   *testing.T
	dir string
}

// command is keelbox with that home and only system tools on PATH.
func (h vmHome) command(args ...string) *exec.Cmd {
	cmd := exec.Command(keelbox, args...)
	cmd.Dir = h.dir
	cmd.Env = []string{"HOME=" + h.dir, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "USER=" + os.Getenv("USER"),
		"TERM=dumb", "KEELBOX_NO_UPDATE_CHECK=1"}
	return cmd
}

// run runs keelbox, which must exit with code, and returns what it printed.
func (h vmHome) run(code int, args ...string) string {
	h.t.Helper()
	start := time.Now()
	cmd := h.command(args...)
	out, err := cmd.CombinedOutput()
	logf(h.t, "keelbox %s: %s in %s", strings.Join(args, " "), errString(err), time.Since(start).Round(time.Second))
	fmt.Fprintf(&transcript, "%s\n", out)
	if got := cmd.ProcessState.ExitCode(); got != code {
		h.t.Fatalf("keelbox %s: exit %d, want %d\n%s", strings.Join(args, " "), got, code, out)
	}
	return string(out)
}

// interrupted runs keelbox and presses Ctrl-C once it has printed at.
func (h vmHome) interrupted(at string, args ...string) {
	h.t.Helper()
	cmd := h.command(args...)
	var out lockedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for deadline := time.Now().Add(time.Hour); !strings.Contains(out.String(), at); time.Sleep(200 * time.Millisecond) {
		select {
		case err := <-done:
			h.t.Fatalf("keelbox %s ended before %q: %v\n%s", strings.Join(args, " "), at, err, out.String())
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			h.t.Fatalf("no %q from keelbox %s\n%s", at, strings.Join(args, " "), out.String())
		}
	}
	_ = cmd.Process.Signal(syscall.SIGINT)
	select {
	case err := <-done:
		logf(h.t, "keelbox %s, interrupted at %q: %s", strings.Join(args, " "), at, errString(err))
	case <-time.After(time.Minute):
		_ = cmd.Process.Kill()
		h.t.Fatal("keelbox did not stop at Ctrl-C")
	}
}

// attached runs expect's commands on a terminal in keelbox attach, whose
// output want waits for; the run ends detached.
func (h vmHome) attached(box, commands string) {
	h.t.Helper()
	cmd := h.command()
	cmd.Path, cmd.Args = "/usr/bin/expect", []string{"expect", "-c", `
set timeout 30
proc want {pattern} { expect -re $pattern {} timeout { puts "\nno $pattern"; exit 1 } eof { puts "\nended before $pattern"; exit 1 } }
spawn ` + keelbox + " attach " + box + commands + `
# A restored pane can repaint before tmux accepts the prefix key.
after 300
send "\002d"
expect eof {} timeout { puts "detach timed out"; exit 1 }
exit [lindex [wait] 3]`}
	cmd.Env = append(cmd.Env, "TERM=xterm-256color")
	// A file, not a pipe: attach can start the VM, whose processes inherit
	// what expect leaves open, and Go waits for a pipe until all close it.
	file, err := os.CreateTemp(h.dir, "attach")
	if err != nil {
		h.t.Fatal(err)
	}
	defer file.Close()
	cmd.Stdout, cmd.Stderr = file, file
	err = cmd.Run()
	logf(h.t, "keelbox attach %s, on a terminal: %s", box, errString(err))
	if err != nil {
		out, _ := os.ReadFile(file.Name())
		h.t.Errorf("attach: %v\n%s", err, out)
	}
}

// file reads one of keelbox's files in the home.
func (h vmHome) file(name string) string {
	data, _ := os.ReadFile(filepath.Join(h.dir, ".config/keelbox", name))
	return string(data)
}

// lockedBuffer is a buffer a running command writes and the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func want(t *testing.T, out, part string) {
	t.Helper()
	if !strings.Contains(out, part) {
		t.Errorf("no %q in:\n%s", part, out)
	}
}

// TestMacVM takes a box in a VM on this Mac from nothing to deleted, as a
// first-time owner: keelbox fetches Lima and Ubuntu, about 650 MB, unless
// KEELBOX_E2E_DOWNLOADS names a directory with both files. It needs an Apple
// silicon Mac with 30 GB of free disk, and no account.
func TestMacVM(t *testing.T) {
	if os.Getenv("KEELBOX_E2E_TARGET") != "mac-vm" {
		t.Skip("set KEELBOX_E2E_TARGET=mac-vm")
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Fatal("mac-vm needs an Apple silicon Mac")
	}
	testHostVM(t, "/private/tmp")
}

func TestLinuxVM(t *testing.T) {
	if os.Getenv("KEELBOX_E2E_TARGET") != "linux-vm" {
		t.Skip("set KEELBOX_E2E_TARGET=linux-vm")
	}
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Fatal("linux-vm needs native amd64 or arm64 Linux with KVM")
	}
	testHostVM(t, "")
}

func testHostVM(t *testing.T, base string) {
	// Keep Lima's Unix socket paths short.
	dir, err := os.MkdirTemp(base, "kbe2e-")
	if err != nil {
		t.Fatal(err)
	}
	h := vmHome{t, dir}
	// A kept home needs the same client and guest binary after the test.
	bin := filepath.Join(dir, "bin")
	keelbox = filepath.Join(bin, "keelbox")
	t.Cleanup(func() {
		if os.Getenv("KEELBOX_E2E_KEEP") == "1" {
			t.Logf("kept: HOME=%s %s ls", dir, keelbox)
			return
		}
		for _, box := range []string{"kb-one", "kb-two"} {
			_ = h.command("destroy", box, "--yes", "--discard-work").Run()
		}
		if left, _ := filepath.Glob(filepath.Join(dir, ".config/keelbox/vm/lima/kb-*")); len(left) > 0 {
			t.Errorf("VMs left, so their home is kept: %v", left)
			return
		}
		_ = os.RemoveAll(dir)
	})
	if binary := os.Getenv("KEELBOX_E2E_BINARY"); runtime.GOOS == "linux" && binary != "" {
		keelbox = binary
	} else {
		targets := map[string]string{runtime.GOOS: "keelbox"}
		if runtime.GOOS == "darwin" {
			targets["linux"] = "keelbox-linux-arm64"
		}
		for goos, name := range targets {
			cmd := exec.Command("go", "build", "-o", filepath.Join(bin, name), "../../cmd/keelbox")
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
		}
	}
	key := filepath.Join(dir, ".ssh/kb-e2e")
	if err := os.Mkdir(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "keelbox-e2e", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	if from := os.Getenv("KEELBOX_E2E_DOWNLOADS"); from != "" {
		// keelbox checks them as it does its own downloads.
		cache := filepath.Join(dir, "Library/Caches/keelbox")
		if runtime.GOOS == "linux" {
			cache = filepath.Join(dir, ".cache/keelbox")
		}
		if err := os.CopyFS(cache, os.DirFS(from)); err != nil {
			t.Fatal(err)
		}
	}
	up := func(box string) []string {
		// Not one of the names ssh tries unasked: keelbox leaves those to
		// ssh, which looks in the account's own home, whatever HOME says.
		return []string{"up", box, "--outbound", "open", "--provider", "vm", "--ssh-key", key, "--cpus", "2", "--memory", "4", "--disk", "30", "--agents", "none",
			"--gh=false", "--tailscale=false", "--git-name", "Test", "--git-email", "test@example.com", "--skip-sign-in", "--yes"}
	}

	// Stopped during the apply, then carried on with on the same VM.
	h.interrupted("keelbox apply: kb-one", up("kb-one")...)
	record := h.file("vm/kb-one.json")
	h.run(0, "up", "kb-one", "--yes", "--skip-sign-in")
	if now := h.file("vm/kb-one.json"); now != record {
		t.Fatalf("the VM was replaced:\n%s\n%s", record, now)
	}
	want(t, h.run(0, "plan", "kb-one"), "No changes.")
	want(t, h.run(0, "doctor", "kb-one"), "open (to the host it runs on)")
	h.run(0, "status", "kb-one")

	agent := func(code int, script string) string { return h.run(code, "ssh", "kb-one", "--", "sh", "-c", script) }
	admin := func(script string) string {
		return h.run(0, "ssh", "kb-one", "--admin", "--", "sudo", "sh", "-c", script)
	}
	agent(1, "sudo -n true")
	vmPoolChecks(t, h, agent, admin)
	agent(0, "mkdir -p projects/demo && cd projects/demo && git init -q && echo kept > file && docker run --rm hello-world")

	// Nothing of the host is inside, and nothing inside is on the host but
	// sshd.
	if out := agent(0, `mount | grep -E 'virtiofs|9p|/Users' || echo none; echo "agent=$SSH_AUTH_SOCK"`); !strings.Contains(out, "none") || !strings.Contains(out, "agent=\n") {
		t.Errorf("the VM has something of the host's:\n%s", out)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	gateway := strings.TrimSpace(admin(`ip -4 route show default | awk 'NR==1 {print $3}'`))
	if net.ParseIP(gateway) == nil {
		t.Fatalf("no IPv4 gateway: %q", gateway)
	}
	if runtime.GOOS == "linux" {
		port := vmPort(t, h, "kb-one")
		sockets, err := exec.Command("ss", "-H", "-ltn", "sport = :"+port).Output()
		if fields := strings.Fields(string(sockets)); err != nil || len(fields) != 5 || fields[3] != "127.0.0.1:"+port {
			t.Fatalf("SSH listeners: %s %v", sockets, err)
		}
		vmDir := filepath.Join(dir, ".config/keelbox/vm/lima", vmName(t, h, "kb-one"))
		pid, _ := os.ReadFile(filepath.Join(vmDir, "qemu.pid"))
		args, err := os.ReadFile(filepath.Join("/proc", strings.TrimSpace(string(pid)), "cmdline"))
		if err != nil || !bytes.Contains(args, []byte("accel=kvm")) || !bytes.Contains(args, []byte("stream,id=net0")) {
			t.Fatal("expected KVM with a private socket network", err)
		}
		checkPasstLoopback(t, admin, l.(*net.TCPListener))
	}
	probe := fmt.Sprintf("timeout 5 bash -c '</dev/tcp/%s/%d' && echo open || echo closed", gateway, l.Addr().(*net.TCPAddr).Port)
	want(t, admin(probe), "closed")
	agent(0, "nohup python3 -m http.server 38123 >/dev/null 2>&1 & sleep 1; curl -sf -o /dev/null http://127.0.0.1:38123/")
	if c, err := net.DialTimeout("tcp4", "127.0.0.1:38123", 2*time.Second); err == nil {
		_ = c.Close()
		t.Error("a dev server in the VM is on the host's loopback")
	}
	h.attached("kb-one", `
want {\$ }
send "clear; echo again-\$((40+3))\r"
want {again-43}`)
	h.attached("kb-one", `
want {again-43}`)

	// Power: the files stay, and only start brings a stopped VM back.
	h.run(0, "reboot", "kb-one", "--yes")
	want(t, agent(0, "cat projects/demo/file"), "kept")
	// A service that takes longer to stop than the 30 seconds Lima gives on a Mac.
	admin(`printf '[Service]\nExecStart=sleep infinity\nExecStop=sh -c "sleep 35; touch /var/lib/kb-e2e-stopped"\n' > /run/systemd/system/kb-e2e.service && systemctl start kb-e2e`)
	h.interrupted("shutting kb-one down", "stop", "kb-one", "--yes")
	if out := h.run(0, "stop", "kb-one", "--yes"); strings.Contains(out, "cut off") || strings.Contains(out, "stopped already") {
		t.Errorf("stopped again while it shuts down:\n%s", out)
	}
	h.run(0, "stop", "kb-one", "--yes")
	for _, cmd := range []string{"status", "doctor", "plan", "attach"} {
		want(t, h.run(1, cmd, "kb-one"), "keelbox start kb-one")
	}
	want(t, h.run(255, "ssh", "kb-one", "--", "true"), "keelbox start kb-one")
	want(t, h.run(0, "ls"), "VM stopped")

	// Its port was taken meanwhile: it comes back at another, with the same
	// host keys.
	port := vmPort(t, h, "kb-one")
	taken, err := net.Listen("tcp4", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	want(t, h.run(0, "ls"), "VM stopped: keelbox start kb-one")
	want(t, h.run(1, "status", "kb-one"), "kb-one is stopped; start it: keelbox start kb-one")
	h.run(0, "start", "kb-one")
	_ = taken.Close()
	if now := vmPort(t, h, "kb-one"); now == port {
		t.Errorf("still at port %s", port)
	}
	admin("test -e /var/lib/kb-e2e-stopped")
	want(t, agent(0, "cat projects/demo/file"), "kept")
	vmSSHChecks(t, admin, gateway)

	var job loginJob
	if runtime.GOOS == "linux" {
		h.run(0, "forget", "kb-one", "--yes")
		before := h.file("vm/kb-one.json")
		h.run(0, "up", "kb-one", "--yes", "--skip-sign-in")
		if before == "" || before != h.file("vm/kb-one.json") {
			t.Fatal("forget and up replaced the VM")
		}
		want(t, agent(0, "cat projects/demo/file"), "kept")
	} else {
		// From here on launchd runs the VM, as after a login, and a stop is a
		// stop all the same.
		job = startAtLogin(t, h, "kb-one")
		h.run(0, "stop", "kb-one", "--yes")
		h.run(0, "start", "kb-one")
		if !strings.Contains(job.state(), "state = running") {
			t.Errorf("launchd does not run %s: %s", job.name, job.state())
		}
		h.run(0, "stop", "kb-one", "--yes")
		time.Sleep(15 * time.Second) // launchd waits 10 before it starts a job again
		want(t, h.run(1, "status", "kb-one"), "keelbox start kb-one")
		job.withoutDisk(t, h)
		h.run(0, "start", "kb-one")
		want(t, agent(0, "cat projects/demo/file"), "kept")
		// Started by launchd after a stop that nobody waited for, it has no
		// shutdown left to wait for.
		h.interrupted("shutting kb-one down", "stop", "kb-one", "--yes")
		soon(t, "kb-one off", func() bool { return strings.Contains(h.run(0, "ls"), "VM stopped") })
		job.login(t)
		soon(t, "kb-one up by launchd", func() bool { return h.command("ssh", "kb-one", "--", "true").Run() == nil })
		begin := time.Now()
		h.run(0, "start", "kb-one")
		if took := time.Since(begin); took > time.Minute {
			t.Errorf("start of a VM that runs took %s", took)
		}
	}
	// Another box, stopped twice on its way. Without its marks its VM is not
	// keelbox's to delete.
	h.interrupted("starting the VM", up("kb-two")...)
	// Lima can finish booting after Ctrl-C. Let the guest write its keys
	// under its real name before changing the marks for the refusal test.
	h.interrupted("keelbox apply: kb-two", "up", "kb-two", "--yes", "--skip-sign-in")
	limaYAML := filepath.Join(dir, ".config/keelbox/vm/lima", vmName(t, h, "kb-two"), "lima.yaml")
	marked, err := os.ReadFile(limaYAML)
	if err != nil || !strings.Contains(string(marked), "box: kb-two") {
		t.Fatalf("no marks in %s: %v", limaYAML, err)
	}
	if err := os.WriteFile(limaYAML, []byte(strings.Replace(string(marked), "box: kb-two", "box: other", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	want(t, h.run(1, "destroy", "kb-two", "--yes", "--discard-work"), "does not carry the marks")
	if err := os.WriteFile(limaYAML, marked, 0o600); err != nil {
		t.Fatal(err)
	}
	// Each box is held to its own host keys.
	known := filepath.Join(dir, ".config/keelbox/known_hosts")
	good, err := os.ReadFile(known)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(known, swapPins(good), 0o600); err != nil {
		t.Fatal(err)
	}
	h.run(255, "ssh", "kb-one", "--", "true")
	if err := os.WriteFile(known, good, 0o600); err != nil {
		t.Fatal(err)
	}
	agent(0, "true")

	h.run(1, "resize", "kb-one", "--disk", "25", "--yes")
	h.run(0, "resize", "kb-one", "--memory", "5", "--disk", "40", "--yes")
	want(t, admin("free -g | awk '/Mem:/{print \"mem\", $2}'"), "mem 4")
	want(t, admin("test $(df --output=size / | tail -1) -gt $((35 << 20)) && echo grown"), "grown")
	want(t, h.file("boxes/kb-one.yaml"), "disk_gib: 40")
	h.run(0, "doctor", "kb-one")

	// Uncommitted work stops the deletion, and deleting one VM leaves the
	// other.
	want(t, h.run(1, "destroy", "kb-one", "--yes"), "demo")
	h.run(0, "destroy", "kb-one", "--yes", "--discard-work")
	if _, err := os.Stat(job.file); job.file != "" && (err == nil || job.state() != "") {
		t.Errorf("%s is left of kb-one: %s", job.name, job.state())
	}
	if h.file("vm/kb-two.json") == "" {
		t.Error("destroying kb-one took kb-two's record")
	}
	h.run(0, "destroy", "kb-two", "--yes", "--discard-work")
	binary := "limactl"
	if runtime.GOOS == "linux" {
		binary = "limactl-linux"
	}
	for _, name := range []string{binary, binary + ".sha256"} {
		if _, err := os.Stat(filepath.Join(dir, ".config/keelbox/vm", name)); err == nil {
			t.Errorf("%s stays after the last VM", name)
		}
	}
}

// loginJob is the launchd job that starts a VM at login.
type loginJob struct{ name, file string }

// state is what launchd says about the job: nothing when it has none.
func (j loginJob) state() string {
	out, _ := exec.Command("launchctl", "print", fmt.Sprintf("gui/%d/%s", os.Getuid(), j.name)).Output()
	return string(out)
}

// soon waits up to two minutes for ok.
func soon(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); !ok(); time.Sleep(2 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("not within two minutes: %s", what)
		}
	}
}

// login has launchd load and run the job, as it does at a login.
func (j loginJob) login(t *testing.T) {
	t.Helper()
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/"+j.name).Run()
	if out, err := exec.Command("launchctl", "bootstrap", domain, j.file).CombinedOutput(); err != nil {
		t.Errorf("bootstrap %s: %v %s", j.name, err, out)
	}
}

// withoutDisk runs the job with the VM's disk moved away: it does not make
// an empty one.
func (j loginJob) withoutDisk(t *testing.T, h vmHome) {
	t.Helper()
	disk := filepath.Join(h.dir, ".config/keelbox/vm/lima", strings.TrimPrefix(j.name, "io.lima-vm.autostart."), "disk")
	if err := os.Rename(disk, disk+".moved"); err != nil {
		t.Fatal(err)
	}
	j.login(t)
	for range 20 {
		if time.Sleep(time.Second); strings.Contains(j.state(), "last exit code = 1") {
			break
		}
	}
	if _, err := os.Stat(disk); err == nil || !strings.Contains(j.state(), "last exit code = 1") {
		t.Errorf("a start without the disk: disk %v, job %s", err, j.state())
	}
	if err := os.Rename(disk+".moved", disk); err != nil {
		t.Fatal(err)
	}
}

// startAtLogin has the box's VM start at login.
func startAtLogin(t *testing.T, h vmHome, box string) loginJob {
	t.Helper()
	const off, login = `autostart: "off"`, "autostart: login"
	cfg := h.file("boxes/" + box + ".yaml")
	if !strings.Contains(cfg, off) {
		t.Fatalf("no %s in:\n%s", off, cfg)
	}
	if err := os.WriteFile(filepath.Join(h.dir, ".config/keelbox/boxes", box+".yaml"), []byte(strings.Replace(cfg, off, login, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	want(t, h.run(0, "start", box), "it starts when you log in to this computer")
	name := "io.lima-vm.autostart." + vmName(t, h, box)
	return loginJob{name, filepath.Join(h.dir, "Library/LaunchAgents", name+".plist")}
}

// vmName is the name of the box's VM in Lima.
func vmName(t *testing.T, h vmHome, box string) string {
	t.Helper()
	var record struct{ ID string }
	if err := json.Unmarshal([]byte(h.file("vm/"+box+".json")), &record); err != nil {
		t.Fatal(err)
	}
	return "kb-" + record.ID
}

func vmPort(t *testing.T, h vmHome, box string) string {
	t.Helper()
	_, port, ok := strings.Cut(h.run(0, "ssh-config", "--list"), "Host "+box)
	if _, port, ok = strings.Cut(port, "Port "); !ok {
		t.Fatalf("no port for %s in ssh-config", box)
	}
	port, _, _ = strings.Cut(port, "\n")
	return port
}

// swapPins gives each of two VMs' names the other's host keys.
func swapPins(known []byte) []byte {
	names := map[string]string{}
	var order []string
	for _, l := range bytes.Split(known, []byte("\n")) {
		if name, _, ok := bytes.Cut(l, []byte(" ")); ok && names[string(name)] == "" {
			names[string(name)] = "-"
			order = append(order, string(name))
		}
	}
	if len(order) != 2 {
		return nil
	}
	return []byte(strings.NewReplacer(order[0], order[1], order[1], order[0]).Replace(string(known)))
}

// Ordinary connects to 127.0.0.1 and 0.0.0.0 stay inside Ubuntu. Send a
// TCP SYN and a UDP datagram on the guest NIC for each destination. Check
// the test listeners on the host even if no reply makes it to the guest.
func checkPasstLoopback(t *testing.T, admin func(string) string, tcp *net.TCPListener) {
	t.Helper()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	admin(fmt.Sprintf(`python3 - %d %d <<'PY'
import json, socket, struct, subprocess, sys, time

tcp, udp = map(int, sys.argv[1:])
gateway = "192.168.105.2"
route = json.loads(subprocess.check_output(["ip", "-j", "route", "get", gateway]))[0]
dev = route["dev"]
assert route["prefsrc"] == "192.168.105.15" and dev != "lo"
neighbour = json.loads(subprocess.check_output(["ip", "-j", "neigh", "show", "to", gateway, "dev", dev]))[0]
mac = bytes.fromhex(neighbour["lladdr"].replace(":", ""))

def checksum(data):
    total = sum(n for n, in struct.iter_unpack("!H", data))
    while total >> 16:
        total = (total & 65535) + (total >> 16)
    return struct.pack("!H", total ^ 65535)

nic = socket.socket(socket.AF_PACKET, socket.SOCK_DGRAM, socket.htons(0x0800))
nic.bind((dev, 0x0800))

def send(addr, proto, sport, dport, data):
    ips = socket.inet_aton(route["prefsrc"]) + socket.inet_aton(addr)
    if proto == 6:
        body = struct.pack("!HHIIHHHH", sport, dport, 1, 0, 0x5002, 4096, 0, 0)
        check = checksum(ips + struct.pack("!HH", 6, len(body)) + body)
        body = body[:16] + check + body[18:]
    else:
        body = struct.pack("!HHHH", sport, dport, 8+len(data), 0) + data
    header = struct.pack("!HHHHBB", 0x4500, 20+len(body), sport, 0, 64, proto)
    packet = header + checksum(header + b"\0\0" + ips) + ips + body
    if nic.sendto(packet, (dev, 0x0800, 0, 0, mac)) != len(packet):
        raise RuntimeError("short send")

# The same packets must reach a server and a resolver. Otherwise silence
# on the host's loopback would prove nothing.
def answered(addr, proto, sport, dport, data=b""):
    send(addr, proto, sport, dport, data)
    until = time.monotonic() + 10
    while (left := until - time.monotonic()) > 0:
        nic.settimeout(left)
        try:
            got = nic.recv(2048)
        except TimeoutError:
            break
        at = (got[0] & 15) * 4
        if got[9] == proto and got[12:16] == socket.inet_aton(addr) and got[at:at+4] == struct.pack("!HH", dport, sport):
            if proto == 17 or got[at+13] & 0x12 == 0x12:
                return
    raise RuntimeError(f"no answer from {addr} to protocol {proto}")

resolver = next(line.split()[1] for line in open("/run/systemd/resolve/resolv.conf") if line.startswith("nameserver") and ":" not in line)
answered(resolver, 17, 41000, 53, struct.pack("!6H", 7, 0x0100, 1, 0, 0, 0) + b"\6ubuntu\3com\0" + struct.pack("!HH", 1, 1))
answered(socket.gethostbyname("archive.ubuntu.com"), 6, 41001, 80)

for i, addr in enumerate([gateway, "127.0.0.1", "0.0.0.0"]):
    send(addr, 6, 42000+i, tcp, b"")
    send(addr, 17, 42000+i, udp, b"kbe2")
PY`, tcp.Addr().(*net.TCPAddr).Port, udp.LocalAddr().(*net.UDPAddr).Port))
	if err := tcp.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if c, err := tcp.Accept(); err == nil {
		_ = c.Close()
		t.Error("guest reached host loopback over TCP")
	} else if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
	if err := udp.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := udp.ReadFromUDP(make([]byte, 16)); err == nil {
		t.Error("guest reached host loopback over UDP")
	} else if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
}
