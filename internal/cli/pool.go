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

// Take the box lock first. A start holds this lock from counting the other
// VMs until Lima reports it running. No lock is held during provisioning.
func poolLock(ctx context.Context) (*runlock.Lock, error) {
	if err := os.MkdirAll(configDir(), 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(configDir(), "vm-pool.lock")
	// systemd starts the login jobs together and does not retry. The
	// first can spend a minute waiting for DHCP before it even boots.
	if os.Getenv(vm.LoginInstanceEnv) != "" {
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			l, err := runlock.Apply(path, 0)
			if !errors.Is(err, runlock.ErrBusy) {
				return l, err
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	l, err := runlock.Apply(path, 30*time.Second)
	if errors.Is(err, runlock.ErrBusy) {
		return nil, errors.New("another VM is changing size or starting. Wait for it to finish and retry")
	}
	return l, err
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
func poolUsage(ctx context.Context, vms *vm.VMs, exclude string, out io.Writer) (int, error) {
	entries, err := os.ReadDir(vms.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	used := 0
	for _, ent := range entries {
		box, ok := strings.CutSuffix(ent.Name(), ".json")
		if !ok || box == exclude {
			continue
		}
		r, err := vms.Load(box)
		if err != nil {
			return 0, err
		}
		if r == nil || (!r.Created && !r.Starting) {
			continue
		}
		st, err := vms.Inspect(ctx, r)
		if err != nil {
			return 0, err
		}
		state := "stopped"
		switch {
		case st.Running:
			state = "running"
		case r.Starting:
			state = "starting"
		case r.Autostart() == config.AutostartLogin:
			state = "reserved for login"
		}
		if err := checkPoolSize(box, st.Size.MemoryGiB); err != nil {
			return 0, err
		}
		if state != "stopped" {
			used += st.Size.MemoryGiB
		}
		fmt.Fprintf(out, "%s  %s  %d CPUs  %d GiB\n", box, state, st.Size.CPUs, st.Size.MemoryGiB)
	}
	return used, nil
}

// Lima can omit memory from a listing. Never count a VM as free.
func checkPoolSize(box string, gib int) error {
	if gib < vm.MinMemoryGiB {
		return fmt.Errorf("unknown size for %s. Check its memory in Lima, then retry keelbox pool", box)
	}
	return nil
}

func (v *vmRun) fitsPool(gib int) error {
	limit, err := poolLimit()
	if err != nil || limit == 0 {
		return err
	}
	if err := checkPoolSize(v.cfg.Box, gib); err != nil {
		return err
	}
	used, err := poolUsage(v.ctx, v.vms, v.cfg.Box, io.Discard)
	if err != nil {
		return err
	}
	if gib > limit-used {
		return fmt.Errorf("%s needs %d GiB, %d of %d GiB already reserved. Run keelbox pool and stop a box or raise the budget", v.cfg.Box, gib, used, limit)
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
		if err != nil || limit < vm.MinMemoryGiB || limit > host.MaxMemoryGiB() {
			return poolUsageError(fmt.Sprintf("set a VM budget of %d to %d GiB with keelbox pool GIB", vm.MinMemoryGiB, host.MaxMemoryGiB()))
		}
	}
	l, err := poolLock(ctx)
	if err != nil {
		return err
	}
	defer l.Unlock()
	if len(args) == 1 && args[0] == "off" {
		if err := os.Remove(poolPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		fmt.Fprintln(out, "VM budget and wake on attach off. Guest idle settings are unchanged.")
		return nil
	}
	used, err := poolUsage(ctx, openVMs(), "", out)
	if err != nil {
		return err
	}
	if len(args) == 1 {
		if limit < used {
			return fmt.Errorf("%d GiB reserved. Stop a box first or run keelbox pool %d", used, used)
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
		return fmt.Errorf("idle setting failed: %w. Use a VM created and set up with this build", err)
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
	if err != nil || limit == 0 {
		return err
	}
	// Another process can take the loopback port while the VM is off.
	// Lima knows whether to wake it. Start will pick a free port.
	st, err := openVMs().Inspect(ctx, r)
	if err != nil || st.Running && !r.Starting && !r.Stopping {
		return err
	}
	unlock, err := lockBox(cfg.Box, "keelbox attach "+cfg.Box)
	if err != nil {
		return err
	}
	defer unlock()
	l, err := poolLock(ctx)
	if err != nil {
		return err
	}
	defer l.Unlock()
	// A concurrent pool off may have disabled wake while we waited.
	if limit, err := poolLimit(); err != nil || limit == 0 {
		return err
	}
	v := newVMRun(ctx, cfg, o, nil, out, stderr)
	defer v.view.close()
	defer refreshSSHConfig("start")
	return v.readyLocked(false)
}
