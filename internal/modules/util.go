// Package modules holds keelbox's box modules. Each is an ordered list of
// idempotent steps plus verify checks; see internal/engine.
package modules

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/logbook"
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

// accountFlushLimit bounds the wait for each of flushAsAccount's syncs.
var accountFlushLimit = 5 * time.Second

// flushAsAccount asks the disk to hold path, which user has just written,
// and then its directory: sync -d, an fdatasync of that path alone, run as
// user, never as root (ADR 0015). It is best effort and never fails the
// step: an error, such as a sync without -d, is ignored, and a sync still
// going after accountFlushLimit is left to finish on its own, with the
// directory not flushed. writes as an account are otherwise not flushed
// (ADR 0109); this is for the one file whose loss stops the apply that
// would put it back.
func flushAsAccount(ctx context.Context, e *engine.Env, user, file string) {
	if user == "" || user == "root" {
		return
	}
	for _, p := range []string{file, path.Dir(file)} {
		c := system.C("sync", "-d", "--", p)
		c.User = user
		c.Timeout = accountFlushLimit
		done := make(chan error, 1)
		go func() {
			_, err := e.X.Run(context.WithoutCancel(ctx), c)
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				return
			}
		case <-time.After(accountFlushLimit):
			return
		}
	}
}

// installPrefix names rootTempDir's directories in logbook.Dir.
const installPrefix = "install."

// staleDownloadsStep removes rootTempDir's directories that an apply which
// was killed left behind. It comes first in apply, which holds the apply
// lock for its whole run, and only apply's steps make such a directory, so
// none it finds belongs to a run still going.
func staleDownloadsStep() engine.Step {
	stale := func(e *engine.Env) ([]string, error) {
		names, err := e.X.ReadDir(logbook.Dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		var out []string
		for _, n := range names {
			if strings.HasPrefix(n, installPrefix) {
				out = append(out, logbook.Dir+"/"+n)
			}
		}
		return out, err
	}
	return engine.Step{
		Name: "stale-downloads",
		Check: func(_ context.Context, e *engine.Env) (engine.Status, error) {
			dirs, err := stale(e)
			if err != nil || len(dirs) == 0 {
				return engine.Converged(), err
			}
			return engine.Pending("remove %s, left by an apply that was stopped", strings.Join(dirs, ", ")), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			dirs, err := stale(e)
			if err != nil || len(dirs) == 0 {
				return err
			}
			_, err = e.X.Run(ctx, system.C("rm", append([]string{"-rf", "--"}, dirs...)...))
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

// keyFingerprint returns the primary key fingerprint of an OpenPGP key file.
func keyFingerprint(ctx context.Context, e *engine.Env, path string) (string, error) {
	out, err := system.Output(ctx, e.X, system.C("gpg", "--batch", "--quiet", "--show-keys", "--with-colons", path))
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "fpr:") {
			f := strings.Split(l, ":")
			if len(f) > 9 {
				return f[9], nil
			}
		}
	}
	return "", fmt.Errorf("no fingerprint in %s", path)
}

// aptKeyStep installs a repository signing key after checking it against
// the fingerprint pinned in the release manifest, so a tampered key server
// response is refused rather than trusted.
func aptKeyStep(name, url, dest, fingerprint string) engine.Step {
	return engine.Step{
		Name: name,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			if st, _ := e.X.Stat(dest); !st.Exists {
				return engine.Pending("install signing key %s", dest), nil
			}
			fpr, err := keyFingerprint(ctx, e, dest)
			if err != nil || fpr != fingerprint {
				return engine.Pending("replace signing key %s (fingerprint mismatch)", dest), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			dir, cleanup, err := tempDir(ctx, e, "")
			if err != nil {
				return err
			}
			defer cleanup()
			tmp := dir + "/key"
			if _, err := e.X.Run(ctx, curl(url, tmp)); err != nil {
				return err
			}
			fpr, err := keyFingerprint(ctx, e, tmp)
			if err != nil {
				return err
			}
			if fpr != fingerprint {
				return fmt.Errorf("signing key from %s has fingerprint %s, expected %s; refusing to trust it", url, fpr, fingerprint)
			}
			if _, err := e.X.Run(ctx, system.C("install", "-D", "-m", "0644", tmp, dest)); err != nil {
				return err
			}
			e.AptStale = true
			return nil
		},
	}
}

// aptSourceStep writes an apt source file and marks package lists stale.
func aptSourceStep(name, path, content string) engine.Step {
	return engine.FileStep(name, engine.File{Path: path, Content: []byte(content), Mode: 0o644,
		OnChange: func(ctx context.Context, e *engine.Env) error {
			e.AptStale = true
			return nil
		}})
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

// flaky marks a finding that depends on the network or another machine:
// scheduled doctor alerts on it only after two failing runs in a row.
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
