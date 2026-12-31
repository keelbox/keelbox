package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Runner runs limactl.
type Runner interface {
	Run(ctx context.Context, limactl, home string, args ...string) (stdout []byte, err error)
}

// Exec is the Runner that runs the real limactl.
type Exec struct{}

// Run implements Runner. An interrupt reaches limactl as Ctrl-C would, so
// that it can stop cleanly.
func (Exec) Run(ctx context.Context, limactl, home string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, limactl, args...)
	// A login item copies PATH from here, and Lima reads LIMA_* settings
	// and proxies: none of the user's own reach it.
	cmd.Env = []string{"LIMA_HOME=" + home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C.UTF-8", "LANGUAGE="}
	for _, k := range []string{"HOME", "USER", "LOGNAME", "TMPDIR"} {
		if val, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+val)
		}
	}
	if runtime.GOOS == "linux" && args[0] == "start" {
		env, err := qemuEnv()
		if err != nil {
			return nil, err
		}
		cmd.Env = append(cmd.Env, env...)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	// A session of its own. Lima's host agent opens /dev/tty and outlives
	// this command, so it would hold the user's terminal until the VM stops.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 20 * time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("limactl %s: %w", args[0], context.Cause(ctx))
	}
	if err != nil {
		// A missing ELF interpreter looks like a missing executable.
		if runtime.GOOS == "linux" && (errors.Is(err, os.ErrNotExist) || strings.Contains(errOut.String(), "GLIBC_")) {
			if _, statErr := os.Stat(limactl); statErr == nil {
				return nil, fmt.Errorf("cannot run Lima: %w. Use a Linux host with glibc 2.34 or later", err)
			}
		}
		return nil, fmt.Errorf("limactl %s: %w%s", args[0], err, lastMessage(errOut.String()))
	}
	return out.Bytes(), nil
}

// lastMessage is the last thing limactl logged (time="..." level=... msg="..."),
// as the end of a sentence.
func lastMessage(log string) string {
	lines := strings.Split(strings.TrimSpace(log), "\n")
	last := lines[len(lines)-1]
	if _, msg, ok := strings.Cut(last, "msg="); ok {
		last = strings.Trim(msg, `"`)
	}
	if last == "" {
		return ""
	}
	return ": " + last
}

// lima runs limactl on keelbox's own Lima home, for at most limit.
func (v *VMs) lima(ctx context.Context, limit time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, limit, fmt.Errorf("no answer within %s", limit))
	defer cancel()
	out, err := v.Run.Run(ctx, v.limactl(), v.home(), args...)
	// A legacy stamp cannot detect a replaced executable. Retry only
	// when the kernel rejected the file before the command could run.
	if errors.Is(err, syscall.ENOEXEC) {
		if err := v.fetchLima(ctx, nil); err != nil {
			return nil, err
		}
		return v.Run.Run(ctx, v.limactl(), v.home(), args...)
	}
	return out, err
}

// State is a VM as Lima reports it.
type State struct {
	Running bool
	Size    Size
	Port    int
}

// instance is the part of limactl list --json that keelbox reads.
type instance struct {
	Name         string            `json:"name"`
	Status       string            `json:"status"`
	Dir          string            `json:"dir"`
	CPUs         int               `json:"cpus"`
	Memory       int64             `json:"memory"`
	Disk         int64             `json:"disk"`
	SSHLocalPort int               `json:"sshLocalPort"`
	Param        map[string]string `json:"param"`
}

// ErrGone is a VM keelbox created that is no longer on this computer.
var ErrGone = errors.New("the VM is not on this computer any more")

// owned returns the VM a record names, after checking that it is the one
// keelbox created for the box: its directory, name and the marks in its
// config all match the record. Every change starts with it.
func (v *VMs) owned(ctx context.Context, r *Record) (instance, error) {
	dir := v.instanceDir(r)
	fi, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return instance{}, fmt.Errorf("%w: %s is missing, and the box's disk was in it. If you moved it, put it back; to clear what is left and start again: keelbox destroy %s", ErrGone, dir, v.ref(r.Box))
	}
	if err != nil {
		return instance{}, err
	}
	if !fi.IsDir() {
		return instance{}, fmt.Errorf("%s is not a directory, so keelbox leaves it alone. Put the VM of %s back there, or remove it and run the same command again", dir, r.Box)
	}
	if err := v.anyLima(ctx); err != nil {
		return instance{}, err
	}
	// The marks are in the instance's lima.yaml. Lima does not list one
	// without it.
	var in instance
	if _, err := os.Lstat(filepath.Join(dir, "lima.yaml")); !errors.Is(err, os.ErrNotExist) {
		out, err := v.lima(ctx, 30*time.Second, "list", "--json", r.Instance())
		if err != nil {
			return instance{}, err
		}
		if err := json.Unmarshal(out, &in); err != nil {
			return instance{}, fmt.Errorf("limactl list: unexpected answer for %s: %w", r.Instance(), err)
		}
	}
	if in.Name != r.Instance() || !sameDir(in.Dir, dir) || !sameParams(in.Param, r.params()) {
		wayOut := fmt.Sprintf("Its disk is the file named disk there. To give it up: rm -rf '%s', then keelbox destroy %s --discard-work", dir, v.ref(r.Box))
		if !r.Created {
			wayOut = fmt.Sprintf("If it holds nothing you need: rm -rf '%s', then run the same command again", dir)
		}
		return instance{}, fmt.Errorf("%s does not carry the marks of the VM keelbox created for %s, so keelbox leaves it alone. %s", dir, r.Box, wayOut)
	}
	return in, nil
}

// CheckOwnership checks the VM's marks before commands that can also
// operate on a broken VM. ErrGone means only local cleanup is possible.
func (v *VMs) CheckOwnership(ctx context.Context, r *Record) error {
	_, err := v.owned(ctx, r)
	return err
}

// Inspect returns the state of the VM a record names, if it is keelbox's
// and in a state to be used.
func (v *VMs) Inspect(ctx context.Context, r *Record) (State, error) {
	in, err := v.owned(ctx, r)
	if err != nil {
		return State{}, err
	}
	// After an interrupted start, Lima can report Broken between writing
	// the host agent PID and bringing up its socket, and at a shutdown
	// between the VM's exit and the host agent's. Recheck the marks on
	// each attempt. Never force a shutdown on the strength of that status.
	settle := 3 * time.Second
	if r.Starting {
		settle = 10 * time.Second
	}
	for deadline := time.Now().Add(settle); in.Status == "Broken" && time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return State{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		if in, err = v.owned(ctx, r); err != nil {
			return State{}, err
		}
	}
	if in.Status != "Running" && in.Status != "Stopped" {
		ref := v.ref(r.Box)
		return State{}, fmt.Errorf("the VM of %s is %s according to Lima. If SSH still answers, run keelbox ssh %s --admin -- sudo systemctl poweroff. Wait until %s list %s shows it stopped, then run keelbox start %s. %s && keelbox start %s", r.Box, in.Status, ref, v.limaCommand(), r.Instance(), ref, v.forceStop(r), ref)
	}
	return State{
		Running: in.Status == "Running",
		Size:    Size{CPUs: in.CPUs, MemoryGiB: int(in.Memory >> 30), DiskGiB: int(in.Disk >> 30)},
		Port:    in.SSHLocalPort,
	}, nil
}

func (v *VMs) limaCommand() string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	return "LIMA_HOME=" + quote(v.home()) + " " + quote(v.limactl())
}

// keelbox ls only lists registered boxes.
func (v *VMs) listCommand(r *Record) string {
	if v.ref(r.Box) != r.Box {
		return v.limaCommand() + " list " + r.Instance()
	}
	return "keelbox ls"
}

// forceStop warns about lost writes before giving the command.
func (v *VMs) forceStop(r *Record) string {
	return fmt.Sprintf("A forced stop is like a power cut and can lose what was being written. As a last resort, run %s stop --force %s", v.limaCommand(), r.Instance())
}

func sameDir(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

func sameParams(got, want map[string]string) bool {
	for k, val := range want {
		if got[k] != val {
			return false
		}
	}
	return true
}
