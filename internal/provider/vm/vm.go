// Package vm runs a box as an Ubuntu VM on the user's own computer,
// through a Lima that keelbox fetches and keeps to itself
// (docs/adr/0112-ubuntu-vm-on-a-mac.md). The VM is only reached over SSH,
// like every other box.
package vm

import (
	"context"
	"crypto/rand"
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
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/manifest"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/runlock"
)

// VMs are the boxes' VMs on this computer. Dir holds a record per box
// (<box>.json), limactl, and Lima's home with the VMs' disks.
type VMs struct {
	Dir, Cache string
	ConfigPath string // for the Linux login job, empty for the registered config
	OS, Arch   string
	Pins       *manifest.Manifest
	Run        Runner
	HTTP       *http.Client
	Progress   Progress
	FirstPort  int // of the host's loopback, that a VM's sshd may be at

	refBox, refArg string
}

// New returns the VMs kept in dir; downloads go through cache.
func New(dir, cache string, pins *manifest.Manifest) *VMs {
	return &VMs{OS: runtime.GOOS, Arch: runtime.GOARCH, Dir: dir, Cache: cache, Pins: pins, Run: Exec{}, HTTP: http.DefaultClient, FirstPort: 48200}
}

// WithRef returns a copy that uses the CLI's quoted argument in commands
// for this box. Records for other boxes still use their own names.
func (v VMs) WithRef(box, ref string) *VMs {
	v.refBox, v.refArg = box, ref
	return &v
}

func (v *VMs) ref(box string) string {
	if box == v.refBox && v.refArg != "" {
		return v.refArg
	}
	return box
}

// startCommand starts the VM of r. One that never ran is not a box's VM yet,
// so keelbox start knows of none.
func (v *VMs) startCommand(r *Record) string {
	cmd := "start"
	if now, err := v.Load(r.Box); err == nil && now != nil && !now.Created {
		cmd = "up"
		if v.ref(r.Box) != r.Box { // up only takes a registered box
			cmd = "create"
		}
	}
	return "keelbox " + cmd + " " + v.ref(r.Box)
}

func (v *VMs) home() string                 { return filepath.Join(v.Dir, "lima") }
func (v *VMs) instanceDir(r *Record) string { return filepath.Join(v.home(), r.Instance()) }
func (v *VMs) recordPath(box string) string { return filepath.Join(v.Dir, box+".json") }

// console is what the guest wrote to its serial console since its last
// start.
func (v *VMs) console(r *Record) string { return filepath.Join(v.instanceDir(r), "serialv.log") }

// seed is the VM's own name for the Ubuntu image, which its first start
// makes the disk from. Lima would make another, empty, whenever it starts a
// VM whose disk is missing, also when launchd has it do so: with the seed
// gone after the first start, it cannot.
func (v *VMs) seed(r *Record) string { return filepath.Join(v.Cache, r.Instance()+".img") }

// Record is this computer's note of the VM it holds for a box. Only this computer
// has it: another computer reaches the box over the tailnet.
type Record struct {
	linux bool
	Box   string `json:"box"`
	// ID is random, and in the VM's own config too: a VM is this box's only
	// where the two agree.
	ID string `json:"id"`
	// Port is the loopback port of the host that leads to the guest's sshd.
	Port int `json:"port"`
	// Created is set once the VM has started. Until then a leftover holds
	// nothing, and creating the VM starts over.
	Created bool `json:"created"`
	// Lima can keep booting after an interrupt. Its PID files make it
	// look running before Ubuntu has written its host keys. Keep the
	// start pending until the client has pinned those keys.
	Starting bool `json:"starting,omitempty"`
	// Stopping is set while Ubuntu shuts down because keelbox asked it to.
	// It takes no SSH then, and must not be cut off for that.
	Stopping bool `json:"stopping,omitempty"`
}

// Instance is the VM's name in Lima.
func (r *Record) Instance() string { return "kb-" + r.ID }

// Alias is the name the VM's SSH host keys are pinned under. The address
// is the same for every VM and a port can pass from one to another.
func (r *Record) Alias() string { return "keelbox-vm-" + r.ID }

func (r *Record) params() map[string]string {
	return map[string]string{provider.LabelManaged: "true", "box": r.Box, "id": r.ID}
}

var idRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

// Load returns the record of a box's VM, or nil when this computer has none.
func (v *VMs) Load(box string) (*Record, error) {
	path := v.recordPath(box)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r := Record{linux: v.OS == "linux"}
	if err := json.Unmarshal(data, &r); err != nil || r.Box != box || !idRe.MatchString(r.ID) || r.Port < 1 || r.Port > 65535 {
		return nil, fmt.Errorf("%s does not describe the VM of %s, so keelbox changes nothing. Put the file back from a backup; or, if there is no VM of %s to keep, remove it: rm '%s'", path, box, box, path)
	}
	// A VM with a console has started and may hold work, also where keelbox
	// was stopped before it could note that.
	agent, aerr := os.Stat(filepath.Join(v.instanceDir(&r), "ha.pid")) // Lima writes it at each start
	if _, err := os.Lstat(v.console(&r)); err == nil || (r.Starting && aerr == nil) {
		r.Created = true
	}
	// One that was started since, as launchd does at a login, is past the
	// shutdown the record tells of.
	if r.Stopping {
		noted, err := os.Stat(path)
		r.Stopping = err != nil || aerr != nil || !agent.ModTime().After(noted.ModTime())
	}
	return &r, nil
}

func (v *VMs) save(r *Record) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return durable.WriteFile(v.recordPath(r.Box), append(data, '\n'), 0o600)
}

// socketMax is the shorter of the two hosts' Unix socket path limits.
const socketMax = 103

// Create makes the VM of a box, without starting it, and returns its
// record. A VM that never started is made again, if it carries its marks;
// one that did start is never replaced.
func (v *VMs) Create(ctx context.Context, box string, g Guest) (*Record, error) {
	r, err := v.Load(box)
	if err != nil {
		return nil, err
	}
	if r != nil && r.Created {
		return nil, fmt.Errorf("%s has a VM on this computer already; start it: keelbox start %s", box, v.ref(box))
	}
	if r != nil {
		if err := v.remove(ctx, r); err != nil {
			return nil, err
		}
		// Its failed start no longer reserves memory, even if creating
		// the replacement fails before Lima writes a new instance.
		if err := v.RecordStopped(r); err != nil {
			return nil, err
		}
	} else {
		id := make([]byte, 6)
		if _, err := rand.Read(id); err != nil {
			return nil, err
		}
		r = &Record{linux: v.OS == "linux", Box: box, ID: hex.EncodeToString(id)}
	}
	// Lima's own sockets are ssh.sock and a 16-character suffix.
	if n := len(v.instanceDir(r)) + len("/ssh.sock.") + 16; n > socketMax {
		return nil, fmt.Errorf("the path %s is %d characters too long for the VM's sockets. Use a shorter home directory", v.instanceDir(r), n-socketMax)
	}
	if err := os.MkdirAll(v.home(), 0o700); err != nil {
		return nil, err
	}
	// The record first: from here on, whatever is left has an owner.
	if err := v.reservePort(r); err != nil {
		return nil, err
	}
	if err := v.ensureLima(ctx); err != nil {
		return nil, err
	}
	image, err := v.ensureImage(ctx)
	if err != nil {
		return nil, err
	}
	doc, err := v.template(r, g)
	if err != nil {
		return nil, err
	}
	_ = os.Remove(v.seed(r)) // of an attempt that did not get to the end
	if err := os.Link(image, v.seed(r)); err != nil {
		return nil, err
	}
	tmpl := filepath.Join(v.home(), "_"+r.Instance()+".yaml") // Lima skips names with an underscore
	if err := os.WriteFile(tmpl, doc, 0o600); err != nil {
		return nil, err
	}
	defer os.Remove(tmpl)
	if _, err := v.lima(ctx, 5*time.Minute, "create", "--tty=false", "--name="+r.Instance(), tmpl); err != nil {
		return nil, err
	}
	_, err = v.Inspect(ctx, r)
	return r, err
}

// CheckDisk checks the local disk without starting or downloading Lima.
// A missing VM must not look like one that was deliberately stopped.
func (v *VMs) CheckDisk(r *Record) error {
	disk := filepath.Join(v.instanceDir(r), "disk")
	if fi, err := os.Lstat(disk); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("the disk of %s is not at %s. If you moved it, put it back; to give up what was on it: keelbox destroy %s --discard-work", r.Box, disk, v.ref(r.Box))
	}
	return nil
}

// Start starts the VM and returns once its sshd answers. It does nothing
// to a VM that runs. The port changes when another program has taken it.
func (v *VMs) Start(ctx context.Context, r *Record) error {
	st, err := v.Inspect(ctx, r)
	if err != nil {
		return err
	}
	if st.Running && !r.Stopping {
		if r.Starting {
			if err := v.waitForKeys(ctx, r); err != nil {
				return err
			}
		}
		return v.started(r)
	}
	if st.Running {
		if err := v.WaitOff(ctx, r); err != nil {
			return v.notOff(ctx, r, err)
		}
	}
	if r.Created {
		if err := v.CheckDisk(r); err != nil {
			return err
		}
	}
	if !portFree(r.Port) {
		if err := v.reservePort(r); err != nil {
			return err
		}
	}
	if st.Port != r.Port {
		if err := v.edit(ctx, r, fmt.Sprintf(".ssh.localPort = %d", r.Port)); err != nil {
			return err
		}
	}
	r.Starting, r.Stopping = true, false
	if err := v.save(r); err != nil {
		return err
	}
	launcherError := filepath.Join(v.instanceDir(r), qemuError)
	if r.linux {
		_ = os.Remove(launcherError) // left by an interrupted start
		defer os.Remove(launcherError)
	}
	if _, err := v.lima(ctx, 10*time.Minute, "start", "--tty=false", "--timeout=9m", r.Instance()); err != nil {
		if r.linux {
			if msg, _ := os.ReadFile(launcherError); len(msg) > 0 {
				err = errors.New(strings.TrimSpace(string(msg)))
			}
		}
		return fmt.Errorf("the VM of %s did not start: %w. Its console is in %s; to try again: %s", r.Box, err, v.console(r), v.startCommand(r))
	}
	return v.started(r)
}

func (v *VMs) started(r *Record) error {
	r.Created, r.Stopping = true, false
	if err := os.Remove(v.seed(r)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return v.save(r)
}

// Pinned finishes a start after the client has saved the host keys.
// Until then an old pin on disk must not prevent a retry.
func (v *VMs) Pinned(r *Record) error {
	if !r.Starting {
		return nil
	}
	r.Starting = false
	return v.save(r)
}

// waitForKeys covers an interrupted start whose host agent is still
// running. Never learn a missing key from the forwarded port.
func (v *VMs) waitForKeys(ctx context.Context, r *Record) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		_, err := v.HostKeys(r)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(500 * time.Millisecond):
		}
		in, inspectErr := v.Inspect(ctx, r)
		if inspectErr != nil {
			return inspectErr
		}
		if !in.Running {
			return fmt.Errorf("the VM stopped during startup. Try again: keelbox start %s", v.ref(r.Box))
		}
	}
}

// stopLimit is how long Ubuntu may take to shut down. systemd gives a
// service 90 seconds, and some wait for others.
const stopLimit = 5 * time.Minute

// Stop shuts Ubuntu down and waits until the VM is off. powerOff asks Ubuntu
// to, and an interrupt waits for its answer. limactl stop is only for a guest
// that cannot be asked. It cuts the VM off after three minutes on Linux
// or 30 seconds on a Mac, and calls that a stop too.
func (v *VMs) Stop(ctx context.Context, r *Record, powerOff func(context.Context) error) error {
	st, err := v.Inspect(ctx, r)
	if err != nil {
		return err
	}
	if !st.Running {
		return v.RecordStopped(r)
	}
	asking, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if powerOff(asking) == nil {
		r.Stopping = true
		err = v.save(r)
	} else if !r.Stopping {
		_, err = v.lima(ctx, stopLimit, "stop", r.Instance())
	}
	if err == nil {
		err = v.WaitOff(ctx, r)
	}
	if err != nil {
		return v.notOff(ctx, r, err)
	}
	return v.RecordStopped(r)
}

// RecordStopped clears pending transitions only after Lima confirmed the
// VM is stopped. Its next start will wait for fresh host keys as usual.
func (v *VMs) RecordStopped(r *Record) error {
	if !r.Starting && !r.Stopping {
		return nil
	}
	r.Starting, r.Stopping = false, false
	return v.save(r)
}

// notOff is the error for a VM that err kept from being seen off.
func (v *VMs) notOff(ctx context.Context, r *Record, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("stopped waiting for %s, which may still be shutting down. %s shows whether it is off", r.Box, v.listCommand(r))
	}
	return fmt.Errorf("the VM of %s did not shut down: %w. %s shows whether it is off by now. %s", r.Box, err, v.listCommand(r), v.forceStop(r))
}

// WaitOff waits for Lima to confirm shutdown without sending a stop.
func (v *VMs) WaitOff(ctx context.Context, r *Record) error {
	ctx, cancel := context.WithTimeoutCause(ctx, stopLimit, fmt.Errorf("it still runs after %s", stopLimit))
	defer cancel()
	for {
		if in, err := v.owned(ctx, r); err == nil && in.Status == "Stopped" {
			return nil
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// Resize changes a stopped VM. The disk only grows: Ubuntu takes the new
// space at the next start.
func (v *VMs) Resize(ctx context.Context, r *Record, to Size) error {
	st, err := v.Inspect(ctx, r)
	if err != nil {
		return err
	}
	if st.Running {
		return fmt.Errorf("the VM of %s is running; stop it first: keelbox stop %s", r.Box, v.ref(r.Box))
	}
	if to.DiskGiB < st.Size.DiskGiB {
		return fmt.Errorf("a disk only grows: %s has %d GB", r.Box, st.Size.DiskGiB)
	}
	return v.edit(ctx, r, fmt.Sprintf(".cpus = %d | .memory = %q | .disk = %q", to.CPUs, gib(to.MemoryGiB), gib(to.DiskGiB)))
}

func (v *VMs) edit(ctx context.Context, r *Record, set string) error {
	_, err := v.lima(ctx, time.Minute, "edit", "--tty=false", "--set", set, r.Instance())
	return err
}

// Delete removes the VM with its disk, then the record. A VM that is gone
// already leaves only the record and what starts it to remove. With the
// last VM go Lima, its key and the image.
func (v *VMs) Delete(ctx context.Context, r *Record) error {
	if err := v.remove(ctx, r); err != nil {
		return err
	}
	_ = os.Remove(v.seed(r)) // of a VM that never started
	if err := os.Remove(v.recordPath(r.Box)); err != nil {
		return err
	}
	records, _ := filepath.Glob(filepath.Join(v.Dir, "*.json"))
	vms, _ := filepath.Glob(filepath.Join(v.home(), "kb-*"))
	if len(records)+len(vms) > 0 {
		return nil
	}
	// The VM is gone, so what stays of these is no error. Only what keelbox
	// put here goes: a directory with anything else in it stays.
	_ = v.dropImages("")
	_ = os.RemoveAll(filepath.Join(v.home(), "_config"))
	for _, path := range []string{v.limactl(), v.limaStamp(), v.home(), v.Dir} {
		_ = os.Remove(path)
	}
	return nil
}

// remove deletes the instance, with what an interrupted start may still have
// running. One without its marks stays as it is, and is an error.
func (v *VMs) remove(ctx context.Context, r *Record) error {
	if !r.Created {
		// limactl create starts with the directory. rmdir takes an empty one
		// only, so nothing goes that somebody put there.
		_ = syscall.Rmdir(v.instanceDir(r))
	}
	if _, err := v.owned(ctx, r); errors.Is(err, ErrGone) {
		return r.dropJob(ctx)
	} else if err != nil {
		return err
	}
	if r.linux {
		if err := r.dropJob(ctx); err != nil {
			return err
		}
	} else if err := v.SetAutostart(ctx, r, config.AutostartOff); err != nil {
		return err
	}
	if _, err := v.lima(ctx, 5*time.Minute, "delete", "--force", r.Instance()); err != nil {
		return err
	}
	if _, err := os.Lstat(v.instanceDir(r)); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s is still there; run the same command again", v.instanceDir(r))
	}
	r.unload(ctx)
	return nil
}

// consoleMark starts the console lines that carry the guest's host keys.
const consoleMark = "keelbox-host-key"

// HostKeys returns the SSH host keys the guest wrote to its console at its
// last start. The VM itself writes that file, in a directory only this
// account can open, so it vouches for them without the network.
func (v *VMs) HostKeys(r *Record) ([]provider.HostKey, error) {
	data, err := os.ReadFile(v.console(r))
	if err != nil {
		return nil, err
	}
	mark := strings.Join([]string{consoleMark, "true", r.Box, r.ID, ""}, " ")
	var lines []string
	for line := range strings.Lines(string(data)) {
		if key, ok := strings.CutPrefix(strings.TrimSpace(line), mark); ok {
			lines = append(lines, key)
		}
	}
	keys := provider.ParseHostKeys(strings.Join(lines, "\n"))
	if len(keys) == 0 {
		ref := v.ref(r.Box)
		return nil, fmt.Errorf("the VM of %s wrote no SSH host key to its console (%s), so keelbox cannot tell that it is talking to it; restart it: keelbox stop %s && keelbox start %s", r.Box, v.console(r), ref, ref)
	}
	return keys, nil
}

// lastPort is below the range macOS takes ports for outgoing connections
// from (49152 and up).
const lastPort = 48999

// reservePort holds the registry lock from choosing the SSH port through
// saving it. Other login jobs can then see the reservation before Lima binds.
func (v *VMs) reservePort(r *Record) error {
	lock, err := runlock.Own(filepath.Join(filepath.Dir(v.Dir), "vm-ports.lock"), 10*time.Second)
	if err != nil {
		return fmt.Errorf("reserve a VM port: %w. Retry when the other VM has started", err)
	}
	defer lock.Unlock()
	files, err := os.ReadDir(v.Dir)
	if err != nil {
		return err
	}
	taken := map[int]bool{}
	for _, f := range files {
		if box, ok := strings.CutSuffix(f.Name(), ".json"); ok {
			if other, err := v.Load(box); err == nil && other != nil {
				taken[other.Port] = true
			}
		}
	}
	for p := v.FirstPort; p <= lastPort; p++ {
		if !taken[p] && portFree(p) {
			r.Port = p
			return v.save(r)
		}
	}
	return fmt.Errorf("no port between %d and %d is free on 127.0.0.1", v.FirstPort, lastPort)
}

func loopback(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

func portFree(port int) bool {
	l, err := net.Listen("tcp4", loopback(port))
	if err != nil {
		return false
	}
	return l.Close() == nil
}

// Listening reports whether anything answers on the VM's port.
func (r *Record) Listening(ctx context.Context) bool {
	d := net.Dialer{Timeout: 2 * time.Second}
	c, err := d.DialContext(ctx, "tcp4", loopback(r.Port))
	if err != nil {
		return false
	}
	return c.Close() == nil
}

// SSHReady checks for the SSH greeting. The forward can still accept TCP
// connections after the guest has stopped sshd.
func (r *Record) SSHReady(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second) // a busy guest can be slow to greet
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp4", loopback(r.Port))
	if err != nil {
		return false
	}
	defer func() { _ = c.Close() }()
	deadline, _ := ctx.Deadline()
	_ = c.SetReadDeadline(deadline)
	var prefix [4]byte
	_, err = io.ReadFull(c, prefix[:])
	return err == nil && string(prefix[:]) == "SSH-"
}
