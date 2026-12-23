package vm

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/keelbox/keelbox/internal/config"
)

// Autostart is the mode in force, by the launchd jobs Lima wrote.
func (r *Record) Autostart() string {
	if _, err := os.Stat("/Library/LaunchDaemons/io.lima-vm.daemon." + r.Instance() + ".plist"); err == nil {
		return config.AutostartBoot
	}
	agent := filepath.Join(os.Getenv("HOME"), "Library/LaunchAgents/io.lima-vm.autostart."+r.Instance()+".plist")
	if _, err := os.Stat(agent); err == nil { //nolint:gosec // G703: under the user's own home
		return config.AutostartLogin
	}
	return config.AutostartOff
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
	if _, err := v.Inspect(ctx, r); err != nil {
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
	return run(mode == config.AutostartBoot, "enable", "--condition="+mode)
}
