package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/system"
)

// LoginInstanceEnv identifies the VM whose login service requested a start.
// The config at the saved path can have been replaced since installation.
const LoginInstanceEnv = "KEELBOX_VM_LOGIN_INSTANCE"

// Lima's systemd job calls limactl directly. Start through keelbox so the
// same ownership, disk, port, KVM and network checks run at login too.
func (r *Record) unit() (file, link string) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(base) {
		base = filepath.Join(os.Getenv("HOME"), ".config")
	}
	dir := filepath.Join(base, "systemd/user")
	name := "keelbox-" + r.Instance() + ".service"
	return filepath.Join(dir, name), filepath.Join(dir, "default.target.wants", name)
}

func (r *Record) unitMark() string {
	return "# Managed by keelbox for " + r.Instance() + "\n"
}

// os.Executable resolves Homebrew's links to a versioned Cellar path
// that can disappear on upgrade. Only use a stable link to this same binary.
func serviceExecutable(exe string) string {
	prefix, _, brew := strings.Cut(exe, "/Cellar/keelbox/")
	if brew && prefix != "" {
		for _, name := range []string{"opt/keelbox/bin/keelbox", "bin/keelbox"} {
			if link := filepath.Join(prefix, name); sameDir(link, exe) {
				return link
			}
		}
	}
	return exe
}

func (r *Record) unitText(exe, path string) string {
	// systemd expands % specifiers everywhere, but $ only in arguments.
	quote := func(s string) string { return strconv.Quote(strings.ReplaceAll(s, "%", "%%")) }
	exe = quote(serviceExecutable(exe))
	// A forgotten box has its registered config put aside until the next up.
	condition := ""
	if path == filepath.Join(os.Getenv("HOME"), ".config/keelbox/boxes", r.Box+".yaml") {
		condition = "ConditionPathExists=%h/.config/keelbox/boxes/" + r.Box + ".yaml\n"
	}
	return r.unitMark() + `[Unit]
Description=Start the keelbox VM ` + r.Instance() + `
` + condition + `ConditionPathExists=%h/.config/keelbox/vm/lima/` + r.Instance() + `/disk

[Service]
Type=exec
ExitType=cgroup
Environment=` + LoginInstanceEnv + "=" + r.Instance() + `
ExecStart=` + exe + " start " + quote(strings.ReplaceAll(path, "$", "$$")) + `
ExecStop=` + exe + " __vm-poweroff " + r.Box + `
TimeoutStopSec=6min
Restart=no

[Install]
WantedBy=default.target
`
}

func userSystemd(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := system.ParsedCommand(ctx, "systemctl", append([]string{"--user"}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl --user %s: %w. Log in with a systemd user session or set target.vm.autostart: off", strings.Join(args, " "), err)
	}
	return out, nil
}

func (r *Record) setUnit(ctx context.Context, mode, path string, running bool) error {
	file, link := r.unit()
	content, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && !strings.HasPrefix(string(content), r.unitMark()) {
		return fmt.Errorf("unexpected service at %s. Move it aside and try again", file)
	}
	dest, err := os.Readlink(link)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && dest != file {
		return fmt.Errorf("unexpected link at %s. Move it aside and try again", link)
	}
	if mode == config.AutostartOff {
		if dest == "" && content == nil {
			return nil
		}
		if dest != "" {
			if err := os.Remove(link); err != nil {
				return err
			}
		}
		// Removing the unit from a running VM drops ExecStop on reload.
		// Disable it now and leave its shutdown command until destroy.
		if content != nil && !running {
			if err := os.Remove(file); err != nil {
				return err
			}
		}
		// A logged-out user can also destroy the VM. The next user
		// manager will find no link.
		_, _ = userSystemd(ctx, "daemon-reload")
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if path == "" {
		path = filepath.Join(os.Getenv("HOME"), ".config/keelbox/boxes", r.Box+".yaml")
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	text := r.unitText(exe, path)
	if dest == file && string(content) == text {
		return verifyUnit(ctx, file)
	}
	out, err := userSystemd(ctx, "show", "--property=Version", "--value")
	if err != nil {
		return err
	}
	var version int
	if _, err := fmt.Sscanf(string(out), "%d", &version); err != nil || version < 250 {
		return errors.New("starting at login needs systemd 250 or later for ExitType=cgroup. Update systemd or set target.vm.autostart: off")
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		return err
	}
	if err := durable.WriteFile(file, []byte(text), 0o600); err != nil {
		return err
	}
	if dest == "" {
		if err := os.Symlink(file, link); err != nil {
			return err
		}
	}
	if _, err = userSystemd(ctx, "daemon-reload"); err == nil {
		err = verifyUnit(ctx, file)
	}
	if err != nil {
		if dest == "" {
			_ = os.Remove(link)
		}
		if content == nil {
			_ = os.Remove(file)
		} else {
			_ = durable.WriteFile(file, content, 0o600)
		}
		_, _ = userSystemd(ctx, "daemon-reload")
	}
	return err
}

// A shell and its user manager can have different XDG_CONFIG_HOME values.
func verifyUnit(ctx context.Context, file string) error {
	name := filepath.Base(file)
	out, err := userSystemd(ctx, "show", "--property=FragmentPath", "--value", name)
	if err != nil || !sameDir(strings.TrimSpace(string(out)), file) {
		return fmt.Errorf("systemd did not load %s. Check XDG_CONFIG_HOME and run systemctl --user daemon-reload", file)
	}
	_, err = userSystemd(ctx, "is-enabled", name)
	return err
}
