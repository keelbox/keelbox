package modules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/netip"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/agentlimits"
	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/manifest"
	"github.com/keelbox/keelbox/internal/previews"
	"github.com/keelbox/keelbox/internal/system"
)

// sim is a stateful fake Ubuntu box: enough of apt, systemd, users, ufw,
// sshd, mise, git and the installers for every module to converge. It lets
// tests prove apply is idempotent without root or a VM.
type sim struct {
	*system.Fake
	// miseLs, when set, answers mise ls in place of the sim's own.
	miseLs      func(system.Cmd) (system.Result, error)
	m           *manifest.Manifest
	pkgs        map[string]string // package -> version
	groups      map[string][]string
	gids        map[string]int
	units       map[string]bool // enabled+active
	guardLoaded bool            // stopping a guard oneshot leaves its chains in place
	ufw         map[string]bool
	ufwAdded    []string // keelbox allow rules, as ufw show added lists them
	tz          string
	swap        []string
	mise        map[string]bool
	gitHead     map[string]string
	gitConfig   map[string]string // the account's git config, by account and key
	tmpN        int
	tailscale   string
	// restic, when set, answers restic commands (backup tests).
	restic func(c system.Cmd) (system.Result, error)
	// listening is what ss reports.
	listening string
	// connected is what ss reports of connected sockets, with their owners.
	connected string
	// The user manager's environment. A reload replaces what it took from
	// environment.d (userEnvFile) and keeps the rest. userEnvByHand has the
	// value of a variable set with systemctl set-environment.
	userEnv, userEnvFile, userEnvByHand string
	// managerXDG is whether the agent's running user manager started with
	// keelbox's XDG_CONFIG_DIRS, so reads AgentUserConfig's drop-ins.
	managerXDG bool
	// sliceHigh is MemoryHigh of the agent's user manager's slices.
	sliceHigh map[string]string
	// sliceDropIns is systemd's load order when other files also set limits.
	sliceDropIns []string
	// systemdRAM overrides MemTotal for percentages resolved by systemd.
	systemdRAM int64
	// tmuxEnv is the agent's running tmux server's global environment;
	// nil while no server runs.
	tmuxEnv map[string]string
	// tsIface, when set, replaces the addresses on tailscale0 (by default
	// the Tailscale addresses while the tailnet runs).
	tsIface []string
	// localAddrs are the box's own addresses besides loopback and the
	// tailnet's: what ip route get calls local.
	localAddrs []string
	// noGhostty is a release whose ncurses-term lacks ghostty (24.04);
	// ncursesRev stands for the release's version of its entries, which
	// an upgrade or an update changes. umask is root's when tic runs.
	// noBase is a box whose ncurses-base and ncurses-term entries are gone.
	noGhostty  bool
	noBase     bool
	ncursesRev string
	umask      fs.FileMode
	// nftLoaded is the agent table as the kernel has it: the rules file as
	// it was when keelbox-agent-net.service last started.
	nftLoaded                                string
	netLinks, netRoutes4, netRoutes6, netDNS string
	rejected                                 int
	probeFails                               bool
	// noBwrapInPackage is an apparmor-profiles package from before Ubuntu
	// added the bwrap profile to it.
	noBwrapInPackage bool
	// installerFails makes the vendors' installers fail, as when their
	// host cannot be reached.
	installerFails bool
	// claudeSignedIn is what `claude auth status` reports for the agent.
	claudeSignedIn bool
	// rcUnanswered is Remote Control's first run with its questions not
	// answered yes: the server exits at once.
	rcUnanswered bool
	// rcFlaps is the same first run as systemd shows it on a real box: the
	// server reads as running for a moment after each start, then has
	// exited and waits to be started again. rcShows counts the readings.
	rcFlaps bool
	rcShows int
	// codexSignedIn is what `codex login status` reports.
	codexSignedIn bool
	// rcRepos is what the check of repositories under Remote Control's
	// directory prints (rcReposPy); a non-zero rcReposExit is its exit code.
	rcRepos     string
	rcReposExit int
	// noPackage are names apt has no package for. conflicts maps a
	// package to the installed ones apt would remove to install it.
	noPackage map[string]bool
	conflicts map[string][]string
	// lxc makes the box an LXC container; nestingOff and noTun are its
	// host's settings: no new user namespace may mount /proc, and
	// /dev/net/tun does not open.
	lxc, nestingOff, noTun bool
	container              string // any other kind, such as "docker"
	// agentProcs run in the agent's slice until it stops.
	agentProcs []string
	// guestName is what LXD's or Incus's guest API reports as the
	// container's local-hostname; "" when it does not answer.
	guestName string
}

// simSelf is the running keelbox, as the ssh provider stages it.
const simSelf = "/var/lib/keelbox/stage/keelbox"

const adminKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAdmin admin@laptop"

func newSim(t *testing.T) *sim {
	t.Helper()
	m, err := manifest.ForChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	s := &sim{Fake: system.NewFake(), m: m, pkgs: map[string]string{"openssh-server": "1", "locales": "1"},
		groups: map[string][]string{"sudo": nil}, units: map[string]bool{"ssh.socket": true, "enabled:ufw.service": true},
		gids: map[string]int{"sudo": 27, "docker": 990},
		ufw:  map[string]bool{}, tz: "Etc/UTC", mise: map[string]bool{}, gitHead: map[string]string{}, gitConfig: map[string]string{}, tailscale: "NeedsLogin"}
	s.AddFile("/etc/os-release", "ID=ubuntu\nVERSION_ID=\"26.04\"\nVERSION_CODENAME=resolute\n", 0o644)
	s.AddFile("/etc/hostname", "ubuntu\n", 0o644)
	s.AddFile("/etc/default/ufw", "IPV6=yes\n", 0o644)
	s.AddFile("/etc/hosts", "127.0.0.1 localhost\n", 0o644)
	s.AddFile("/etc/fstab", "LABEL=root / ext4 defaults 0 1\n", 0o644)
	s.AddFile("/usr/share/zoneinfo/UTC", "", 0o644)
	s.AddFile("/usr/share/zoneinfo/Europe/London", "", 0o644)
	s.AddFile(simSelf, "keelbox binary", 0o755)
	// The cloud image's default user, as cloud-init leaves it.
	s.AddUser("ubuntu", 1000)
	s.Users["_apt"] = system.User{Name: "_apt", UID: 42, Home: "/nonexistent"}
	s.Users["daemon"] = system.User{Name: "daemon", UID: 1, Home: "/usr/sbin"}
	// Ubuntu's own service accounts that the agent network table knows.
	// Nothing has installed chrony, so there is no _chrony.
	for name, uid := range map[string]int{"systemd-network": 998, "systemd-timesync": 997, "systemd-resolve": 992} {
		s.Users[name] = system.User{Name: name, UID: uid, GID: uid, Home: "/run/systemd"}
	}
	s.AddFile("/usr/bin/sudo", "", 0o755)
	s.AddFile("/etc/sudoers", "%sudo ALL=(ALL:ALL) ALL\n", 0o440)
	s.AddFile(cloudInitSudoers, "# Created by cloud-init\n\n# User rules for ubuntu\nubuntu ALL=(ALL) NOPASSWD:ALL\n", 0o440)
	s.AddFile("/etc/shadow", "root:*:20000:0:99999:7:::\nubuntu:!:20000:0:99999:7:::\n", 0o640)
	s.OnFunc("", s.run)
	return s
}

// vendorCommand answers an agent CLI the vendor's installer put in the
// agent's home: --version, Codex's sandbox self-test and the sign-in
// checks, which exit as the sim says.
func (s *sim) vendorCommand(c system.Cmd) (system.Result, error) {
	if !s.has(c.Name) {
		return failed(c)
	}
	cli := path.Base(c.Name)
	switch strings.Join(c.Args, " ") {
	case "--version":
		if cli == "agy" {
			u, _ := s.LookupUser(c.User)
			if s.content(u.Home+agyDir+"/agy") != "antigravity" {
				return failed(c)
			}
			v, _, _ := strings.Cut(s.m.Antigravity.Version, "-")
			return res(v + "\n")
		}
		if cli == "opencode" {
			bin := c.Name
			if target := s.Files[bin].Target; target != "" {
				bin = target
			}
			if s.content(bin) != "opencode" {
				return failed(c)
			}
			return res("opencode v" + s.m.OpenCode.Version + "\n")
		}
		if cli == "codex" {
			return res("codex-cli 1.0.0\n")
		}
		return res("1.0.0 (Claude Code)\n")
	case "sandbox -- /usr/bin/true":
		if cli == "codex" && s.bwrapWorks() {
			return res("")
		}
		return failed(c)
	case "auth status", "login status":
		if (cli == "codex" && !s.codexSignedIn) || (cli == "claude" && !s.claudeSignedIn) {
			return failed(c)
		}
		return res("")
	}
	return res("")
}

// What Ubuntu 24.04's apparmor-profiles package holds, as far as the sim
// goes: its version and the profile for bwrap.
const (
	simAppArmorProfiles   = "4.0.1really4.0.1-0ubuntu0.24.04.9"
	simUbuntuBwrapProfile = "abi <abi/4.0>,\n\nprofile bwrap /usr/bin/bwrap flags=(attach_disconnected) {\n  allow userns,\n}\n\nprofile unpriv_bwrap flags=(attach_disconnected) {\n  audit deny capability,\n}\n"
)

// Tests do not wait to see Remote Control stay up; the ones about that set
// their own times.
func init() { rcSteady = 0 }

// bwrapWorks is whether bwrap can set up a network namespace for an
// unprivileged account: with AppArmor's user namespace restriction on, only
// under a profile for /usr/bin/bwrap (Ubuntu's in /etc/apparmor.d, or the
// one keelbox loads from Ubuntu's package).
func (s *sim) bwrapWorks() bool {
	if strings.TrimSpace(s.content(userNSRestriction)) != "1" {
		return true
	}
	return s.has(ubuntuBwrapPath) || s.has(bwrapProfilePath)
}

// move renames a file or a directory tree, as mv -T does.
func (s *sim) move(src, dst string) bool {
	moved := false
	for k, f := range s.Files {
		if k == src || strings.HasPrefix(k, src+"/") {
			delete(s.Files, k)
			s.Files[dst+strings.TrimPrefix(k, src)] = f
			moved = true
		}
	}
	return moved
}

// has and content look at the fake's files directly, as the box's own
// programs would, without the access checks keelbox's file calls go through.
func (s *sim) has(p string) bool { _, ok := s.Files[p]; return ok }

func (s *sim) content(p string) string {
	if f, ok := s.Files[p]; ok {
		return string(f.Data)
	}
	return ""
}

// A running slice keeps its limits until systemd reads the unit again.
// In particular, changing MemTotal alone does not change memory.max.
func (s *sim) reloadAgentSlice() {
	uid := s.Users["agent"].UID
	dir := agentlimits.Dir(uid)
	if !s.has(dir + "/cpu.max") {
		return
	}
	var unit strings.Builder
	for _, p := range s.agentDropIns() {
		unit.WriteString(s.content(p))
	}
	conf := engine.ParseEnvFile(unit.String())
	quota := "max"
	if pct, err := strconv.Atoi(strings.TrimSuffix(conf["CPUQuota"], "%")); err == nil {
		quota = strconv.Itoa(pct * 1000)
	}
	s.AddFile(dir+"/cpu.max", quota+" 100000\n", 0o644)
	s.AddFile(dir+"/cpu.weight", conf["CPUWeight"]+"\n", 0o644)
	for field, name := range map[string]string{"MemoryMax": "memory.max", "MemorySwapMax": "memory.swap.max"} {
		value := conf[field]
		switch {
		case value == "":
			value = "max"
		case strings.HasSuffix(value, "%"):
			pct, _ := strconv.ParseInt(strings.TrimSuffix(value, "%"), 10, 64)
			var kb int64
			_, _ = fmt.Sscanf(s.content("/proc/meminfo"), "MemTotal: %d", &kb)
			ram := s.systemdRAM
			if ram == 0 {
				ram = kb << 10
			}
			value = fmt.Sprint((ram * pct / 100) &^ 4095)
		case strings.HasSuffix(value, "G"):
			n, _ := strconv.ParseInt(strings.TrimSuffix(value, "G"), 10, 64)
			value = fmt.Sprint(n << 30)
		default:
			n, _ := strconv.ParseInt(value, 10, 64)
			value = fmt.Sprint(n &^ 4095)
		}
		s.AddFile(dir+"/"+name, value+"\n", 0o644)
	}
}

func (s *sim) agentDropIns() []string {
	if s.sliceDropIns != nil {
		return s.sliceDropIns
	}
	return []string{fmt.Sprintf(agentSliceDropIn, s.Users["agent"].UID)}
}

// PID 1 can still read the controls when root's path check refuses them.
func (s *sim) showAgentSlice() string {
	dir := agentlimits.Dir(s.Users["agent"].UID)
	if !s.has(dir + "/cpu.stat") {
		return "ActiveState=inactive\n"
	}
	value := func(file string) string {
		switch v := strings.TrimSpace(s.content(dir + "/" + file)); v {
		case "max":
			return "infinity"
		case "":
			return "[not set]"
		default:
			return v
		}
	}
	quota := "infinity"
	if n, err := strconv.Atoi(strings.Fields(value("cpu.max"))[0]); err == nil {
		quota = fmt.Sprintf("%dms", n/100)
	}
	return fmt.Sprintf("ActiveState=active\nCPUQuotaPerSecUSec=%s\nCPUWeight=%s\nIOWeight=50\nMemoryMax=%s\nMemorySwapMax=%s\nMemoryHigh=%s\nMemoryCurrent=%s\n",
		quota, value("cpu.weight"), value("memory.max"), value("memory.swap.max"), value("memory.high"), value("memory.current"))
}

const simForward = `-P FORWARD DROP
-A FORWARD -j DOCKER-USER
-A FORWARD -j DOCKER-FORWARD
`
const simDockerUser = `-N DOCKER-USER
-A DOCKER-USER -j KEELBOX-DOCKER
`
const simDockerGuard = `-N KEELBOX-DOCKER
-A KEELBOX-DOCKER -o docker+ -m conntrack --ctstate NEW -j DROP
-A KEELBOX-DOCKER -o br-+ -m conntrack --ctstate NEW -j DROP
-A KEELBOX-DOCKER -m conntrack --ctstate NEW -m conntrack --ctstate DNAT -j DROP
`

func res(out string) (system.Result, error) { return system.Result{Stdout: out}, nil }

func failed(c system.Cmd) (system.Result, error) {
	r := system.Result{ExitCode: 1}
	return r, &system.ExitError{Cmd: c, Result: r}
}

// terminfoPackaged is an entry a package installs, as infocmp prints its
// capabilities: ncurses-base's xterm-256color, ncurses-term's ghostty and
// kitty, kitty-terminfo's xterm-kitty and the ghostty package's
// xterm-ghostty, all in /usr/share/terminfo.
func (s *sim) terminfoPackaged(dir, name string) (string, bool) {
	from := map[string]string{"xterm-256color": "ncurses-base", "kitty": "ncurses-term", "xterm-kitty": "kitty-terminfo", "xterm-ghostty": "ghostty"}[name]
	switch {
	case dir != "/usr/share/terminfo":
		return "", false
	case s.noBase && (from == "ncurses-base" || from == "ncurses-term" || name == "ghostty"):
		return "", false
	case name == "ghostty" && !s.noGhostty:
		from = "ncurses-term"
	case from == "":
		return "", false
	}
	if from != "ncurses-base" && s.pkgs[from] == "" {
		return "", false
	}
	return "\tam,\n\tcolors#256,\n\tsrc=" + name + s.ncursesRev + ",\n", true
}

// addManagedAgent models an earlier apply, including the private group
// and root's approval record. Unfamiliar accounts still use AddUser.
func (s *sim) addManagedAgent(uid int) {
	s.AddUser("agent", uid)
	s.groups["agent"] = nil
	s.gids["agent"] = uid
	s.AddFile(accountPath("agent"), accountRecord(s.Users["agent"]), 0o600)
}

func (s *sim) userGroups(u string) []string {
	var g []string
	for name, members := range s.groups {
		if name == u || contains(members, u) {
			g = append(g, name)
		}
	}
	sort.Strings(g)
	return g
}

// simMiseLs is what mise 2026.12.14 prints for mise ls --current --json
// TOOL, with the version, tool, source path and installed filled in.
const simMiseLs = `[
  {
    "version": "%s",
    "requested_version": "%s",
    "install_path": "/home/agent/.local/share/mise/installs/%s/%s",
    "source": {
      "type": "mise.toml",
      "path": "%s"
    },
    "installed": %t,
    "active": true
  }
]
`

// miseIgnores reports whether c runs mise without the agent's config.toml.
func miseIgnores(c system.Cmd) bool {
	for _, kv := range c.Env {
		if kv == "MISE_IGNORED_CONFIG_PATHS="+agentMiseConfig {
			return true
		}
	}
	return false
}

// miseConfigBroken stands in for mise failing on a config it cannot
// parse (here, one with a key and no value): the agent's config.toml unless
// c ignores it, and ~/mise.toml unless c runs away from the home directory.
func (s *sim) miseConfigBroken(c system.Cmd) bool {
	if c.User != "agent" {
		return false
	}
	var files []string
	if !miseIgnores(c) {
		files = append(files, agentMiseConfig)
	}
	if c.Dir != "/" {
		files = append(files, agentHomeMiseToml)
	}
	for _, f := range files {
		for _, l := range strings.Split(s.content(f), "\n") {
			if strings.HasSuffix(strings.TrimSpace(l), "=") {
				return true
			}
		}
	}
	return false
}

// miseSelects is the version of tool the agent's mise selects and the file
// it comes from: the agent's config.toml if it pins one, else keelbox's.
func (s *sim) miseSelects(c system.Cmd, tool string) (string, string) {
	if !miseIgnores(c) {
		for _, l := range strings.Split(s.content(agentMiseConfig), "\n") {
			if k, v, ok := strings.Cut(l, " = "); ok && k == tool {
				return strings.Trim(v, `"`), agentMiseConfig
			}
		}
	}
	if tool == "node" {
		return s.m.Node, agentMiseFragment
	}
	return s.m.Pnpm, agentMiseFragment
}

func (s *sim) run(c system.Cmd) (system.Result, error) {
	a := c.Args
	arg := func(i int) string {
		if i < len(a) {
			return a[i]
		}
		return ""
	}
	switch c.Name {
	case "systemd-detect-virt":
		if s.lxc {
			return res("lxc\n")
		}
		if s.container != "" {
			return res(s.container + "\n")
		}
		r := system.Result{Stdout: "none\n", ExitCode: 1}
		return r, &system.ExitError{Cmd: c, Result: r}
	case "unshare":
		if i := slices.Index(a, "sh"); i > 0 { // sshd in a mount namespace of its own (system.SSHDConfig)
			return s.sshd(system.C("sshd", append([]string{"-T"}, a[i+1:]...)...))
		}
		if s.nestingOff && strings.Contains(strings.Join(a, " "), "--mount-proc") {
			r := system.Result{Stderr: "unshare: mount /proc failed: Operation not permitted\n", ExitCode: 1}
			return r, &system.ExitError{Cmd: c, Result: r}
		}
		return res("")
	case "dpkg":
		return res("amd64\n")
	case "nproc":
		return res("4\n")
	case "apparmor_parser":
		return res("")
	case "dpkg-deb":
		// The package apt downloaded: its version, or its files unpacked.
		if arg(0) == "-f" {
			return res(simAppArmorProfiles + "\n")
		}
		if !s.noBwrapInPackage {
			s.AddFile(arg(2)+ubuntuBwrapExtra, simUbuntuBwrapProfile, 0o644)
		}
		return res("")
	case "cat":
		data, err := s.ReadFile(a[len(a)-1])
		if err != nil {
			return failed(c)
		}
		return res(string(data))
	case "bwrap":
		if s.bwrapWorks() {
			return res("")
		}
		r := system.Result{ExitCode: 1, Stderr: "bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted\n"}
		return r, &system.ExitError{Cmd: c, Result: r}
	case "dpkg-query":
		if arg(1) == "-f=${Version}" {
			if v, ok := s.pkgs[arg(2)]; ok {
				return res(v)
			}
			return failed(c)
		}
		var b strings.Builder
		for _, p := range a[2:] {
			if _, ok := s.pkgs[p]; ok {
				fmt.Fprintf(&b, "%s ii \n", p)
			}
		}
		return res(b.String())
	case "apt-get":
		var rest []string
		for i := 0; i < len(a); i++ {
			if a[i] == "-o" {
				i++
				continue
			}
			if !strings.HasPrefix(a[i], "-") {
				rest = append(rest, a[i])
			}
		}
		switch rest[0] {
		case "download":
			s.AddFile(c.Dir+"/"+rest[1]+"_"+simAppArmorProfiles+"_all.deb", "deb", 0o644)
		case "install":
			// What installing them would remove; with --no-remove apt
			// stops there. -s only says what it would do.
			var remv []string
			for _, p := range rest[1:] {
				for _, r := range s.conflicts[p] {
					if _, ok := s.pkgs[r]; ok {
						remv = append(remv, r)
					}
				}
			}
			if len(remv) > 0 && contains(a, "--no-remove") {
				r := system.Result{ExitCode: 100, Stdout: "The following packages will be REMOVED:\n  " + strings.Join(remv, " ") + "\n",
					Stderr: "E: Packages need to be removed but remove is disabled.\n"}
				return r, &system.ExitError{Cmd: c, Result: r}
			}
			if contains(a, "-s") {
				var out strings.Builder
				for _, r := range remv {
					fmt.Fprintf(&out, "Remv %s [1]\n", r)
				}
				for _, p := range rest[1:] {
					fmt.Fprintf(&out, "Inst %s (1 Ubuntu:26.04/resolute [amd64])\n", p)
				}
				return res(out.String())
			}
			for _, r := range remv {
				delete(s.pkgs, r)
			}
			for _, p := range rest[1:] {
				name, ver, _ := strings.Cut(p, "=")
				if ver == "" {
					ver = "1"
				}
				s.pkgs[name] = ver
				switch name {
				case "docker-ce":
					if _, ok := s.groups["docker"]; !ok {
						s.groups["docker"] = nil
					}
					s.units["docker.service"] = true
					if s.units["enabled:"+dockerGuardEarly] {
						s.guardLoaded = true
						for _, marker := range []string{dockerMarker4, dockerMarker6} {
							s.AddFile(marker, "# Managed by keelbox.\n", 0600)
						}
					}
				case "tailscale":
					s.units["tailscaled.service"] = true
				}
			}
		case "remove":
			for _, p := range rest[1:] {
				delete(s.pkgs, p)
			}
		}
		return res("")
	case "apt-cache":
		if arg(0) == "policy" {
			var out strings.Builder
			for _, p := range a[1:] {
				if p == "--" || s.noPackage[p] {
					continue
				}
				inst := "(none)"
				if v, ok := s.pkgs[p]; ok {
					inst = v
				}
				fmt.Fprintf(&out, "%s:\n  Installed: %s\n  Candidate: 1\n  Version table:\n", p, inst)
			}
			return res(out.String())
		}
		return res(" docker-ce | 5:29.9.3-1~ubuntu.26.04~resolute | https://download.docker.com/linux/ubuntu resolute/stable amd64 Packages\n" +
			" docker-ce | 5:28.5.0-1~ubuntu.26.04~resolute | https://download.docker.com/linux/ubuntu resolute/stable amd64 Packages\n")
	case "getent":
		if slices.Equal(a, []string{"group"}) {
			var out strings.Builder
			for name, members := range s.groups {
				fmt.Fprintf(&out, "%s:x:%d:%s\n", name, s.gids[name], strings.Join(members, ","))
			}
			return res(out.String())
		}
		if arg(0) == "hosts" {
			h, _ := s.ReadFile("/etc/hosts")
			for _, l := range strings.Split(string(h), "\n") {
				if contains(strings.Fields(l), arg(1)) {
					return res(l)
				}
			}
			return failed(c)
		}
		if _, ok := s.groups[arg(1)]; ok {
			return res(arg(1))
		}
		return failed(c)
	case "hostnamectl":
		s.AddFile("/etc/hostname", arg(1)+"\n", 0o644)
		return res("")
	case "timedatectl":
		if arg(0) == "show" {
			return res(s.tz + "\n")
		}
		s.tz = arg(1)
		return res("")
	case "locale":
		return res("C\nC.utf8\nPOSIX\n")
	case "update-locale":
		s.AddFile("/etc/default/locale", arg(0)+"\n", 0o644)
		return res("")
	case "swapon":
		if arg(0) == "--show=NAME" {
			return res(strings.Join(s.swap, "\n"))
		}
		s.swap = append(s.swap, arg(0))
		return res("")
	case "fallocate":
		var n int64
		fmt.Sscan(arg(1), &n)
		s.Files[arg(2)] = &system.FakeFile{Size: n, Mode: 0o644, Owner: "root", Group: "root"}
		return res("")
	case "chmod":
		if m, err := strconv.ParseUint(arg(0), 8, 32); err == nil && s.has(arg(1)) {
			s.Files[arg(1)].Mode = fs.FileMode(m)
		}
		return res("")
	case "infocmp": // infocmp -D, or infocmp -A DIR -x -1 NAME
		if strings.Join(a, " ") == "-D" {
			return res("/etc/terminfo\n/root/.terminfo\n/usr/share/terminfo\n")
		}
		if len(a) != 5 || a[0] != "-A" || a[2] != "-x" || a[3] != "-1" {
			return failed(c)
		}
		dir, name := a[1], a[4]
		if dir == TerminfoDir {
			f, ok := s.Files[terminfoFile(name)]
			if !ok || !strings.Contains(string(f.Data), "|") {
				return failed(c) // missing, or not an entry infocmp reads
			}
			return res("#\tReconstructed via infocmp from file: " + terminfoFile(name) + "\n" + string(s.Files[terminfoFile(name)].Data))
		}
		body, ok := s.terminfoPackaged(dir, name)
		if !ok {
			return failed(c)
		}
		return res(name + "|" + name + ",\n" + body)
	case "tic": // an entry's source on stdin, with no use=: tic resolves nothing
		if strings.Join(a, " ") != "-x -o "+TerminfoDir+" -" || strings.Contains(string(c.Stdin), "use=") {
			return failed(c)
		}
		names, body, _ := strings.Cut(string(c.Stdin), "\n")
		name, _, _ := strings.Cut(names, "|")
		if name == "" || !strings.HasSuffix(names, ",") {
			return failed(c)
		}
		f := terminfoFile(name)
		if !s.has(path.Dir(f)) {
			s.Files[path.Dir(f)] = &system.FakeFile{Dir: true, Mode: 0o777 &^ s.umask, Owner: "root", Group: "root"}
		}
		s.Files[f] = &system.FakeFile{Data: []byte(names + "\n" + body), Mode: 0o666 &^ s.umask, Owner: "root", Group: "root"}
		return res("")
	case "tmux":
		switch arg(0) {
		case "show-environment":
			if s.tmuxEnv == nil {
				return failed(c) // no server running
			}
			if v, ok := s.tmuxEnv[arg(2)]; ok {
				return res(arg(2) + "=" + v + "\n")
			}
			return res("-" + arg(2) + "\n")
		case "set-environment":
			if s.tmuxEnv == nil {
				return failed(c)
			}
			if arg(1) == "-gu" {
				delete(s.tmuxEnv, arg(2))
			} else {
				s.tmuxEnv[arg(2)] = arg(3)
			}
		case "show-options":
			if s.tmuxEnv == nil {
				return failed(c)
			}
			return res(s.tmuxEnv[arg(2)])
		case "set-option":
			if s.tmuxEnv == nil {
				return failed(c)
			}
			s.tmuxEnv[arg(2)] = arg(3)
		case "has-session", "list-sessions":
			if s.tmuxEnv == nil {
				return failed(c) // no server running
			}
		}
		return res("")
	case "chown", "sync", "mkswap", "sysctl", "visudo":
		return res("")
	case "rm":
		paths := a[len(a)-1:]
		if i := slices.Index(a, "--"); i >= 0 {
			paths = a[i+1:]
		}
		for _, p := range paths {
			for k := range s.Files {
				if k == p || strings.HasPrefix(k, p+"/") {
					delete(s.Files, k)
				}
			}
		}
		return res("")
	case "mv":
		src, dst := a[len(a)-2], a[len(a)-1]
		if arg(0) == "-Tn" && s.has(dst) {
			return res("")
		}
		if st, _ := s.Stat(dst); st.Exists && st.IsDir && !strings.Contains(arg(0), "f") {
			return failed(c)
		}
		if !s.move(src, dst) {
			return failed(c)
		}
		return res("")
	case "userdel":
		delete(s.Users, arg(0))
		return res("")
	case "useradd":
		name := a[len(a)-1]
		uid := 1000 // the next one free, as useradd picks for a login account
		for _, u := range s.Users {
			if u.UID >= uid {
				uid = u.UID + 1
			}
		}
		if contains(a, "--no-create-home") {
			s.Users[name] = system.User{Name: name, UID: uid, GID: uid, Home: "/nonexistent"}
		} else {
			s.AddUser(name, uid)
		}
		s.groups[name] = nil
		s.gids[name] = uid
		shadow, _ := s.ReadFile("/etc/shadow")
		s.AddFile("/etc/shadow", string(shadow)+name+":!:20000:0:99999:7:::\n", 0o640)
		return res("")
	case "/usr/bin/sudo", "/usr/bin/sudo.ws", "/usr/bin/sudo-rs", "/usr/lib/cargo/bin/sudo":
		user := arg(3)
		if c.User != "" || !slices.Equal(a, []string{"-n", "-l", "-U", user}) || !slices.Contains(c.Env, "LC_ALL=C.UTF-8") {
			return failed(c)
		}
		if _, err := s.LookupUser(user); err != nil {
			return failed(c)
		}
		var rules []string
		for _, p := range s.Paths() {
			if p != "/etc/sudoers" && (path.Dir(p) != "/etc/sudoers.d" || strings.Contains(path.Base(p), ".") || strings.HasSuffix(p, "~")) {
				continue
			}
			for line := range strings.SplitSeq(s.content(p), "\n") {
				who, rule, found := strings.Cut(line, " ALL=")
				if found && (who == user || who == "ALL" || strings.HasPrefix(who, "%") && contains(s.userGroups(user), who[1:])) {
					rules = append(rules, "    "+rule)
				}
			}
		}
		if len(rules) == 0 {
			return res("User " + user + " is not allowed to run sudo on testbox.\n")
		}
		return res("User " + user + " may run the following commands on testbox:\n" + strings.Join(rules, "\n") + "\n")
	case "ps":
		if slices.Equal(a, []string{"-ww", "-u", arg(2), "-o", "cgroup:128,supgid"}) && c.User == "" && slices.Contains(c.Env, "LC_ALL=C.UTF-8") {
			return res(groupRows("-"))
		}
		if arg(1) == "-e" {
			// A container of the system Docker uses the agent's number.
			uid := s.Users["agent"].UID
			out := fmt.Sprintf("1 0 4026531836 0::/init.scope systemd\n77 %d 4026532999 0::/system.slice/docker-1f.scope postgres\n", uid)
			for i, p := range s.agentProcs {
				out += fmt.Sprintf("%d %d 4026531836 0::/user.slice/user-%d.slice/user@%d.service/app.slice/x.service %s\n", 501+i, uid, uid, uid, p)
			}
			return res(out)
		}
		return failed(c)
	case "id":
		if _, err := s.LookupUser(arg(1)); err != nil {
			return failed(c)
		}
		if arg(0) == "-gn" {
			return res(arg(1))
		}
		groups := s.userGroups(arg(1))
		if arg(0) == "-G" {
			for i, name := range groups {
				groups[i] = strconv.Itoa(s.gids[name])
			}
		}
		return res(strings.Join(groups, " "))
	case "usermod":
		if arg(0) == "--lock" {
			shadow, _ := s.ReadFile("/etc/shadow")
			name := a[len(a)-1]
			out := strings.Replace(string(shadow), name+":!:20000:0:99999:7:::", name+":!:20000:0:99999:7::1:", 1)
			s.AddFile("/etc/shadow", out, 0o640)
			return res("")
		}
		s.groups[arg(1)] = append(s.groups[arg(1)], arg(2))
		return res("")
	case "chage":
		if arg(0) == "--expiredate" && arg(1) == "-1" {
			shadow, _ := s.ReadFile("/etc/shadow")
			var lines []string
			for _, l := range strings.Split(strings.TrimSuffix(string(shadow), "\n"), "\n") {
				if f := strings.Split(l, ":"); len(f) >= 8 && f[0] == arg(2) {
					f[7] = ""
					l = strings.Join(f, ":")
				}
				lines = append(lines, l)
			}
			s.AddFile("/etc/shadow", strings.Join(lines, "\n")+"\n", 0o640)
			return res("")
		}
		return failed(c)
	case "gpasswd":
		var keep []string
		for _, m := range s.groups[arg(2)] {
			if m != arg(1) {
				keep = append(keep, m)
			}
		}
		s.groups[arg(2)] = keep
		return res("")
	case "systemctl":
		if arg(0) == "--user" {
			unit := a[len(a)-1]
			switch arg(3) {
			case "set-property":
				// set-property --runtime SLICE MemoryHigh=X
				if s.sliceHigh == nil {
					s.sliceHigh = map[string]string{}
				}
				v := strings.TrimPrefix(a[len(a)-1], "MemoryHigh=")
				s.sliceHigh[a[len(a)-2]] = v
				uid := s.Users["agent"].UID
				s.AddFile(fmt.Sprintf("/run/user/%d/systemd/user.control/%s.d/50-MemoryHigh.conf", uid, a[len(a)-2]), "[Slice]\nMemoryHigh="+v+"\n", 0o644)
				return res("")
			case "daemon-reload":
				if s.managerXDG {
					s.sliceHigh = map[string]string{}
					for _, sl := range agentWorkSlices {
						if f, ok := s.Files[workSliceDropIn(sl)]; ok {
							s.sliceHigh[sl] = strings.TrimSpace(strings.SplitN(string(f.Data), "MemoryHigh=", 2)[1])
						}
					}
				}
				if f, ok := s.Files["/home/agent/"+EnvironmentD]; ok {
					content := strings.ReplaceAll(string(f.Data), "${XDG_RUNTIME_DIR}", fmt.Sprintf("/run/user/%d", s.Users["agent"].UID))
					var merged strings.Builder
					merged.WriteString(content)
					for line := range strings.SplitSeq(s.userEnv+"\n"+s.userEnvByHand, "\n") {
						key, _, ok := strings.Cut(line, "=")
						fromFile := envValue(s.userEnvFile, key) != "" && envValue(s.userEnvByHand, key) == ""
						if ok && !fromFile && envValue(merged.String(), key) == "" {
							merged.WriteString(line + "\n")
						}
					}
					s.userEnv, s.userEnvFile = merged.String(), content
				}
			case "show-environment":
				if s.userEnv == "" {
					return res("PATH=/usr/local/bin:/usr/bin:/bin\n")
				}
				return res(s.userEnv)
			case "disable":
				if contains(a, "--now") {
					s.units["user:"+unit] = false
				}
				delete(s.Files, "/home/agent/.config/systemd/user/default.target.wants/"+unit)
			case "enable":
				s.Files["/home/agent/.config/systemd/user/default.target.wants/"+unit] = &system.FakeFile{Target: "../" + unit, Owner: "agent", Group: "agent"}
				// The Remote Control unit is skipped by its ExecCondition
				// until Claude Code is signed in.
				s.units["user:"+unit] = unit != RemoteControlUnit || s.claudeSignedIn
			case "restart":
				s.units["user:"+unit] = unit != RemoteControlUnit || s.claudeSignedIn && !s.rcUnanswered
			case "show":
				if strings.Contains(c.String(), "-p MemoryHigh") {
					if v, ok := s.sliceHigh[unit]; ok {
						return res(v + "\n")
					}
					return res("infinity\n")
				}
				if unit == RemoteControlUnit && s.rcFlaps && s.claudeSignedIn {
					if s.rcShows++; s.rcShows == 1 {
						return res("ActiveState=active\nSubState=running\nResult=success\nNRestarts=0\n")
					}
					return res("ActiveState=activating\nSubState=auto-restart\nResult=exit-code\nNRestarts=1\n")
				}
				if s.units["user:"+unit] {
					return res("ActiveState=active\nSubState=running\nResult=success\nNRestarts=0\n")
				}
				return res("ActiveState=inactive\nSubState=dead\nResult=exec-condition\nNRestarts=0\n")
			case "is-active":
				if !s.units["user:"+unit] {
					return failed(c)
				}
			}
			return res("")
		}
		unit := a[len(a)-1]
		if strings.HasPrefix(unit, "user@") {
			return res("") // lingering runs every user manager
		}
		switch arg(0) {
		case "daemon-reload":
			s.reloadAgentSlice()
		case "mask", "unmask":
			for _, u := range a[1:] {
				s.units["masked:"+u] = arg(0) == "mask"
			}
		case "is-failed":
			if !s.units["failed:"+unit] {
				return failed(c)
			}
		case "is-enabled":
			if s.units["masked:"+unit] {
				r := system.Result{ExitCode: 1, Stdout: "masked\n"}
				return r, &system.ExitError{Cmd: c, Result: r}
			}
			if !s.units[unit] && !s.units["enabled:"+unit] {
				return failed(c)
			}
			if unit == "ufw.service" {
				return res("enabled\n")
			}
		case "is-active":
			if !s.units[unit] {
				return failed(c)
			}
		case "enable":
			s.units[unit], s.units["enabled:"+unit] = true, true
			if unit == agentNetName && contains(a, "--now") {
				s.nftLoaded = s.content(agentNetRules)
			}
		case "try-restart":
			if unit == localSSHUnit && s.units[unit] {
				s.AddFile(localSSHPath, "", 0o666)
				if strings.Contains(s.content(localSSHDropIn), "SocketMode=0600") {
					s.Files[localSSHPath].Mode = 0o600
				}
			}
		case "start", "restart":
			s.units[unit] = true
			if unit == dockerGuardName {
				s.guardLoaded = true
				if !s.has(dockerBridges) {
					s.AddFile(dockerBridges, "# Managed by keelbox.\n", 0600)
				}
			}
			if unit == agentNetName {
				s.nftLoaded = s.content(agentNetRules)
			}
		case "disable":
			s.units["enabled:"+unit] = false
			if contains(a, "--now") {
				if unit == agentNetName && s.units[unit] {
					s.nftLoaded = ""
				}
				s.units[unit] = false
			}
		case "stop":
			s.units[unit] = false
			if strings.HasSuffix(unit, ".slice") {
				s.agentProcs = nil
			}
		case "show":
			if unit == localSSHUnit {
				active, exists := s.units[unit]
				if !exists {
					return res("LoadState=not-found\nActiveState=inactive\n")
				}
				if active {
					return res("LoadState=loaded\nActiveState=active\n")
				}
				return res("LoadState=loaded\nActiveState=inactive\n")
			}
			if unit == "ssh.socket" || unit == "ssh.service" {
				if s.units[unit] {
					return res("ActiveState=active\nListen=[::]:22 (Stream)\n")
				}
				return res("ActiveState=inactive\n")
			}
			if strings.Contains(c.String(), "-p DropInPaths") {
				return res(strings.Join(s.agentDropIns(), " ") + "\n")
			}
			if unit == agentlimits.Slice(s.Users["agent"].UID) {
				return res(s.showAgentSlice())
			}
			return res("0.0.0.0/0 ::/0\n")
		}
		return res("")
	case "/usr/bin/getent":
		if (c.User == "_apt" || c.User == "daemon") && c.Dir == "/" && arg(0) == "ahosts" {
			return res("192.0.2.8")
		}
		return failed(c)
	case "apt-config":
		return res("")
	case "nft":
		if strings.Join(a, " ") == "delete table inet keelbox_agent" {
			s.nftLoaded = ""
			return res("")
		}
		if arg(0) == "-f" && arg(1) == "-" {
			s.nftLoaded = string(c.Stdin)
			return res("")
		}
		if arg(0) == "-f" {
			s.nftLoaded = s.content(agentNetRules)
			s.rejected = 0
		}
		if arg(0) == "list" {
			if arg(1) == "tables" {
				if s.nftLoaded != "" {
					return res("table inet keelbox_agent\n")
				}
				return res("")
			}
			if s.nftLoaded == "" {
				return failed(c)
			}
			// As nft lists it: without the script's own first lines, and
			// with the counters' values.
			_, table, _ := strings.Cut(s.nftLoaded, "delete table inet keelbox_agent\n")
			table = strings.ReplaceAll(table, "counter ", "counter packets 0 bytes 0 ")
			return res(strings.Replace(table, `packets 0 bytes 0 reject comment "local internet-only probe"`, fmt.Sprintf(`packets %d bytes 0 reject comment "local internet-only probe"`, s.rejected), 1))
		}
		return res("")
	case "/usr/bin/python3":
		if c.User == "agent" && arg(2) == outboundProbe {
			if !s.probeFails {
				s.rejected++
			}
			return res("")
		}
		if c.User != "agent" || arg(2) != rcReposPy {
			return failed(c)
		}
		if s.rcReposExit != 0 {
			r := system.Result{ExitCode: s.rcReposExit}
			return r, &system.ExitError{Cmd: c, Result: r}
		}
		return res(s.rcRepos)
	case "sshd":
		// As after a boot, until ssh.service starts or keelbox makes it.
		if !s.has("/run/sshd") && !s.units["ssh.service"] {
			r := system.Result{ExitCode: 255, Stderr: "Missing privilege separation directory: /run/sshd\n"}
			return r, &system.ExitError{Cmd: c, Result: r}
		}
		if arg(0) == "-T" && arg(1) == "-C" {
			data, _ := s.ReadFile(sshdDropIn)
			out := "allowagentforwarding yes\n"
			if strings.Contains(string(data), "AllowAgentForwarding no") {
				out = "allowagentforwarding no\n"
			}
			_, peer, _ := strings.Cut(arg(2), ",addr=")
			peer, _, _ = strings.Cut(peer, ",")
			ip, _ := netip.ParseAddr(peer)
			lanClient := strings.Contains(s.content(sshdTailnetOnly), " Address *,!10.0.0.0/8") && ip.IsPrivate()
			if s.has(sshdTailnetOnly) && strings.Contains(arg(2), "laddr=") && !strings.Contains(arg(2), "laddr=100.") && !strings.Contains(arg(2), "laddr=127.") && !lanClient {
				out += "denyusers *\n"
			}
			return res(out)
		}
		return s.sshd(c)
	case "ufw":
		return s.runUFW(c)
	case "mktemp":
		s.tmpN++
		d := fmt.Sprintf("/tmp/keelbox.%d", s.tmpN)
		if tmpl := a[len(a)-1]; strings.HasSuffix(tmpl, "XXXXXXXX") {
			d = strings.TrimSuffix(tmpl, "XXXXXXXX") + strconv.Itoa(s.tmpN)
		}
		return res(d + "\n")
	case "curl":
		if strings.Contains(strings.Join(a, " "), "--unix-socket") {
			if s.guestName == "" {
				return failed(c)
			}
			return res("instance-id: 1\nlocal-hostname: " + s.guestName + "\n")
		}
		if arg(0) == "-fsSI" {
			return res("HTTP/2 200\n")
		}
		out, url := a[len(a)-2], a[len(a)-1]
		s.AddFile(out, "URL:"+url, 0o644)
		return res("")
	case "gpg":
		data, err := s.ReadFile(a[len(a)-1])
		if err != nil {
			return failed(c)
		}
		fpr := s.m.Tailscale.GPGFingerprint
		switch {
		case strings.Contains(string(data), "docker"):
			fpr = s.m.Docker.GPGFingerprint
		case strings.Contains(string(data), "cli.github.com"):
			fpr = s.m.GitHubCLI.GPGFingerprint
		}
		return res("pub:-:4096:1:X:::\nfpr:::::::::" + fpr + ":\n")
	case "install":
		src, dst := a[len(a)-2], a[len(a)-1]
		data, _ := s.ReadFile(src)
		s.AddFile(dst, string(data), 0o755)
		return res("")
	case "sha256sum":
		if arg(0) == "--" {
			data, err := s.ReadFile(arg(1))
			if err != nil {
				return failed(c)
			}
			sum := sha256.Sum256(data)
			out := hex.EncodeToString(sum[:])
			return res(out + "  " + arg(1) + "\n")
		}
		if strings.HasSuffix(arg(0), "/opencode.tar.gz") {
			data, _ := s.ReadFile(arg(0))
			arch := "amd64"
			if strings.Contains(string(data), "linux-arm64") {
				arch = "arm64"
			}
			return res(s.m.OpenCode.SHA256[arch] + "  " + arg(0) + "\n")
		}
		if strings.Contains(arg(0), "restic") {
			return res(s.m.Restic.SHA256["amd64"] + "  " + arg(0) + "\n")
		}
		return res(s.m.Mise.SHA256["amd64"] + "  " + arg(0) + "\n")
	case "sha512sum":
		if strings.HasSuffix(arg(0), "/antigravity.tar.gz") {
			data, _ := s.ReadFile(arg(0))
			arch := "amd64"
			if strings.Contains(string(data), "linux-arm/") {
				arch = "arm64"
			}
			return res(s.m.Antigravity.SHA512[arch] + "  " + arg(0) + "\n")
		}
		return res(s.m.Caddy.SHA512["amd64"] + "  " + arg(0) + "\n")
	case "tar":
		// mise and Caddy: tar --no-same-owner -xzf TARBALL -C DIR [caddy]
		if arg(0) != "--no-same-owner" {
			return failed(c)
		}
		if arg(5) == "opencode" || arg(5) == "antigravity" {
			s.Files[arg(4)+"/"+arg(5)] = &system.FakeFile{Data: []byte(arg(5)), Mode: 0o755, Owner: c.User, Group: c.User}
			return res("")
		}
		if arg(5) == "caddy" {
			s.AddFile(arg(4)+"/caddy", "caddy", 0o755)
			return res("")
		}
		s.AddFile(arg(4)+"/mise/bin/mise", "mise", 0o755)
		return res("")
	case "bunzip2":
		s.AddFile(strings.TrimSuffix(arg(0), ".bz2"), "restic", 0o644)
		return res("")
	case previews.CaddyBin:
		if !s.has(previews.CaddyBin) {
			return failed(c)
		}
		return res("v" + s.m.Caddy.Version + " h1:simulated\n")
	case backup.ResticBin, "/bin/bash":
		if c.Name == backup.ResticBin && arg(0) == "version" {
			if !s.has(backup.ResticBin) {
				return failed(c)
			}
			return res("restic " + s.m.Restic.Version + " compiled with go1.25.0 on linux/amd64\n")
		}
		if s.restic != nil {
			return s.restic(c)
		}
		return failed(c)
	case "ss":
		if arg(0) == "-Htunpe" {
			return res(s.connected)
		}
		return res(s.listening)
	case "find":
		if contains(a, "-print0") {
			var names []string
			for p := range s.Files {
				if strings.HasPrefix(p, arg(0)+"/") {
					names = append(names, p)
				}
			}
			return res(strings.Join(names, "\x00"))
		}
		if contains(a, "-perm") {
			var bad []string
			for p, f := range s.Files {
				for _, root := range a[:len(a)-15] {
					if (p == root || strings.HasPrefix(p, root+"/")) && f.Target == "" && (f.Owner != "root" || f.Mode&0o022 != 0) {
						bad = append(bad, p)
					}
				}
			}
			sort.Strings(bad)
			return res(strings.Join(bad, "\n"))
		}
		for p := range s.Files {
			if strings.HasPrefix(p, arg(0)+"/") {
				return res(p + "\n")
			}
		}
		return res("")
	case "systemd-analyze":
		return res("")
	case miseBin:
		if arg(0) == "ls" && s.miseLs != nil {
			return s.miseLs(c)
		}
		if arg(0) != "--version" && s.miseConfigBroken(c) {
			return failed(c)
		}
		switch arg(0) {
		case "ls":
			// mise ls --current --json TOOL, in mise's own shape.
			tool := a[len(a)-1]
			v, src := s.miseSelects(c, tool)
			return res(fmt.Sprintf(simMiseLs, v, v, tool, v, src, s.mise[tool+"@"+v]))
		case "--version":
			if st, _ := s.Stat(miseBin); !st.Exists {
				return failed(c)
			}
			return res(s.m.Mise.Version + " linux-x64 (2026-11-01)\n")
		case "where":
			if !s.mise[arg(1)] {
				return failed(c)
			}
		case "install":
			// Only the versions named: a bare install would follow the
			// agent's own config, which the sim does not model.
			for _, t := range a[1:] {
				if strings.Contains(t, "@") {
					s.mise[t] = true
				}
			}
		}
		return res("")
	case "git":
		if arg(0) == "config" {
			kv := a[1:]
			if len(kv) > 0 && kv[0] == "--global" {
				kv = kv[1:]
			}
			if len(kv) == 2 && kv[0] == "--get" {
				v, ok := s.gitConfig[c.User+" "+kv[1]]
				if !ok {
					return failed(c)
				}
				return res(v + "\n")
			}
			if len(kv) == 2 {
				s.gitConfig[c.User+" "+kv[0]] = kv[1]
				return res("")
			}
			return failed(c)
		}
		switch {
		case arg(0) == "clone":
			s.gitHead[arg(3)] = "upstream-head"
			s.Files[arg(3)+"/.git"] = &system.FakeFile{Dir: true, Mode: 0o755, Owner: c.User, Group: c.User}
		case arg(2) == "rev-parse":
			h, ok := s.gitHead[arg(1)]
			if !ok {
				return failed(c)
			}
			return res(h + "\n")
		case strings.Contains(strings.Join(a, " "), "checkout"):
			s.gitHead[arg(1)] = a[len(a)-1]
		}
		return res("")
	case "journalctl":
		return res("1790000010.000000 box kernel: kb-refused IN= OUT=eth0 DST=10.0.0.2 PROTO=TCP DPT=443 UID=1001\n")
	case "resolvectl":
		if arg(0) == "dnsovertls" {
			return res("Global: no")
		}
		return res(s.netDNS)
	case "ip":
		if arg(0) == "-j" {
			switch arg(1) {
			case "address":
				return res(s.netLinks)
			case "-4":
				return res(firstNonEmptyString(s.netRoutes4, "[]"))
			case "-6":
				return res(firstNonEmptyString(s.netRoutes6, "[]"))
			}
		}
		if arg(1) == "route" && arg(2) == "get" {
			local := append([]string{"127.0.0.1", "::1", "10.0.0.5"}, s.localAddrs...)
			if s.tailscale == "Running" {
				local = append(local, "100.101.102.103", "fd7a:115c:a1e0::1")
			}
			if contains(local, arg(3)) {
				return res("local " + arg(3) + " dev lo table local src " + arg(3) + " uid 0 \\    cache <local> \n")
			}
			return res(arg(3) + " via 10.0.0.1 dev eth0 src 10.0.0.5 uid 0 \\    cache \n")
		}
		if s.tailscale != "Running" && s.tsIface == nil {
			return failed(c)
		}
		addrs := s.tsIface
		if addrs == nil {
			addrs = []string{"100.101.102.103", "fd7a:115c:a1e0::1"}
		}
		var info []string
		for _, a := range addrs {
			info = append(info, `{"local":"`+a+`"}`)
		}
		return res(`[{"ifname":"tailscale0","addr_info":[` + strings.Join(info, ",") + `]}]`)
	case "bash", "sh":
		if c.String() == "sh -s -- remove" && strings.Contains(string(c.Stdin), "-D DOCKER-USER -j KEELBOX-DOCKER") {
			s.guardLoaded = false
			for _, file := range []string{dockerBridges, dockerMarker4, dockerMarker6} {
				delete(s.Files, file)
			}
			return res("")
		}
		if arg(0) == "-s" && arg(1) == "--" && strings.Contains(string(c.Stdin), "os.scandir") {
			return res("T 0\n")
		}
		if arg(1) == tunProbe.Args[1] {
			if s.noTun {
				return failed(c)
			}
			return res("")
		}
		if s.installerFails {
			return failed(c)
		}
		data, _ := s.ReadFile(arg(0))
		u, _ := s.LookupUser(c.User)
		bin := "codex"
		if strings.Contains(string(data), "claude.ai") {
			bin = "claude"
		}
		s.Files[u.Home+"/.local/bin/"+bin] = &system.FakeFile{Target: "versions/" + bin, Owner: c.User, Group: c.User}
		s.Files[u.Home+"/.local/bin/versions/"+bin] = &system.FakeFile{Data: []byte(bin), Mode: 0o755, Owner: c.User, Group: c.User}
		return res("")
	case "loginctl":
		if arg(0) == "disable-linger" || arg(0) == "terminate-user" {
			delete(s.Files, "/var/lib/systemd/linger/"+arg(1))
			return res("")
		}
		s.AddFile("/var/lib/systemd/linger/"+arg(1), "", 0o644)
		return res("")
	case "tailscale":
		if arg(0) == "status" {
			if s.tailscale == "Running" {
				return res(`{"BackendState":"Running","CertDomains":["testbox.tail1234.ts.net"],"Self":{"DNSName":"testbox.tail1234.ts.net.","TailscaleIPs":["100.101.102.103","fd7a:115c:a1e0::1"]}}`)
			}
			return res(`{"BackendState":"` + s.tailscale + `"}`)
		}
		if arg(0) == "cert" {
			s.AddFile(arg(2), "CERT for "+arg(5), 0o644)
			s.AddFile(arg(4), "KEY for "+arg(5), 0o600)
			return res("")
		}
		if arg(0) == "up" {
			s.tailscale = "Running"
		}
		return res("")
	case "test":
		if arg(0) == "-w" && arg(1) == "/var/run/docker.sock" {
			if !contains(s.userGroups(c.User), "docker") {
				return failed(c)
			}
			return res("")
		}
		if arg(0) == "-d" || arg(0) == "-w" || arg(0) == "-x" {
			p := arg(1)
			f := s.Files[p]
			for hops := 0; f != nil && f.Target != "" && hops < 40; hops++ {
				target := f.Target
				if !path.IsAbs(target) {
					target = path.Join(path.Dir(p), target)
				}
				p, f = target, s.Files[target]
			}
			if f == nil || !f.Dir {
				return failed(c)
			}
			mode := f.Mode
			if f.Owner == c.User {
				mode >>= 6
			}
			if arg(0) == "-w" && mode&2 == 0 || arg(0) == "-x" && mode&1 == 0 {
				return failed(c)
			}
		}
		return res("")
	case "docker":
		// The system socket answers docker group members; the rootless one
		// answers its owner once the user unit runs.
		if arg(0) == "-H" {
			if c.User == "" && arg(2) == "network" && arg(3) == "ls" && s.units["docker.service"] {
				return res("")
			}
			if !contains(s.userGroups(c.User), "docker") {
				return failed(c)
			}
			return res("29.9.3\n")
		}
		if _, ok := s.pkgs["docker-ce-rootless-extras"]; !ok || !s.units["user:docker.service"] || !strings.Contains(strings.Join(c.Env, " "), "DOCKER_HOST=unix:///run/user/") {
			return failed(c)
		}
		return res("29.9.3\n")
	case "iptables", "ip6tables":
		if strings.Join(a, " ") == "-w 10 -t nat -S" {
			return res("")
		}
		switch strings.Join(a, " ") {
		case "-w 10 -S FORWARD":
			return res(simForward)
		case "-w 10 -S DOCKER-USER":
			if !s.guardLoaded {
				return res("-N DOCKER-USER\n")
			}
			return res(simDockerUser)
		case "-w 10 -S KEELBOX-DOCKER":
			if !s.guardLoaded {
				return failed(c)
			}
			return res(simDockerGuard)
		}
		return failed(c)
	case "node", "pnpm":
		// The shim runs the version the agent's mise selects.
		v, _ := s.miseSelects(c, c.Name)
		if s.miseConfigBroken(c) || !s.mise[c.Name+"@"+v] {
			return failed(c)
		}
		if c.Name == "node" {
			v = "v" + v
		}
		return res(v + "\n")
	case "gh":
		if _, ok := s.pkgs["gh"]; !ok {
			return failed(c)
		}
		return res("gh version 2.103.3 (2026-10-30)\n")
	case "claude", "codex", "agy", "opencode":
		u, _ := s.LookupUser(c.User)
		c.Name = u.Home + "/.local/bin/" + c.Name
		return s.vendorCommand(c)
	}
	if u, err := s.LookupUser(c.User); err == nil && c.User != "" && (strings.HasPrefix(c.Name, u.Home+"/.local/bin/") || c.Name == u.Home+"/.opencode/bin/opencode" || c.Name == u.Home+agyDir+"/agy") {
		// A vendor-installed CLI, found on the agent's PATH.
		return s.vendorCommand(c)
	}
	return failed(c)
}

func testConfig(t *testing.T, extra string) *config.Config {
	t.Helper()
	y := fmt.Sprintf("version: 1\nbox: testbox\nusers:\n  admin:\n    ssh_authorized_keys: [%q]\n%s", adminKey, extra)
	c, err := config.Parse([]byte(y), "test.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func simEnv(t *testing.T, s *sim, c *config.Config) *engine.Env {
	t.Helper()
	facts, err := engine.GatherFacts(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.CheckPlatform(facts, s.m); err != nil {
		t.Fatal(err)
	}
	// Most tests exercise a complete apply from the owner's computer.
	facts.InvokingUser = c.Users.Admin.Name
	return &engine.Env{X: s, Cfg: c, M: s.m, Facts: facts, SSHConnection: overPublic, AptStale: true, Self: simSelf}
}

func TestFreshPlanSharedDirectoriesAndGroups(t *testing.T) {
	for _, extra := range []string{"", "primer: {enabled: false}\nreports: {enabled: false}\n"} {
		s := newSim(t)
		e := simEnv(t, s, testConfig(t, extra))
		var configDir, stateDir int
		steps := map[string]string{}
		for _, it := range engine.Plan(t.Context(), e, All()) {
			if it.OK {
				continue
			}
			switch it.Step {
			case "primer-dir", "config-dir":
				configDir++
			case "agent-events-dir", "agent-requests-dir":
				stateDir++
			}
			steps[it.Step] = it.Detail
		}
		if configDir != 1 || stateDir != 1 {
			t.Errorf("config directory planned %d times, agent state directory %d times", configDir, stateDir)
		}
		if steps["admin-sudo-group"] != "add admin to group sudo" || steps["agent-not-sudo"] != "" || steps["agent-not-in-docker-group"] != "" {
			t.Errorf("group changes for new accounts: %q, %q, %q", steps["admin-sudo-group"], steps["agent-not-sudo"], steps["agent-not-in-docker-group"])
		}
	}
}

func (s *sim) sshd(c system.Cmd) (system.Result, error) {
	a := c.Args
	arg := func(i int) string {
		if i < len(a) {
			return a[i]
		}
		return ""
	}
	if arg(0) == "-T" && arg(1) == "-C" {
		data, _ := s.ReadFile(sshdDropIn)
		out := "allowagentforwarding yes\n"
		if strings.Contains(string(data), "AllowAgentForwarding no") {
			out = "allowagentforwarding no\n"
		}
		lanClient := strings.Contains(s.content(sshdTailnetOnly), " Address *,!10.0.0.0/8") &&
			(strings.Contains(arg(2), "addr=192.168.") || strings.Contains(arg(2), "addr=10."))
		if s.has(sshdTailnetOnly) && strings.Contains(arg(2), "laddr=") && !strings.Contains(arg(2), "laddr=100.") && !strings.Contains(arg(2), "laddr=127.") && !lanClient {
			out += "denyusers *\n"
		}
		return res(out)
	}
	if arg(0) == "-T" {
		settings := make(map[string]string)
		for _, p := range s.Paths() {
			if path.Dir(p) != "/etc/ssh/sshd_config.d" || !strings.HasSuffix(p, ".conf") {
				continue
			}
			for line := range strings.SplitSeq(s.content(p), "\n") {
				f := strings.Fields(strings.ToLower(strings.ReplaceAll(line, "=", " ")))
				if len(f) < 2 || strings.HasPrefix(f[0], "#") {
					continue
				}
				if f[0] == "match" {
					break
				}
				if f[0] == "challengeresponseauthentication" {
					f[0] = "kbdinteractiveauthentication"
				}
				if settings[f[0]] == "" {
					settings[f[0]] = f[1]
				}
			}
		}
		if settings["port"] == "" {
			settings["port"] = "22"
		}
		if settings["passwordauthentication"] == "" {
			settings["passwordauthentication"] = "yes"
		}
		if settings["permitrootlogin"] == "" {
			settings["permitrootlogin"] = "prohibit-password"
		}
		var out string
		for k, v := range settings {
			out += k + " " + v + "\n"
		}
		return res(out)
	}
	return res("")
}

func (s *sim) runUFW(c system.Cmd) (system.Result, error) {
	a := c.Args
	arg := func(i int) string {
		if i < len(a) {
			return a[i]
		}
		return ""
	}
	if arg(0) == "app" && arg(1) == "info" && arg(2) == "OpenSSH" {
		return res("Port: 22/tcp")
	}
	if arg(0) == "status" {
		if !s.ufw["enable"] {
			return res("Status: inactive\n")
		}
		out := "Status: active\nDefault: deny (incoming), allow (outgoing), deny (routed)\n\nTo Action From\n"
		if s.ufw["allow in"] {
			out = strings.Replace(out, "deny (incoming)", "allow (incoming)", 1)
		}
		if s.ufw["ssh"] {
			out += "22/tcp                     ALLOW IN    Anywhere                   # keelbox ssh\n"
		}
		if s.ufw["tailscale0"] {
			out += "Anywhere on tailscale0     ALLOW IN    Anywhere                   # keelbox tailnet\n"
		}
		return res(out)
	}
	if arg(0) == "show" && arg(1) == "added" {
		out := "Added user rules (see 'ufw status' for running firewall):\n"
		if s.ufw["tailscale0"] {
			out += "ufw allow in on tailscale0 comment 'keelbox tailnet'\n"
		}
		if s.ufw["ssh"] {
			out += "ufw allow 22/tcp comment 'keelbox ssh'\n"
		}
		if !s.ufw["ssh"] && !s.ufw["tailscale0"] && len(s.ufwAdded) == 0 {
			out += "(None)\n"
		}
		for _, r := range s.ufwAdded {
			out += r + "\n"
		}
		return res(out)
	}
	switch {
	case arg(0) == "allow" && arg(1) == "from":
		rule := "ufw " + strings.Join(a[:len(a)-2], " ") + " comment '" + a[len(a)-1] + "'"
		s.ufwAdded = append(s.ufwAdded, rule)
	case arg(0) == "delete" && arg(2) == "from":
		prefix := "ufw " + strings.Join(a[1:], " ") + " comment "
		var keep []string
		for _, r := range s.ufwAdded {
			if !strings.HasPrefix(r, prefix) {
				keep = append(keep, r)
			}
		}
		s.ufwAdded = keep
	case arg(0) == "--force":
		s.ufw["enable"] = true
	case arg(0) == "allow" && arg(1) == "22/tcp":
		s.ufw["ssh"] = true
	case arg(0) == "allow" && strings.HasSuffix(arg(1), "/tcp"):
		s.ufwAdded = append(s.ufwAdded, "ufw allow "+arg(1)+" comment 'keelbox ssh'")
	case arg(0) == "delete" && arg(2) != "22/tcp":
		s.ufwAdded = slices.DeleteFunc(s.ufwAdded, func(l string) bool { return l == "ufw allow "+arg(2)+" comment 'keelbox ssh'" })
	case arg(0) == "allow" && arg(3) == "tailscale0":
		s.ufw["tailscale0"] = true
	case arg(0) == "delete":
		s.ufw["ssh"] = false
	}
	return res("")
}
