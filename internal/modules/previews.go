package modules

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/previews"
	"github.com/keelbox/keelbox/internal/system"
)

// Previews installs Caddy and the root service that publishes the agent's
// loopback dev servers on the tailnet (docs/adr/0019-previews.md). Apply
// installs the pieces; what is served follows the agent's own file, which
// the service reads as the agent whenever it changes.
type Previews struct{}

func (Previews) Name() string                  { return "previews" }
func (Previews) Enabled(c *config.Config) bool { return c.PreviewsEnabled() }

const unitDir = "/etc/systemd/system/"

func caddyUnit() string {
	return `# Managed by keelbox. Serves the agent's previews on the tailnet only.
[Unit]
Description=keelbox previews (Caddy, tailnet addresses only)
After=network-online.target tailscaled.service
Wants=network-online.target
ConditionPathExists=` + previews.CaddyConfig + `

[Service]
User=` + previews.ServiceUser + `
Group=` + previews.ServiceUser + `
ExecStart=` + previews.CaddyBin + ` run --config ` + previews.CaddyConfig + `
Environment=HOME=` + previews.StateDir + ` XDG_CONFIG_HOME=` + previews.StateDir + `/config XDG_DATA_HOME=` + previews.StateDir + `/data
StateDirectory=keelbox-preview
StateDirectoryMode=0700
Restart=on-failure
RestartSec=5
# Caddy may talk only to loopback (the dev servers) and the tailnet.
IPAddressDeny=any
IPAddressAllow=localhost 100.64.0.0/10 fd7a:115c:a1e0::/48
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
CapabilityBoundingSet=
AmbientCapabilities=
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
RestrictNamespaces=yes
RestrictRealtime=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native

[Install]
WantedBy=multi-user.target
`
}

const syncUnitText = `# Managed by keelbox. Renders the agent's previews for Caddy.
[Unit]
Description=keelbox previews: publish the agent's previews
After=tailscaled.service

[Service]
Type=oneshot
ExecStart=` + BinaryPath + ` previews-sync --local ` + ConfigPath + `
`

func pathUnit(agentHome string) string {
	return `# Managed by keelbox. Runs the previews service when the agent's previews file changes.
[Unit]
Description=keelbox previews: watch the agent's previews file

[Path]
PathChanged=` + agentHome + "/" + previews.AgentFile + `
Unit=` + previews.SyncUnit + `

[Install]
WantedBy=paths.target
`
}

const timerUnitText = `# Managed by keelbox. Re-publishes previews when the tailnet or certificate changes.
[Unit]
Description=keelbox previews: periodic refresh

[Timer]
OnBootSec=1min
OnUnitActiveSec=10min
Unit=` + previews.SyncUnit + `

[Install]
WantedBy=timers.target
`

func (Previews) Steps(e *engine.Env) []engine.Step {
	agent := e.AgentUser()
	return []engine.Step{
		caddyBinaryStep(),
		systemUserStep("preview-user", previews.ServiceUser),
		engine.DirStep("previews-dir", previews.Dir, 0o755, "root", "root"),
		engine.DirStep("previews-tls-dir", previews.TLSDir, 0o750, "root", previews.ServiceUser),
		engine.DirStep("agent-previews-dir", agent.Home+"/.config/keelbox", 0, agent.Name, agent.Name),
		unitFileStep("caddy-unit", previews.CaddyUnit, caddyUnit(), true),
		unitFileStep("previews-service-unit", previews.SyncUnit, syncUnitText, false),
		unitFileStep("previews-path-unit", previews.PathUnit, pathUnit(agent.Home), false),
		unitFileStep("previews-timer-unit", previews.TimerUnit, timerUnitText, false),
		unitEnabledStep("caddy-enabled", previews.CaddyUnit),
		engine.ServiceStep("previews-path", previews.PathUnit),
		engine.ServiceStep("previews-timer", previews.TimerUnit),
		previewsSyncStep(),
	}
}

// unitFileStep writes a system unit; a change reloads systemd, and when
// restart is set restarts the unit if it is running.
func unitFileStep(step, unit, content string, restart bool) engine.Step {
	return engine.FileStep(step, engine.File{Path: unitDir + unit, Content: []byte(content), Mode: 0o644,
		OnChange: func(ctx context.Context, e *engine.Env) error {
			if _, err := e.X.Run(ctx, system.C("systemctl", "daemon-reload")); err != nil {
				return err
			}
			if restart && system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", unit)) {
				_, err := e.X.Run(ctx, system.C("systemctl", "restart", unit))
				return err
			}
			return nil
		}})
}

// unitEnabledStep enables a unit at boot without starting it now.
func unitEnabledStep(step, unit string) engine.Step {
	return engine.CommandStep(step, "enable "+unit, system.C("systemctl", "is-enabled", "--quiet", unit), system.C("systemctl", "enable", unit))
}

// systemUserStep creates a locked system account with no home and no shell.
func systemUserStep(step, name string) engine.Step {
	return engine.Step{
		Name: step,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			if _, err := e.X.LookupUser(name); err == nil {
				return engine.Converged(), nil
			}
			return engine.Pending("create system user %s", name), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			_, err := e.X.Run(ctx, system.C("useradd", "--system", "--user-group", "--no-create-home",
				"--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", name))
			return err
		},
	}
}

// caddyBinaryStep installs the manifest's Caddy release, checked against the
// manifest's SHA-512, root-owned in /usr/local/bin.
func caddyBinaryStep() engine.Step {
	return engine.Step{
		Name: "caddy",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			out, err := system.Output(ctx, e.X, system.C(previews.CaddyBin, "version"))
			if err != nil {
				return engine.Pending("install caddy %s", e.M.Caddy.Version), nil
			}
			if !strings.HasPrefix(out, "v"+e.M.Caddy.Version+" ") && out != "v"+e.M.Caddy.Version {
				return engine.Pending("move caddy to %s (have %s)", e.M.Caddy.Version, firstField(out)), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			want := e.M.Caddy.SHA512[e.Facts.Arch]
			if want == "" {
				return fmt.Errorf("release %s has no caddy checksum for %s", e.M.Release, e.Facts.Arch)
			}
			dir, cleanup, err := rootTempDir(ctx, e)
			if err != nil {
				return err
			}
			defer cleanup()
			tarball := dir + "/caddy.tar.gz"
			if _, err := e.X.Run(ctx, curl(e.M.CaddyURL(e.Facts.Arch), tarball)); err != nil {
				return err
			}
			sum, err := system.Output(ctx, e.X, system.C("sha512sum", tarball))
			if err != nil {
				return err
			}
			if got := firstField(sum); got != want {
				return fmt.Errorf("caddy tarball checksum %s does not match the release manifest (%s); refusing to install", got, want)
			}
			if _, err := e.X.Run(ctx, system.C("tar", "--no-same-owner", "-xzf", tarball, "-C", dir, "caddy")); err != nil {
				return err
			}
			return installBinary(e, dir+"/caddy", previews.CaddyBin)
		},
	}
}

// previewsSyncStep publishes the agent's current previews once, so the
// status file exists and matches the config as soon as apply finishes. The
// service keeps it current afterwards.
func previewsSyncStep() engine.Step {
	return engine.Step{
		Name: "previews-sync",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			st, ok := previews.ReadStatus(e)
			lo, hi := e.Cfg.PreviewPorts()
			switch {
			case !ok:
				return engine.Pending("publish the agent's previews"), nil
			case st.Agent != e.Cfg.Users.Agent.Name || st.Ports != [2]int{lo, hi} || !slices.Equal(st.Skip, e.Cfg.PreviewSkipped()):
				return engine.Pending("publish the agent's previews for the new config"), nil
			case st.Render < previews.Render:
				return engine.Pending("publish the agent's previews with this keelbox's proxy settings"), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			_, err := previews.Sync(ctx, e)
			return err
		},
	}
}

func (Previews) Verify(ctx context.Context, e *engine.Env) []engine.Finding {
	const mod = "previews"
	var out []engine.Finding
	st, found := previews.ReadStatus(e)
	retry := ". Retry with " + adminCommand(e, "sudo systemctl restart "+previews.SyncUnit)
	switch {
	case !found:
		out = append(out, fail(mod, "service", "no status from "+previews.SyncUnit+retry))
		return out
	case !st.Tailnet.Connected:
		out = append(out, warn(mod, "tailnet", "previews need a tailnet connection. To connect, "+TailnetJoin(e)))
	case !st.Tailnet.HTTPS:
		out = append(out, warn(mod, "tailnet", "HTTPS certificates are off. As tailnet admin, enable them on the DNS page of the Tailscale admin console"+retry))
	default:
		out = append(out, ok(mod, "tailnet", "certificates for "+st.Tailnet.Name))
	}
	if st.Tailnet.Connected && st.Tailnet.HTTPS && st.Error != "" {
		out = append(out, fail(mod, "service", "preview sync failed: "+st.Error+retry))
	} else if age := time.Since(st.Updated); age > 30*time.Minute {
		out = append(out, warn(mod, "service", fmt.Sprintf("preview sync last ran %s ago, more than three 10-minute intervals ago", age.Round(time.Minute))+retry))
	} else {
		out = append(out, ok(mod, "service", plural(len(st.Previews), "preview", "previews")+" published"))
	}
	for _, p := range st.Problems {
		out = append(out, warn(mod, "agent-file", p+". Correct the preview entries with keelbox ssh "+e.Cfg.Box+", then editor ~/"+previews.AgentFile))
	}

	// Caddy must listen on tailnet addresses and nowhere else.
	ss, err := system.Output(ctx, e.X, system.C("ss", "-Hltnp"))
	if err != nil {
		out = append(out, fail(mod, "binding", "could not check Caddy's listeners: "+err.Error()+". As owner, restore ss if missing and retry with "+adminCommand(e, "sudo ss -Hltnp")))
	} else {
		var bad, good []string
		for ap, proc := range previews.Listeners(ss) {
			if !strings.Contains(proc, `"caddy"`) {
				continue
			}
			if previews.InTailnet(ap.Addr()) {
				good = append(good, ap.String())
			} else {
				bad = append(bad, ap.String())
			}
		}
		switch {
		case len(bad) > 0:
			stop := "sudo systemctl stop " + strings.Join([]string{previews.TimerUnit, previews.PathUnit, previews.SyncUnit, previews.CaddyUnit}, " ")
			out = append(out, fail(mod, "binding", "Caddy listens off the tailnet at "+strings.Join(bad, ", ")+". Identify the conflicting listener with "+adminCommand(e, "sudo ss -Hltnp")+". Stop it and remove the binding. For keelbox previews, stop sync and Caddy with "+stop+". Then run keelbox apply "+e.Cfg.Box))
		case len(good) > 0:
			out = append(out, ok(mod, "binding", "Caddy listens on tailnet addresses only"))
		default:
			out = append(out, ok(mod, "binding", "Caddy is not listening (nothing to serve)"))
		}
	}
	if deny, _ := system.Output(ctx, e.X, system.C("systemctl", "show", "-p", "IPAddressDeny", "--value", previews.CaddyUnit)); deny == "" {
		out = append(out, fail(mod, "caddy-sandbox", previews.CaddyUnit+" has no IPAddressDeny, so run keelbox apply "+e.Cfg.Box))
	}
	out = append(out, verifyPreviewFirewall(ctx, e))
	return out
}

// Check the numbered rules so the owner can identify the offending
// entry even when earlier rules admit only this machine or its containers.
func verifyPreviewFirewall(ctx context.Context, e *engine.Env) engine.Finding {
	const mod = "previews"
	if !e.Cfg.FirewallEnabled() {
		return warn(mod, "firewall", "ufw is disabled in the config. Set host.firewall.enabled: true and run keelbox apply "+e.Cfg.Box)
	}
	s, _ := readUFW(ctx, e)
	if !s.active || !s.denyIn {
		return s.finding(e, mod, "firewall")
	}
	out, err := system.Output(ctx, e.X, system.C("ufw", "status", "numbered"))
	if err != nil {
		return fail(mod, "firewall", "could not check the preview port rules. Inspect them with "+adminCommand(e, "sudo ufw status numbered"))
	}
	lo, hi := e.Cfg.PreviewPorts()
	skip := e.Cfg.PreviewSkipped()
	for line := range strings.SplitSeq(out, "\n") {
		index, rule, numbered := strings.Cut(line, "]")
		rule, _, _ = strings.Cut(rule, "#")
		f := strings.Fields(rule)
		i := slices.Index(f, "ALLOW")
		if !numbered || i < 1 || !portRuleOverlaps(f[0], lo, hi, skip) {
			continue
		}
		var r inventory.Inbound
		if on := slices.Index(f[:i], "on"); on >= 0 && on+1 < i {
			r.Interface = f[on+1]
		}
		from := f[i+1:]
		if len(from) > 0 && from[0] == "IN" {
			from = from[1:]
		}
		if len(from) > 0 {
			r.From = from[0]
		}
		if r.Interface == "tailscale0" || s.localOnly(r) {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(index, "[")))
		if err == nil && n > 0 {
			return fail(mod, "firewall", "a ufw rule admits preview ports off the tailnet ("+strings.TrimSpace(line)+"). As owner, check its number with "+adminCommand(e, "sudo ufw status numbered")+", then if unchanged run sudo ufw delete "+strconv.Itoa(n))
		}
	}
	detail := fmt.Sprintf("ports %d-%d from other computers admitted only on tailscale0", lo, hi)
	if note := e.Cfg.PreviewSkipNote(); note != "" {
		detail += "; " + note
	}
	return ok(mod, "firewall", detail)
}

// portRuleOverlaps reports whether a ufw "To" column such as 8401/tcp,
// 8400:8500/tcp or Anywhere admits a TCP port in lo-hi that previews use:
// one not in skip, which host.firewall.allow keeps open on purpose.
func portRuleOverlaps(to string, lo, hi int, skip []int) bool {
	if to == "Anywhere" || to == "Anywhere (v6)" {
		return true
	}
	spec, proto, _ := strings.Cut(to, "/")
	if proto == "udp" {
		return false // previews are HTTPS: TCP only
	}
	for _, part := range strings.Split(spec, ",") {
		a, b, isRange := strings.Cut(part, ":")
		var x, y int
		if _, err := fmt.Sscan(a, &x); err != nil {
			continue
		}
		y = x
		if isRange {
			if _, err := fmt.Sscan(b, &y); err != nil {
				continue
			}
		}
		for q := max(x, lo); q <= min(y, hi); q++ {
			if !slices.Contains(skip, q) {
				return true
			}
		}
	}
	return false
}

// PreviewsSummary is one line for keelbox status.
func PreviewsSummary(e *engine.Env) string {
	st, ok := previews.ReadStatus(e)
	switch {
	case !ok:
		return "not set up yet (keelbox apply)"
	case st.Error != "":
		if !st.Tailnet.Connected {
			return "not on the tailnet"
		}
		if !st.Tailnet.HTTPS {
			return "tailnet HTTPS certificates off"
		}
		return "error, see keelbox doctor"
	}
	var urls []string
	for _, p := range st.Previews {
		urls = append(urls, p.Name+" "+p.URL)
	}
	if len(urls) == 0 {
		return "none"
	}
	return strings.Join(urls, ", ")
}
