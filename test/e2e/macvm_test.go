//go:build e2e

package e2e

import (
	"bytes"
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

// macHome is a home directory with nothing in it but an SSH key: keelbox
// starts as on a Mac it has never run on, and leaves its owner's boxes, Lima
// and Homebrew alone.
type macHome struct {
	t   *testing.T
	dir string
}

// command is keelbox with that home and only the tools macOS comes with.
func (h macHome) command(args ...string) *exec.Cmd {
	cmd := exec.Command(keelbox, args...)
	cmd.Dir = h.dir
	cmd.Env = []string{"HOME=" + h.dir, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "USER=" + os.Getenv("USER"),
		"TERM=dumb", "KEELBOX_NO_UPDATE_CHECK=1"}
	return cmd
}

// run runs keelbox, which must exit with code, and returns what it printed.
func (h macHome) run(code int, args ...string) string {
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
func (h macHome) interrupted(at string, args ...string) {
	h.t.Helper()
	cmd := h.command(args...)
	var out lockedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for deadline := time.Now().Add(20 * time.Minute); !strings.Contains(out.String(), at); time.Sleep(200 * time.Millisecond) {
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

// file reads one of keelbox's files in the home.
func (h macHome) file(name string) string {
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
// first-time owner: keelbox fetches Lima and Ubuntu, about 650 MB. It needs
// an Apple silicon Mac with 30 GB of free disk, and no account.
func TestMacVM(t *testing.T) {
	if os.Getenv("KEELBOX_E2E_TARGET") != "mac-vm" {
		t.Skip("set KEELBOX_E2E_TARGET=mac-vm")
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Fatal("mac-vm needs an Apple silicon Mac")
	}
	workDir = t.TempDir()
	keelbox = filepath.Join(workDir, "keelbox")
	for goos, name := range map[string]string{"darwin": "keelbox", "linux": "keelbox-linux-arm64"} {
		cmd := exec.Command("go", "build", "-o", filepath.Join(workDir, name), "../../cmd/keelbox")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOARCH=arm64", "GOOS="+goos)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
	}
	// A short path: a socket's path has a limit of 104 bytes.
	dir, err := os.MkdirTemp("/private/tmp", "kbe2e-")
	if err != nil {
		t.Fatal(err)
	}
	h := macHome{t, dir}
	t.Cleanup(func() {
		if os.Getenv("KEELBOX_E2E_KEEP") == "1" {
			t.Logf("kept: HOME=%s %s ls", dir, keelbox)
			return
		}
		for _, box := range []string{"kb-one", "kb-two"} {
			_ = h.command("destroy", box, "--yes", "--discard-work").Run()
		}
		if left, _ := filepath.Glob(filepath.Join(dir, ".config/keelbox/vm/lima/keelbox-*")); len(left) > 0 {
			t.Errorf("VMs left, so their home is kept: %v", left)
			return
		}
		_ = os.RemoveAll(dir)
	})
	if err := os.Mkdir(filepath.Join(dir, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "keelbox-e2e", "-f", filepath.Join(dir, ".ssh/id_ed25519")).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	up := func(box string) []string {
		return []string{"up", box, "--provider", "vm", "--cpus", "2", "--memory", "4", "--disk", "30", "--agents", "none",
			"--gh=false", "--tailscale=false", "--git-name", "Test", "--git-email", "test@example.com", "--skip-sign-in", "--yes"}
	}

	// Stopped during the apply, then carried on with on the same VM.
	h.interrupted("keelbox apply: kb-one", up("kb-one")...)
	record := h.file("vm/kb-one.json")
	h.run(0, "up", "kb-one", "--yes", "--skip-sign-in")
	if now := h.file("vm/kb-one.json"); now != record {
		t.Fatalf("the VM was replaced:\n%s\n%s", record, now)
	}
	want(t, h.run(0, "plan", "kb-one"), "0 to change")
	h.run(0, "doctor", "kb-one")
	h.run(0, "status", "kb-one")

	agent := func(code int, script string) string { return h.run(code, "ssh", "kb-one", "--", "sh", "-c", script) }
	admin := func(script string) string {
		return h.run(0, "ssh", "kb-one", "--admin", "--", "sudo", "sh", "-c", script)
	}
	agent(1, "sudo -n true")
	agent(0, "mkdir -p projects/demo && cd projects/demo && git init -q && echo kept > file && docker run --rm hello-world")

	// Nothing of the Mac is inside, and nothing inside is on the Mac but
	// sshd.
	if out := agent(0, `mount | grep -E 'virtiofs|9p|/Users' || echo none; echo "agent=$SSH_AUTH_SOCK"`); !strings.Contains(out, "none") || !strings.Contains(out, "agent=\n") {
		t.Errorf("the VM has something of the Mac's:\n%s", out)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	probe := fmt.Sprintf("timeout 5 bash -c '</dev/tcp/192.168.5.2/%d' && echo open || echo closed", l.Addr().(*net.TCPAddr).Port)
	want(t, admin(probe), "closed")
	agent(0, "nohup python3 -m http.server 38123 >/dev/null 2>&1 & sleep 1; curl -sf -o /dev/null http://127.0.0.1:38123/")
	if c, err := net.DialTimeout("tcp4", "127.0.0.1:38123", 2*time.Second); err == nil {
		_ = c.Close()
		t.Error("a dev server in the VM is on the Mac's loopback")
	}

	// Power: the files stay, and only start brings a stopped VM back.
	h.run(0, "reboot", "kb-one", "--yes")
	want(t, agent(0, "cat projects/demo/file"), "kept")
	h.run(0, "stop", "kb-one", "--yes")
	h.run(0, "stop", "kb-one", "--yes")
	for _, cmd := range []string{"status", "doctor", "plan", "attach"} {
		want(t, h.run(1, cmd, "kb-one"), "keelbox start kb-one")
	}
	want(t, h.run(0, "ls"), "VM stopped")

	// Its port was taken meanwhile: it comes back at another, with the same
	// host keys.
	port := vmPort(t, h, "kb-one")
	taken, err := net.Listen("tcp4", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	h.run(0, "start", "kb-one")
	_ = taken.Close()
	if now := vmPort(t, h, "kb-one"); now == port {
		t.Errorf("still at port %s", port)
	}
	want(t, agent(0, "cat projects/demo/file"), "kept")

	// Another box takes the port the first one had. Each is held to its own
	// host keys.
	h.interrupted("keelbox apply: kb-two", up("kb-two")...)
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
	want(t, admin("free -g | awk '/Mem:/{print \"mem\", $2}'; df -BG --output=size / | tail -1"), "mem 4")
	want(t, h.file("boxes/kb-one.yaml"), "disk_gib: 40")
	h.run(0, "doctor", "kb-one")

	// Uncommitted work stops the deletion, and deleting one VM leaves the
	// other.
	want(t, h.run(1, "destroy", "kb-one", "--yes"), "demo")
	h.run(0, "destroy", "kb-one", "--yes", "--discard-work")
	if h.file("vm/kb-two.json") == "" {
		t.Error("destroying kb-one took kb-two's record")
	}
	h.run(0, "destroy", "kb-two", "--yes", "--discard-work")
	if _, err := os.Stat(filepath.Join(dir, ".config/keelbox/vm/limactl")); err == nil {
		t.Error("Lima stays after the last VM")
	}
}

func vmPort(t *testing.T, h macHome, box string) string {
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
