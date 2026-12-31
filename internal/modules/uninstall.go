package modules

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/agentcli"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/installs"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/system"
)

// Uninstall uses the applied config, never account names or paths supplied
// by the laptop. The caller holds the apply lock through confirmation.
type UninstallOptions struct {
	Login                   string
	RemoveAgent, RemoveHome bool
}

type phase int

const (
	triggers phase = iota
	unitFiles
	settings
	network
	guard
	access
	keep
)

// The table also covers earlier applies with different options. No glob or
// directory walk can turn another file into an uninstall target.
func removalRules(e *engine.Env) map[string]phase {
	u := e.AgentUser()
	rules := map[string]phase{
		needrestartPath: settings, sysctlFile: settings, uuLocalFile: settings, uuPeriodic: settings, LogindDropIn: settings,
		agentSudoers: access, CloudInitKeepFile: settings, bwrapProfilePath: settings,
		loginsDropIn: settings, PaneOOMFile: settings, unitDir + conversationsDrop: settings,
		dockerPin: settings, PrimerPath: settings, claudeSettingsFile: settings, claudeHooksFile: settings, CodexRequirements: settings,
		agentNetUnit: network, agentNetRules: network, outsideAddrsPath: network, localSSHDropIn: network,
		dockerGuardUnit: guard, unitDir + dockerGuardEarly: guard, dockerGuardScript: guard,
		dockerBridges: guard, dockerMarker4: guard, dockerMarker6: guard,
		sshdDropIn: access, sshdTailnetOnly: access, adminSudoers: access,
		accountPath("admin"): keep, accountPath("agent"): keep,
		dockerSources: keep, ghSources: keep, tailscaleSources: keep, ConfigPath: keep, installs.ModePath: keep,
		BinaryPath: settings,
	}
	for _, p := range agentOOMDropIns {
		rules[p] = settings
	}
	for _, s := range agentWorkSlices {
		rules[workSliceDropIn(s)] = settings
	}
	for _, unit := range []string{"watch", "backup", "doctor", "previews", "events", "install", "boot", "conversations", "preview-caddy"} {
		rules[unitDir+"keelbox-"+unit+".service"] = unitFiles
	}
	for _, unit := range []string{"watch.timer", "backup.timer", "doctor.timer", "previews.timer", "previews.path", "events.path", "install.path"} {
		rules[unitDir+"keelbox-"+unit] = triggers
	}
	if u.UID >= 0 {
		rules[fmt.Sprintf(agentSliceDropIn, u.UID)] = settings
		rules[fmt.Sprintf(managerDropIn, u.UID)] = settings
		for _, p := range []string{EnvironmentD, ".config/mise/conf.d/keelbox.toml", ".config/tmux/keelbox.conf", ".config/tmux/keelbox-restore"} {
			rules[u.Home+"/"+p] = settings
		}
		for _, unit := range []string{tmuxService, RemoteControlUnit} {
			rules[u.Home+"/.config/systemd/user/"+unit] = unitFiles
		}
		rules[u.Home+"/.config/systemd/user/docker.service"] = keep
		rules[u.Home+agyLauncherPath] = settings
		rules[u.Home+openCodePluginPath] = settings
		rules[u.Home+agyHooksPath] = keep // shared JSON, only the exact entry may go
	}
	return rules
}

type removal struct {
	path, owner string
	phase       phase
	before      []byte
	info        system.FileInfo
	edit        bool // write after, otherwise remove the file
	after       []byte
	part        string
	stopOnly    bool // an edited unit: stop and disable it, keep its file
}

// RemovalPlan is what uninstall does and says. Remaining lists the units,
// hooks and binary that stay because keelbox cannot verify them.
type RemovalPlan struct {
	Remaining []string

	options UninstallOptions
	box     string
	files   []removal
	agent   system.User
	left    []string
	// What the owner reads before confirming.
	check, stops, credentials, network []string
	unmask                             []string
	removeGuard                        bool
}

func (p *RemovalPlan) String() string {
	var remove []string
	stops := slices.Clone(p.stops)
	for _, f := range p.files {
		switch {
		case f.stopOnly:
			stops = append(stops, path.Base(f.path)+", which was edited or is unverified. Its file stays.")
			continue
		case f.path == LogindDropIn && len(p.unmask) > 0:
			remove = append(remove, "The masks on "+strings.Join(p.unmask, ", ")+".")
		}
		remove = append(remove, f.path+f.part)
	}
	left := slices.Clone(p.left)
	left = append(left, "The admin account, packages, repositories, shared settings and box records.")
	switch {
	case p.agent.UID < 0:
	case !p.options.RemoveAgent:
		left = append(left, "The agent account, home and projects.")
	default:
		stops = append(stops, "Every session, service and container of "+p.agent.Name+".")
		remove = append(remove, "Last of all, the account "+p.agent.Name+".")
		if p.options.RemoveHome {
			remove = append(remove, p.agent.Home+" including projects, sign-ins and all other data.")
		} else {
			left = append(left, fmt.Sprintf("%s including projects. Its files will belong to user ID %d with no account. A later account given that ID would own them.", p.agent.Home, p.agent.UID))
		}
	}
	var b strings.Builder
	for _, group := range []struct {
		name  string
		items []string
	}{{"Check first", p.check}, {"Stop", stops}, {"Remove", remove}, {"Leave", left}, {"Credentials that stay", p.credentials}, {"Network access afterwards", p.network}} {
		if len(group.items) == 0 {
			continue
		}
		fmt.Fprintln(&b, group.name)
		for _, item := range group.items {
			fmt.Fprintln(&b, "  "+item)
		}
	}
	fmt.Fprintln(&b, "Keep a second sudo login open. Removing the SSH settings can allow password login again.")
	return b.String()
}

// Compare older installs against the module's own rendered bytes. Files
// computed inside Apply have a receipt on newer boxes.
func renderedFiles(ctx context.Context, e *engine.Env) (map[string][]byte, []engine.Block) {
	files := map[string][]byte{sshdTailnetOnly: []byte(sshdClosedConfig(e.Cfg))}
	if e.Self != "" && e.Self != BinaryPath {
		if b, err := e.X.ReadFile(e.Self); err == nil {
			files[BinaryPath] = b
		}
	}
	blocks := renderModuleFiles(e, files, false)
	if addrs, err := readOutsideAddrs(e.X); err == nil {
		files[outsideAddrsPath] = []byte(renderOutsideAddrs(addrs))
	}
	u := e.AgentUser()
	if u.UID >= 0 {
		files[fmt.Sprintf(managerDropIn, u.UID)] = []byte(managerConfig)
		if limits, on := e.Cfg.AgentLimits(); on {
			if n, err := cpuCount(ctx, e); err == nil {
				mem := forLimits(e, system.ReadMemory(ctx, e.X))
				files[fmt.Sprintf(agentSliceDropIn, u.UID)] = []byte(agentSliceConfig(limits, n, mem))
			}
		}
		if rules, _, err := desiredNet(ctx, e, u.Name); err == nil {
			files[agentNetRules] = []byte(rules)
		}
	}
	return files, blocks
}

func renderModuleFiles(e *engine.Env, files map[string][]byte, all bool) []engine.Block {
	var blocks []engine.Block
	for _, m := range All() {
		if !all && !m.Enabled(e.Cfg) {
			continue
		}
		for _, s := range m.Steps(e) {
			if s.File != nil && len(s.File.Content) > 0 {
				files[s.File.Path] = s.File.Content
			}
			if s.Block != nil {
				blocks = append(blocks, *s.Block)
			}
		}
	}
	return blocks
}

// Older boxes have no receipts for features disabled before the upgrade.
// Render their default files too, without running a step or changing the
// applied config. A custom schedule or other edit must still match exactly.
func legacyFiles(e *engine.Env) map[string][]byte {
	env, c := *e, *e.Cfg
	env.Cfg = &c
	c.Host.UnattendedUpgrades, c.Host.Firewall.Enabled = nil, nil
	c.Runtime.Docker, c.Runtime.Node, c.Runtime.GH, c.Runtime.DevTools = nil, nil, nil, nil
	c.Sessions.Tmux, c.Sessions.Recovery, c.Sessions.StartOnBoot, c.Sessions.Welcome = nil, nil, nil, nil
	c.Sessions.Watchdog = nil
	c.Sessions.RemoteControl.Enabled = new(true)
	c.Access.Tailscale.Enabled, c.Previews.Enabled, c.Primer.Enabled, c.Reports.Enabled = nil, nil, nil, nil
	c.Agents = agentcli.IDs()
	if c.Backup.Schedule == "" {
		c.Backup.Schedule = "daily" // The 0.7.0 timer default.
	}
	files := make(map[string][]byte)
	renderModuleFiles(&env, files, true)
	return files
}

// PlanRemoval only reads the machine.
func PlanRemoval(ctx context.Context, e *engine.Env, o UninstallOptions) (*RemovalPlan, error) {
	u := e.AgentUser()
	if o.Login == "" || o.Login == u.Name || o.RemoveHome && !o.RemoveAgent || o.RemoveAgent && u.UID >= 0 && (u.UID < 1000 || u.UID == e.AdminUser().UID || u.Home != "/home/"+u.Name) {
		return nil, fmt.Errorf("cannot confirm a separate agent account. Inspect it with getent passwd %s", u.Name)
	}
	for role, user := range map[string]system.User{"admin": e.AdminUser(), "agent": u} {
		if _, present := readAccountRecord(e, role); present && user.UID >= 0 && !managedAccount(e, role, user) {
			return nil, fmt.Errorf("the %s account no longer matches %s. Check getent passwd %s and run keelbox up %s to review the account", role, accountPath(role), user.Name, e.Cfg.Box)
		}
	}
	p := &RemovalPlan{options: o, agent: u, box: e.Cfg.Box}
	rules := removalRules(e)
	want, blocks := renderedFiles(ctx, e)
	var legacy map[string][]byte
	if o.Login == e.Cfg.Users.Admin.Name {
		rules[adminSudoers] = keep
	}
	hooks := false
	if u.UID >= 0 && !o.RemoveHome {
		var err error
		hooks, err = p.antigravityHook(e)
		if err != nil {
			return nil, err
		}
	}
	// Offer an upgrade only when every unverified unit, hook and binary
	// is still managed. An apply cannot fix a disabled feature or a
	// personal hook, and we never suggest overwriting a known edit.
	canUpdate := !hooks
	for _, file := range slices.Sorted(maps.Keys(rules)) {
		phase, owner := rules[file], "root"
		if strings.HasPrefix(file, u.Home+"/") {
			owner = u.Name
		}
		if o.RemoveHome && owner == u.Name && phase != unitFiles {
			continue
		}
		saved, found, err := engine.ReadOriginal(e.X, file)
		damaged := errors.Is(err, engine.ErrDamagedRecord)
		if err != nil && !damaged {
			return nil, err
		}
		if phase == keep {
			if file == accountPath("admin") || file == accountPath("agent") {
				if st, err := e.X.Stat(file); err == nil && st.Exists {
					p.left = append(p.left, file+" (account approval record)")
				}
			}
			if saved.Saved {
				p.left = append(p.left, fmt.Sprintf(`Your own %s from before keelbox. To read it, run sudo cat %s | python3 -c 'import base64,json,sys; sys.stdout.buffer.write(base64.b64decode(json.load(sys.stdin)["Data"]))'`, file, engine.OriginalPath(file)))
			}
			continue
		}
		f, err := readRemoval(e, file, owner, phase)
		if err != nil {
			return nil, err
		}
		if !f.info.Exists {
			continue
		}
		if phase == guard {
			p.removeGuard = true
		}
		if guardState(file) {
			if !validGuardState(f) {
				return nil, p.unverifiedGuardState(file)
			}
			p.files = append(p.files, f)
			continue
		}
		content, rendered := want[file]
		exact := rendered && bytes.Equal(f.before, content)
		if file == sshdDropIn && bytes.Equal(f.before, initialSSHFile(u.Name).Content) {
			exact = true // Both SSH steps write the same path.
		}
		if found {
			exact = sha256.Sum256(f.before) == saved.Installed && f.info.Mode == saved.InstalledMode && f.info.Group == saved.InstalledGroup
		} else if !exact && f.info.IsRegular {
			if legacy == nil {
				legacy = legacyFiles(e)
			}
			content, rendered = legacy[file]
			exact = rendered && bytes.Equal(f.before, content)
			if file == unitDir+ConversationsUnit && !exact {
				// Only the description of the panes changed after 0.7.0.
				old := strings.Replace(conversationsUnit, "running a recognised agent CLI", "where Claude Code or Codex runs", 1)
				exact = bytes.Equal(f.before, []byte(old))
			}
			if !exact && phase == guard {
				exact = legacyGuardFile(e, f)
			}
		}
		if f.info.IsRegular && f.info.Owner == owner && exact {
			p.files = append(p.files, f)
			continue
		}
		why := " (edited or unverified)"
		if damaged {
			why = " (unverified, its record " + engine.OriginalPath(file) + " is damaged)"
		}
		p.left = append(p.left, file+why)
		callsKeelbox := (file == claudeHooksFile || file == CodexRequirements || file == u.Home+openCodePluginPath) && (f.info.IsSymlink || bytes.Contains(f.before, []byte(BinaryPath)))
		hooks = hooks || callsKeelbox
		if isUnit(file) {
			if f.info.IsRegular {
				f.stopOnly = true
				p.files = append(p.files, f)
			}
		} else if !callsKeelbox && file != BinaryPath {
			continue
		}
		p.Remaining = append(p.Remaining, file)
		if found || damaged || want[file] == nil || phase == guard || !f.info.IsRegular || f.info.Owner != owner || file == CodexRequirements && !codexOurs(f.before) {
			canUpdate = false
		}
	}
	if hooks {
		// A hook without its binary fails on every turn of the agent.
		if i := slices.IndexFunc(p.files, func(f removal) bool { return f.path == BinaryPath }); i >= 0 {
			p.files = slices.Delete(p.files, i, i+1)
			p.left = append(p.left, BinaryPath+" (the hooks that stay call it)")
			p.Remaining = append(p.Remaining, BinaryPath)
		}
	}
	if o.Login == e.Cfg.Users.Admin.Name {
		p.left = append(p.left, adminSudoers+" and the admin key block keep this login working.")
	}
	for _, b := range blocks {
		if b.Owner == o.Login || b.Owner == u.Name && (u.UID < 0 || o.RemoveHome) {
			continue
		}
		if err := p.shared(e, b, ""); err != nil {
			return nil, err
		}
	}
	if u.UID >= 0 && !o.RemoveHome {
		for file, line := range map[string]string{"/.tmux.conf": "source-file -q " + u.Home + "/.config/tmux/keelbox.conf", "/.claude/CLAUDE.md": "@" + PrimerPath} {
			if err := p.shared(e, engine.Block{Owner: u.Name, Path: u.Home + file}, line); err != nil {
				return nil, err
			}
		}
		if err := p.primers(e); err != nil {
			return nil, err
		}
	}
	// Once only stopped, unverified units remain, a retry should finish
	// the removal without suggesting that the owner reinstall services.
	if canUpdate && len(p.Remaining) > 0 && slices.ContainsFunc(p.files, func(f removal) bool {
		return isUnit(f.path) && !f.stopOnly
	}) {
		p.check = append(p.check, "To update older files before uninstalling, save your edits and run keelbox apply "+p.box+" first. It also applies other pending changes.")
	}
	p.explain(ctx, e)
	slices.Sort(p.left)
	slices.SortStableFunc(p.files, func(a, b removal) int {
		if a.phase != b.phase {
			return int(a.phase - b.phase)
		}
		return strings.Compare(a.path, b.path)
	})
	return p, nil
}

// A settings import can replace the link with a personal file. Match the
// installed primer, which may have changed on a resize, before editing it.
// Also check CLIs disabled since that import.
func (p *RemovalPlan) primers(e *engine.Env) error {
	u := p.agent
	var primer string
	for _, f := range p.files {
		if f.path == PrimerPath {
			primer = string(f.before)
		}
	}
	for _, a := range agentcli.All {
		if a.PrimerDir == "" {
			continue
		}
		file := u.Home + "/" + a.PrimerDir + "/AGENTS.md"
		f, err := readRemoval(e, file, u.Name, settings)
		if err != nil {
			return err
		}
		switch {
		case !f.info.Exists:
		case f.info.IsSymlink && f.info.LinkTarget == PrimerPath:
			p.files = append(p.files, f)
		case primer != "" && bytes.Contains(f.before, []byte("# >>> keelbox primer >>>")):
			b := PrimerBlock(primer)
			b.Path, b.Owner = file, u.Name
			if err := p.shared(e, b, ""); err != nil {
				return err
			}
		default:
			p.left = append(p.left, file+" (personal or unverified file)")
		}
	}
	return nil
}

func isUnit(file string) bool {
	switch path.Ext(file) {
	case ".service", ".timer", ".path":
		return true
	}
	return false
}

func readRemoval(e *engine.Env, file, owner string, stage phase) (removal, error) {
	f := removal{path: file, owner: owner, phase: stage}
	x := e.FS(owner)
	var err error
	f.info, err = x.Stat(file)
	if err == nil && f.info.IsRegular {
		if owner == "root" {
			f.before, err = x.ReadFile(file)
		} else {
			f.before, err = system.ReadData(x, file, 16<<20)
		}
	}
	return f, err
}

// Edits outside a block belong to the owner. Preserve every byte, including
// missing final newlines. Coalesce the two blocks in the same .bashrc.
func (p *RemovalPlan) shared(e *engine.Env, b engine.Block, line string) error {
	f, err := readRemoval(e, b.Path, b.Owner, settings)
	if err != nil || !f.info.Exists {
		return err
	}
	if b.Owner == e.Cfg.Users.Admin.Name {
		f.phase = access
	}
	i := slices.IndexFunc(p.files, func(old removal) bool { return old.path == f.path })
	cur := string(f.before)
	if i >= 0 {
		f = p.files[i]
		cur = string(f.after)
	}
	var next string
	switch {
	case !f.info.IsRegular || f.info.Owner != b.Owner:
		p.left = append(p.left, f.path+" (unverified)")
		return nil
	case line != "":
		var out strings.Builder
		personal := false
		for l := range strings.SplitAfterSeq(cur, "\n") {
			text := strings.TrimRight(l, "\r\n")
			if text == "# >>> keelbox settings >>>" {
				personal = true
			}
			if text == "# <<< keelbox settings <<<" {
				personal = false
			}
			if personal || text != line {
				out.WriteString(l)
			}
		}
		next = out.String()
		f.part = " (keelbox line)"
	default:
		before, body, after, found := b.Split(cur)
		_, want, _, _ := b.Split(b.Render(""))
		// 0.7.0 always exported the rootless socket, even with Docker off.
		legacyPath := b.ID == "path" && b.Path == p.agent.Home+"/.bashrc" && body == ShellPath+"\n"
		if !found || body != want && !legacyPath {
			if found || strings.Contains(cur, "# >>> keelbox "+b.ID+" >>>") {
				p.left = append(p.left, f.path+" (edited "+b.ID+" block)")
			}
			return nil
		}
		next = before + after
		f.part += " (" + b.ID + " block)"
	}
	if cur == next {
		return nil
	}
	f.edit, f.after = true, []byte(next)
	if i >= 0 {
		p.files[i] = f
	} else {
		p.files = append(p.files, f)
	}
	return nil
}

func (f removal) unchanged(e *engine.Env) error {
	cur, err := readRemoval(e, f.path, f.owner, f.phase)
	if err != nil {
		return err
	}
	if !cur.info.Exists || cur.info.IsRegular != f.info.IsRegular || cur.info.Group != f.info.Group || cur.info.LinkTarget != f.info.LinkTarget || cur.info.Mode != f.info.Mode || cur.info.Owner != f.info.Owner || !bytes.Equal(cur.before, f.before) {
		return fmt.Errorf("%s changed during uninstall", f.path)
	}
	return nil
}

func (f removal) change(e *engine.Env) error {
	if f.stopOnly {
		return nil
	}
	if err := f.unchanged(e); err != nil {
		return err
	}
	fs := e.FS(f.owner)
	if f.edit {
		return fs.WriteFile(f.path, f.after, f.info.Mode, f.owner, f.info.Group)
	}
	return fs.Remove(f.path)
}

// Run keeps the caller's session open. Prove a separate login before
// changing anything, immediately before SSH changes and after the reload.
func (p *RemovalPlan) Run(ctx context.Context, e *engine.Env, prove func() error) error {
	if err := prove(); err != nil {
		return err
	}
	// Settings that fail already would fail again at the end, with the rest
	// of keelbox gone.
	if err := checkUninstallAccess(ctx, e); err != nil {
		return err
	}
	for _, f := range p.files {
		if f.phase >= network {
			continue
		}
		if isUnit(f.path) {
			if err := stopUnit(ctx, e, f); err != nil {
				return err
			}
		}
		if f.path == LogindDropIn && len(p.unmask) > 0 {
			if ours, known := ourSleepMasks(e); !known || !slices.Equal(ours, p.unmask) {
				return fmt.Errorf("%s changed during uninstall", BeforePath)
			}
			if err := unmaskSleep(ctx, e, p.unmask); err != nil {
				return err
			}
		}
		if err := f.change(e); err != nil {
			return err
		}
	}
	removeAgent := p.options.RemoveAgent && p.agent.UID >= 0
	if removeAgent {
		// Nothing of the agent's may run once its network limits go.
		if err := p.endSessions(ctx, e); err != nil {
			return err
		}
	} else if p.agent.UID >= 0 {
		if err := reloadUserManager(ctx, e, p.agent); err != nil {
			return err
		}
	}
	for _, f := range p.files {
		if f.phase == network && isUnit(f.path) {
			if err := stopUnit(ctx, e, f); err != nil {
				return err
			}
		}
	}
	for _, f := range p.files {
		if f.phase == network {
			if f.path == agentNetRules {
				if err := removeLoadedRules(ctx, e, f.before); err != nil {
					return err
				}
			}
			if err := f.change(e); err != nil {
				return err
			}
		}
	}
	if err := p.removeDockerGuard(ctx, e); err != nil {
		return err
	}
	if err := daemonReload(ctx, e); err != nil {
		return err
	}
	if slices.ContainsFunc(p.files, func(f removal) bool { return f.path == localSSHDropIn }) {
		if err := rebindLocalSSH(ctx, e, true); err != nil {
			return err
		}
	}
	if err := prove(); err != nil {
		return err
	}
	if err := p.finishAccess(ctx, e, prove); err != nil {
		return err
	}
	if removeAgent {
		return p.deleteAgent(ctx, e, prove)
	}
	return nil
}

// The boot unit normally deletes the table in ExecStop. Watch can also
// reload it after that unit has stopped. Only delete a matching table.
func removeLoadedRules(ctx context.Context, e *engine.Env, rules []byte) error {
	tables, err := system.Output(ctx, e.X, nft("list", "tables"))
	if err != nil {
		return err
	}
	for line := range strings.Lines(tables) {
		if strings.TrimSpace(line) != "table inet keelbox_agent" {
			continue
		}
		got, err := liveNet(ctx, e)
		if err != nil || netListing(e.X, got) != netListing(e.X, string(rules)) {
			return fmt.Errorf("the live network rules differ from the verified file. Review sudo nft list table inet keelbox_agent. To remove them, run sudo nft delete table inet keelbox_agent on the box, then keelbox uninstall %s", e.Cfg.Box)
		}
		_, err = e.X.Run(ctx, nft("delete", "table", "inet", "keelbox_agent"))
		return err
	}
	return nil
}

func stopUnit(ctx context.Context, e *engine.Env, f removal) error {
	unit := path.Base(f.path)
	cmd := system.C("systemctl", "disable", "--now", unit)
	if f.owner != "root" {
		u := e.AgentUser()
		if !system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", fmt.Sprintf("user@%d.service", u.UID))) {
			// There is no user bus. Remove only the matching enablement link.
			link := path.Dir(f.path) + "/default.target.wants/" + unit
			fs := e.FS(f.owner)
			st, err := fs.Stat(link)
			if err != nil || !st.Exists {
				return err
			}
			if st.IsSymlink && (st.LinkTarget == "../"+unit || st.LinkTarget == f.path) {
				return fs.Remove(link)
			}
			return fmt.Errorf("unexpected enablement link. Inspect it with ls -l %s", link)
		}
		// Disabling tmux leaves existing sessions alone.
		cmd = userctl(f.owner, "disable", "--now", unit)
		if unit == tmuxService {
			cmd = userctl(f.owner, "disable", unit)
		}
	} else if !f.stopOnly && !bytes.Contains(f.before, []byte("[Install]")) {
		cmd = system.C("systemctl", "stop", unit)
	}
	_, err := e.X.Run(ctx, cmd)
	return err
}

// How long the agent's processes get to end after their slice stops.
var (
	agentStopWait = 30 * time.Second
	agentStopPoll = 500 * time.Millisecond
)

// endSessions returns once the agent has no process, or says which are left.
func (p *RemovalPlan) endSessions(ctx context.Context, e *engine.Env) error {
	u := p.agent
	if got, err := e.X.LookupUser(u.Name); err != nil || got != u {
		return fmt.Errorf("account %s changed during uninstall. Inspect it with getent passwd %s", u.Name, u.Name)
	}
	if _, err := e.X.Run(ctx, system.C("loginctl", "disable-linger", u.Name)); err != nil {
		return err
	}
	units := []string{fmt.Sprintf("user@%d.service", u.UID), fmt.Sprintf("user-%d.slice", u.UID)}
	stop := system.C("systemctl", append([]string{"stop"}, units...)...)
	stop.Timeout = 3 * time.Minute
	_, stopErr := e.X.Run(ctx, stop)
	for deadline := time.Now().Add(agentStopWait); ; time.Sleep(agentStopPoll) {
		names, pids, err := agentProcesses(ctx, e, u.UID)
		if err != nil {
			return fmt.Errorf("could not list the processes of %s: %w", u.Name, err)
		}
		if len(pids) == 0 {
			// What had to be killed would stay in systemctl --failed until
			// a reboot, for an account that may be gone. Not worth stopping for.
			_, _ = e.X.Run(ctx, system.C("systemctl", append([]string{"reset-failed"}, units...)...))
			return nil
		}
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			what := strings.Join(names[:min(len(names), 5)], ", ")
			if n := len(names); n > 5 {
				what += fmt.Sprintf(" and %d more", n-5)
			}
			err := fmt.Errorf("%s still runs %s, so its account and home are untouched. Check them with ps -fp %s, then end them with sudo kill -KILL %s", u.Name, what, strings.Join(pids, ","), strings.Join(pids, " "))
			return errors.Join(stopErr, err)
		}
	}
}

// agentProcesses lists what runs in the account's own slice, its containers
// included, and what runs under its user ID elsewhere on the machine, such
// as a cron job. Another container may use the same number for a user of
// its own. It has a process ID namespace of its own, so it does not count.
func agentProcesses(ctx context.Context, e *engine.Env, uid int) (names, pids []string, err error) {
	out, err := system.Output(ctx, e.X, system.C("ps", "-ww", "-e", "-o", "pid=", "-o", "uid=", "-o", "pidns=", "-o", "cgroup:512=", "-o", "comm="))
	if err != nil {
		return nil, nil, err
	}
	var rows [][]string
	host := ""
	for l := range strings.Lines(out) {
		if f := strings.Fields(l); len(f) >= 5 {
			rows = append(rows, f)
			if f[0] == "1" {
				host = f[2]
			}
		}
	}
	if host == "" {
		return nil, nil, errors.New("ps does not show process 1")
	}
	slice := fmt.Sprintf("/user-%d.slice", uid)
	for _, f := range rows {
		inSlice := strings.HasSuffix(f[3], slice) || strings.Contains(f[3], slice+"/")
		if !inSlice && (f[1] != strconv.Itoa(uid) || f[2] != host) || f[len(f)-1] == "<defunct>" {
			continue
		}
		pids = append(pids, f[0])
		names = append(names, plain.Line(strings.Join(f[4:], " "))+" ("+f[0]+")")
	}
	return names, pids, nil
}

// deleteAgent is the last thing uninstall does. Every step can run again.
func (p *RemovalPlan) deleteAgent(ctx context.Context, e *engine.Env, prove func() error) error {
	u := p.agent
	// A cron job or a login may have started something since.
	if err := p.endSessions(ctx, e); err != nil {
		return err
	}
	// The owner may have stopped keelbox meanwhile, and this cannot be undone.
	if err := prove(); err != nil {
		return err
	}
	if p.options.RemoveHome {
		if err := deleteHome(ctx, e, u); err != nil {
			return err
		}
	}
	if _, err := e.X.Run(ctx, system.C("userdel", u.Name)); err != nil {
		return fmt.Errorf("could not delete the account. Run sudo userdel %s to see why: %w", u.Name, err)
	}
	return nil
}

// Only the account walks its home, inside its own user namespace, where it
// may also delete what its containers wrote under subordinate user IDs.
// Root removes the empty entry directly under /home and nothing else.
func deleteHome(ctx context.Context, e *engine.Env, u system.User) error {
	st, err := e.FS(u.Name).Stat(u.Home)
	if err != nil || !st.Exists {
		return err
	}
	if !st.IsDir || st.IsSymlink || st.Owner != u.Name {
		return fmt.Errorf("%s is not a directory %s owns. Inspect it with ls -ld %s", u.Home, u.Name, u.Home)
	}
	mounts, err := e.X.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(mounts)) {
		f := strings.Fields(line)
		if len(f) >= 5 && (f[4] == u.Home || strings.HasPrefix(f[4], u.Home+"/")) {
			return fmt.Errorf("a mount remains in %s. Check findmnt -R -T %s", u.Home, u.Home)
		}
	}
	ns, err := e.X.Stat("/usr/bin/rootlesskit")
	if err != nil {
		return err
	}
	run := func(args ...string) error {
		if ns.Exists {
			args = append([]string{"rootlesskit"}, args...)
		}
		cmd := system.As(u.Name, args[0], args[1:]...)
		cmd.Dir = "/"
		_, err := e.X.Run(ctx, cmd)
		return err
	}
	// Docker's data first: if this fails the projects are still there.
	docker := u.Home + "/.local/share/docker"
	if st, err := e.FS(u.Name).Stat(docker); err != nil {
		return err
	} else if st.Exists {
		if err := run("rm", "-rf", "--one-file-system", docker); err != nil {
			return fmt.Errorf("%s remains. The rest of %s is untouched. Remove it with sudo rm -rf --one-file-system %s", docker, u.Home, docker)
		}
	}
	if err := run("find", u.Home, "-xdev", "-mindepth", "1", "-delete"); err != nil {
		out, _ := system.Output(ctx, e.X, system.As(u.Name, "find", u.Home, "-xdev", "-mindepth", "1", "-maxdepth", "1", "-printf", "%f\\n"))
		var names []string
		for l := range strings.Lines(out) {
			names = append(names, plain.Line(strings.TrimSpace(l)))
		}
		slices.Sort(names)
		what := "Files remain"
		if n := len(names); n > 5 {
			what = fmt.Sprintf("%s and %d more remain", strings.Join(names[:5], ", "), n-5)
		} else if n > 0 {
			what = strings.Join(names, ", ") + " remain"
		}
		return fmt.Errorf("%s in %s, which %s may not delete. Review them, then remove them with sudo find %s -xdev -mindepth 1 -delete", what, u.Home, u.Name, u.Home)
	}
	return e.X.Remove(u.Home)
}

func checkUninstallAccess(ctx context.Context, e *engine.Env) error {
	if _, err := e.X.Run(ctx, system.C("visudo", "-c")); err != nil {
		return fmt.Errorf("sudo refuses its rules: %w. Correct what sudo visudo -c names", err)
	}
	if err := checkSSHD(ctx, e); err != nil {
		return fmt.Errorf("sshd refuses its settings: %w. Correct what sudo sshd -t names", err)
	}
	return nil
}

func (p *RemovalPlan) finishAccess(ctx context.Context, e *engine.Env, prove func() error) (err error) {
	var changed []removal
	defer func() {
		if err == nil || len(changed) == 0 {
			return
		}
		for _, f := range changed {
			err = errors.Join(err, e.FS(f.owner).WriteFile(f.path, f.before, f.info.Mode, f.owner, f.info.Group))
		}
		err = errors.Join(err, reloadSSHD(context.WithoutCancel(ctx), e))
	}()
	for _, f := range p.files {
		if f.phase == access {
			if err = f.change(e); err != nil {
				return err
			}
			changed = append(changed, f)
		}
	}
	if err = checkUninstallAccess(ctx, e); err != nil {
		return err
	}
	if err = reloadSSHD(ctx, e); err != nil {
		return err
	}
	return prove()
}
