package modules

import (
	"context"
	"fmt"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

const (
	localSSHUnit   = "sshd-unix-local.socket"
	localSSHPath   = "/run/ssh-unix-local/socket"
	localSSHDropIn = unitDir + localSSHUnit + ".d/90-keelbox.conf"
)

// systemd-ssh-generator's .host socket never passes through the IP hooks.
// Accept=yes gives each connection its own service. Rebind only the
// listener, leaving its sessions and an inactive listener alone.
func localSSHSocketStep() engine.Step {
	s := engine.FileStep("ssh-unix-local", engine.File{
		Path: localSSHDropIn, Mode: 0o644,
		Content: []byte("# Managed by keelbox.\n[Socket]\nSocketUser=root\nSocketMode=0600\n"),
		OnChange: func(ctx context.Context, e *engine.Env) error {
			if err := daemonReload(ctx, e); err != nil {
				return err
			}
			return rebindLocalSSH(ctx, e, false)
		},
	})
	check := s.Check
	s.Check = func(ctx context.Context, e *engine.Env) (engine.Status, error) {
		state, err := localSSHState(ctx, e)
		active := state["ActiveState"] == "active"
		if !active && (state["LoadState"] == "not-found" || state["LoadState"] == "masked") {
			return engine.Converged(), nil
		}
		if active && state["LoadState"] == "masked" {
			return engine.Status{}, fmt.Errorf("the local SSH socket is masked but still active. Run sudo systemctl stop %s", localSSHUnit)
		}
		if err != nil || state["LoadState"] != "loaded" || state["ActiveState"] == "" {
			return engine.Status{}, fmt.Errorf("cannot check the local SSH socket. Check sudo systemctl status %s, then keelbox apply %s", localSSHUnit, e.Cfg.Box)
		}
		st, err := check(ctx, e)
		if err != nil {
			return st, err
		}
		if !st.OK {
			st.Failure = "the root-only SSH setting differs at " + localSSHDropIn
		}
		if active {
			socket, err := e.X.Stat(localSSHPath)
			if err != nil || !socket.Exists || socket.IsSymlink || socket.Owner != "root" || socket.Mode != 0o600 ||
				!system.Succeeds(ctx, e.X, system.C("test", "-S", localSSHPath)) {
				st = engine.Pending("rebind %s as root with mode 0600", localSSHUnit)
				st.Failure = localSSHPath + " is missing or not verifiably owned by root with mode 0600"
			}
		}
		return st, nil
	}
	return s
}

func localSSHState(ctx context.Context, e *engine.Env) (map[string]string, error) {
	r, err := e.X.Run(ctx, system.C("systemctl", "show", "-p", "LoadState", "-p", "ActiveState", localSSHUnit))
	return engine.ParseEnvFile(r.Stdout), err
}

func rebindLocalSSH(ctx context.Context, e *engine.Env, uninstall bool) error {
	state, err := localSSHState(ctx, e)
	if state["LoadState"] == "not-found" || state["LoadState"] == "masked" {
		return nil
	}
	if err != nil || state["LoadState"] == "" || state["ActiveState"] == "" {
		if uninstall {
			e.Printf("  warning  keelbox could not read the local SSH socket state. Local SSH stays limited to root until the socket restarts.\n")
		}
		return nil
	}
	if state["LoadState"] != "loaded" || state["ActiveState"] != "active" {
		return nil
	}
	if _, err := e.X.Run(ctx, system.C("systemctl", "try-restart", localSSHUnit)); err != nil {
		return fmt.Errorf("%w. Check sudo systemctl status %s, then run sudo systemctl daemon-reload && sudo systemctl try-restart %s", err, localSSHUnit, localSSHUnit)
	}
	return nil
}
