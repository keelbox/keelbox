package modules

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/notify"
)

// explain says what the lists of files do not: what stops working, which
// secrets stay and what the network can still reach.
func (p *RemovalPlan) explain(ctx context.Context, e *engine.Env) {
	going := map[string]bool{}
	for _, f := range p.files {
		going[f.path] = true
	}
	if p.removeGuard {
		p.network = append(p.network, "The system Docker guard stops. Published ports can become reachable past UFW immediately, without a Docker restart. Check sudo docker ps and close unwanted ports before confirming.")
	}
	if n := len(p.Remaining); n > 0 {
		p.check = append(p.check, fmt.Sprintf("keelbox cannot verify %d of its own files here. An older keelbox wrote them, or they were edited. Check each file and save any edits you want to keep. Delete the files you no longer need, then run keelbox uninstall %s again.", n, p.box))
	}
	before, readable := readBefore(e.X)
	if !readable {
		p.check = append(p.check, BeforePath+" is damaged, so keelbox cannot tell what this machine was like before it.")
	}
	if ours, known := ourSleepMasks(e); going[LogindDropIn] && len(ours) > 0 {
		if known {
			p.unmask = ours
		} else {
			p.left = append(p.left, "Sleep masks. There is no record of which targets you masked before setup.")
		}
	}
	name := p.agent.Name
	if uid, ok := before.Created[name]; p.options.RemoveAgent && p.agent.UID >= 0 && (!ok || uid != p.agent.UID) {
		p.check = append(p.check, "keelbox has no record of creating the account "+name+". It may be yours from before keelbox.")
	}
	if home := "/home/" + name; p.agent.UID < 0 {
		if st, err := e.X.Stat(home); err == nil && st.Exists {
			p.left = append(p.left, home+" (its account is gone). To delete it, run sudo rm -rf --one-file-system "+home)
		}
	}

	for _, s := range []struct{ file, what string }{
		{unitDir + "keelbox-backup.timer", "Scheduled backups. Snapshots made so far stay in the repository."},
		{unitDir + "keelbox-watch.timer", "Status snapshots and network rule refreshes."},
		{unitDir + "keelbox-doctor.timer", "Scheduled health checks."},
		{unitDir + "keelbox-install.path", "Automatic handling of package requests."},
		{unitDir + "keelbox-previews.timer", "Scheduled preview updates."},
		{e.AgentUser().Home + "/.config/systemd/user/" + RemoteControlUnit, "Claude Code Remote Control. Its sessions end."},
	} {
		if going[s.file] {
			p.stops = append(p.stops, s.what)
		}
	}
	for _, user := range CloudUsers(e) {
		if locked, err := shadowLocked(e, user); err == nil && locked {
			p.left = append(p.left, fmt.Sprintf("The image's default account %s stays locked. To restore access, run sudo usermod --unlock %s && sudo chage -E -1 %s", user, user, user))
		}
	}
	p.explainSoftware(ctx, e, going)
	for _, f := range p.files {
		if p.options.RemoveAgent {
			break
		}
		if f.path == p.agent.Home+"/.config/systemd/user/"+tmuxService {
			p.stops = append(p.stops, fmt.Sprintf("Starting tmux of %s at boot. A session that is open now stays until this machine restarts.", name))
		}
		if f.path == p.agent.Home+"/.bashrc" && strings.Contains(f.part, "(path block)") {
			vars := `PATH="$HOME/.local/bin:$PATH"`
			if e.Cfg.Node() {
				vars = `PATH="$HOME/.local/share/mise/shims:$HOME/.local/bin:$HOME/.local/share/pnpm:$PATH" PNPM_HOME="$HOME/.local/share/pnpm"`
			}
			if e.Cfg.Docker() {
				vars = "DOCKER_HOST=unix:///run/user/$UID/docker.sock " + vars
			}
			p.stops = append(p.stops, fmt.Sprintf("The shell path settings for %s. To keep them, put this line at the top of %s afterwards. `export %s`", name, f.path, vars))
		}
		if f.path != p.agent.Home+"/.ssh/authorized_keys" || keyLines(f.before) == keyLines(f.after) {
			continue
		}
		with := ""
		if keyLines(f.after) > 0 {
			with = " with the keys keelbox put there"
		}
		p.stops = append(p.stops, fmt.Sprintf("SSH login as %s%s. Use ssh to log in as %s, then run sudo -iu %s.", name, with, p.options.Login, name))
	}
	p.listCredentials(e)
	p.explainNetwork(ctx, e, before, going)
}

func (p *RemovalPlan) explainSoftware(ctx context.Context, e *engine.Env, going map[string]bool) {
	c, home := e.Cfg, p.agent.Home
	if c.DevTools() {
		p.left = append(p.left, "The development packages from runtime.dev_tools.")
	}
	var vendors []string
	// Turning off Docker stops managing it. Both daemons and their
	// data may still be here, even if neither is running.
	pkgs, _ := engine.InstalledPackages(ctx, e, []string{"docker-ce", "docker.io"})
	data, _ := e.X.Stat("/var/lib/docker")
	socket, _ := e.X.Stat("/run/docker.sock")
	if pkgs["docker-ce"] || pkgs["docker.io"] || data.Exists || socket.Exists {
		p.left = append(p.left, "System Docker and its data.")
	}
	if !p.options.RemoveHome && p.agent.UID >= 0 {
		fs := e.FS(p.agent.Name)
		data, _ := fs.Stat(home + "/.local/share/docker")
		unit, _ := fs.Stat(home + "/.config/systemd/user/docker.service")
		if data.Exists || unit.Exists {
			p.left = append(p.left, "The agent's rootless Docker data.")
		}
	}
	if c.Docker() {
		vendors = append(vendors, "Docker")
	}
	if c.Tailscale() {
		vendors = append(vendors, "Tailscale")
		p.left = append(p.left, "Tailscale and its machine registration.")
	}
	if c.GH() {
		vendors = append(vendors, "the GitHub CLI")
	}
	if going[uuLocalFile] && c.UnattendedUpgrades() && len(vendors) != 0 {
		names := vendors[0]
		if len(vendors) > 1 {
			names = strings.Join(vendors[:len(vendors)-1], ", ") + " and " + vendors[len(vendors)-1]
		}
		p.stops = append(p.stops, "Automatic updates of "+names+" through keelbox's apt policy. Ubuntu's own updates follow your other files in /etc/apt/apt.conf.d.")
	}
	if going[unitDir+"keelbox-watch.timer"] {
		if c.Watchdog() {
			p.stops = append(p.stops, "The session watchdog.")
		}
		if len(c.Notify.Channels) > 0 {
			p.stops = append(p.stops, "Alerts.")
		}
	}
	for _, path := range []string{ghKeyring, ghSources, dockerKeyring, dockerSources, tailscaleKeyring, tailscaleSources, logbook.Path, backup.StatusPath, PublicSSHStatusPath} {
		if st, err := e.X.Stat(path); err == nil && st.Exists {
			p.left = append(p.left, path)
		}
	}
	if p.options.RemoveHome || p.agent.UID < 0 {
		return
	}
	if going[home+agyLauncherPath] {
		p.stops = append(p.stops, "The Antigravity launcher and its permission settings. The vendor binary stays at "+home+agyDir+"/agy.")
	}
	if going[home+openCodePluginPath] {
		p.stops = append(p.stops, "The OpenCode plugin. Restart OpenCode to unload it.")
	}
	fs := e.FS(p.agent.Name)
	for _, rel := range []string{"/.local/bin/claude", "/.local/bin/codex", agyDir + "/agy", "/.opencode/bin/opencode", "/.local/bin/opencode", "/.claude/skills", "/.agents/skills", "/.codex/skills", "/.claude/settings.json", "/.claude.json", "/.codex/config.toml", "/.claude/commands", "/.claude/agents", "/.codex/prompts", "/.codex/agents"} {
		if st, err := fs.Stat(home + rel); err == nil && st.Exists {
			p.left = append(p.left, home+rel)
		}
	}
	p.left = append(p.left, "Personal settings, including settings blocks, *.keelbox-*.bak backups and copied skills.")
}

func keyLines(b []byte) (n int) {
	for l := range strings.Lines(string(b)) {
		if hasKey(l) {
			n++
		}
	}
	return n
}

func (p *RemovalPlan) listCredentials(e *engine.Env) {
	for _, dir := range []string{"/etc/keelbox/backup", notify.SecretDir} {
		names, _ := e.X.ReadDir(dir)
		for _, n := range names {
			p.credentials = append(p.credentials, dir+"/"+n)
		}
	}
	if e.Cfg.Tailscale() {
		p.credentials = append(p.credentials, "/var/lib/tailscale (this machine's Tailscale sign-in)")
	}
	if p.agent.UID < 0 || p.options.RemoveHome {
		return
	}
	for _, f := range []string{".claude/.credentials.json", ".codex/auth.json", ".local/share/opencode/auth.json", ".gemini/antigravity-cli", ".config/gh/hosts.yml", ".docker/config.json", ".git-credentials", ".ssh/id_ed25519"} {
		f = p.agent.Home + "/" + f
		if st, err := e.FS(p.agent.Name).Stat(f); err == nil && st.Exists {
			p.credentials = append(p.credentials, f)
		}
	}
}

// Uninstall changes no UFW rule and never turns UFW off: while it refuses
// what no rule allows, the owner's services need the rules keelbox added.
func (p *RemovalPlan) explainNetwork(ctx context.Context, e *engine.Env, before beforeRecord, going map[string]bool) {
	say := func(format string, a ...any) { p.network = append(p.network, fmt.Sprintf(format, a...)) }
	s, ufwErr := readUFW(ctx, e)
	unreadable := s.unreadable || ufwErr != nil
	ports, err := sshPorts(ctx, e)
	if err != nil {
		p.check = append(p.check, "The SSH ports are unknown. Check sudo sshd -T and sudo systemctl show -p Listen -p ActiveState ssh.socket.")
	}
	if going[sshdTailnetOnly] {
		p.explainOpening(e, unreadable, s, ports, say)
	}
	switch {
	case unreadable:
		say("keelbox could not read UFW. Check it with sudo ufw status verbose. Uninstall does not change it.")
	case !s.active:
		say("UFW is off and stays off, so its rules block nothing.")
	default:
		p.explainUFW(e, s, ports, say)
		switch {
		case before.UFWActive == nil:
			say("keelbox has no record of whether UFW was on before it.")
		case !*before.UFWActive:
			say("keelbox turned UFW on. To turn it off again and open every listening port to the network, run sudo ufw disable")
		}
	}
	if going[localSSHDropIn] {
		say("Removing the local SSH socket restriction can let other accounts connect with ssh .host.")
	}
	if going[agentNetUnit] || going[agentNetRules] {
		say("Removing the nftables table inet keelbox_agent lifts the limits on local SSH, link-local and metadata connections for all accounts.")
		if e.Cfg.Host.Firewall.Outbound == config.InternetOnly {
			say("The internet-only rules and their exceptions go. Private networks become reachable, including through forwarded traffic.")
		}
	}
}

// Follow the same expanded inbound rules as apply. A refusal on just one
// interface leaves the others open. An unknown rule cannot prove access.
type sshAdmission struct {
	public, some, denied, unknown bool
}

func admission(rules []inventory.Inbound, port int) sshAdmission {
	var a sshAdmission
	for _, r := range rules {
		if r.Interface == "tailscale0" || localInterface(r.Interface) || !r.TCP(port) {
			continue
		}
		if r.Unknown {
			a.unknown = true
			continue
		}
		any := anyAddr(r.From) && anyAddr(r.To) && (r.SourcePort == "any" || r.SourcePort == "")
		if r.Action == "allow" || r.Action == "limit" {
			a.some = true
			a.public = a.public || any
		} else if any && r.Interface == "" {
			a.denied = true
			break
		}
	}
	return a
}

func (p *RemovalPlan) explainUFW(e *engine.Env, s ufwState, ports []int, say func(string, ...any)) {
	if s.denyIn {
		say("UFW stays on. Its inbound policy admits what the rules allow. Everything else stays closed.")
	} else {
		say("UFW stays on and lets incoming connections in by default, except where a rule denies them.")
	}
	for line := range strings.Lines(s.added) {
		if r, ok := strings.CutPrefix(strings.TrimSpace(line), "ufw "); ok {
			body, comment, _ := strings.Cut(r, " comment ")
			if strings.HasPrefix(comment, "'keelbox ") {
				body += " comment " + comment
			}
			say("  %s", body)
		}
	}
	for _, port := range ports {
		a := admission(s.rules, port)
		if a.unknown {
			say("Check which rules admit SSH on port %d with sudo ufw status verbose.", port)
			continue
		}
		if a.public || !s.denyIn && !a.denied {
			continue
		}
		say("No rule opens SSH (port %d) to every network.", port)
		if a.denied {
			say("A rule blocks wider access. Review its position with sudo ufw status numbered before changing SSH.")
			continue
		}
		if e.Cfg.Tailscale() && s.tailnet {
			way := "Tailscale is then the only way in over SSH"
			if a.some {
				way = "Tailscale and the networks listed above are then the only ways in over SSH"
			}
			say("%s. Before you remove Tailscale or sign it out, test a second route.", way)
		}
		say("To admit one computer, replace ADDRESS in %s. To allow every source instead, run sudo ufw allow %d/tcp.", allowClient("ADDRESS", port), port)
	}
}

// sshdOwnClosed is where the plan has the owner keep the closed setting.
const sshdOwnClosed = "/etc/ssh/sshd_config.d/02-tailnet-only.conf"

func (p *RemovalPlan) explainOpening(e *engine.Env, unreadable bool, s ufwState, ports []int, say func(string, ...any)) {
	if st, err := e.X.Stat(sshdOwnClosed); err != nil || st.Exists {
		if data, _ := rootRecord(e, sshdOwnClosed); data == sshdTailnetOnlyConfig || data == sshdTailnetLANConfig {
			say("%s still refuses SSH logins as before. To lift that restriction, run sudo rm %s && sudo sshd -t && sudo systemctl reload ssh", sshdOwnClosed, sshdOwnClosed)
		} else {
			say("Removing %s can open SSH. Check the existing file with sudo cat %s before confirming.", sshdTailnetOnly, sshdOwnClosed)
		}
		return
	}
	var open []string
	for _, port := range ports {
		a := admission(s.rules, port)
		if unreadable || !s.active || a.public || a.unknown || !s.denyIn && !a.denied {
			open = append(open, strconv.Itoa(port))
		}
		unreadable = unreadable || a.unknown
	}
	if len(open) == 0 && len(ports) > 0 {
		return
	}
	verb, where := "opens", " (port "+strings.Join(open, ", ")+")"
	if unreadable || len(ports) == 0 {
		verb = "can open"
	}
	if len(ports) == 0 {
		where = ""
	}
	say("SSH %s to every network%s. keelbox's sshd setting closed it, and that setting goes. To keep it closed, run sudo cp %s %s before you confirm.", verb, where, sshdTailnetOnly, sshdOwnClosed)
}
