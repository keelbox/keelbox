// Package modules holds keelbox's box modules. Each is an ordered list of
// idempotent steps plus verify checks; see internal/engine.
package modules

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/previews"
	"github.com/keelbox/keelbox/internal/system"
)

// All returns every module in apply order. Access comes straight after the
// host, so a box is reachable over the tailnet even if a later module
// fails; previews and backups follow the logbook, whose step installs the
// keelbox their services run, as does the service that takes the agent's
// package requests (permissions, after watch, whose queue its events go
// to); the agent CLIs come last because their downloads change most often
// and nothing else depends on them: root's managed settings for them,
// then the vendors' installs and Remote Control.
func All() []engine.Module {
	return []engine.Module{Host{}, Access{}, Runtime{}, Sessions{}, Primer{}, Logbook{}, Previews{}, Backup{}, Notify{}, Doctor{}, Watch{}, Permissions{}, AgentPolicyModule{}, Agents{}}
}

func curl(url, out string) system.Cmd {
	return system.C("curl", "--proto", "=https", "--tlsv1.2", "-fsSL", "--retry", "3", "--retry-all-errors", "-o", out, url)
}

// tempDir makes a private temporary directory owned by user ("" for root).
// The same user removes it: a directory another account owns is never
// removed by root.
func tempDir(ctx context.Context, e *engine.Env, user string) (string, func(), error) {
	c := system.C("mktemp", "-d", "/tmp/keelbox.XXXXXXXX")
	c.User = user
	dir, err := system.Output(ctx, e.X, c)
	if err != nil {
		return "", func() {}, err
	}
	rm := system.C("rm", "-rf", "--", dir)
	rm.User = user
	return dir, func() { _, _ = e.X.Run(context.Background(), rm) }, nil
}

// rootTempDir is tempDir for root in /var/lib/keelbox, whose directories
// only root can change, so root's file calls may read what is downloaded
// there: CheckRootPath refuses /tmp, which every account can write.
func rootTempDir(ctx context.Context, e *engine.Env) (string, func(), error) {
	if err := e.X.MkdirAll(logbook.Dir, 0o755, "root", "root"); err != nil {
		return "", func() {}, err
	}
	dir, err := system.Output(ctx, e.X, system.C("mktemp", "-d", logbook.Dir+"/"+installPrefix+"XXXXXXXX"))
	if err != nil {
		return "", func() {}, err
	}
	return dir, func() { _, _ = e.X.Run(context.Background(), system.C("rm", "-rf", "--", dir)) }, nil
}

// installPrefix names rootTempDir's directories in logbook.Dir.
const installPrefix = "install."

// staleDownloadsStep removes what an apply that was stopped leaves of the
// downloaded tools: rootTempDir's directories, and CopyFile's temporary
// file beside each tool (mise is about 217 MB). It comes first in apply,
// which holds the apply lock for its whole run, and only apply's steps make
// these, so none it removes belongs to a run still going. Soft: a failed
// removal does not stop the steps after it.
func staleDownloadsStep() engine.Step {
	stale := func(e *engine.Env) ([]string, error) {
		var out []string
		add := func(dir, prefix string) error {
			names, err := e.X.ReadDir(dir)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			for _, n := range names {
				if strings.HasPrefix(n, prefix) {
					out = append(out, dir+"/"+n)
				}
			}
			return err
		}
		if err := add(logbook.Dir, installPrefix); err != nil {
			return nil, err
		}
		for _, bin := range []string{miseBin, backup.ResticBin, previews.CaddyBin} {
			if err := add(path.Dir(bin), durable.TempPrefix(bin)); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return engine.Step{
		Name: "stale-downloads",
		Soft: true,
		Check: func(_ context.Context, e *engine.Env) (engine.Status, error) {
			left, err := stale(e)
			if err != nil || len(left) == 0 {
				return engine.Converged(), err
			}
			return engine.Pending("remove %s: keelbox's downloads, left by an apply that stopped, or in use by one running now", strings.Join(left, ", ")), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			left, err := stale(e)
			if err != nil || len(left) == 0 {
				return err
			}
			_, err = e.X.Run(ctx, system.C("rm", append([]string{"-rf", "--"}, left...)...))
			return err
		},
	}
}

// installBinary puts the binary at src at dst, 0755 root:root, streamed
// through root's CopyFile: a temporary file beside dst, flushed to the
// disk, renamed into place and the directory flushed, so a power cut
// leaves the old binary or the new one. install(1) wrote dst in place,
// which could leave it empty.
func installBinary(e *engine.Env, src, dst string) error {
	return e.X.CopyFile(src, dst, 0o755, "root", "root")
}

// checkKeyring checks every primary, in either order. GnuPG also prints
// fpr records for subkeys. Those neither grant nor satisfy a primary pin.
func checkKeyring(ctx context.Context, e *engine.Env, path, current string, allowed []string) error {
	out, err := system.Output(ctx, e.X, system.C("gpg", "--batch", "--quiet", "--show-keys", "--with-colons", path))
	if err != nil {
		return err
	}
	found, primary := false, false
	for line := range strings.SplitSeq(out, "\n") {
		kind, _, _ := strings.Cut(line, ":")
		if primary {
			f := strings.Split(line, ":")
			if kind != "fpr" || len(f) <= 9 || f[9] == "" {
				return errors.New("missing primary fingerprint")
			}
			if f[9] == current {
				found = true
			} else if !slices.Contains(allowed, f[9]) {
				return fmt.Errorf("unexpected primary fingerprint %s", f[9])
			}
		}
		if kind == "sec" {
			return errors.New("unexpected secret key")
		}
		primary = kind == "pub"
	}
	if primary || !found {
		return fmt.Errorf("missing required primary fingerprint %s", current)
	}
	return nil
}

// aptKeyStep applies the same rules to an installed keyring and a download.
func aptKeyStep(name, url, dest, current string, allowed ...string) engine.Step {
	return engine.Step{
		Name: name,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			if st, _ := e.X.Stat(dest); !st.Exists {
				return engine.Pending("install signing key %s", dest), nil
			}
			if err := checkKeyring(ctx, e, dest, current, allowed); err != nil {
				return engine.Pending("replace signing key %s (fingerprint mismatch)", dest), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			dir, cleanup, err := rootTempDir(ctx, e)
			if err != nil {
				return err
			}
			defer cleanup()
			tmp := dir + "/key"
			if _, err := e.X.Run(ctx, curl(url, tmp)); err != nil {
				return err
			}
			if err := checkKeyring(ctx, e, tmp, current, allowed); err != nil {
				return fmt.Errorf("refusing signing key from %s: %w. Check the vendor's keys and update keelbox before running keelbox apply %s", url, err, e.Cfg.Box)
			}
			// Through CopyFile, flushed before the rename: an empty key
			// would fail every apt update, unattended upgrades included.
			if err := e.X.MkdirAll(path.Dir(dest), 0o755, "root", "root"); err != nil {
				return err
			}
			if err := e.X.CopyFile(tmp, dest, 0o644, "root", "root"); err != nil {
				return err
			}
			e.AptStale = true
			return nil
		},
	}
}

// aptSourceStep writes an apt source file and marks package lists stale.
func aptSourceStep(name, path, content string) engine.Step {
	return engine.FileStep(name, engine.File{Path: path, Content: []byte(content), Mode: 0o644, Shared: true,
		OnChange: func(ctx context.Context, e *engine.Env) error {
			e.AptStale = true
			return nil
		}})
}

// Commands printed for the owner can include filenames from the box.
var simplePath = regexp.MustCompile(`^/[A-Za-z0-9._@+/-]+$`)

func commandPath(p string) string {
	if simplePath.MatchString(p) {
		return p
	}
	return shellQuote(p)
}

func adminCommand(e *engine.Env, cmd string) string {
	return "keelbox ssh " + e.Cfg.Box + " --admin, then " + cmd
}

// finding helpers

func ok(module, check, detail string) engine.Finding {
	return engine.Finding{Module: module, Check: check, Level: engine.LevelOK, Detail: detail}
}

func fail(module, check, detail string) engine.Finding {
	return engine.Finding{Module: module, Check: check, Level: engine.LevelFail, Detail: detail}
}

func warn(module, check, detail string) engine.Finding {
	return engine.Finding{Module: module, Check: check, Level: engine.LevelWarn, Detail: detail}
}

// Scheduled doctor alerts on a transient failure only after two failing
// runs in a row.
func flaky(f engine.Finding) engine.Finding {
	f.Flaky = true
	return f
}

// versionOf runs `<bin> --version` as the agent and returns the first line.
func versionOf(ctx context.Context, e *engine.Env, bin string, args ...string) (string, error) {
	if len(args) == 0 {
		args = []string{"--version"}
	}
	c := system.As(e.Cfg.Users.Agent.Name, bin, args...)
	c.Timeout = time.Minute
	out, err := system.Output(ctx, e.X, c)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(out, "\n")
	return strings.TrimSpace(line), nil
}
