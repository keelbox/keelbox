package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/projects"
	"github.com/keelbox/keelbox/internal/system"
)

// Runtime is the toolchain: Docker Engine from Docker's apt repository,
// mise, and Node + pnpm through mise for the agent user.
type Runtime struct{}

func (Runtime) Name() string                { return "runtime" }
func (Runtime) Enabled(*config.Config) bool { return true }

const (
	dockerKeyring = "/etc/apt/keyrings/docker.asc"
	dockerSources = "/etc/apt/sources.list.d/docker.sources"
	dockerDaemon  = "/etc/docker/daemon.json"
	dockerBaseURL = "https://download.docker.com/linux/ubuntu"
	miseBin       = "/usr/local/bin/mise"
	ghKeyring     = "/etc/apt/keyrings/githubcli-archive-keyring.gpg"
	ghSources     = "/etc/apt/sources.list.d/github-cli.list"
	ghRepoURL     = "https://cli.github.com/packages"
	dockerPin     = "/etc/apt/preferences.d/keelbox-docker"
)

// DockerConflicts are packages Docker documents as conflicting.
var DockerConflicts = []string{"docker.io", "docker-compose", "docker-compose-v2", "podman-docker", "containerd", "runc"}

// dockerLogOpts bound container logs; unbounded json-file logs fill disks.
var dockerLogOpts = map[string]any{
	"log-driver": "json-file",
	"log-opts":   map[string]any{"max-size": "10m", "max-file": "3"},
}

func (r Runtime) Steps(e *engine.Env) []engine.Step {
	var steps []engine.Step
	agent := e.AgentUser()
	if e.Cfg.Docker() {
		steps = append(steps,
			dockerConflictsStep(),
			aptKeyStep("docker-key", dockerBaseURL+"/gpg", dockerKeyring, e.M.Docker.GPGFingerprint),
			dockerSourceStep(e),
			engine.FileStep("docker-series-pin", engine.File{Path: dockerPin, Content: []byte(dockerPinConfig(e.M.Docker.Series)), Mode: 0o644}),
		)
		// Package installation itself can start Docker, as can the restart
		// for daemon.json. Install the early guard before either.
		steps = append(steps, dockerGuardSteps(e.Cfg)...)
		steps = append(steps,
			dockerPackagesStep(),
			daemonJSONStep("docker-daemon-json", dockerDaemon, "root", func(ctx context.Context, e *engine.Env) error {
				// Only when the file changed: a restart stops running containers.
				if !dockerRunning(ctx, e.X) {
					return nil
				}
				_, err := e.X.Run(ctx, system.C("systemctl", "restart", "docker.service"))
				return err
			}),
			dockerServiceStep(),
			dockerGuardServiceStep(),
		)
		steps = append(steps, rootlessSteps(e)...)
	} else {
		// keelbox leaves an existing Docker alone, without holding it.
		pin := absentStep("docker-series-pin", dockerPin)
		check := pin.Check
		pin.Check = func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			st, err := check(ctx, e)
			if err == nil && !st.OK {
				st.Detail += ". " + dockerManagementStops
			}
			return st, err
		}
		steps = append(steps, pin)

		// An old guard still filters routed traffic after Docker setup is
		// switched off. Keep it current without installing or starting Docker.
		// An owner who disabled the unit wants it off, so leave that alone.
		ctx := context.Background()
		if dockerGuardEnabled(ctx, e.X) {
			steps = append(steps, dockerGuardSteps(e.Cfg)...)
			if dockerRunning(ctx, e.X) {
				steps = append(steps, dockerGuardServiceStep())
			} else {
				// Starting the late guard could activate docker.socket.
				steps = append(steps, unitEnabledStep("docker-guard-service", dockerGuardName))
			}
		}
	}
	if e.Cfg.GH() {
		steps = append(steps,
			aptKeyStep("gh-key", ghRepoURL+"/githubcli-archive-keyring.gpg", ghKeyring, e.M.GitHubCLI.GPGFingerprint, e.M.GitHubCLI.PreviousGPGFingerprint),
			aptSourceStep("gh-repo", ghSources, fmt.Sprintf("# Managed by keelbox.\ndeb [arch=%s signed-by=%s] %s stable main\n", e.Facts.Arch, ghKeyring, ghRepoURL)),
			engine.PackagesStep("gh-package", func(*engine.Env) []string { return []string{"gh"} }),
		)
	}
	steps = append(steps, gitIdentitySteps(e)...)
	steps = append(steps, projectsDirStep(agent, e.Cfg.ProjectsDir()), shellPathStep(agent, e.Cfg.Docker()))
	steps = append(steps, environmentDStep(agent, e.Cfg.Docker())...)
	if e.Cfg.Node() {
		steps = append(steps, miseBinaryStep(), miseConfigStep(e, agent), miseLegacyConfigStep(agent), miseToolsStep(agent.Name))
	}
	return steps
}

// The agent may already keep projects on another disk or share the
// directory with a group. Only create a missing directory.
func projectsDirStep(u system.User, dir string) engine.Step {
	path := u.Home + "/" + dir
	return engine.Step{
		Name: "agent-projects",
		User: u.Name,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			st, err := e.FS(u.Name).Stat(path)
			if err != nil {
				return engine.Status{}, err
			}
			if !st.Exists {
				return engine.Pending("create %s", path), nil
			}
			// Stat leaves the final link alone. Ask as the agent where it leads.
			if st.IsDir || st.IsSymlink && system.Succeeds(ctx, e.X, system.As(u.Name, "test", "-d", path)) {
				return engine.Converged(), nil
			}
			return engine.Status{}, fmt.Errorf("%s exists but is not a directory. Log in as %s and move it aside or repair the link, then run keelbox apply %s", path, u.Name, e.Cfg.Box)
		},
		Apply: func(_ context.Context, e *engine.Env) error {
			return e.FS(u.Name).MkdirAll(path, 0o755, u.Name, u.Name)
		},
	}
}

// dockerConflictsStep removes packages Docker documents as conflicting,
// such as Ubuntu's docker.io. Removing them stops their containers, so on a
// box that already has them keelbox refuses unless the user passes --adopt.
func dockerConflictsStep() engine.Step {
	present := func(ctx context.Context, e *engine.Env) []string {
		have, _ := engine.InstalledPackages(ctx, e, DockerConflicts)
		var p []string
		for _, c := range DockerConflicts {
			if have[c] {
				p = append(p, c)
			}
		}
		return p
	}
	return engine.Step{
		Name: "docker-conflicts",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			if p := present(ctx, e); len(p) > 0 {
				return engine.Pending("remove %s (needs --adopt)", strings.Join(p, " ")), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			p := present(ctx, e)
			if !e.Adopt {
				return fmt.Errorf("this box already has %s, which conflicts with Docker Engine from Docker's repository; "+
					"keelbox would remove it, stopping its containers (images and volumes under /var/lib/docker are kept). "+
					"Set runtime.docker: false to keep it. To replace it, run keelbox apply %s --adopt", strings.Join(p, " "), e.Cfg.Box)
			}
			// Stop the old daemon and its socket first. Removing the package
			// leaves docker.socket active with no listening socket, and
			// docker-ce's daemon then fails to start from it.
			_, _ = e.X.Run(ctx, system.C("systemctl", "stop", "docker.socket", "docker.service"))
			return engine.Apt(ctx, e, append([]string{"remove", "-y"}, p...)...)
		},
	}
}

// dockerServiceStep enables and starts the system daemon. Docker starts it
// through docker.socket; a socket unit left failed or without its listener
// (after a replaced docker.io, say) is reset and restarted first, or the
// daemon exits with "no sockets found via socket activation".
func dockerServiceStep() engine.Step {
	s := engine.ServiceStep("docker-service", "docker.service")
	s.Apply = func(ctx context.Context, e *engine.Env) error {
		_, _ = e.X.Run(ctx, system.C("systemctl", "reset-failed", "docker.socket", "docker.service"))
		_, _ = e.X.Run(ctx, system.C("systemctl", "restart", "docker.socket"))
		if _, err := e.X.Run(ctx, system.C("systemctl", "enable", "--now", "docker.service")); err != nil {
			return err
		}
		return refreshDockerOutbound(ctx, e)
	}
	return s
}

// Either apt or the service step can start a stopped daemon whose
// custom bridges were invisible when the host module set the limits.
func refreshDockerOutbound(ctx context.Context, e *engine.Env) error {
	if e.Cfg.Host.Firewall.Outbound != config.InternetOnly {
		return nil
	}
	return refreshAgentNet(ctx, e)
}

func dockerSource(codename, arch string) string {
	return fmt.Sprintf("# Managed by keelbox.\nTypes: deb\nURIs: %s\nSuites: %s\nComponents: stable\nArchitectures: %s\nSigned-By: %s\n",
		dockerBaseURL, codename, arch, dockerKeyring)
}

// dockerSourceStep checks Docker publishes a suite for this release before
// writing the source, so a brand-new Ubuntu gives a clear error instead of
// an opaque apt 404.
func dockerSourceStep(e *engine.Env) engine.Step {
	s := aptSourceStep("docker-repo", dockerSources, dockerSource(e.Facts.Codename, e.Facts.Arch))
	apply := s.Apply
	s.Apply = func(ctx context.Context, e *engine.Env) error {
		url := fmt.Sprintf("%s/dists/%s/stable/binary-%s/Packages", dockerBaseURL, e.Facts.Codename, e.Facts.Arch)
		if !system.Succeeds(ctx, e.X, system.C("curl", "-fsSI", "--retry", "3", url)) {
			return fmt.Errorf("docker publishes no %q suite for %s yet (%s/dists/); use a supported Ubuntu release", e.Facts.Codename, e.Facts.Arch, dockerBaseURL)
		}
		return apply(ctx, e)
	}
	return s
}

// dockerPinConfig holds Docker Engine to the manifest's major series for
// apt itself, so unattended-upgrades (which may update from Docker's
// repository, unattendedConfig) takes the newest version in the series and
// never one outside it. apt uses the first entry that matches a version.
// An install that names its version, as dockerPackagesStep's does, is not
// held back: apply moves the series by rewriting this file first.
func dockerPinConfig(series string) string {
	pkgs := "docker-ce docker-ce-cli docker-ce-rootless-extras"
	return "# Managed by keelbox. Docker Engine stays in the release manifest's " + series + " series:\n" +
		"# apt and unattended-upgrades take the newest " + series + ".x and nothing outside it.\n" +
		"Package: " + pkgs + "\nPin: version 5:" + series + ".*\nPin-Priority: 990\n\n" +
		"Package: " + pkgs + "\nPin: version *\nPin-Priority: -1\n"
}

var dockerPackages = []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"}

// dockerPackagesStep installs the newest Docker Engine in the manifest's
// major series. Engine and CLI are pinned to the same version.
func dockerPackagesStep() engine.Step {
	state := func(ctx context.Context, e *engine.Env) (missing []string, engineVer string) {
		have, _ := engine.InstalledPackages(ctx, e, dockerPackages)
		for _, p := range dockerPackages {
			if !have[p] {
				missing = append(missing, p)
			}
		}
		if have["docker-ce"] {
			engineVer, _ = system.Output(ctx, e.X, system.C("dpkg-query", "-W", "-f=${Version}", "docker-ce"))
		}
		return missing, engineVer
	}
	inSeries := func(e *engine.Env, v string) bool { return strings.HasPrefix(v, "5:"+e.M.Docker.Series+".") }
	return engine.Step{
		Name: "docker-packages",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			missing, v := state(ctx, e)
			if len(missing) > 0 {
				return engine.Pending("install %s (Docker %s series)", strings.Join(missing, " "), e.M.Docker.Series), nil
			}
			if !inSeries(e, v) {
				return engine.Pending("move docker-ce %s to the %s series", v, e.M.Docker.Series), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			if err := engine.AptUpdate(ctx, e); err != nil {
				return err
			}
			out, err := system.Output(ctx, e.X, system.C("apt-cache", "madison", "docker-ce"))
			if err != nil {
				return err
			}
			ver := ""
			for _, l := range strings.Split(out, "\n") {
				f := strings.Split(l, "|")
				if len(f) >= 2 {
					if v := strings.TrimSpace(f[1]); inSeries(e, v) {
						ver = v // madison lists newest first
						break
					}
				}
			}
			if ver == "" {
				return fmt.Errorf("no docker-ce %s.x package in the Docker repository for %s", e.M.Docker.Series, e.Facts.Codename)
			}
			if err := engine.Apt(ctx, e, "install", "-y", "--allow-downgrades",
				"docker-ce="+ver, "docker-ce-cli="+ver, "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"); err != nil {
				return err
			}
			return refreshDockerOutbound(ctx, e)
		},
	}
}

func parseDaemonJSON(path string, existing []byte) (map[string]any, error) {
	cur := map[string]any{}
	if len(strings.TrimSpace(string(existing))) > 0 {
		if err := json.Unmarshal(existing, &cur); err != nil {
			return nil, fmt.Errorf("%s is not valid JSON: %w", path, err)
		}
	}
	if cur == nil {
		return nil, fmt.Errorf("%s contains null. Set it to a JSON object such as {}", path)
	}
	return cur, nil
}

// mergeDaemonJSON overlays keelbox's keys on an existing daemon.json,
// keeping unrelated settings.
func mergeDaemonJSON(path string, existing []byte) ([]byte, bool, error) {
	cur, err := parseDaemonJSON(path, existing)
	if err != nil {
		return nil, false, err
	}
	// Options belong to their driver. Even json-file may be tuned.
	if _, ok := cur["log-driver"]; ok {
		return existing, false, nil
	}
	for k, v := range dockerLogOpts {
		cur[k] = v
	}
	out, err := json.MarshalIndent(cur, "", "  ")
	return append(out, '\n'), true, err
}

// daemonJSONStep bounds container logs in a daemon.json, keeping other keys,
// and runs onChange only when the file actually changed. The file is read
// and written as owner.
func daemonJSONStep(name, path, owner string, onChange func(context.Context, *engine.Env) error) engine.Step {
	user := owner
	if user == "root" {
		user = ""
	}
	return engine.Step{
		Name: name,
		User: user,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			data, _ := e.FS(owner).ReadFile(path)
			_, changed, err := mergeDaemonJSON(path, data)
			if err != nil {
				return engine.Status{}, err
			}
			if changed {
				return engine.Pending("bound container logs in %s (json-file, 10m x 3)", path), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			data, _ := e.FS(owner).ReadFile(path)
			out, _, err := mergeDaemonJSON(path, data)
			if err != nil {
				return err
			}
			if err := e.FS(owner).WriteFile(path, out, 0o644, owner, owner); err != nil {
				return err
			}
			return onChange(ctx, e)
		},
	}
}

// ShellPath is the managed .bashrc block. It sits at the top of the file,
// before Ubuntu's "not interactive, return" guard, because bash reads
// .bashrc for non-interactive SSH commands too: `ssh box node -v` then finds
// mise's shims and the agent's rootless Docker. Per-user, unlike a
// system-wide /etc/environment PATH, so no user-writable directory lands on
// the admin's PATH.
const shellTools = `# PATH for interactive and non-interactive shells (ssh box 'node -v').
case ":$PATH:" in
  *":$HOME/.local/share/mise/shims:"*) ;;
  *) export PATH="$HOME/.local/share/mise/shims:$HOME/.local/bin:$HOME/.local/share/pnpm:$PATH" ;;
esac
export PNPM_HOME="$HOME/.local/share/pnpm"`

const ShellPath = shellTools + `
# This user's own rootless Docker daemon.
export DOCKER_HOST="unix:///run/user/$UID/docker.sock"`

func shellPathStep(u system.User, docker bool) engine.Step {
	content := shellTools
	if docker {
		content = ShellPath
	}
	return engine.BlockStep("agent-shell-path", engine.Block{Path: u.Home + "/.bashrc", ID: "path", Content: content, Top: true, Mode: 0o644, Owner: u.Name})
}

// EnvironmentD is the agent's environment.d file, relative to its home. It
// sorts after Ubuntu's 99-environment.conf, which sets PATH from
// /etc/environment and would replace an earlier file's PATH, and before
// snapd's 990-snapd.conf, which appends /snap/bin to it.
const EnvironmentD = ".config/environment.d/99-keelbox.conf"

// oldEnvironmentD is where releases before 0.2 wrote it, where Ubuntu's
// 99-environment.conf overrode its PATH.
const oldEnvironmentD = ".config/environment.d/10-keelbox.conf"

// agentEnvPath is the PATH of the agent's user services and tmux: its own
// tools, then the system's.
func agentEnvPath(u system.User) string {
	return u.Home + "/.local/share/mise/shims:" + u.Home + "/.local/bin:" + u.Home + "/.local/share/pnpm:/usr/local/bin:/usr/bin:/bin"
}

// environmentDStep gives systemd user services the agent shell's PATH
// and, when managed, the rootless Docker socket.
func environmentDStep(u system.User, docker bool) []engine.Step {
	content := fmt.Sprintf("# Managed by keelbox.\nPATH=%s\nPNPM_HOME=%s/.local/share/pnpm\n",
		agentEnvPath(u), u.Home)
	if docker {
		content += "DOCKER_HOST=unix://${XDG_RUNTIME_DIR}/docker.sock\n"
	}
	file := engine.File{Path: u.Home + "/" + EnvironmentD, Content: []byte(content), Mode: 0o644, Owner: u.Name}
	if !docker {
		// Report this once, when we remove the setting. A reload drops what
		// environment.d no longer sets. It keeps a value set by hand, and
		// services already running keep the environment they started with.
		file.OnChange = func(ctx context.Context, e *engine.Env) error {
			set := func() bool {
				out, err := system.Output(ctx, e.X, userctl(u.Name, "show-environment"))
				return err == nil && envValue(out, "DOCKER_HOST") == DockerHost(e.AgentUser().UID)
			}
			if !set() {
				return nil
			}
			if _, err := e.X.Run(ctx, userctl(u.Name, "daemon-reload")); err != nil || set() {
				e.Printf("  note    %s's user services will lose DOCKER_HOST at the next restart of the box.\n", u.Name)
				return nil
			}
			e.Printf("  note    %s's user services no longer get DOCKER_HOST. Those already running keep it until they restart.\n", u.Name)
			return nil
		}
	}
	old := u.Home + "/" + oldEnvironmentD
	return []engine.Step{
		engine.FileStep("agent-environment-d", file),
		{
			Name: "agent-environment-d-old",
			User: u.Name,
			Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
				if st, _ := e.FS(u.Name).Stat(old); st.Exists {
					return engine.Pending("remove %s (now %s)", old, EnvironmentD), nil
				}
				return engine.Converged(), nil
			},
			Apply: func(ctx context.Context, e *engine.Env) error { return e.FS(u.Name).Remove(old) },
		},
		agentEnvironmentLiveStep(u),
	}
}

// agentEnvironmentLiveStep gives the running agent's user manager and tmux
// server keelbox's environment. The user manager starts with lingering,
// before apply writes environment.d, and keeps the environment it started
// with: a daemon-reload re-reads it, for the services it starts next. A
// tmux server already running keeps its own: set-environment -g gives
// sessions and windows made from now on the new one, and ends none.
func agentEnvironmentLiveStep(u system.User) engine.Step {
	// Set the socket where there is none and clear only the one keelbox
	// set. A personal Docker endpoint stays either way.
	staleTmuxDocker := func(e *engine.Env, value string) bool {
		if e.Cfg.Docker() {
			return value == ""
		}
		return value == DockerHost(e.AgentUser().UID)
	}
	managerStale := func(ctx context.Context, e *engine.Env) bool {
		out, err := system.Output(ctx, e.X, userctl(u.Name, "show-environment"))
		return err == nil && (!strings.HasPrefix(envValue(out, "PATH"), agentEnvPath(u)) || e.Cfg.Docker() && envValue(out, "DOCKER_HOST") == "")
	}
	tmuxStale := func(ctx context.Context, e *engine.Env) (path, docker bool) {
		read := func(key string) (string, error) {
			out, err := system.Output(ctx, e.X, system.As(u.Name, "tmux", "show-environment", "-g", key))
			return envValue(out, key), err
		}
		value, err := read("PATH")
		if err != nil {
			return false, false
		}
		socket, _ := read("DOCKER_HOST")
		return !strings.HasPrefix(value, agentEnvPath(u)), staleTmuxDocker(e, socket)
	}
	managerUp := func(ctx context.Context, e *engine.Env) (int, bool) {
		usr, err := e.X.LookupUser(u.Name)
		if err != nil {
			return 0, false
		}
		return usr.UID, system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", fmt.Sprintf("user@%d.service", usr.UID)))
	}
	return engine.Step{
		Name: "agent-environment-live",
		User: u.Name,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			var stale []string
			if _, up := managerUp(ctx, e); up && managerStale(ctx, e) {
				stale = append(stale, "user manager")
			}
			if path, docker := tmuxStale(ctx, e); path || docker {
				stale = append(stale, "running tmux server")
			}
			if len(stale) == 0 {
				return engine.Converged(), nil
			}
			return engine.Pending("refresh the environment of %s's %s", u.Name, strings.Join(stale, " and ")), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			uid, up := managerUp(ctx, e)
			if up && managerStale(ctx, e) {
				if _, err := e.X.Run(ctx, userctl(u.Name, "daemon-reload")); err != nil {
					return err
				}
			}
			set := func(args ...string) error {
				_, err := e.X.Run(ctx, system.As(u.Name, "tmux", append([]string{"set-environment"}, args...)...))
				return err
			}
			path, docker := tmuxStale(ctx, e)
			if path {
				if err := set("-g", "PATH", agentEnvPath(u)); err != nil {
					return err
				}
				if err := set("-g", "PNPM_HOME", u.Home+"/.local/share/pnpm"); err != nil {
					return err
				}
			}
			if docker {
				if e.Cfg.Docker() {
					return set("-g", "DOCKER_HOST", DockerHost(uid))
				}
				return set("-gu", "DOCKER_HOST")
			}
			return nil
		},
	}
}

// envValue is NAME's value in NAME=value lines (systemctl show-environment,
// tmux show-environment).
func envValue(out, name string) string {
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), name+"="); ok {
			return v
		}
	}
	return ""
}

// miseBinaryStep installs the manifest's mise release, checksum-verified
// against the manifest, root-owned in /usr/local/bin so versions move only
// with keelbox's release manifest.
func miseBinaryStep() engine.Step {
	return engine.Step{
		Name: "mise",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			out, err := system.Output(ctx, e.X, system.C(miseBin, "--version"))
			if err != nil {
				return engine.Pending("install mise %s", e.M.Mise.Version), nil
			}
			if !strings.HasPrefix(out, e.M.Mise.Version+" ") && out != e.M.Mise.Version {
				return engine.Pending("move mise to %s (have %s)", e.M.Mise.Version, firstField(out)), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			want := e.M.Mise.SHA256[e.Facts.Arch]
			if want == "" {
				return fmt.Errorf("release %s has no mise checksum for %s", e.M.Release, e.Facts.Arch)
			}
			dir, cleanup, err := rootTempDir(ctx, e)
			if err != nil {
				return err
			}
			defer cleanup()
			tarball := dir + "/mise.tar.gz"
			if _, err := e.X.Run(ctx, curl(e.M.MiseURL(e.Facts.Arch), tarball)); err != nil {
				return err
			}
			sum, err := system.Output(ctx, e.X, system.C("sha256sum", tarball))
			if err != nil {
				return err
			}
			if got := firstField(sum); got != want {
				return fmt.Errorf("mise tarball checksum %s does not match the release manifest (%s); refusing to install", got, want)
			}
			if _, err := e.X.Run(ctx, system.C("tar", "--no-same-owner", "-xzf", tarball, "-C", dir)); err != nil {
				return err
			}
			return installBinary(e, dir+"/mise/bin/mise", miseBin)
		},
	}
}

func firstField(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

// miseConfig is keelbox's part of the agent's global mise config: a conf.d
// fragment, which mise reads before ~/.config/mise/config.toml. That file is
// the agent's own (mise use -g writes there) and overrides the fragment, so
// apply never rewrites what the agent adds (ADR 0107).
func miseConfig(e *engine.Env) string {
	return fmt.Sprintf(`# Managed by keelbox from release %s. Your own global tools go in
# ~/.config/mise/config.toml (mise use -g), which overrides this file; pin
# per-project versions in each repository's mise.toml.
[tools]
node = "%s"
pnpm = "%s"

[settings]
# Shims, not shell activation: they also work in non-interactive shells.
not_found_auto_install = false
`, e.M.Release, e.M.Node, e.M.Pnpm)
}

func miseConfigStep(e *engine.Env, u system.User) engine.Step {
	return engine.FileStep("mise-config", miseFile(e, u))
}

func miseFile(e *engine.Env, u system.User) engine.File {
	return engine.File{Path: u.Home + miseFragment, Content: []byte(miseConfig(e)), Mode: 0o644, Owner: u.Name}
}

const (
	miseFragment     = "/.config/mise/conf.d/keelbox.toml"
	miseGlobalConfig = "/.config/mise/config.toml"
	// miseLegacyHeader starts the config.toml keelbox wrote before the
	// fragment.
	miseLegacyHeader = "# Managed by keelbox from release "
)

// The lines, other than the header, that keelbox wrote in config.toml
// before the fragment: the second header line right after the first, the
// pins in [tools], and the setting and its comment in [settings].
var (
	miseLegacyHeader2  = "# repository's mise.toml instead of editing this file."
	miseLegacyTools    = regexp.MustCompile(`^(node|pnpm) = "[^"]*"$`)
	miseLegacySettings = regexp.MustCompile(`^(# Shims, not shell activation: they also work in non-interactive shells\.|not_found_auto_install = false)$`)
	// tomlTableHeader is a plain [name] header, with an optional comment.
	// Any other line that starts with [ (an array of tables, a quoted or
	// dotted name) opens a table the migration does not know, and nothing
	// in it is removed.
	tomlTableHeader = regexp.MustCompile(`^\[\s*([A-Za-z0-9_-]+)\s*\]\s*(#.*)?$`)
)

// miseLegacyConfigStep takes keelbox's lines out of a config.toml that an
// older keelbox wrote, keeping anything the agent added, and removes the
// file when nothing else is left: config.toml overrides the fragment, so
// the old pins would otherwise win.
func miseLegacyConfigStep(u system.User) engine.Step {
	path := u.Home + miseGlobalConfig
	dir := path[:strings.LastIndex(path, "/")]
	// giveBack is the error for a file or directory the agent cannot use,
	// most often one root made: it ends with the fix, which gives back
	// each of fix (the file, its directory or both). The group is named:
	// Ubuntu 26.04's chown leaves it as it was for "agent:".
	giveBack := func(e *engine.Env, verb, p string, err error, fix ...string) error {
		return fmt.Errorf("%s cannot %s %s (%w); give it back: keelbox ssh %s --admin, then sudo chown %s:%s %s, then keelbox apply %s",
			u.Name, verb, p, err, e.Cfg.Box, u.Name, u.Name, strings.Join(fix, " "), e.Cfg.Box)
	}
	read := func(e *engine.Env) ([]byte, system.FileInfo, bool, error) {
		fs := e.FS(u.Name)
		st, err := fs.Stat(path)
		if err != nil {
			return nil, st, false, giveBack(e, "look in", dir, err, dir)
		}
		if !st.Exists || st.IsDir || st.IsSymlink {
			return nil, st, false, nil
		}
		data, err := fs.ReadFile(path)
		if err != nil {
			return nil, st, false, giveBack(e, "read", path, err, path)
		}
		return data, st, strings.HasPrefix(string(data), miseLegacyHeader), nil
	}
	return engine.Step{
		Name: "mise-config-legacy",
		User: u.Name,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			_, _, legacy, err := read(e)
			if err != nil || !legacy {
				return engine.Converged(), err
			}
			return engine.Pending("move keelbox's Node and pnpm pins from %s to %s", path, u.Home+miseFragment), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			data, st, legacy, err := read(e)
			if err != nil || !legacy {
				return err
			}
			// Replacing or removing the file needs its directory too.
			rest := stripMiseLegacy(string(data))
			if rest == "" {
				if err := e.FS(u.Name).Remove(path); err != nil {
					return giveBack(e, "remove", path, err, dir, path)
				}
				return nil
			}
			// The agent can give the file only a group it is in: keep the
			// file's group if it is the agent's own, else use the agent's.
			group := ""
			if st.Group == u.Name {
				group = st.Group
			}
			if err := e.FS(u.Name).WriteFile(path, []byte(rest), st.Mode, u.Name, group); err != nil {
				return giveBack(e, "write", path, err, dir, path)
			}
			return nil
		},
	}
}

// stripMiseLegacy removes keelbox's old lines, each only in the table
// keelbox wrote it in, and a table header whose every line was keelbox's.
// A table the agent left empty itself is kept. A file with a multi-line
// string loses only the header: a line inside the string could look like
// keelbox's, and the agent's content is never removed. It returns "" when
// nothing but blank lines would be left.
func stripMiseLegacy(s string) string {
	type table struct {
		header        int // index in lines, or -1 before any header
		removed, kept int
	}
	if strings.Contains(s, `"""`) || strings.Contains(s, "'''") {
		return stripMiseLegacyHeader(s)
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	drop := make([]bool, len(lines))
	tables := []*table{{header: -1}}
	name := ""
	for i, l := range lines {
		t := strings.TrimSpace(l)
		cur := tables[len(tables)-1]
		if strings.HasPrefix(t, "[") {
			name = "" // a table the migration does not know
			if m := tomlTableHeader.FindStringSubmatch(t); m != nil {
				name = m[1]
			}
			tables = append(tables, &table{header: i})
			continue
		}
		switch {
		case i == 0 && strings.HasPrefix(l, miseLegacyHeader),
			i == 1 && drop[0] && t == miseLegacyHeader2,
			name == "tools" && miseLegacyTools.MatchString(t),
			name == "settings" && miseLegacySettings.MatchString(t):
			drop[i] = true
			cur.removed++
		case t != "":
			cur.kept++
		}
	}
	for _, tb := range tables {
		if tb.header >= 0 && tb.removed > 0 && tb.kept == 0 {
			drop[tb.header] = true
		}
	}
	var out []string
	for i, l := range lines {
		if drop[i] || (strings.TrimSpace(l) == "" && (len(out) == 0 || strings.TrimSpace(out[len(out)-1]) == "")) {
			continue
		}
		out = append(out, l)
	}
	r := strings.TrimSpace(strings.Join(out, "\n"))
	if r == "" {
		return ""
	}
	return r + "\n"
}

// miseKeelbox is a mise command run as the agent for keelbox's own pins:
// it skips the agent's config.toml (MISE_IGNORED_CONFIG_PATHS) and runs
// from /, away from any mise.toml in the agent's home, so a file the agent
// broke cannot stop the release's Node and pnpm installing (ADR 0107).
func miseKeelbox(e *engine.Env, args ...string) system.Cmd {
	c := system.As(e.Cfg.Users.Agent.Name, miseBin, args...)
	c.Env = []string{"MISE_IGNORED_CONFIG_PATHS=" + e.AgentUser().Home + miseGlobalConfig}
	c.Dir = "/"
	return c
}

// stripMiseLegacyHeader removes only keelbox's two header lines and leaves
// the rest byte for byte.
func stripMiseLegacyHeader(s string) string {
	first, rest, _ := strings.Cut(s, "\n")
	if !strings.HasPrefix(first, miseLegacyHeader) {
		return s
	}
	if second, after, _ := strings.Cut(rest, "\n"); second == miseLegacyHeader2 {
		rest = after
	}
	if strings.TrimSpace(rest) == "" {
		return ""
	}
	return rest
}

// miseToolsStep installs the pinned Node and pnpm for the agent user.
func miseToolsStep(user string) engine.Step {
	missing := func(ctx context.Context, e *engine.Env) []string {
		var m []string
		for _, t := range []string{"node@" + e.M.Node, "pnpm@" + e.M.Pnpm} {
			if !system.Succeeds(ctx, e.X, miseKeelbox(e, "where", t)) {
				m = append(m, t)
			}
		}
		return m
	}
	return engine.Step{
		Name: "mise-tools",
		User: user,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			if m := missing(ctx, e); len(m) > 0 {
				return engine.Pending("install %s for %s", strings.Join(m, " "), e.Cfg.Users.Agent.Name), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			// Only the release's versions, named: a bare mise install would
			// install what the agent's config.toml selects instead, and the
			// pins would stay missing (ADR 0107).
			m := missing(ctx, e)
			if len(m) == 0 {
				return nil
			}
			_, err := e.X.Run(ctx, miseKeelbox(e, append([]string{"install", "--yes"}, m...)...))
			if err != nil {
				return err
			}
			_, err = e.X.Run(ctx, miseKeelbox(e, "reshim"))
			return err
		},
	}
}

func (Runtime) Verify(ctx context.Context, e *engine.Env) []engine.Finding {
	var out []engine.Finding
	if e.Cfg.Docker() {
		out = append(out, verifyDocker(ctx, e)...)
	} else if dockerGuardEnabled(ctx, e.X) {
		out = append(out, verifyDockerGuard(ctx, e))
	}
	if e.Cfg.GH() {
		if v, err := versionOf(ctx, e, "gh"); err != nil {
			out = append(out, fail("runtime", "gh", "gh is missing from the agent's PATH, so run keelbox apply "+e.Cfg.Box))
		} else {
			out = append(out, ok("runtime", "gh", v))
		}
	}
	if e.Cfg.Node() {
		// Which config mise cannot load is the same for Node and pnpm:
		// found once, for the first tool whose mise ls fails.
		broken, looked := "", false
		for _, t := range []struct{ bin, want string }{{"node", "v" + e.M.Node}, {"pnpm", e.M.Pnpm}} {
			v, err := versionOf(ctx, e, e.AgentTool(t.bin))
			if err == nil && v == t.want {
				out = append(out, ok("runtime", t.bin, t.bin+" "+v))
				continue
			}
			sel, exited := miseSelects(ctx, e, t.bin)
			if exited {
				if !looked {
					broken, looked = miseBroken(ctx, e, t.bin), true
				}
				sel.Broken = broken
			}
			out = append(out, pinFinding(e, t.bin, v, err == nil, t.want, sel))
		}
	}
	out = append(out, verifyGitIdentity(ctx, e))
	// The agent needs both write and search permission to create a project.
	u := e.AgentUser()
	dir := u.Home + "/" + e.Cfg.ProjectsDir()
	test := func(flag string) bool { return system.Succeeds(ctx, e.X, system.As(u.Name, "test", flag, dir)) }
	if test("-d") && (!test("-w") || !test("-x")) {
		out = append(out, warn("runtime", "agent-projects", fmt.Sprintf("%s cannot create projects in %s. Ask the directory owner to grant %s write and search permission, then run keelbox doctor %s", u.Name, dir, u.Name, e.Cfg.Box)))
	}
	return append(out, verifyProjects(e.Cfg.Box, projects.Probe(ctx, e.X, e.Cfg)))
}

// miseSelection is what mise ls --current says the agent's mise selects
// for a tool; Source is "" when it could not be read. Broken names the
// config mise cannot load when mise fails with the agent's own config and
// works without it.
type miseSelection struct {
	Version   string
	Source    string
	Installed bool
	Broken    string
}

var (
	// A version can be a path: or ref: request as well as a number.
	miseVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_:/@~-]{0,127}$`)
	misePath    = regexp.MustCompile(`^/[A-Za-z0-9._@+/-]{1,255}$`)
)

// miseBrokenInHome is Broken for a config file mise cannot load in the
// agent's home directory, such as ~/mise.toml: doctor's mise runs there.
const miseBrokenInHome = "a mise config file in the agent's home directory"

// miseExited reports whether err is mise exiting with an error, not a
// timeout (exit -1, killed) or a command that did not start.
func miseExited(err error) bool {
	var xe *system.ExitError
	return errors.As(err, &xe) && xe.Result.ExitCode > 0
}

// miseSelects reads what the agent's mise selects for tool. exited is true
// when mise ls exited with an error, for miseBroken to look into.
func miseSelects(ctx context.Context, e *engine.Env, tool string) (sel miseSelection, exited bool) {
	c := system.As(e.Cfg.Users.Agent.Name, miseBin, "ls", "--current", "--json", tool)
	c.Timeout = time.Minute
	raw, err := system.Output(ctx, e.X, c)
	if err != nil {
		return miseSelection{}, miseExited(err)
	}
	return parseMiseLs(raw), false
}

// miseBroken names the config mise cannot load, after mise ls failed for
// tool: it runs mise ls again without config.toml, then away from the home
// directory, then both, within one minute in all, and names what the first
// that works left out. It stops at a retry that times out or does not
// start, and returns "" when none works.
func miseBroken(ctx context.Context, e *engine.Env, tool string) string {
	deadline := time.Now().Add(time.Minute)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	ignore := []string{"MISE_IGNORED_CONFIG_PATHS=" + e.AgentUser().Home + miseGlobalConfig}
	for _, try := range []struct {
		env    []string
		dir    string
		broken string
	}{
		{ignore, "", "~" + miseGlobalConfig},
		{nil, "/", miseBrokenInHome},
		{ignore, "/", "~" + miseGlobalConfig + " and " + miseBrokenInHome},
	} {
		left := time.Until(deadline)
		if left <= 0 {
			return ""
		}
		c := system.As(e.Cfg.Users.Agent.Name, miseBin, "ls", "--current", "--json", tool)
		c.Env, c.Dir, c.Timeout = try.env, try.dir, left
		_, err := system.Output(ctx, e.X, c)
		switch {
		case err == nil:
			return try.broken
		case !miseExited(err):
			return ""
		}
	}
	return ""
}

// parseMiseLs reads mise ls --current --json TOOL's output.
func parseMiseLs(raw string) miseSelection {
	var sel []struct {
		Version   string `json:"version"`
		Installed bool   `json:"installed"`
		Source    struct {
			Path string `json:"path"`
		} `json:"source"`
	}
	if json.Unmarshal([]byte(raw), &sel) != nil || len(sel) == 0 {
		return miseSelection{}
	}
	// What mise prints is the agent's to write: only a version and a path
	// that look like one reach doctor's output, each checked on its own.
	out := miseSelection{Installed: sel[0].Installed}
	if miseVersion.MatchString(sel[0].Version) {
		out.Version = sel[0].Version
	}
	if misePath.MatchString(sel[0].Source.Path) {
		out.Source = sel[0].Source.Path
	}
	return out
}

// pinFinding is doctor's finding for a Node or pnpm that is not the
// release's: have is what the shim printed (ran is false when it did not
// run), sel what mise selects and from which file.
func pinFinding(e *engine.Env, tool, have string, ran bool, want string, sel miseSelection) engine.Finding {
	agent, box := e.Cfg.Users.Agent.Name, e.Cfg.Box
	if sel.Broken != "" {
		return fail("runtime", tool, fmt.Sprintf("mise cannot load %s, so %s does not run for %s; as %s (keelbox ssh %s), correct the file named by mise ls, then run mise install",
			sel.Broken, tool, agent, agent, box))
	}
	home := e.AgentUser().Home
	src := sel.Source
	if home != "" && strings.HasPrefix(src, home+"/") {
		src = "~" + strings.TrimPrefix(src, home)
	}
	fix := "keelbox apply " + box
	if src != "" && src != "~"+miseFragment {
		// Not mise unuse -g: it removes the tool from every global file,
		// keelbox's fragment too.
		fix = fmt.Sprintf("to use the release's version, run keelbox ssh %s, then mise unuse --path %s %s", box, src, tool)
	}
	switch {
	case src != "" && !sel.Installed:
		return fail("runtime", tool, fmt.Sprintf("mise selects %s from %s, which is not installed; %s", strings.TrimSpace(tool+" "+sel.Version), src, fix))
	case !ran:
		return fail("runtime", tool, fmt.Sprintf("%s not on the agent's PATH; %s", tool, fix))
	case src != "" && src != "~"+miseFragment:
		return warn("runtime", tool, fmt.Sprintf("%s %s from %s, release pins %s; %s", tool, plain.Line(have), src, want, fix))
	}
	return warn("runtime", tool, fmt.Sprintf("%s %s, release pins %s; %s", tool, plain.Line(have), want, fix))
}
