package modules

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/agentcli"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/system"
)

// Agents installs CLIs in the agent's home and runs Remote Control.
// Each vendor handles subsequent updates (ADRs 0088 and 0125). Only
// the user signs in, through the vendor's command on their terminal.
type Agents struct{}

func (Agents) Name() string { return "agents" }

// Enabled always: a box with an older agent store under /opt/keelbox/agents
// has it removed, whatever agents it has now.
func (Agents) Enabled(*config.Config) bool { return true }

// AgentBins lists commands as typed in a shell.
func AgentBins() []string {
	var bins []string
	for _, a := range agentcli.All {
		bins = append(bins, a.Bin)
	}
	return bins
}

func forCLI(id string, step engine.Step) engine.Step {
	step.AgentCLI = id
	return step
}

func (a Agents) Steps(e *engine.Env) []engine.Step {
	// The vendors' installs come before the old store goes, so a box whose
	// installer download fails keeps the old binaries until one succeeds.
	var steps []engine.Step
	if !e.Cfg.AgentSudo() {
		guard := agentAccessStep()
		guard.GuardsModule = true
		steps = append(steps, guard)
	}
	for _, id := range e.Cfg.Agents {
		if spec, ok := agentcli.Lookup(id); ok {
			steps = append(steps, agentStep(e, spec))
		}
	}
	steps = append(steps, oldStoreSteps()...)
	if e.Cfg.RemoteControl() {
		for _, step := range remoteControlSteps(e) {
			steps = append(steps, forCLI(config.AgentClaudeCode, step))
		}
	}
	return steps
}

// An older agent store and its nightly upgrade run, which ADR 0088
// replaced with the vendors' installs. Everything here is keelbox's own;
// with it gone the agent's PATH finds the vendors' installs.
var (
	oldStoreDirs  = []string{"/usr/local/lib/keelbox/agents", "/opt/keelbox/agents", "/var/lib/keelbox/agents", "/var/lib/keelbox/smoke"}
	oldStoreUnits = []string{"keelbox-agents.timer", "keelbox-agents.service"}
	oldSmokeUser  = "keelbox-smoke"
)

func oldStoreSteps() []engine.Step {
	var steps []engine.Step
	for _, u := range oldStoreUnits {
		steps = append(steps, removeRootUnitStep("old-"+u, u))
	}
	for _, dir := range oldStoreDirs {
		steps = append(steps, engine.Step{
			Name: "old-agent-store" + strings.ReplaceAll(dir, "/", "-"),
			Soft: true,
			Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
				st, err := e.X.Stat(dir)
				if err != nil || !st.Exists {
					return engine.Converged(), err
				}
				return engine.Pending("remove %s: the agent CLIs are now the vendors' own installs", dir), nil
			},
			Apply: func(ctx context.Context, e *engine.Env) error {
				if missing := missingAgentCLIs(ctx, e); len(missing) > 0 {
					return fmt.Errorf("kept %s, since %s did not install; the next keelbox apply %s tries again", dir, strings.Join(missing, " and "), e.Cfg.Box)
				}
				_, err := e.X.Run(ctx, system.C("rm", "-rf", "--", dir))
				return err
			},
		})
	}
	return append(steps, engine.Step{
		Name: "old-smoke-user",
		Soft: true,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			if _, err := e.X.LookupUser(oldSmokeUser); err != nil {
				return engine.Converged(), nil
			}
			return engine.Pending("remove system user %s", oldSmokeUser), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			// A process of the account left running makes userdel fail.
			_, _ = e.X.Run(ctx, system.C("pkill", "-KILL", "-u", oldSmokeUser))
			_, err := e.X.Run(ctx, system.C("userdel", oldSmokeUser))
			return err
		},
	})
}

// missingAgentCLIs are the configured agent CLIs not yet on the agent's
// PATH.
func missingAgentCLIs(ctx context.Context, e *engine.Env) []string {
	var out []string
	for _, id := range e.Cfg.Agents {
		if spec, ok := agentcli.Lookup(id); ok && !onAgentPath(ctx, e, spec.Bin) {
			out = append(out, spec.Bin)
		}
	}
	return out
}

// onAgentPath reports whether bin resolves on the agent's PATH, wherever
// the vendor's installer chose to put it.
func onAgentPath(_ context.Context, e *engine.Env, bin string) bool {
	a := e.AgentUser()
	_, err := system.AccountLookPath(e.X.UserFS(a.Name), a.Home, bin)
	return err == nil
}

// A working CLI keeps its vendor updates. OpenCode needs the v2 plugin API.
func agentStep(e *engine.Env, spec agentcli.Spec) engine.Step {
	user := e.Cfg.Users.Agent.Name
	arch := e.Facts.Arch
	url := spec.Installer
	var archive agentArchive
	switch spec.ID {
	case config.AgentAntigravity:
		url = e.M.AntigravityURL(arch)
		archive = agentArchive{agyDir + "/agy", "antigravity", "sha512sum", e.M.Antigravity.SHA512[arch]}
	case config.AgentOpenCode:
		url = e.M.OpenCodeURL(arch)
		archive = agentArchive{"/.opencode/bin/opencode", "opencode", "sha256sum", e.M.OpenCode.SHA256[arch]}
	}
	return engine.Step{
		Name:     spec.ID,
		AgentCLI: spec.ID,
		Soft:     true,
		User:     user,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			if onAgentPath(ctx, e, spec.Bin) {
				path := e.AgentTool(spec.Bin)
				if spec.ID == config.AgentAntigravity && path != e.AgentUser().Home+"/.local/bin/agy" {
					return engine.Status{}, fmt.Errorf("another agy takes precedence over the permission settings. Move %s aside as the agent and run keelbox apply %s", path, e.Cfg.Box)
				}
				if v, err := versionOf(ctx, e, path); err == nil {
					if spec.ID == config.AgentOpenCode && !e.M.SupportsOpenCode(v) {
						return engine.Status{}, fmt.Errorf("OpenCode needs the version 2 permission plugin. Run keelbox ssh %s -- opencode upgrade %s", e.Cfg.Box, e.M.OpenCode.Version)
					}
					return engine.Converged(), nil
				}
				return engine.Pending("reinstall %s for %s with %s: %s --version fails", spec.ID, user, url, spec.Bin), nil
			}
			return engine.Pending("install %s for %s with %s", spec.ID, user, url), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) (err error) {
			defer func() {
				if err != nil {
					err = fmt.Errorf("%w. Retry with keelbox apply %s", err, e.Cfg.Box)
				}
			}()
			// The installer is downloaded to a file first, then run, so a
			// truncated download cannot execute half a script.
			dir, cleanup, err := tempDir(ctx, e, user)
			if err != nil {
				return err
			}
			defer cleanup()
			if archive.member != "" {
				return archive.install(ctx, e, dir, url)
			}
			script := dir + "/install.sh"
			dl := curl(url, script)
			dl.User = user
			if _, err := e.X.Run(ctx, dl); err != nil {
				return err
			}
			run := system.As(user, spec.Interpreter, script)
			run.Env = spec.Env
			if _, err := e.X.Run(ctx, run); err != nil {
				return fmt.Errorf("%s installer: %w", spec.ID, err)
			}
			return nil
		},
	}
}

// Both archives contain a single executable. The launcher or link in
// ~/.local/bin stays in place when the vendor updates the binary.
type agentArchive struct {
	target, member, checksum, digest string
}

func (a agentArchive) install(ctx context.Context, e *engine.Env, dir, url string) error {
	u := e.AgentUser()
	f := e.FS(u.Name)
	bin := u.Home + a.target
	link := u.Home + "/.local/bin/opencode"
	linkNeeded := false
	if a.member == "opencode" {
		st, err := f.Stat(link)
		if err != nil {
			return err
		}
		if st.Exists && st.LinkTarget != bin {
			return fmt.Errorf("another opencode is in the way. Run keelbox ssh %s and mv -n ~/.local/bin/opencode ~/.local/bin/opencode.previous", e.Cfg.Box)
		}
		linkNeeded = !st.Exists
	}
	st, err := f.Stat(bin)
	if err != nil {
		return err
	}
	download := !st.Exists
	if st.Exists {
		if !st.IsRegular {
			return fmt.Errorf("~%s is not a regular file. Run keelbox ssh %s and mv -n ~%s ~%s.previous", a.target, e.Cfg.Box, a.target, a.target)
		}
		// The link alone may be missing. Keep a working vendor update.
		v, err := versionOf(ctx, e, bin)
		download = err != nil
		if !download && a.member == "opencode" && !e.M.SupportsOpenCode(v) {
			return fmt.Errorf("OpenCode needs the version 2 permission plugin. Run keelbox ssh %s and ~%s upgrade %s", e.Cfg.Box, a.target, e.M.OpenCode.Version)
		}
	}
	if download {
		if err := a.fetch(ctx, e, dir, url); err != nil {
			return err
		}
		if err := ensureBinDir(f, u, path.Dir(bin)); err != nil {
			return err
		}
		// Keep the broken file beside its replacement, with mktemp's suffix.
		if st.Exists {
			if err := moveAgentBinary(ctx, e, bin, bin+".broken-"+path.Base(dir)); err != nil {
				return err
			}
		}
		if err := moveAgentBinary(ctx, e, dir+"/"+a.member, bin); err != nil {
			return err
		}
	}
	if linkNeeded {
		if err := ensureBinDir(f, u, path.Dir(link)); err != nil {
			return err
		}
		return f.Symlink(bin, link)
	}
	return nil
}

// Neither move may overwrite a concurrent update. mv -n can exit zero
// without moving the file, so check that the source has gone.
func moveAgentBinary(ctx context.Context, e *engine.Env, src, dst string) error {
	user := e.AgentUser().Name
	if _, err := e.X.Run(ctx, system.As(user, "mv", "-Tn", "--", src, dst)); err != nil {
		return err
	}
	left, err := e.FS(user).Stat(src)
	if err != nil {
		return err
	}
	if left.Exists {
		return fmt.Errorf("%s already exists", dst)
	}
	return nil
}

func ensureBinDir(f system.FS, u system.User, dir string) error {
	if st, err := f.Stat(dir); err != nil || st.Exists {
		return err
	}
	return f.MkdirAll(dir, 0o755, u.Name, u.Name)
}

func (a agentArchive) fetch(ctx context.Context, e *engine.Env, dir, url string) error {
	u := e.AgentUser()
	archive := dir + "/" + a.member + ".tar.gz"
	dl := curl(url, archive)
	dl.User = u.Name
	if _, err := e.X.Run(ctx, dl); err != nil {
		return err
	}
	sum, err := system.Output(ctx, e.X, system.As(u.Name, a.checksum, archive))
	if err != nil {
		return err
	}
	if fields := strings.Fields(sum); len(fields) != 2 || fields[0] != a.digest {
		return fmt.Errorf("%s failed its %s check", url, a.checksum)
	}
	_, err = e.X.Run(ctx, system.As(u.Name, "tar", "--no-same-owner", "-xzf", archive, "-C", dir, a.member))
	return err
}

func (Agents) Verify(ctx context.Context, e *engine.Env) []engine.Finding {
	var out []engine.Finding
	for _, id := range e.Cfg.Agents {
		spec, found := agentcli.Lookup(id)
		if !found {
			continue
		}
		if !onAgentPath(ctx, e, spec.Bin) {
			out = append(out, fail("agents", id, spec.Bin+" is not on "+e.Cfg.Users.Agent.Name+"'s PATH, so run keelbox apply "+e.Cfg.Box))
			continue
		}
		v, err := versionOf(ctx, e, e.AgentTool(spec.Bin))
		if err != nil {
			out = append(out, fail("agents", id, spec.Bin+" does not run for "+e.Cfg.Users.Agent.Name+" ("+plain.Line(err.Error())+"). Reinstall it with keelbox apply "+e.Cfg.Box))
			continue
		}
		out = append(out, ok("agents", id, plain.Line(v))) // the agent's own binary wrote it
	}
	if len(e.Cfg.Agents) > 0 {
		out = append(out, verifySandbox(ctx, e))
	}
	if slices.Contains(e.Cfg.Agents, "codex") {
		out = append(out, verifyCodexSandbox(ctx, e))
	}
	if e.Cfg.RemoteControl() {
		out = append(out, verifyRemoteControl(ctx, e))
		out = append(out, verifyRemoteControlRepos(ctx, e)...)
	}
	return out
}
