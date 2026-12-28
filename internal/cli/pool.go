package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/provider/vm"
	"github.com/keelbox/keelbox/internal/runlock"
	"github.com/keelbox/keelbox/internal/watch"
)

// Take the box lock first. Without a budget, starts can run together.
// The shared lock keeps pool GIB from overlooking a boot in progress.
func poolLock(ctx context.Context, again string, exclusive bool) (*runlock.Lock, error) {
	if err := os.MkdirAll(configDir(), 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(configDir(), "vm-pool.lock")
	// systemd starts login jobs together and does not retry.
	if os.Getenv(vm.LoginInstanceEnv) == "" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, 30*time.Second, errors.New("another VM is changing size or starting"))
		defer cancel()
	}
	for ctx.Err() == nil {
		var l *runlock.Lock
		var err error
		if exclusive {
			l, err = runlock.Apply(path, 0)
		} else {
			l, err = runlock.Shared(path)
		}
		if !exclusive && err == nil {
			// Check under the shared lock in case a budget was just set.
			if limit, err := poolLimit(); err == nil && limit == 0 {
				return l, nil
			}
			l.Unlock()
			exclusive = true
			continue
		}
		if !errors.Is(err, runlock.ErrBusy) {
			return l, err
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("%w. Try again with %s", context.Cause(ctx), again)
}

func poolPath() string { return filepath.Join(configDir(), "vm-memory-gib") }

func poolLimit() (int, error) {
	data, err := os.ReadFile(poolPath())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || n < vm.MinMemoryGiB {
		return 0, fmt.Errorf("invalid VM budget in %s. Set it again with keelbox pool %d", poolPath(), vm.MinMemoryGiB)
	}
	return n, nil
}

// A login job on macOS can boot a VM independently. Reserve its memory
// even when stopped. Include forgotten boxes, whose disks still live here.
func poolUsage(ctx context.Context, vms *vm.VMs, exclude string, out io.Writer) (int, string, error) {
	entries, err := os.ReadDir(vms.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	used, release := 0, ""
	for _, ent := range entries {
		box, ok := strings.CutSuffix(ent.Name(), ".json")
		if !ok || box == exclude {
			continue
		}
		r, err := vms.Load(box)
		if err != nil {
			return 0, "", err
		}
		if r == nil || (!r.Created && !r.Starting) {
			continue
		}
		st, err := vms.Inspect(ctx, r)
		if errors.Is(err, vm.ErrGone) && !r.Starting && !r.Listening(ctx) {
			fmt.Fprintf(out, "%s  missing  no VM directory\n", box)
			continue
		}
		if err != nil {
			return 0, "", err
		}
		login := r.Autostart() == config.AutostartLogin
		state := "stopped"
		switch {
		case r.Starting:
			state = "starting"
		case st.Running:
			state = "running"
		case login:
			state = "reserved for login"
		}
		if state != "stopped" {
			release = freeReservation(box, login)
			if st.Size.MemoryGiB < vm.MinMemoryGiB {
				return 0, "", fmt.Errorf("unknown size for %s. %s", box, release)
			}
			used += st.Size.MemoryGiB
		} else if st.Size.MemoryGiB < vm.MinMemoryGiB {
			fmt.Fprintf(out, "%s  stopped  unknown size\n", box)
			continue
		}
		fmt.Fprintf(out, "%s  %s  %d CPUs  %d GiB\n", box, state, st.Size.CPUs, st.Size.MemoryGiB)
	}
	return used, release, nil
}

func freeReservation(box string, login bool) string {
	ref, path := box, boxConfigPath(box)
	if !isRegistered(box) {
		path = vmConfig(box)
		if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
			if login {
				return fmt.Sprintf(`To free the login reservation, set target.vm.autostart: "off" in the config file of %s, then run keelbox start and keelbox stop with that file`, box)
			}
			return "To free memory, run keelbox stop with the config file of " + box
		}
		ref = shellWords([]string{path})
	}
	if login {
		return fmt.Sprintf(`To free the login reservation, set target.vm.autostart: "off" in %s, then run keelbox start %s and keelbox stop %s`, tildePath(path), ref, ref)
	}
	return "To free memory, run keelbox stop " + ref
}

func (v *vmRun) fitsPool(gib int) error {
	limit, err := poolLimit()
	if err != nil || limit == 0 {
		return err
	}
	if gib < vm.MinMemoryGiB {
		return fmt.Errorf("unknown size for %s. Set its memory with keelbox resize %s --memory %d", v.cfg.Box, v.ref, v.cfg.Target.VM.MemoryGiB)
	}
	used, release, err := poolUsage(v.ctx, v.vms, v.cfg.Box, io.Discard)
	if err != nil {
		return err
	}
	if gib > limit-used {
		if gib > limit {
			release = fmt.Sprintf("Raise the budget with keelbox pool %d", gib)
			if used > 0 {
				release = fmt.Sprintf("Free the reservations shown by keelbox pool, then run keelbox pool %d", gib)
			}
		}
		return fmt.Errorf("%s needs %d GiB, %d of %d GiB already reserved. %s", v.cfg.Box, gib, used, limit, release)
	}
	return nil
}

type poolUsageError string

func (e poolUsageError) Error() string { return string(e) }

func cmdPool(ctx context.Context, args []string, out, stderr io.Writer) int {
	var err error
	if len(args) > 0 && (args[0] == "idle" || args[0] == "awake") {
		err = setIdle(ctx, args, out)
	} else {
		err = showPool(ctx, args, out)
	}
	if err == nil {
		return 0
	}
	fail(stderr, err)
	if _, ok := errors.AsType[poolUsageError](err); ok {
		return 2
	}
	return 1
}

func showPool(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 1 {
		return poolUsageError("use keelbox pool, keelbox pool GIB or keelbox pool off")
	}
	var limit int
	if len(args) == 1 && args[0] != "off" {
		var err error
		limit, err = strconv.Atoi(args[0])
		host := vmHost(ctx)
		if host.MemoryGiB == 0 {
			return fmt.Errorf("could not read host memory. Check that this host reports its RAM, then run keelbox pool %s", shellWords(args))
		}
		if host.MaxMemoryGiB() < vm.MinMemoryGiB {
			return fmt.Errorf("too little host memory for a VM. Use a host with at least 8 GiB and run keelbox pool %d", vm.MinMemoryGiB)
		}
		if err != nil || limit < vm.MinMemoryGiB || limit > host.MaxMemoryGiB() {
			return poolUsageError(fmt.Sprintf("set a VM budget of %d to %d GiB with keelbox pool GIB", vm.MinMemoryGiB, host.MaxMemoryGiB()))
		}
	}
	// A listing may see a start in progress. Only budget changes must wait.
	if len(args) == 1 {
		l, err := poolLock(ctx, shellWords(append([]string{"keelbox", "pool"}, args...)), true)
		if err != nil {
			return err
		}
		defer l.Unlock()
	}
	if len(args) == 1 && args[0] == "off" {
		if err := os.Remove(poolPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		fmt.Fprintln(out, "VM budget and wake on attach off. Guest idle settings are unchanged.")
		return nil
	}
	used, release, err := poolUsage(ctx, openVMs(), "", out)
	if err != nil {
		return err
	}
	if len(args) == 1 {
		if limit < used {
			return fmt.Errorf("%d GiB reserved. %s", used, release)
		}
		if err := durable.WriteFile(poolPath(), []byte(strconv.Itoa(limit)+"\n"), 0600); err != nil {
			return err
		}
	} else if limit, err = poolLimit(); err != nil {
		return err
	}
	if limit == 0 {
		fmt.Fprintf(out, "%d GiB reserved. Budget and wake on attach off. Set with keelbox pool GIB.\n", used)
	} else {
		fmt.Fprintf(out, "%d of %d GiB reserved, %d GiB available. Wake on attach on.\n", used, limit, max(0, limit-used))
	}
	return nil
}

func setIdle(ctx context.Context, args []string, out io.Writer) error {
	const usage = poolUsageError("use keelbox pool idle BOX [MINUTES] (2 to 1440) or keelbox pool awake BOX")
	if len(args) < 2 || !boxNameRe.MatchString(args[1]) {
		return usage
	}
	minutes := 0
	switch {
	case args[0] == "idle" && len(args) == 3:
		n, err := strconv.Atoi(args[2])
		if err != nil || !watch.ValidIdleMinutes(n) {
			return usage
		}
		minutes = n
	case len(args) == 2 && (args[0] == "awake" || args[0] == "idle"):
	default:
		return usage
	}
	box := args[1]
	unlock, err := lockBox(box, "keelbox pool "+strings.Join(args, " "))
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := loadConfig(boxConfigPath(box))
	if errors.Is(err, os.ErrNotExist) {
		return poolUsageError(box + " is not registered. List boxes with keelbox ls")
	}
	if err != nil {
		return poolUsageError(err.Error())
	}
	r, err := vmOf(cfg)
	if err != nil {
		return err
	}
	if r == nil || cfg.Box != box {
		return errors.New("choose a registered VM on this computer with keelbox pool")
	}
	if err := vmDown(ctx, cfg, box); err != nil {
		return err
	}
	if err := openVMs().CheckOwnership(ctx, r); err != nil {
		return err
	}
	s := sshTarget(cfg, loopback(r), options{}, io.Discard, io.Discard)
	action := strconv.Itoa(minutes)
	if args[0] == "idle" && len(args) == 2 {
		action = "status"
	}
	result, err := s.Output(ctx, fmt.Sprintf("sudo -n /usr/local/bin/keelbox __vm-idle %s %s", r.ID, action))
	if err != nil {
		if sshFailed(err, s) {
			return sshFailure(ctx, err, cfg, s, options{}, "")
		}
		switch {
		case strings.Contains(err.Error(), "watch timer is off"), strings.Contains(err.Error(), "unknown command"), strings.Contains(err.Error(), "command not found"):
			return fmt.Errorf("%w. Run keelbox apply %s", err, box)
		case strings.Contains(err.Error(), "instance mark"), strings.Contains(err.Error(), "VM identity"):
			return fmt.Errorf("%w. This VM lacks a matching boot marker. Use manual shutdown with keelbox stop %s", err, box)
		}
		return fmt.Errorf("idle setting failed: %w. Try again with keelbox pool %s", err, shellWords(args))
	}
	if action == "status" {
		fmt.Fprintln(out, plain.Line(result))
	} else if minutes == 0 {
		fmt.Fprintf(out, "%s stays awake.\n", box)
	} else {
		fmt.Fprintf(out, "%s shuts down after %d idle minutes, checked every two minutes. Check: keelbox pool idle %s. Disable: keelbox pool awake %s\n", box, minutes, box, box)
	}
	return nil
}

// Only an explicit attach may wake a VM. Check the session name first.
func wakeForAttach(ctx context.Context, cfg *config.Config, o options, out, stderr io.Writer) error {
	r, err := vmOf(cfg)
	if err != nil || r == nil {
		return err
	}
	limit, err := poolLimit()
	if err != nil {
		return err
	}
	if limit == 0 {
		// A reboot can finish while we wait, but only an opted-in
		// attach may start a VM. boxShell reports a stopped VM.
		if openVMs().Stopped(ctx, r) || !r.Stopping && r.SSHReady(ctx) {
			return nil
		}
		v := newVMRun(ctx, cfg, o, nil, out, stderr)
		defer v.view.close()
		_, err := v.waitForVM(r, "attach")
		return err
	}
	// Another process can take the loopback port while the VM is off.
	// Lima knows whether to wake it. Start will pick a free port.
	st, err := openVMs().WithRef(cfg.Box, boxRef(cfg, o.configFile)).Inspect(ctx, r)
	if err != nil || st.Running && !r.Starting && !r.Stopping && r.SSHReady(ctx) {
		return err
	}
	unlock, err := lockBox(cfg.Box, attachAgain(boxRef(cfg, o.configFile), o.session))
	if err != nil {
		return err
	}
	defer unlock()
	v := newVMRun(ctx, cfg, o, nil, out, stderr)
	defer v.view.close()
	defer refreshSSHConfig("start")
	return v.ready("attach", false)
}
