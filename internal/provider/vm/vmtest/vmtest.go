// Package vmtest is a fake Lima for tests, on any system: it answers
// limactl's arguments with the JSON the real one prints, keeps each VM as a
// directory in the Lima home, and listens on a running VM's port. The
// real one is held to the same by make e2e-mac-vm.
package vmtest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/keelbox/keelbox/internal/manifest"
	"github.com/keelbox/keelbox/internal/provider/vm"
)

// HostKey is the SSH host key every fake guest writes to its console.
const HostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIO7ZJOMBOS9WPNRJtuPSd7I/oVaNzM5nfrX9c5NLxivV"

// Instance is a VM in the fake.
type Instance struct {
	Name, Status, Dir  string
	CPUs, Memory, Disk int
	Port               int
	Param              map[string]string
	Template           string
	NoGreeting         bool
	listener           net.Listener
}

// Lima is the fake. Fields may be changed between calls.
type Lima struct {
	mu        sync.Mutex
	Instances map[string]*Instance
	// Calls are the commands that were run, without list.
	Calls []string
	// Fail makes a command (create, start, stop, ...) fail; Hook, when set,
	// runs before each.
	Fail map[string]error
	Hook func(command string)
	// EnableFails makes autostart enable fail once its job is written.
	EnableFails error
	// BrokenOnce makes the next list report a transient startup state.
	BrokenOnce bool
	// Mute leaves the host keys off the console.
	Mute bool
	// Downloads counts the requests for Lima and for the image.
	Downloads int
	// Tarball and Image are what the fake web serves.
	Tarball, Image []byte
}

// New returns VMs in a directory of the test's own, run by the fake.
func New(t *testing.T) (*vm.VMs, *Lima) {
	t.Helper()
	l := &Lima{Instances: map[string]*Instance{}, Fail: map[string]error{}, Image: []byte("an Ubuntu image")}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"./share/doc", "./bin/limactl"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(name)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	l.Tarball = buf.Bytes()
	m, err := manifest.ForChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	pins := *m
	for k := range pins.Lima.SHA256 {
		pins.Lima.SHA256[k] = sum(l.Tarball)
	}
	pins.UbuntuImage.SHA256 = map[string]string{"arm64": sum(l.Image), "amd64": sum(l.Image)}
	// Keep the socket path short even on macOS. Only the link lives in
	// /tmp: forget renames the config, so the VM and the test home must
	// stay on the same filesystem when TMPDIR is on another volume.
	dir, err := os.MkdirTemp("/tmp", "kbvm-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, in := range l.Instances {
			in.off()
		}
		_ = os.RemoveAll(dir)
	})
	root := filepath.Join(dir, "data")
	if err := os.Symlink(t.TempDir(), root); err != nil {
		t.Fatal(err)
	}
	v := vm.New(filepath.Join(root, "vm"), filepath.Join(root, "cache"), &pins)
	v.OS, v.Arch = "darwin", "arm64"
	v.Run, v.HTTP = l, &http.Client{Transport: l}
	v.FirstPort += os.Getpid() * 37 % 750 // packages are tested side by side
	return v, l
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// RoundTrip serves the pinned downloads.
func (l *Lima) RoundTrip(req *http.Request) (*http.Response, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Downloads++
	body := l.Image
	if strings.Contains(req.URL.Path, "lima") {
		body = l.Tarball
	}
	status := http.StatusOK
	if from, ok := strings.CutPrefix(req.Header.Get("Range"), "bytes="); ok {
		n, _ := strconv.Atoi(strings.TrimSuffix(from, "-"))
		if n >= len(body) {
			return &http.Response{StatusCode: http.StatusRequestedRangeNotSatisfiable, Body: http.NoBody, Request: req}, nil
		}
		body, status = body[n:], http.StatusPartialContent
	}
	return &http.Response{StatusCode: status, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
}

func (in *Instance) off() {
	in.closeSSH()
	in.Status = "Stopped"
	for _, file := range []string{"ha.pid", "vz.pid"} {
		_ = os.Remove(filepath.Join(in.Dir, file))
	}
}

// ensureDisk makes a missing disk from the image the template names, as Lima
// does at any start.
func (in *Instance) ensureDisk() error {
	disk := filepath.Join(in.Dir, "disk")
	if _, err := os.Stat(disk); err == nil {
		return nil
	}
	var c struct{ Images []struct{ Location string } }
	if err := yaml.Unmarshal([]byte(in.Template), &c); err != nil {
		return err
	}
	image, err := os.ReadFile(c.Images[0].Location)
	if err != nil {
		return err
	}
	return os.WriteFile(disk, image, 0o600) //nolint:gosec // G703: in the test's own directory
}

// PowerOff is the guest shutting itself down.
func (l *Lima) PowerOff(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Instances[name].off()
}

// SetSSH simulates the guest losing or regaining SSH while Lima runs.
func (l *Lima) SetSSH(name string, up bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	in := l.Instances[name]
	if up {
		return in.on(l.Mute)
	}
	in.closeSSH()
	return nil
}

func (in *Instance) closeSSH() {
	if in.listener != nil {
		_ = in.listener.Close()
		in.listener = nil
	}
}

func (in *Instance) on(mute bool) error {
	if err := in.ensureDisk(); err != nil {
		return err
	}
	l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(in.Port))
	if err != nil {
		return err
	}
	noGreeting := in.NoGreeting
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if !noGreeting {
				_, _ = io.WriteString(c, "SSH-2.0-vmtest\r\n")
			}
			_ = c.Close()
		}
	}()
	in.listener, in.Status = l, "Running"
	for _, file := range []string{"ha.pid", "vz.pid"} {
		if err := os.WriteFile(filepath.Join(in.Dir, file), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
			return err
		}
	}
	console := "[    0.000000] Booting Linux\r\n"
	if !mute {
		console += fmt.Sprintf("keelbox-host-key true %s %s %s\r\n", in.Param["box"], in.Param["id"], HostKey)
	}
	return os.WriteFile(filepath.Join(in.Dir, "serialv.log"), []byte(console), 0o600)
}

var editRe = regexp.MustCompile(`\.([a-zA-Z.]+) = "?([0-9]+)`)

// Run implements vm.Runner.
func (l *Lima) Run(ctx context.Context, _, home string, args ...string) ([]byte, error) {
	name := args[len(args)-1]
	if l.Hook != nil {
		l.Hook(args[0])
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if args[0] != "list" {
		l.Calls = append(l.Calls, strings.Join(args, " "))
	}
	if err := l.Fail[args[0]]; err != nil {
		return nil, fmt.Errorf("limactl %s: %w", args[0], err)
	}
	if args[0] == "create" {
		return nil, l.create(home, args)
	}
	in := l.Instances[name]
	if in == nil {
		return nil, fmt.Errorf("limactl %s: exit status 1: instance %s not found", args[0], name)
	}
	switch args[0] {
	case "list":
		status := in.Status
		if l.BrokenOnce {
			l.BrokenOnce = false
			status = "Broken"
		}
		return json.Marshal(map[string]any{"name": in.Name, "status": status, "dir": in.Dir, "cpus": in.CPUs,
			"memory": in.Memory << 30, "disk": in.Disk << 30, "sshLocalPort": in.Port, "param": in.Param})
	case "start":
		return nil, in.on(l.Mute)
	case "stop":
		in.off()
	case "delete":
		in.off()
		delete(l.Instances, name)
		return nil, os.RemoveAll(in.Dir)
	case "edit":
		for _, m := range editRe.FindAllStringSubmatch(strings.Join(args, " "), -1) {
			n, _ := strconv.Atoi(m[2])
			*map[string]*int{"cpus": &in.CPUs, "memory": &in.Memory, "disk": &in.Disk, "ssh.localPort": &in.Port}[m[1]] = n
		}
	case "autostart":
		plist := filepath.Join(os.Getenv("HOME"), "Library/LaunchAgents/io.lima-vm.autostart."+name+".plist")
		if args[1] == "disable" {
			return nil, os.Remove(plist) //nolint:gosec // G703: the test's own home
		}
		if err := os.MkdirAll(filepath.Dir(plist), 0o700); err != nil { //nolint:gosec // G703: the test's own home
			return nil, err
		}
		return nil, errors.Join(os.WriteFile(plist, nil, 0o600), l.EnableFails) //nolint:gosec // G703: the test's own home
	default:
		return nil, errors.New("vmtest: unexpected limactl " + strings.Join(args, " "))
	}
	return nil, nil
}

func (l *Lima) create(home string, args []string) error {
	doc, err := os.ReadFile(args[len(args)-1])
	if err != nil {
		return err
	}
	var c struct {
		CPUs         int
		Memory, Disk string
		SSH          struct {
			LocalPort int `yaml:"localPort"`
		}
		Param map[string]string
	}
	if err := yaml.Unmarshal(doc, &c); err != nil {
		return err
	}
	in := &Instance{Status: "Stopped", CPUs: c.CPUs, Port: c.SSH.LocalPort, Param: c.Param, Template: string(doc)}
	_, _ = fmt.Sscanf(c.Memory+" "+c.Disk, "%dGiB %dGiB", &in.Memory, &in.Disk)
	for _, a := range args {
		if n, ok := strings.CutPrefix(a, "--name="); ok {
			in.Name = n
		}
	}
	in.Dir = filepath.Join(home, in.Name)
	l.Instances[in.Name] = in
	return errors.Join(os.Mkdir(in.Dir, 0o700), os.WriteFile(filepath.Join(in.Dir, "lima.yaml"), doc, 0o600)) //nolint:gosec // G703: in the test's own directory
}
