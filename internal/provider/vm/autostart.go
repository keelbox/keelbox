package vm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/keelbox/keelbox/internal/config"
)

// job is the launchd job Lima writes to start the VM at login, and its file.
func (r *Record) job() (name, file string) {
	name = "io.lima-vm.autostart." + r.Instance()
	return name, filepath.Join(os.Getenv("HOME"), "Library/LaunchAgents", name+".plist")
}

// Autostart is the mode in force, from the login item for this VM.
func (r *Record) Autostart() string {
	_, file := r.job()
	if r.linux {
		_, file = r.unit()
	}
	if _, err := os.Stat(file); err == nil { //nolint:gosec // G703: under the user's own home
		return config.AutostartLogin
	}
	return config.AutostartOff
}

// dropJob ends the job of a VM that is gone, which Lima no longer does:
// launchd would try to start it at each login.
func (r *Record) dropJob(ctx context.Context) error {
	if r.linux {
		return r.setUnit(ctx, config.AutostartOff, "", false)
	}
	if r.Autostart() == config.AutostartOff {
		return nil
	}
	r.unload(ctx)
	_, file := r.job()
	return os.Remove(file) //nolint:gosec // G703: under the user's own home
}

// unload has launchd forget the job, which it otherwise holds until the
// owner logs out. There may be none.
func (r *Record) unload(ctx context.Context) {
	if r.linux {
		return
	}
	name, _ := r.job()
	_ = exec.CommandContext(ctx, "launchctl", "bootout", fmt.Sprintf("gui/%d/%s", os.Getuid(), name)).Run() //nolint:gosec // G204: a name keelbox made
}

// SetAutostart makes mode the one in force.
func (v *VMs) SetAutostart(ctx context.Context, r *Record, mode string) error {
	if !r.linux && r.Autostart() == mode {
		return nil
	}
	in, err := v.owned(ctx, r)
	if err != nil {
		return err
	}
	if r.linux {
		return r.setUnit(ctx, mode, v.ConfigPath, in.Status == "Running")
	}
	disable := func() error {
		_, err := v.lima(ctx, time.Minute, "autostart", "disable", r.Instance())
		return err
	}
	if mode == config.AutostartOff {
		return disable()
	}
	// Lima's job otherwise starts the VM again whenever it ends in an error:
	// after a stop that did not go well, and for ever once it is deleted.
	_, err = v.lima(ctx, time.Minute, "autostart", "enable", "--condition=login", "--keep-alive=false", r.Instance())
	if err != nil && r.Autostart() == mode {
		// Lima wrote the job and macOS did not take it: a job that is there
		// has to be one that works.
		_ = disable()
	}
	return err
}
