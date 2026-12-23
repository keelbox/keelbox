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

// job is the launchd job Lima writes for a mode, and its file.
func (r *Record) job(mode string) (name, file string) {
	if mode == config.AutostartBoot {
		name = "io.lima-vm.daemon." + r.Instance()
		return name, filepath.Join("/Library/LaunchDaemons", name+".plist")
	}
	name = "io.lima-vm.autostart." + r.Instance()
	return name, filepath.Join(os.Getenv("HOME"), "Library/LaunchAgents", name+".plist")
}

// Autostart is the mode in force, by the launchd jobs that are there.
func (r *Record) Autostart() string {
	for _, mode := range []string{config.AutostartBoot, config.AutostartLogin} {
		_, file := r.job(mode)
		if _, err := os.Stat(file); err == nil { //nolint:gosec // G703: under the user's own home
			return mode
		}
	}
	return config.AutostartOff
}

// dropJob ends the job of a VM that is gone, which Lima no longer does:
// launchd would try to start it for ever.
func (r *Record) dropJob(ctx context.Context) error {
	mode := r.Autostart()
	name, file := r.job(mode)
	switch mode {
	case config.AutostartBoot:
		return fmt.Errorf("the VM of %s is gone, and macOS still starts it at boot. End that, then run the same command again: sudo launchctl bootout system/%s; sudo rm %s", r.Box, name, file)
	case config.AutostartLogin:
		r.unload(ctx)
		return os.Remove(file) //nolint:gosec // G703: under the user's own home
	}
	return nil
}

// unload has launchd forget the login job, which it otherwise holds until
// the owner logs out. There may be none.
func (r *Record) unload(ctx context.Context) {
	name, _ := r.job(config.AutostartLogin)
	_ = exec.CommandContext(ctx, "launchctl", "bootout", fmt.Sprintf("gui/%d/%s", os.Getuid(), name)).Run() //nolint:gosec // G204: a name keelbox made
}

// NeedsPassword reports whether changing to mode makes macOS ask for the
// owner's password: a job that runs at boot belongs to root.
func (r *Record) NeedsPassword(mode string) bool {
	now := r.Autostart()
	return now != mode && (now == config.AutostartBoot || mode == config.AutostartBoot)
}

// SetAutostart makes mode the one in force. sudo asks for the password
// itself, on the terminal; keelbox does not see it.
func (v *VMs) SetAutostart(ctx context.Context, r *Record, mode string) error {
	now := r.Autostart()
	if now == mode {
		return nil
	}
	if _, err := v.owned(ctx, r); err != nil {
		return err
	}
	run := func(tty bool, args ...string) error {
		args = append([]string{"autostart"}, append(args, r.Instance())...)
		if tty {
			_, err := v.Run.Run(ctx, v.limactl(), v.home(), true, args...)
			return err
		}
		_, err := v.lima(ctx, time.Minute, args...)
		return err
	}
	if now != config.AutostartOff {
		if err := run(now == config.AutostartBoot, "disable"); err != nil {
			return err
		}
	}
	if mode == config.AutostartOff {
		return nil
	}
	// Lima's jobs otherwise start the VM again whenever it ends in an error:
	// after a stop that did not go well, and for ever once it is deleted.
	boot := mode == config.AutostartBoot
	err := run(boot, "enable", "--condition="+mode, "--keep-alive=false")
	if err != nil && r.Autostart() == mode {
		// Lima wrote the job and macOS did not take it: a job that is there
		// has to be one that works.
		_ = run(boot, "disable")
	}
	return err
}
