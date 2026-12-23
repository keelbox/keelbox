package vm

import (
	"context"
	"os"
	"path/filepath"
	"time"
)

// When macOS starts a VM by itself (target.vm.autostart).
const (
	AutostartOff   = "off"
	AutostartLogin = "login"
	AutostartBoot  = "boot"
)

// Autostart is the mode in force, by the launchd jobs Lima wrote.
func (r *Record) Autostart() string {
	if _, err := os.Stat("/Library/LaunchDaemons/io.lima-vm.daemon." + r.Instance() + ".plist"); err == nil {
		return AutostartBoot
	}
	agent := filepath.Join(os.Getenv("HOME"), "Library/LaunchAgents/io.lima-vm.autostart."+r.Instance()+".plist")
	if _, err := os.Stat(agent); err == nil { //nolint:gosec // G703: under the user's own home
		return AutostartLogin
	}
	return AutostartOff
}

// NeedsPassword reports whether changing to mode makes macOS ask for the
// owner's password: a job that runs at boot belongs to root.
func (r *Record) NeedsPassword(mode string) bool {
	now := r.Autostart()
	return now != mode && (now == AutostartBoot || mode == AutostartBoot)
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
	if now != AutostartOff {
		if err := run(now == AutostartBoot, "disable"); err != nil {
			return err
		}
	}
	if mode == AutostartOff {
		return nil
	}
	return run(mode == AutostartBoot, "enable", "--condition="+mode)
}
