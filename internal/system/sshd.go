package system

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"slices"
	"strconv"
	"strings"
)

// SSHDDropIn sorts before Ubuntu's cloud-init settings.
const SSHDDropIn = "/etc/ssh/sshd_config.d/01-keelbox.conf"

// SSHDConfig prints sshd's effective config: sshd -T with args. sshd
// refuses to run without /run/sshd, which ssh.service makes when it
// starts. With socket activation, as on Ubuntu 24.04, that waits for the
// first SSH connection, so a check made after a boot by a timer, or from
// the console before anyone connected, found no directory and no config.
// Then sshd runs again in a mount namespace of its own, with an empty /run
// that holds the directory: the machine's own /run is left as it is.
func SSHDConfig(ctx context.Context, x Executor, args ...string) (string, error) {
	out, err := Output(ctx, x, C("sshd", append([]string{"-T"}, args...)...))
	if err == nil || !strings.Contains(err.Error(), "privilege separation directory") {
		return out, err
	}
	out, ferr := Output(ctx, x, C("unshare", append([]string{"--mount", "--propagation", "private", "--", "/bin/sh", "-c",
		`mount -t tmpfs -o mode=0755 keelbox-check /run && mkdir -m 0755 /run/sshd && exec sshd -T "$@"`, "sh"}, args...)...))
	if ferr != nil {
		why := ferr.Error()
		var ee *ExitError
		if errors.As(ferr, &ee) && strings.TrimSpace(ee.Result.Stderr) != "" {
			why = ee.Result.Stderr
		}
		why, _, _ = strings.Cut(strings.TrimSpace(why), "\n")
		return "", fmt.Errorf("%w; reading it in a mount namespace of its own failed too (%s). Create the directory with sudo install -d -m 0755 /run/sshd", err, why)
	}
	return out, nil
}

// SSHSettings returns the effective config and listeners.
func SSHSettings(ctx context.Context, x Executor, connection string) (string, []int, error) {
	eff, ports, _, err := InspectSSH(ctx, x, connection)
	return eff, ports, err
}

// InspectSSH also reports whether local setup must prepare for first
// start. An unpacked server may lack its config or keys. Conversely,
// sshd -T can work long before anything accepts an SSH connection.
func InspectSSH(ctx context.Context, x Executor, connection string) (string, []int, bool, error) {
	eff, err := SSHDConfig(ctx, x)
	first := false
	if connection == "" {
		var checkErr error
		first, checkErr = sshFirstStart(ctx, x, err != nil)
		if checkErr != nil {
			return eff, nil, false, checkErr
		}
	}
	if err != nil {
		if first {
			have, pkgErr := InstalledPackages(ctx, x, []string{"openssh-server"})
			if pkgErr == nil && !have["openssh-server"] {
				// The packages step can finish configuration, but only
				// after sshd-before-install has written the drop-in.
				return "", []int{22}, true, nil
			}
		}
		return "", nil, false, fmt.Errorf("cannot read SSH ports (%w). Correct /etc/ssh/sshd_config and run sudo sshd -T", err)
	}
	ports, err := SSHPorts(ctx, x, eff, connection)
	return eff, ports, first && err == nil, err
}

// Unpacking a reinstall restores the binary before dpkg creates
// sshd_config. The removed server's socket can still be active.
func sshUnconfigured(ctx context.Context, x Executor) bool {
	if st, err := x.Stat("/usr/sbin/sshd"); err != nil || !st.Exists {
		return err == nil
	}
	if st, err := x.Stat("/etc/ssh/sshd_config"); err != nil || st.Exists {
		return false
	}
	unpacked, err := packagesInState(ctx, x, []string{"openssh-server"}, "iU")
	return err == nil && unpacked["openssh-server"]
}

func sshFirstStart(ctx context.Context, x Executor, configFailed bool) (bool, error) {
	// A listening socket admits the owner's logins even while the
	// service is idle. Also preserve a daemon started outside systemd.
	var unitErr error
	var active []string
	for _, unit := range []string{"ssh.socket", "ssh.service"} {
		state, err := Output(ctx, x, C("systemctl", "show", "-p", "ActiveState", unit))
		switch {
		case err == nil && strings.Contains(state, "ActiveState=active"):
			if len(active) == 0 && (!configFailed || !sshUnconfigured(ctx, x)) {
				return false, unitErr
			}
			// On 24.04 either unit can outlive the removed server.
			// Asking systemctl to stop an absent unit fails.
			active = append(active, unit)
		case err != nil || (state != "ActiveState=inactive" && state != "ActiveState=failed"):
			// Check the other unit too, but never assume SSH is idle.
			unitErr = errSSHPorts
		}
	}
	if len(active) != 0 {
		slices.Sort(active)
		return false, fmt.Errorf("OpenSSH Server was removed but SSH is still active. The next command ends SSH access until setup finishes. Run sudo systemctl stop %s at the machine itself, then try again", strings.Join(active, " "))
	}
	if unitErr != nil {
		return false, unitErr
	}
	out, err := Output(ctx, x, C("ss", "-Hltnp"))
	if err != nil {
		return false, fmt.Errorf("cannot check for an existing SSH listener (%w). Check sudo ss -Hltnp", err)
	}
	if strings.Contains(out, `("sshd",`) {
		return false, nil
	}
	main, err := x.ReadFile("/etc/ssh/sshd_config")
	if !errors.Is(err, fs.ErrNotExist) && (err != nil || !includesDropInsFirst(string(main))) {
		return false, errors.New("cannot enforce key-only SSH at first start. Run sudoedit /etc/ssh/sshd_config and make 'Include /etc/ssh/sshd_config.d/*.conf' the first directive")
	}
	// A file before ours can win globally. A Match block in any
	// file can override those defaults for individual logins.
	if err := firstStartPolicy("/etc/ssh/sshd_config", string(main)); err != nil {
		return false, err
	}
	const dir = "/etc/ssh/sshd_config.d"
	names, err := x.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("cannot check SSH policy (%w). Check sudo ls -l %s", err, dir)
	}
	for _, name := range names {
		path := dir + "/" + name
		if path == SSHDDropIn || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".conf") {
			continue
		}
		data, err := x.ReadFile(path)
		if err != nil {
			return false, fmt.Errorf("cannot check SSH policy (%w). Check sudo ls -l %s", err, dir)
		}
		if err := firstStartPolicy(path, string(data)); err != nil {
			return false, err
		}
	}
	return true, nil
}

func firstStartPolicy(path, data string) error {
	override := path != "/etc/ssh/sshd_config" && path < SSHDDropIn
	for line := range strings.SplitSeq(data, "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(strings.ToLower(strings.ReplaceAll(line, "=", " ")))
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "match":
			override = true
			continue
		case "include":
			if path == "/etc/ssh/sshd_config" && len(f) == 2 && f[1] == "/etc/ssh/sshd_config.d/*.conf" {
				continue
			}
		case "passwordauthentication", "kbdinteractiveauthentication", "challengeresponseauthentication", "permitemptypasswords":
			if !override || strings.Trim(f[1], `"`) == "no" {
				continue
			}
		default:
			continue
		}
		return fmt.Errorf("cannot enforce key-only SSH at first start. Review %s with sudoedit '%s' and remove the overriding directive", f[0], strings.ReplaceAll(path, "'", "'\\''"))
	}
	return nil
}

// Ubuntu can start sshd during installation. A retained main file must
// read the key-only drop-in before it sets any login options.
func includesDropInsFirst(main string) bool {
	for line := range strings.SplitSeq(main, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		return len(f) >= 2 && strings.EqualFold(f[0], "Include") && f[1] == "/etc/ssh/sshd_config.d/*.conf"
	}
	return false
}

// SSHPorts returns the local TCP ports sshd accepts. ListenAddress in -T
// already has the Port defaults expanded. With socket activation systemd
// owns the listeners, even when sshd_config says something different.
// Always include the server end of this session (possibly behind NAT).
func SSHPorts(ctx context.Context, x Executor, effective, connection string) ([]int, error) {
	var ports, listens []int
	port := func(s string) int {
		n, err := strconv.ParseUint(s, 10, 16)
		if err != nil {
			return 0
		}
		return int(n)
	}
	for line := range strings.SplitSeq(effective, "\n") {
		f := strings.Fields(line)
		if len(f) < 1 {
			continue
		}
		switch f[0] {
		case "port", "listenaddress":
			if len(f) < 2 {
				return nil, errSSHPorts
			}
			if f[0] == "port" {
				ports = append(ports, port(f[1]))
				continue
			}
			_, p, _ := net.SplitHostPort(f[1])
			listens = append(listens, port(p))
		}
	}
	if len(listens) > 0 {
		ports = listens
	}
	if len(ports) == 0 || slices.Contains(ports, 0) {
		return nil, errSSHPorts
	}
	state, err := Output(ctx, x, C("systemctl", "show", "-p", "Listen", "-p", "ActiveState", "ssh.socket"))
	if err != nil {
		return nil, errSSHPorts
	}
	var active string
	for line := range strings.SplitSeq(state, "\n") {
		if v, ok := strings.CutPrefix(line, "ActiveState="); ok {
			active = v
		}
	}
	switch active {
	case "active":
		ports = nil
		for line := range strings.SplitSeq(state, "\n") {
			if value, ok := strings.CutPrefix(line, "Listen="); ok {
				f := strings.Fields(value)
				for len(f) >= 2 && f[1] == "(Stream)" {
					p := f[0]
					if strings.Contains(p, ":") {
						_, p, _ = net.SplitHostPort(p)
					}
					ports = append(ports, port(p))
					f = f[2:]
				}
				if len(f) > 0 {
					return nil, errSSHPorts
				}
			}
		}
		if len(ports) == 0 {
			return nil, errSSHPorts
		}
	case "inactive", "failed":
	default:
		return nil, errSSHPorts
	}
	if connection != "" {
		f := strings.Fields(connection)
		if len(f) != 4 {
			return nil, errSSHPorts
		}
		ports = append(ports, port(f[3]))
	}
	if slices.Contains(ports, 0) {
		return nil, errSSHPorts
	}
	slices.Sort(ports)
	return slices.Compact(ports), nil
}

var errSSHPorts = errors.New("cannot determine SSH ports. Check sudo sshd -T and sudo systemctl show -p Listen -p ActiveState ssh.socket")
