package modules

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"text/template"

	"github.com/keelbox/keelbox/internal/agentcli"
	"github.com/keelbox/keelbox/internal/agentlimits"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	snap "github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/watch"
)

// Primer writes one AGENTS.md describing the box and links it into every
// agent's user-scope instructions: Claude Code imports it from
// ~/.claude/CLAUDE.md, Codex reads it as ~/.codex/AGENTS.md.
type Primer struct{}

func (Primer) Name() string                  { return "primer" }
func (Primer) Enabled(c *config.Config) bool { return c.PrimerEnabled() }

// PrimerPath is root-owned and the agent has neither sudo nor the docker
// group, so the agent reads it but cannot rewrite it by ordinary means.
const PrimerPath = "/etc/keelbox/AGENTS.md"

var primerTmpl = template.Must(template.New("primer").Parse(`# {{.Box}}: agent primer

Managed by keelbox from the box config. Do not edit here: change the
config and run ` + "`keelbox apply`" + ` again. Box-specific notes are at the end.

You are on **{{.Box}}**, an Ubuntu {{.OS}} box for AI coding agents. You run as
the Linux user ` + "`{{.Agent}}`" + `{{if .Sudo}}, which has sudo{{else}}, with **no sudo** granted by keelbox{{end}}.
{{- if .Size}}
It has {{.Size}}.{{if .Small}} That is small: {{.Small}}. Run one heavy process
at a time (stop a dev server before a browser test), and tell the human if
memory runs out.{{end}}
{{- end}}
{{- if .MemoryMax}}
The box config sets a shared ceiling of {{.MemoryMax}}.
It covers sub-agents, test runners, builds, dev servers and containers alike.
{{- if .AboveRAM}}
The box can run out of memory before you reach that ceiling.
{{- else}}
At the ceiling the kernel stops the largest process and the rest keep running.
{{- if .MemoryHigh}}
Your services are set to slow down from {{.MemoryHigh}}.{{end}}
{{- end}}
{{- else}}
The box config sets no memory ceiling. If the box runs out of memory,
the whole box stalls, SSH included, and the kernel stops the largest process.
{{- end}}
Limit concurrent heavy jobs. The box can change size mid-session.
Check ` + "`keelbox status`" + ` for current usage and the ceiling.

## Rules
- **Bind every service to 127.0.0.1**, never 0.0.0.0. In Compose:
  ` + "`ports: [\"127.0.0.1:3000:3000\"]`" + `.{{if .LocalVM}} The host reaches this VM over a local
  SSH port{{if .Tailscale}}, even after the box joins the tailnet{{end}}.
- The owner can set this VM to shut down when idle. Timers and cron jobs
  do not keep it awake. Before unattended work, ask the owner to run
  ` + "`keelbox pool awake {{.Box}}`" + `.{{else}} The owner's SSH and firewall rules stay in force.
  Only root may connect to this box's SSH ports over TCP from the box itself.{{if .Allow}}
  The human asked for these LAN ports: {{.Allow}}.{{end}}
{{- end}}
{{- if .InternetOnly}}
- **Internet-only is on.** Direct connections to private and connected
  networks, broadcast and multicast can be refused. Local services still
  work except for SSH over TCP. Root services can reach further. Run ` + "`keelbox network`" + ` to check
  the last snapshot for drift and recent refusals. Tell the human the
  address, port and why the work needs access.
  Give them the exact allow command shown for that destination to review.
  Do not change the rules or work around them.
{{- end}}
- To forward a service, have the human run ` + "`keelbox ssh-config`" + ` on their
  computer, accept the Include line, then run
  ` + "`ssh -L 3000:127.0.0.1:3000 {{.Box}}.keelbox`" + `.
{{- if .Previews}}
- To show the human a dev server, run ` + "`keelbox expose PORT`" + ` (no sudo). It publishes
  127.0.0.1:PORT at an HTTPS URL on the tailnet only, never on a public
  address; ` + "`keelbox expose --list`" + ` and ` + "`--remove NAME`" + ` manage them. Anyone on the
  tailnet whose ACLs reach this box can open the URL, without signing in.
{{- else}}
- Previews are off on this box, so ` + "`keelbox expose`" + ` refuses. Give the human the
  SSH forwarding command above.{{if .Tailscale}} To enable previews, ask them to set
  ` + "`previews.enabled: true`" + ` in the box config and run ` + "`keelbox apply {{.Box}}`" + `.{{else}}
  Previews need Tailscale.{{end}}
{{- end}}
- Never run ` + "`tailscale funnel`" + ` or ` + "`tailscale serve`" + `, and do not try to change sshd, the
  firewall or system services. Ask the human.
- Never copy credentials into repositories, logs or chat:
  ` + "`~/.claude/.credentials.json`" + ` (Claude Code), ` + "`~/.codex/auth.json`" + ` (Codex),
  ` + "`~/.config/gh/hosts.yml`" + ` (GitHub), anything in ` + "`~/.ssh`" + `, and tokens in ` + "`.env`" + ` files.
  Signing in to agent CLIs is the human's step, done with each CLI's own login.
- Git over SSH needs a key of your own (a deploy key or token scoped to the
  repositories you work on). You will not get the human's forwarded SSH agent.
  Claude Code's sandbox hides saved SSH and cloud logins from the commands it
  runs. If git fails there for want of a key, ask the human to add the key's
  path to ` + "`sandbox.filesystem.allowRead`" + ` in your Claude Code settings.
- This box is persistent: files, sessions and installed tools stay across
  reboots{{if .Backup}}. Backups cover what the admin chose, on a schedule; they are not
  version control{{else}}, but **nothing on it is backed up**{{end}}.
{{- if .AutoReboot}}
- When an update needs it, the box reboots itself between 01:00 and 06:00{{if .Weekly}}
  on a Sunday{{end}} once it has been idle for 30 minutes: no tmux output, no
  recent agent activity, little CPU. Programs in tmux stop then, and
  tmux can reopen local agent conversations after it. A long job that
  prints nothing for that long should write to a log, or run as a user service
  with ` + "`systemctl --user`" + `.
{{- end}}

## Your work
- **Work that is not pushed to a remote exists only on this box.** If the box
  is deleted or its disk fails, it is gone.
- Start every new project with ` + "`git init`" + ` in ` + "`~/{{.Projects}}/<name>`" + `, and add a
  ` + "`.gitignore`" + ` (dependencies, build output, ` + "`.env`" + ` files) before the first commit.
- Commit as you go: after each step that works, not once at the end.
- Run anything long (a build, a test suite, a dev server, another agent) in a
  tmux window or with ` + "`systemd-run --user`" + `, not in the foreground of an SSH
  command: it ends when that connection drops.
- Push it to a remote often. If a project has no remote, say so and ask the
  human where to push; do not leave it for later.
- ` + "`keelbox status`" + ` (no sudo) lists each project and flags work that may
  exist only here. Ignored paths and stashes count. Keep secrets out of git.
  Check worktrees outside the scan, files elsewhere, Docker volumes and databases separately.
{{- if .GitIdentity}}
- Commits carry the name and email the human chose for this box
  (` + "`git config user.name`" + `, ` + "`user.email`" + `). Leave them as they are.
{{- else}}
- git has no name and email here unless someone set them. If ` + "`git commit`" + ` says
  "Please tell me who you are", ask the human which to use; they can set
  ` + "`users.agent.git`" + ` in the box config.
{{- end}}

## System packages
{{- if eq .Permissions "manual"}}
- When the work needs an Ubuntu package (a library, its headers, a system
  tool), run ` + "`keelbox install NAME --why \"what needs it\"`" + ` (no sudo). On this box
  that records a request and installs nothing: the human approves it from
  their computer with ` + "`keelbox approve {{.Box}}`" + `. Tell them that command and what
  you asked for, carry on with other work, and look with
  ` + "`keelbox install --status`" + `. Exit status 3 means recorded and waiting.
{{- else if eq .Permissions "auto"}}
- When the work needs an Ubuntu package (a library, its headers, a system
  tool), run ` + "`keelbox install NAME --why \"what needs it\"`" + ` (no sudo). A root
  service installs packages that pass its checks without asking the human.
  Package install scripts run as root. Exit status 0 means the installation
  succeeded. Several names in one command are one request.
  ` + "`keelbox install --status`" + ` lists the last ones.
{{- else}}
- You have sudo on this box. For an Ubuntu package still prefer
  ` + "`keelbox install NAME --why \"what needs it\"`" + `: it checks the request, installs
  it and keeps the record the human sees of what you had installed.
{{- end}}
- It takes package names and nothing else, from the apt sources this box
  already has: no version, no ` + "`.deb`" + ` file or URL, no option, no new source, at
  most 20 names. It only installs: it never removes a package and never
  upgrades one you name. It refuses packages that would replace or
  reconfigure what keelbox manages (the SSH server, the firewall, sudo and
  its like, Docker's engine, Tailscale, AppArmor, systemd, PAM and NSS
  modules, network managers, kernels and boot loaders, proxies), also when another
  package would bring one in. A refusal says why.
- Command-line tools and language runtimes still come from {{if .Node}}mise
  (` + "`mise use node@22`" + `, ` + "`mise use -g ripgrep`" + `){{else}}a version manager in your home{{end}}, and services (a database, a
  queue){{if .Docker}} from containers{{else}} run from your home{{end}}, not from apt.
{{- if .Sudo}}
- **Never work around a refusal** by another route to the same package.
  Tell the human what was refused and why, and what you changed with sudo.
{{- else}}
- **Never try sudo, and never work around a refusal**: not with another
  package that brings the same thing, not with a downloaded binary that does
  root's work. Tell the human what was refused and why; they can install it
  as the admin (` + "`keelbox ssh {{.Box}} --admin`" + ` from their computer).
{{- end}}

## What this box enforces, and what it does not
- ` + "`{{.Agent}}`" + `{{if .Sudo}} has sudo (` + "`users.agent.permissions: full`" + `), so none of the limits below bind it.{{else}} gets no sudo from keelbox. Apply and doctor fail on sudo grants, privileged groups or write access to the system Docker socket. Tell the admin if you find any.{{end}}
{{- if .Docker}}
- Docker here is ` + "`{{.Agent}}`" + `'s own rootless daemon (` + "`DOCKER_HOST`" + ` points at it).
  Containers run in a user namespace mapped onto ` + "`{{.Agent}}`" + `'s subordinate IDs, so
  root in a container is not root on the box. Published ports are opened by
  ` + "`{{.Agent}}`" + `'s own process and filtered by the firewall like any other port.
{{- end}}
- Connections from ` + "`{{.Agent}}`" + `{{if .Docker}} and its containers{{end}} to SSH over TCP on this
  box, and to link-local and cloud metadata addresses, are refused. Only
  root can use systemd's local SSH socket. VM sockets have separate rules.
- cron and at are closed to ` + "`{{.Agent}}`" + `: their jobs would run outside its limits.
  For scheduled work use a systemd user timer (` + "`systemctl --user`" + `).
- Everything else ` + "`{{.Agent}}`" + ` can read, it can send anywhere on the internet:
  code, tokens in its home, files in its projects. These limits do not stop a
  determined or tricked agent from leaking what it can read, and they do not
  protect against kernel bugs. The details are in keelbox's security model:
  https://keelbox.dev/docs/security-model.

## Where things are
- Projects: ` + "`~/{{.Projects}}/<name>`" + `, one git repository each, with its own AGENTS.md.
{{- if .Node}}
- Node {{.NodeVersion}} and pnpm {{.PnpmVersion}} via mise (` + "`~/.config/mise/conf.d/keelbox.toml`" + `, which apply
  rewrites). Your global tools go in ` + "`~/.config/mise/config.toml`" + ` (` + "`mise use -g`" + `), which apply
  leaves alone and which overrides ` + "`keelbox.toml`" + `. For Node or pnpm, ` + "`mise use -g`" + ` edits
  ` + "`keelbox.toml`" + `, which apply puts back; ` + "`mise use --path ~/.config/mise/config.toml node@22`" + `
  sets another version that stays, and makes doctor warn.
  Pin per-project versions in the repository's ` + "`mise.toml`" + `. Never apt-install node.
{{- end}}
{{- if .Docker}}
- Docker (rootless) with Compose and Buildx. Container logs are capped at 10 MB x 3.
{{- end}}
{{- if .AgentCLIs}}
- Start {{.AgentCLIs}} from the project directory. They update themselves.
  To update by hand, use {{.Updates}}.
  Never install a second copy with npm, pnpm or mise. It would come first on PATH.
  Leave sign-in to the human.
{{- if .Antigravity}}
- Use the ` + "`agy`" + ` launcher in ~/.local/bin. It supplies the box's {{.Permissions}}
  tool settings. Never inspect Antigravity's saved sign-in.
{{- end}}
{{- if .OpenCode}}
- OpenCode uses a plugin for {{.Permissions}} tool permissions. Leave it enabled.
  Never inspect OpenCode's database or share its local server.
{{- end}}
{{- end}}
{{- if .Tmux}}
- Sessions: tmux. Attach with ` + "`tmux new -A -s main`" + `.{{if .Recovery}} The default server restores
  sessions at startup. Saves run every 15 minutes and pause if keelbox cannot copy a
  failed layout. It keeps up to five. Press Ctrl-b Ctrl-r to retry the newest.
  A retry leaves a busy pane alone.
  Run ~/.config/tmux/keelbox-restore drop to discard all copies. After an orderly reboot,
  local conversations can reopen for 20 minutes after tmux starts.{{end}}
{{- end}}
{{- if .Backup}}
- Backups: the box backs up your home (or the paths the admin chose) with
  restic on a schedule. The credentials are root's; ask the human to restore.
  Caches and ` + "`node_modules`" + ` are left out.
{{- end}}
{{- if .Hooks}}
{{- if or .Claude .Codex}}
- Hooks: {{if and .Claude .Codex}}Claude Code and Codex here run a hook keelbox manages, from
  ` + "`" + claudeHooksFile + "`" + ` and
  ` + "`" + CodexRequirements + "`" + `. When a session stops, fails or waits for an
  answer, it runs{{else if .Claude}}Claude Code reports stops, failures and notifications through
  ` + "`" + claudeHooksFile + "`" + `.
  The hook runs{{else}}Codex reports stops and permission requests through
  ` + "`" + CodexRequirements + "`" + `.
  The hook runs{{end}} ` + "`keelbox event`" + `, which notifies the human{{if .AgentText}} with
  your last message{{end}}.
  The hook cannot be changed from your home, and your own hooks run as well.
{{- end}}
{{- if .Antigravity}}
- Antigravity reports completed turns and errors through ~/.gemini/config/hooks.json.
{{- end}}
{{- if .OpenCode}}
- OpenCode reports completed turns, errors and permission requests through
  ~/.config/opencode/plugins/keelbox.js.
{{- end}}
{{- end}}
{{- if .Codex}}
- Images Codex generates are saved in ` + "`~/.codex/generated_images/`" + `. To use one,
  copy it from that folder into the project. Never copy, list or read other
  files under ` + "`~/.codex`" + `: ` + "`auth.json`" + ` there holds the human's sign-in.
{{- end}}
- Box record: every ` + "`keelbox apply`" + ` goes into the rotating logbook,
  ` + "`/var/lib/keelbox/logbook.jsonl`" + `. Health: ` + "`keelbox status`" + ` (no sudo) shows the box's size,
  disk, pending updates, the last doctor run, the tailnet and previews as root
  last saw them. ` + "`keelbox doctor`" + ` needs root: ask the human. Commands that reach a
  box from a laptop (` + "`keelbox ssh`" + `, ` + "`login`" + `, ` + "`up`" + `) do not apply here.
{{- if .Reports}}

## If keelbox gets in your way
When keelbox itself blocks your work (a keelbox command fails, a doctor check
is wrong, the box lacks something it should have), tell the human what
happened and ask whether to file a keelbox report. **Never file one without
the human's yes in this conversation.** On a yes:

    keelbox report "short title" --area AREA --detail "exact error and the command you ran"

One report per problem. Give the exact error text. Do not include code,
secrets, tokens or file contents beyond the error. It saves a draft on this
box; nothing is sent. Relay what it prints: the human reviews and sends it
from their laptop. Do not work around keelbox's security controls; if you
had to work around a problem, say how in the report.
{{- end}}
{{- if .Notes}}

## Box notes
{{.Notes}}
{{- end}}
`))

// RenderPrimer renders AGENTS.md for a config.
func RenderPrimer(e *engine.Env) string {
	return renderPrimer(e, snap.ReadHost(context.Background(), e.X))
}

func renderPrimer(e *engine.Env, h *snap.Host) string {
	c := e.Cfg
	var size, small string
	var ram int64
	if h != nil {
		st, _ := watch.ReadState(e.X)
		ram = st.LimitRAM(h.Memory)
		if h.CPUs > 0 && ram > 0 {
			size = fmt.Sprintf("%s and %s memory", plural(h.CPUs, "CPU", "CPUs"), agentlimits.Size(ram))
			if why := SmallHost(h.CPUs, ram); why != "" {
				small = strings.SplitN(why, ", ", 2)[1]
			}
		}
	}
	var memMax, memHigh string
	l, on := limitsMemory(c)
	if on {
		if l.MemoryBytes > 0 {
			memMax = agentlimits.Size(l.MemoryBytes) + " of memory"
		} else {
			memMax = fmt.Sprintf("%d%% of the box's memory", l.MemoryPercent)
			if ram > 0 {
				memMax += " (" + agentlimits.Size(l.MemoryMax(ram)) + " when this was written)"
			}
		}
		if l.SlowDown {
			if n := highBytes(l, ram); n >= 0 {
				memHigh = agentlimits.Size(n)
			} else {
				memHigh = fmt.Sprintf("%d%%", l.MemoryHighPercent())
			}
		}
	}
	var b bytes.Buffer
	_ = primerTmpl.Execute(&b, map[string]any{
		"LocalVM": inVM(e.X), "InternetOnly": c.Host.Firewall.Outbound == config.InternetOnly,
		"MemoryMax": memMax, "MemoryHigh": memHigh, "AboveRAM": ram > 0 && l.MemoryBytes >= ram,
		"Box": c.Box, "OS": e.Facts.OSVersion, "Agent": c.Users.Agent.Name, "Sudo": c.AgentSudo(), "Permissions": c.AgentPermissions(),
		"Tailscale": c.Tailscale(), "Allow": config.AllowSummary(c.Host.Firewall.Allow), "Node": c.Node(), "NodeVersion": e.M.Node, "PnpmVersion": e.M.Pnpm,
		"Docker": c.Docker(), "Tmux": c.Tmux(), "Recovery": c.TmuxRecovery(),
		"Previews": c.PreviewsEnabled(), "Backup": c.BackupEnabled(), "AutoReboot": c.RebootsItself(), "Weekly": c.Host.AutoReboot == config.AutoRebootWeekly,
		"Hooks": len(c.Notify.Channels) > 0, "AgentText": c.NotifyAgentText(),
		"Claude": c.HasAgent(config.AgentClaudeCode), "Codex": c.HasAgent(config.AgentCodex), "Antigravity": c.HasAgent(config.AgentAntigravity), "OpenCode": c.HasAgent(config.AgentOpenCode),
		"AgentCLIs": agentCLIList(c.Agents, false), "Updates": agentCLIList(c.Agents, true), "Reports": c.ReportsEnabled(), "Size": size, "Small": small,
		"Notes":    strings.TrimSpace(c.Primer.Notes),
		"Projects": c.ProjectsDir(), "GitIdentity": gitIdentity(c),
	})
	return b.String()
}

func primerStep(content string) engine.Step {
	return engine.FileStep("primer", engine.File{Path: PrimerPath, Content: []byte(content), Mode: 0o644})
}

func (p Primer) Steps(e *engine.Env) []engine.Step {
	u := e.AgentUser()
	content := RenderPrimer(e)
	steps := []engine.Step{
		engine.DirStep("primer-dir", "/etc/keelbox", 0o755, "root", "root"),
		primerStep(content),
		forCLI(config.AgentClaudeCode, engine.DirStep("claude-dir", u.Home+"/.claude", 0, u.Name, u.Name)),
		forCLI(config.AgentClaudeCode, engine.LineStep("claude-import", u.Home+"/.claude/CLAUDE.md", "@"+PrimerPath, 0o644, u.Name)),
	}
	for _, a := range primerLinks(e.Cfg) {
		dir := u.Home + "/" + a.PrimerDir
		steps = append(steps, forCLI(a.ID, engine.DirStep(a.ID+"-dir", dir, 0, u.Name, u.Name)), forCLI(a.ID, primerLinkStep(u, a.ID, dir+"/AGENTS.md", content)))
	}
	return steps
}

func primerLinks(c *config.Config) []agentcli.Spec {
	var links []agentcli.Spec
	for _, a := range agentcli.All {
		if a.PrimerDir != "" && (a.Default || c.HasAgent(a.ID)) {
			links = append(links, a)
		}
	}
	return links
}

// Network edits and confirmed resizes refresh the same text in the shared
// file and in each configured CLI's marked block. Claude imports the shared
// file directly. Leave directory and import repairs to a full apply.
func refreshPrimer(ctx context.Context, e *engine.Env, content string) error {
	if _, err := engine.ApplyStep(ctx, e, "primer", primerStep(content)); err != nil {
		return err
	}
	u := e.AgentUser()
	var errs []error
	for _, a := range primerLinks(e.Cfg) {
		if !e.Cfg.HasAgent(a.ID) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		link := u.Home + "/" + a.PrimerDir + "/AGENTS.md"
		if _, err := engine.ApplyStep(ctx, e, "primer", primerLinkStep(u, a.ID, link, content)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// primerFile reads a CLI's own instruction file. Only a complete block opts
// a regular file into primer updates.
func primerFile(f system.FS, file string) (system.FileInfo, string, bool, error) {
	st, err := f.Stat(file)
	if err != nil || !st.IsRegular || st.IsSymlink || st.Size > 16<<20 {
		return st, "", false, err
	}
	data, err := f.ReadFile(file)
	_, _, _, found := (engine.Block{ID: "primer"}).Split(string(data))
	return st, string(data), found, err
}

// PrimerBlockNote starts the marked block. Codex and people read one file,
// so it says which part keelbox replaces.
const PrimerBlockNote = "<!-- Managed by keelbox. This block updates automatically. Write your own instructions below it. -->"

// PrimerBlock is the primer as part of a personal Codex file.
func PrimerBlock(content string) engine.Block {
	return engine.Block{ID: "primer", Content: PrimerBlockNote + "\n\n" + content}
}

// primerLinkStep links a CLI's instruction file to the primer. The person's
// own file or link stays; only a primer block in a file is kept current.
func primerLinkStep(u system.User, id, link, content string) engine.Step {
	block := PrimerBlock(content)
	return engine.Step{
		Name: id + "-agents-md",
		User: u.Name,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			f := system.WithFSContext(ctx, e.FS(u.Name))
			st, text, managed, err := primerFile(f, link)
			switch {
			case err != nil:
				return engine.Status{}, err
			case !st.Exists:
				return engine.Pending("link %s to the primer", link), nil
			case managed && block.Render(text) != text:
				return engine.Pending("update the primer in %s", link), nil
			}
			return engine.Converged(), nil
		},
		// Read again before writing, so a file that has become the
		// person's own since the check stays theirs.
		Apply: func(ctx context.Context, e *engine.Env) error {
			f := system.WithFSContext(ctx, e.FS(u.Name))
			st, text, managed, err := primerFile(f, link)
			switch {
			case err != nil:
				return err
			case managed:
				return f.WriteFile(link, []byte(block.Render(text)), st.Mode, u.Name, "")
			case st.Exists:
				return nil
			}
			return f.Symlink(PrimerPath, link)
		},
	}
}

func (Primer) Verify(ctx context.Context, e *engine.Env) []engine.Finding {
	u := e.AgentUser()
	var out []engine.Finding
	if e.Cfg.HasAgent(config.AgentCodex) {
		if f, displaced := codexOverride(e, u); displaced {
			out = append(out, f)
		}
	}
	for _, a := range primerLinks(e.Cfg) {
		rel := "/" + a.PrimerDir + "/AGENTS.md"
		if st, _, managed, _ := primerFile(e.FS(u.Name), u.Home+rel); st.Exists && !managed && (!st.IsSymlink || st.LinkTarget != PrimerPath) {
			out = append(out, warn("primer", a.ID, "~"+rel+" is your own file. Merge the primer by hand with keelbox ssh "+e.Cfg.Box+", then editor ~"+rel+" "+PrimerPath))
		}
	}
	if !system.Succeeds(ctx, e.X, system.As(u.Name, "test", "-r", PrimerPath)) {
		return append(out, fail("primer", "readable", PrimerPath+" is unreadable by "+u.Name+", so run keelbox apply "+e.Cfg.Box))
	}
	return append(out, ok("primer", "readable", PrimerPath+" is readable by "+u.Name))
}

// codexOverrideMax is the most of ~/.codex/AGENTS.override.md doctor reads.
const codexOverrideMax = 1 << 20

// codexOverride warns when ~/.codex/AGENTS.override.md would displace the
// primer: Codex reads that file, when it is not empty, instead of
// ~/.codex/AGENTS.md (docs/adr/0104-codex-override-displaces-the-primer.md).
// The file is the agent's; doctor reads it as data. A link to the primer,
// a file that is empty or only white space, or one that holds the primer's
// first line does not count. Nor does one Codex skips: a directory, a FIFO
// or other file that is not regular, or one the agent cannot read, since
// Codex then falls back to ~/.codex/AGENTS.md.
func codexOverride(e *engine.Env, u system.User) (engine.Finding, bool) {
	path := u.Home + "/.codex/AGENTS.override.md"
	f := e.FS(u.Name)
	st, err := f.Stat(path)
	if err != nil || !st.Exists || st.IsDir || st.IsSymlink && st.LinkTarget == PrimerPath {
		return engine.Finding{}, false
	}
	fix := ". Move what it says into a project's AGENTS.md, then remove it: keelbox ssh " + e.Cfg.Box + ", then rm ~/.codex/AGENTS.override.md"
	// Codex follows a link and reads a file of any size; doctor does
	// neither, so it says what Codex may read. The reason is keelbox's own
	// words: a link's target is the agent's to choose.
	may := func(why string) (engine.Finding, bool) {
		return warn("primer", "codex-override", "~/.codex/AGENTS.override.md may replace the primer for Codex: Codex reads it instead of ~/.codex/AGENTS.md, and doctor cannot check it ("+why+")"+fix), true
	}
	switch {
	case st.IsSymlink:
		return may("it is a link")
	case st.Size > codexOverrideMax:
		return may("it is over 1 MiB")
	}
	data, err := system.ReadData(f, path, codexOverrideMax)
	if err != nil {
		// Not a regular file, or not readable by the agent: Codex skips it.
		return engine.Finding{}, false
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if strings.TrimSpace(text) == "" || strings.Contains(text, "# "+e.Cfg.Box+": agent primer\n") {
		return engine.Finding{}, false
	}
	return warn("primer", "codex-override", "~/.codex/AGENTS.override.md replaces the primer for Codex: Codex reads it instead of ~/.codex/AGENTS.md, and it does not include the primer ("+PrimerPath+")"+fix), true
}

func gitIdentity(c *config.Config) bool {
	_, _, ok := c.AgentGit()
	return ok
}

// agentCLIList names the box's agent CLIs for the primer, by their
// start or update commands.
func agentCLIList(agents []string, updates bool) string {
	var bins []string
	for _, id := range agents {
		if spec, ok := agentcli.Lookup(id); ok {
			cmd := spec.Bin
			if updates {
				cmd = spec.Update
			}
			bins = append(bins, "`"+cmd+"`")
		}
	}
	if len(bins) < 2 {
		return strings.Join(bins, "")
	}
	return strings.Join(bins[:len(bins)-1], ", ") + " or " + bins[len(bins)-1]
}
