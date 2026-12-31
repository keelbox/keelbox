package modules

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/agentlimits"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	snap "github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/watch"
)

// Host is the operating-system layer: packages, identity, swap, automatic
// security updates, the two accounts, SSH hardening and the firewall.
type Host struct{}

func (Host) Name() string                { return "host" }
func (Host) Enabled(*config.Config) bool { return true }

// BasePackages returns the packages this config provides before any
// host.packages additions. Package requests use the same list on rebuild.
func BasePackages(c *config.Config) []string {
	pkgs := []string{
		"ca-certificates", "curl", "git", "openssh-server",
		"tmux", "ncurses-term", "kitty-terminfo", "bubblewrap", "socat",
		"unattended-upgrades", "nftables", "locales", "acl",
	}
	if c.FirewallEnabled() {
		pkgs = append(pkgs, "ufw")
	}
	// Each vendor repository needs gpg to check its signing key.
	if c.DevTools() || len(vendorSites(c)) > 0 {
		pkgs = append(pkgs, "gnupg")
	}
	if c.DevTools() {
		pkgs = append(pkgs, "build-essential", "pkg-config", "jq", "unzip", "zip", "xz-utils", "zstd",
			"htop", "ripgrep", "fd-find", "ncdu", "file", "python3-pil")
	}
	return pkgs
}

const (
	sshdDropIn   = system.SSHDDropIn
	sysctlFile   = "/etc/sysctl.d/60-keelbox.conf"
	uuLocalFile  = "/etc/apt/apt.conf.d/52keelbox-unattended-upgrades"
	uuPeriodic   = "/etc/apt/apt.conf.d/21keelbox-auto-upgrades"
	swapFile     = "/swapfile"
	adminSudoers = "/etc/sudoers.d/90-keelbox-admin"
	agentSudoers = "/etc/sudoers.d/91-keelbox-agent"
)

// sshd uses the FIRST value it reads for each keyword, and sshd_config
// includes sshd_config.d/*.conf in lexical order before its own settings.
// The drop-in is therefore 01-, so it wins over cloud-init's
// 50-cloud-init.conf (which sets PasswordAuthentication yes on many images).
//
// The agent account never receives a forwarded SSH agent: a human attaching
// with ssh -A would otherwise hand the agent their keys, including the one
// that logs in as the admin. sshd ends a Match block at the end of an
// included file, so the block cannot capture sshd_config's own settings.
func sshdConfig(agent string) string {
	return `# Managed by keelbox. Key-only SSH, no root login.
# Numbered 01- because sshd keeps the first value it reads for a keyword.
PermitRootLogin no
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitEmptyPasswords no
PubkeyAuthentication yes
AuthenticationMethods publickey
X11Forwarding no

# The agent never gets a forwarded SSH agent.
Match User ` + agent + `
	AllowAgentForwarding no
`
}

const sysctlConfig = `# Managed by keelbox.
# The default inotify limits are exhausted by file watchers over large
# node_modules trees.
fs.inotify.max_user_watches = 1048576
fs.inotify.max_user_instances = 1024
`

func (h Host) Steps(e *engine.Env) []engine.Step {
	c := e.Cfg
	steps := []engine.Step{
		accountCheckStep(),
		accessCheckStep(),
		staleDownloadsStep(),
		needrestartStep(),
		newSSHDStep(c.Users.Agent.Name),
		engine.PackagesStep("packages", func(e *engine.Env) []string {
			pkgs := BasePackages(e.Cfg)
			for _, pkg := range e.Cfg.Host.Packages {
				if pkg != "ufw" {
					pkgs = append(pkgs, pkg)
				}
			}
			return pkgs
		}),
		localSSHSocketStep(),
		bwrapProfileStep(),
		terminfoStep(),
		hostnameStep(c.Host.Hostname),
		timezoneStep(c.Host.Timezone),
	}
	if c.Host.Locale != "C.UTF-8" {
		steps = append(steps, localeGenStep(c.Host.Locale))
	}
	steps = append(steps, localeDefaultStep(c.Host.Locale))
	if n, _ := c.SwapBytes(); n > 0 {
		steps = append(steps, swapStep(n))
	}
	if c.DevTools() {
		steps = append(steps, engine.FileStep("sysctl", engine.File{Path: sysctlFile, Content: []byte(sysctlConfig), Mode: 0o644,
			OnChange: func(ctx context.Context, e *engine.Env) error {
				_, err := e.X.Run(ctx, system.C("sysctl", "--system"))
				return err
			}}))
	}
	steps = append(steps,
		engine.FileStep("unattended-upgrades-periodic", engine.File{Path: uuPeriodic, Content: []byte(periodicConfig(c.UnattendedUpgrades())), Mode: 0o644}),
		engine.FileStep("unattended-upgrades-local", engine.File{Path: uuLocalFile, Content: []byte(unattendedConfig(c)), Mode: 0o644}),
	)
	if c.UnattendedUpgrades() {
		steps = append(steps, engine.ServiceStep("unattended-upgrades-service", "unattended-upgrades.service"))
	}
	steps = append(steps, powerSleepSteps(c)...)

	admin, agent := c.Users.Admin, c.Users.Agent
	steps = append(steps,
		userStep("admin", admin),
		groupMemberStep("admin-sudo-group", admin.Name, "sudo", true),
		sudoersStep("admin-sudoers", adminSudoers, adminRuleHeader, admin.Name, false),
		authorizedKeysDir("admin-ssh-dir", e.AdminUser()),
		authorizedKeysStep("admin-ssh-keys", e.AdminUser(), admin.SSHAuthorizedKeys),
		userStep("agent", agent.Account),
	)
	if c.AgentSudo() {
		steps = append(steps, sudoersStep("agent-sudoers", agentSudoers, agentRuleHeader, agent.Name, false))
	} else {
		steps = append(steps, sudoersStep("agent-no-sudoers", agentSudoers, agentRuleHeader, agent.Name, true))
		if e.Adopt {
			steps = append(steps, groupMemberStep("agent-not-sudo", agent.Name, "sudo", false), groupMemberStep("agent-not-in-docker-group", agent.Name, "docker", false))
		}
		steps = append(steps, agentAccessStep())
	}
	steps = append(steps,
		authorizedKeysDir("agent-ssh-dir", e.AgentUser()),
		authorizedKeysStep("agent-ssh-keys", e.AgentUser(), agent.SSHAuthorizedKeys),
	)
	steps = append(steps, agentSchedulerSteps(agent.Name)...)
	steps = append(steps, agentLimitsSteps(e)...)
	// Enabling linger can start the manager before it reports active.
	// Give it the limit drop-ins at startup, even if the live check skips it.
	steps = append(steps, lingerStep(agent.Name))
	steps = append(steps, sshdStep(agent.Name), cloudInitKeepStep())
	steps = append(steps, rootNotExpiredStep(), bootstrapSudoersStep())
	if c.LockCloudUser() {
		steps = append(steps, cloudUserLockStep())
	}
	steps = append(steps, sshdTailnetOnlyStep())
	if c.FirewallEnabled() {
		steps = append(steps, firewallStep())
	}
	// Record the SSH decision before adding any new LAN permissions.
	// A rule added later cannot have protected the incoming session
	// when we decided whether to remove the public rule.
	steps = append(steps, publicSSHStateStep())
	if c.FirewallEnabled() {
		steps = append(steps, firewallAllowStep())
	}
	return append(steps, agentNetSteps(agent.Name)...)
}

func periodicConfig(on bool) string {
	v := "0"
	if on {
		v = "1"
	}
	return fmt.Sprintf("// Managed by keelbox.\nAPT::Periodic::Update-Package-Lists \"%s\";\nAPT::Periodic::Unattended-Upgrade \"%s\";\n", v, v)
}

// unattendedConfig is 52keelbox-unattended-upgrades: when unattended-upgrades
// may reboot, and the vendor repositories it may update from.
func unattendedConfig(c *config.Config) string {
	out := rebootConfig(c.Host.AutoReboot)
	sites := vendorSites(c)
	if len(sites) == 0 {
		return out
	}
	out += "\n// The vendor repositories keelbox added, besides Ubuntu's own. Entries here\n" +
		"// add to the Allowed-Origins in 50unattended-upgrades; they replace none.\n"
	if c.Docker() {
		out += "// Docker Engine stays in the release's series (" + dockerPin + ").\n"
	}
	out += "Unattended-Upgrade::Origins-Pattern {\n"
	for _, s := range sites {
		out += "\t\"site=" + s + "\";\n"
	}
	return out + "};\n"
}

// vendorSites are the hosts of the apt repositories keelbox adds for this
// config, in apply order. The sources and the unattended-upgrades origins
// come from the same URLs, so the two cannot drift apart; a site is the
// host apt downloaded the package from, which keelbox chose, where Origin
// and Label are what the vendor writes in its Release file.
func vendorSites(c *config.Config) []string {
	var urls []string
	if c.Tailscale() {
		urls = append(urls, tailscaleRepoURL)
	}
	if c.Docker() {
		urls = append(urls, dockerBaseURL)
	}
	if c.GH() {
		urls = append(urls, ghRepoURL)
	}
	sites := make([]string, 0, len(urls))
	for _, u := range urls {
		host, _, _ := strings.Cut(strings.TrimPrefix(u, "https://"), "/")
		sites = append(sites, host)
	}
	return sites
}

func rebootConfig(when string) string {
	switch when {
	case config.AutoRebootNightly, config.AutoRebootWeekly:
		return "// Managed by keelbox. Agents may be mid-task: keelbox's watch run reboots for\n" +
			"// an update at night, once the box is idle (host.auto_reboot: " + when + ").\n" +
			"Unattended-Upgrade::Automatic-Reboot \"false\";\nUnattended-Upgrade::Automatic-Reboot-WithUsers \"false\";\n"
	case config.AutoRebootNever:
		return "// Managed by keelbox. Agents may be mid-task: never reboot without a human.\n" +
			"Unattended-Upgrade::Automatic-Reboot \"false\";\nUnattended-Upgrade::Automatic-Reboot-WithUsers \"false\";\n"
	}
	return fmt.Sprintf("// Managed by keelbox (host.auto_reboot).\nUnattended-Upgrade::Automatic-Reboot \"true\";\n"+
		"Unattended-Upgrade::Automatic-Reboot-WithUsers \"true\";\nUnattended-Upgrade::Automatic-Reboot-Time \"%s\";\n", when)
}

func visudo(path string) func(context.Context, *engine.Env) error {
	return func(ctx context.Context, e *engine.Env) error {
		_, err := e.X.Run(ctx, system.C("visudo", "-cqf", path))
		return err
	}
}

func hostnameStep(name string) engine.Step {
	return engine.Step{
		Name: "hostname",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			cur, _ := e.X.ReadFile("/etc/hostname")
			if strings.TrimSpace(string(cur)) != name {
				return engine.Pending("set hostname %s", name), nil
			}
			if !system.Succeeds(ctx, e.X, system.C("getent", "hosts", name)) {
				return engine.Pending("make %s resolvable in /etc/hosts", name), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			cur, _ := e.X.ReadFile("/etc/hostname")
			if strings.TrimSpace(string(cur)) != name {
				if _, err := e.X.Run(ctx, system.C("hostnamectl", "set-hostname", name)); err != nil {
					return err
				}
			}
			if !system.Succeeds(ctx, e.X, system.C("getent", "hosts", name)) {
				return engine.LineStep("hosts", "/etc/hosts", "127.0.1.1 "+name+" # keelbox", 0o644, "root").Apply(ctx, e)
			}
			return nil
		},
	}
}

func timezoneStep(tz string) engine.Step {
	return engine.Step{
		Name: "timezone",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			cur, err := system.Output(ctx, e.X, system.C("timedatectl", "show", "-p", "Timezone", "--value"))
			if err == nil && cur == tz {
				return engine.Converged(), nil
			}
			return engine.Pending("set timezone %s", tz), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			if st, _ := e.X.Stat("/usr/share/zoneinfo/" + tz); !st.Exists {
				return fmt.Errorf("unknown timezone %q (no /usr/share/zoneinfo/%s)", tz, tz)
			}
			_, err := e.X.Run(ctx, system.C("timedatectl", "set-timezone", tz))
			return err
		},
	}
}

// localeName normalises en_GB.UTF-8 to locale -a's en_GB.utf8.
func localeName(l string) string {
	l = strings.Replace(l, ".UTF-8", ".utf8", 1)
	return l
}

func localeGenStep(loc string) engine.Step {
	return engine.Step{
		Name: "locale-generated",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			out, _ := system.Output(ctx, e.X, system.C("locale", "-a"))
			for _, l := range strings.Fields(out) {
				if l == localeName(loc) {
					return engine.Converged(), nil
				}
			}
			return engine.Pending("generate locale %s", loc), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			_, err := e.X.Run(ctx, system.C("locale-gen", loc))
			return err
		},
	}
}

func localeDefaultStep(loc string) engine.Step {
	return engine.Step{
		Name: "locale-default",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			data, _ := e.X.ReadFile("/etc/default/locale")
			if engine.ParseEnvFile(string(data))["LANG"] == loc {
				return engine.Converged(), nil
			}
			return engine.Pending("set LANG=%s", loc), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			_, err := e.X.Run(ctx, system.C("update-locale", "LANG="+loc))
			return err
		},
	}
}

const swapFstab = swapFile + " none swap sw 0 0"

// swapStep creates /swapfile only on a machine without swap.
// In a container, swapon would affect the whole host if permitted.
func swapStep(size int64) engine.Step {
	state := func(ctx context.Context, e *engine.Env) (active []string, fstab bool) {
		out, _ := system.Output(ctx, e.X, system.C("swapon", "--show=NAME", "--noheadings"))
		active = strings.Fields(out)
		data, _ := e.X.ReadFile("/etc/fstab")
		for _, l := range strings.Split(string(data), "\n") {
			if f := strings.Fields(l); len(f) >= 3 && f[0] == swapFile && f[2] == "swap" {
				fstab = true
			}
		}
		return active, fstab
	}
	return engine.Step{
		Name: "swap",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			if system.Succeeds(ctx, e.X, system.ContainerProbe) {
				return engine.Converged(), nil
			}
			active, fstab := state(ctx, e)
			ours := contains(active, swapFile)
			switch {
			case len(active) > 0 && !ours:
				return engine.Converged(), nil // existing swap, left alone
			case ours && fstab:
				return engine.Converged(), nil
			case ours:
				return engine.Pending("add %s to /etc/fstab", swapFile), nil
			}
			return engine.Pending("create %s swap file", humanSize(size)), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			active, fstab := state(ctx, e)
			if !contains(active, swapFile) {
				st, err := e.X.Stat(swapFile)
				if err != nil {
					return err
				}
				if !st.Exists || st.Size != size {
					_ = e.X.Remove(swapFile)
					if _, err := e.X.Run(ctx, system.C("fallocate", "-l", strconv.FormatInt(size, 10), swapFile)); err != nil {
						return err
					}
				}
				for _, c := range []system.Cmd{
					system.C("chmod", "600", swapFile),
					system.C("mkswap", swapFile),
					system.C("swapon", swapFile),
				} {
					if _, err := e.X.Run(ctx, c); err != nil {
						return err
					}
				}
			}
			if !fstab {
				return engine.LineStep("fstab", "/etc/fstab", swapFstab, 0o644, "root").Apply(ctx, e)
			}
			return nil
		},
	}
}

func humanSize(n int64) string {
	if n%(1<<30) == 0 {
		return fmt.Sprintf("%dG", n>>30)
	}
	return fmt.Sprintf("%dM", n>>20)
}

func userStep(role string, a config.Account) engine.Step {
	name := a.Name
	return engine.Step{
		Name: role + "-user",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			u, err := e.X.LookupUser(name)
			if errors.Is(err, system.ErrNoUser) {
				return engine.Pending("create user %s", name), nil
			}
			if err != nil {
				return engine.Status{}, err
			}
			if record, _ := readAccountRecord(e, role); record == accountRecord(u) {
				return engine.Converged(), nil
			}
			return engine.Pending("record %s as the %s account", name, role), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			u, err := e.X.LookupUser(name)
			if errors.Is(err, system.ErrNoUser) {
				args := []string{"--create-home", "--shell", "/bin/bash"}
				if system.Succeeds(ctx, e.X, system.C("getent", "group", name)) {
					args = append(args, "--gid", name)
				} else {
					args = append(args, "--user-group")
				}
				if _, err := e.X.Run(ctx, system.C("useradd", append(args, name)...)); err != nil {
					return err
				}
				u, err = e.X.LookupUser(name)
				if err == nil {
					if err := noteCreated(e, u); err != nil {
						return err
					}
				}
			} else if it := accountReview(ctx, e, role, a); it != nil && it.Gate {
				return errors.New(it.Detail + ". " + it.Hint)
			}
			if err != nil {
				return fmt.Errorf("cannot find %s. Check getent passwd %s", name, name)
			}
			if err := e.X.WriteFile(accountPath(role), []byte(accountRecord(u)), 0600, "root", "root"); err != nil {
				return fmt.Errorf("record %s: %w. Check sudo ls -ld /etc/keelbox and run keelbox apply %s", name, err, e.Cfg.Box)
			}
			return nil
		},
	}
}

// UserGroups lists a user's groups.
func UserGroups(ctx context.Context, x system.Executor, user string) ([]string, error) {
	out, err := system.Output(ctx, x, system.C("id", "-nG", user))
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

func groupMemberStep(step, user, group string, want bool) engine.Step {
	return engine.Step{
		Name: step,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			groups, err := UserGroups(ctx, e.X, user)
			if err != nil {
				if _, lookupErr := e.X.LookupUser(user); !errors.Is(lookupErr, system.ErrNoUser) {
					return engine.Status{}, err
				}
				// The account step creates a user without extra groups.
				groups = nil
			}
			if contains(groups, group) == want {
				return engine.Converged(), nil
			}
			if want {
				return engine.Pending("add %s to group %s", user, group), nil
			}
			st := engine.Pending("remove %s from group %s", user, group)
			if group == "sudo" {
				st.Failure = user + " is in the sudo group"
			}
			return st, nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			var err error
			if want {
				_, err = e.X.Run(ctx, system.C("usermod", "-aG", group, user))
			} else {
				_, err = e.X.Run(ctx, system.C("gpasswd", "-d", user, group))
				if err != nil {
					return fmt.Errorf("could not remove %s from %s. Run %s", user, group, adminCommand(e, groupRemoval(ctx, e, group)))
				}
			}
			return err
		},
	}
}

func absentStep(step, path string) engine.Step {
	return engine.Step{
		Name: step,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			st, err := e.X.Stat(path)
			if err != nil || !st.Exists {
				return engine.Converged(), err
			}
			return engine.Pending("remove %s", path), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error { return e.X.Remove(path) },
	}
}

func authorizedKeysDir(step string, u system.User) engine.Step {
	return engine.DirStep(step, u.Home+"/.ssh", 0o700, u.Name, u.Name)
}

// authorizedKeysStep manages a block in authorized_keys; keys the user
// added by hand outside the block are kept.
func authorizedKeysStep(step string, u system.User, keys []string) engine.Step {
	return engine.BlockStep(step, AuthorizedKeys(u, keys))
}

// AuthorizedKeys is the block shared by apply and keelbox keys.
func AuthorizedKeys(u system.User, keys []string) engine.Block {
	return engine.Block{
		Path: u.Home + "/.ssh/authorized_keys", ID: "keys", Content: strings.Join(keys, "\n"),
		Mode: 0o600, Owner: u.Name,
	}
}

func validateSSHD(ctx context.Context, e *engine.Env) error {
	if err := checkSSHD(ctx, e); err != nil {
		return err
	}
	eff, _, err := system.SSHSettings(ctx, e.X, e.SSHConnection)
	if err != nil {
		return err
	}
	_, err = loginPolicy(ctx, e, eff)
	return err
}

// The exact 0.7.0 drop-in proves account ownership on upgrades. This
// file can predate account creation, so distinguish it even after a retry.
func initialSSHFile(agent string) engine.File {
	content := sshdConfig(agent) + "# Written before OpenSSH Server was installed.\n"
	return engine.File{Path: sshdDropIn, Content: []byte(content), Mode: 0o644}
}

// Ubuntu can start SSH during package installation. Put the drop-in in
// place first, including on a retry after apt failed.
func newSSHDStep(agent string) engine.Step {
	s := engine.FileStep("sshd-before-install", initialSSHFile(agent))
	check := s.Check
	s.Check = func(ctx context.Context, e *engine.Env) (engine.Status, error) {
		if e.SSHConnection != "" {
			return engine.Converged(), nil
		}
		if _, _, first, err := system.InspectSSH(ctx, e.X, ""); err != nil || !first {
			return engine.Converged(), err
		}
		st, err := check(ctx, e)
		if !st.OK && err == nil {
			st.Detail = "Require keys before OpenSSH Server starts."
		}
		return st, err
	}
	return s
}

// sshdStep hardens sshd with a drop-in. It refuses to apply unless the admin
// account already has a key, validates with sshd -t and rolls back on
// failure, and reloads rather than restarts so open sessions survive. It
// never enables ssh.service: on Ubuntu 24.04+ sshd is socket-activated and
// starting the service tears down ssh.socket's listener.
func sshdStep(agent string) engine.Step {
	f := engine.File{
		Path: sshdDropIn, Content: []byte(sshdConfig(agent)), Mode: 0o644,
		Validate: validateSSHD,
		// Reload acts only on a running unit; with socket activation a
		// stopped ssh.service reads the new config when the next connection
		// starts it.
		OnChange: reloadSSHD,
	}
	s := engine.FileStep("sshd-hardening", f)
	s.NeedsAdminSSH = true
	check := s.Check
	s.Check = func(ctx context.Context, e *engine.Env) (engine.Status, error) {
		st, err := check(ctx, e)
		if !st.OK && err == nil {
			if initial, err := engine.FileStep(s.Name, initialSSHFile(agent)).Check(ctx, e); initial.OK || err != nil {
				return initial, err
			}
		}
		return st, err
	}
	apply := s.Apply
	s.Apply = func(ctx context.Context, e *engine.Env) error {
		eff, _, err := system.SSHSettings(ctx, e.X, e.SSHConnection)
		if err != nil {
			return err
		}
		if err := checkLogins(ctx, e, eff); err != nil {
			return err
		}
		if e.Cfg.Target.SSH.User == "root" {
			return engine.Defer("The configured login still uses root. %s", switchLogin(e))
		}
		if err := requireAdmin(e); err != nil {
			return err
		}
		admin := e.AdminUser()
		data, err := e.FS(admin.Name).ReadFile(admin.Home + "/.ssh/authorized_keys")
		if err != nil || !hasKey(string(data)) {
			return fmt.Errorf("refusing to disable SSH passwords: %s has no authorised SSH key. Set users.admin.ssh_authorized_keys and run keelbox apply %s", admin.Name, e.Cfg.Box)
		}
		return apply(ctx, e)
	}
	return s
}

func hasKey(authorized string) bool {
	for _, l := range strings.Split(authorized, "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") {
			return true
		}
	}
	return false
}

// AfterApplyChecks reports access settings that can still differ after
// apply has put keelbox's files and group memberships in place.
func AfterApplyChecks(ctx context.Context, e *engine.Env) []engine.Finding {
	out := SSHDChecks(ctx, e)
	return append(out, agentAccess(ctx, e)...)
}

// SSHDChecks reads the effective settings for doctor and the warnings at
// the end of apply. The files alone cannot tell us which values won.
func SSHDChecks(ctx context.Context, e *engine.Env) []engine.Finding {
	eff, err := system.SSHDConfig(ctx, e.X)
	if err != nil {
		return []engine.Finding{fail("host", "sshd-effective", "sshd -T failed: "+err.Error()+". Correct the SSH configuration in "+adminCommand(e, "sudo sshd -t && sudo systemctl reload ssh"))}
	}
	var out []engine.Finding
	if review, _ := loginPolicy(ctx, e, eff); review.agentWarning != "" {
		out = append(out, warn("host", "agent-ssh", review.agentWarning))
	}
	user := e.Cfg.Users.Agent.Name
	for _, c := range []struct{ check, key, want, problem string }{
		{"ssh-password-auth", "passwordauthentication", "no", "SSH password authentication is on"},
		{"ssh-kbd-interactive", "kbdinteractiveauthentication", "no", "SSH keyboard-interactive authentication is on"},
		{"ssh-root-login", "permitrootlogin", "no", "SSH permits root login"},
		{"ssh-empty-passwords", "permitemptypasswords", "no", "SSH permits empty passwords"},
		{"ssh-pubkey", "pubkeyauthentication", "yes", "SSH public key authentication is off"},
		{"ssh-auth-methods", "authenticationmethods", "publickey", "SSH does not require public key authentication alone"},
		{"ssh-x11", "x11forwarding", "no", "SSH X11 forwarding is on"},
		{"ssh-agent-forwarding", "allowagentforwarding", "no", "SSH agent forwarding is on for " + user},
	} {
		settings := eff
		if c.key == "allowagentforwarding" {
			settings, err = system.SSHDConfig(ctx, e.X, "-C", "user="+user+",host=localhost,addr=127.0.0.1")
			if err != nil {
				out = append(out, fail("host", c.check, "could not check SSH agent forwarding for "+user+". Check the SSH config with "+adminCommand(e, "sudo sshd -t")))
				continue
			}
		}
		setting := c.key + " " + c.want
		if strings.Contains("\n"+settings+"\n", "\n"+setting+"\n") {
			out = append(out, ok("host", c.check, setting))
			continue
		}
		fix := ". To apply the SSH settings, " + adminApply(e)
		if e.Cfg.Target.SSH.User == "root" {
			fix = ". " + switchLogin(e)
		}
		if p := sshdOverride(e, c.key, c.want); p != "" {
			fix = " because " + p + " overrides " + sshdDropIn + ". Remove the setting with " + adminCommand(e, "sudoedit "+commandPath(p)+", then sudo sshd -t && sudo systemctl reload ssh")
		} else if st, _ := sshdStep(user).Check(ctx, e); st.OK {
			fix = " despite " + sshdDropIn + ". As owner, check the main file and its includes for " + c.key + " with " + adminCommand(e, "sudoedit /etc/ssh/sshd_config, then sudo sshd -t && sudo systemctl reload ssh")
		}
		finding := fail
		if c.check == "ssh-x11" {
			finding = warn
		}
		out = append(out, finding("host", c.check, c.problem+fix))
	}
	return out
}

// ReadDir returns names in order. Ubuntu includes *.conf first and sshd
// keeps the first value. Do not blame a later cloud-init file or a Match
// block for a global setting.
func sshdOverride(e *engine.Env, key, want string) string {
	const dir = "/etc/ssh/sshd_config.d"
	names, _ := e.X.ReadDir(dir)
	for _, name := range names {
		if dir+"/"+name >= sshdDropIn || !strings.HasSuffix(name, ".conf") || strings.HasPrefix(name, ".") {
			continue
		}
		data, _ := e.X.ReadFile(dir + "/" + name)
		agentOnly := key == "allowagentforwarding"
		applies := !agentOnly
		for line := range strings.SplitSeq(string(data), "\n") {
			line, _, _ = strings.Cut(line, "#")
			f := strings.Fields(strings.ReplaceAll(line, "=", " "))
			if len(f) < 2 {
				continue
			}
			if strings.EqualFold(f[0], "Match") {
				applies = agentOnly && (strings.EqualFold(f[1], "all") || len(f) == 3 && strings.EqualFold(f[1], "user") && (f[2] == e.Cfg.Users.Agent.Name || f[2] == "*"))
			}
			if strings.EqualFold(f[0], "ChallengeResponseAuthentication") {
				f[0] = "KbdInteractiveAuthentication"
			}
			if applies && strings.EqualFold(f[0], key) {
				if strings.EqualFold(f[1], want) {
					return ""
				}
				return dir + "/" + name
			}
		}
	}
	return ""
}

func (Host) Verify(ctx context.Context, e *engine.Env) []engine.Finding {
	out := SSHDChecks(ctx, e)
	out = append(out, verifyAgentNet(ctx, e), verifyBootstrapSudoers(e))
	out = append(out, verifyContainer(ctx, e)...)
	out = append(out, verifyLinkLocalAccounts(e)...)
	out = append(out, verifyResolver(e)...)
	out = append(out, verifyOutbound(ctx, e)...)
	out = append(out, verifyAgentSchedulers(ctx, e)...)
	listening := system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", "ssh.socket")) ||
		system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", "ssh.service"))
	if listening {
		ports, err := sshPorts(ctx, e)
		if err != nil {
			out = append(out, fail("host", "ssh-listening", err.Error()+", then keelbox apply "+e.Cfg.Box))
		} else if rec, recorded := ReadPublicSSHStatus(e.X); recorded && len(rec.Ports) > 0 && !slices.Equal(ports, rec.Ports) {
			out = append(out, fail("host", "ssh-listening", "SSH ports changed to "+sshPortList(ports)+". Review sudo sshd -T and run keelbox apply "+e.Cfg.Box))
		} else {
			out = append(out, ok("host", "ssh-listening", "ssh.socket or ssh.service active on "+sshPortList(ports)))
		}
	} else {
		out = append(out, fail("host", "ssh-listening", "neither ssh.socket nor ssh.service is active. From the console on "+e.Cfg.Box+", run sudo systemctl enable --now ssh.socket"))
	}
	if e.Cfg.FirewallEnabled() {
		s, _ := readUFW(ctx, e)
		f := s.finding(e, "host", "firewall-active")
		if f.Level == engine.LevelOK {
			if ufwAtBoot(ctx, e) {
				f.Detail += ", ufw.service enabled at boot"
			} else {
				f = fail("host", "firewall-active", "ufw.service is not enabled at boot. Run keelbox apply "+e.Cfg.Box)
			}
		}
		out = append(out, f)
	}
	out = append(out, verifyPublicSSH(ctx, e)...)
	if e.Cfg.UnattendedUpgrades() {
		if system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", "unattended-upgrades.service")) {
			out = append(out, ok("host", "unattended-upgrades", "unattended-upgrades.service active"))
		} else {
			out = append(out, fail("host", "unattended-upgrades", "unattended-upgrades.service is inactive, so run keelbox apply "+e.Cfg.Box))
		}
	}
	if watch.RebootNeeded(e.X) {
		out = append(out, warn("host", "reboot-required", "an installed update needs a reboot: "+watch.RebootFix(e.Cfg)))
	}
	if _, sec, known := watch.PendingUpdates(ctx, e.X); known && sec > 0 {
		out = append(out, warn("host", "security-updates", fmt.Sprintf("%s waiting for the daily run. To install now, run %s", plural(sec, "security update", "security updates"), adminCommand(e, "sudo unattended-upgrade"))))
	}
	out = append(out, verifySize(ctx, e)...)
	out = append(out, verifyAgentLimits(ctx, e)...)
	out = append(out, verifyIOWeight(ctx, e)...)
	return append(out, verifyPowerSleep(ctx, e)...)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Below these a dev server, a test run and a headless browser together
// run the box out of memory. 4 GB machines report a
// little less than 4 GiB.
const (
	minCPUs   = 2
	minMemory = 3584 << 20
)

// SmallHost says why a machine is below the recommended size, "" when it
// is not.
func SmallHost(cpus int, memory int64) string {
	var low []string
	if cpus > 0 && cpus < minCPUs {
		low = append(low, fmt.Sprintf("%d CPU", cpus))
	}
	if memory > 0 && memory < minMemory {
		low = append(low, agentlimits.Size(memory)+" memory")
	}
	if len(low) == 0 {
		return ""
	}
	return strings.Join(low, " and ") + ", below the 2 CPUs and 4 GB a dev server, tests and a headless browser need together"
}

func verifySize(ctx context.Context, e *engine.Env) []engine.Finding {
	h := snap.ReadHost(ctx, e.X)
	if h == nil {
		return nil
	}
	if why := SmallHost(h.CPUs, h.Memory); why != "" {
		return []engine.Finding{warn("host", "size", why+": use a larger machine; for a cloud server keelbox created: keelbox resize "+e.Cfg.Box)}
	}
	return []engine.Finding{ok("host", "size", fmt.Sprintf("%d CPUs, %s memory", h.CPUs, agentlimits.Size(h.Memory)))}
}
