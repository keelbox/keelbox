package modules

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/system"
)

const (
	dockerGuardScript = "/usr/local/lib/keelbox/docker-user-guard.sh"
	dockerGuardName   = "keelbox-docker-guard.service"
	dockerGuardUnit   = unitDir + dockerGuardName
	dockerGuardEarly  = "keelbox-docker-guard-early.service"
	dockerBridges     = "/var/lib/keelbox/docker-bridges"
	bridgeFormat      = `{{with .Options}}{{index . "com.docker.network.bridge.name"}}{{end}}`
)

// iptables output interface patterns shared by the guard and Review.
// Explicit Docker bridge names take precedence over these conventions (ADR 0150).
var routedInterfaces = []string{
	"eno+", "enp+", "ens+", "enx+", "enP+", "end+", "enX+", "enu+",
	"eth0+", "eth1+", "eth2+", "eth3+", "eth4+", "eth5+", "eth6+", "eth7+", "eth8+", "eth9+",
	"wlan+", "wlp+", "wlo+", "wls+", "wlx+", "wwan+", "wwp+", "wwo+", "wws+", "wwx+", "bond+",
	"wg+", "tun+", "tap+", "ppp+", "tailscale+", "zt+",
	"cni+", "flannel+", "cali+", "vxlan.calico", "vxlan-v6.calico", "wireguard.cali", "cilium+", "lxc+", "kube+",
	"virbr+", "vnet+", "lxdbr+", "incusbr+", "vmbr+",
}

//go:embed docker-user-guard.sh
var dockerGuardTemplate string

// Published ports on the system daemon see DNAT before UFW's input
// rules. Allow exceptions match the original destination port.
func dockerGuardScriptText(c *config.Config) string {
	v4, v6 := dockerGuardAllow(c.AllowRules())
	return strings.NewReplacer(
		"@CACHE@", dockerBridges,
		"@BRIDGE_FORMAT@", bridgeFormat,
		"@ALLOW4@", strings.Join(v4, "\n"),
		"@ALLOW6@", strings.Join(v6, "\n"),
		"@INTERFACES@", strings.Join(routedInterfaces, " "),
	).Replace(dockerGuardTemplate)
}

// A oneshot without RemainAfterExit runs on every start, including restarts.
// A failed Want does not stop Docker or the guard that follows it.
const dockerGuardEarlyText = `# Managed by keelbox.
[Unit]
Description=keelbox: install the forwarding guard before Docker starts
After=ufw.service
Before=docker.service

[Service]
Type=oneshot
TimeoutStartSec=140
ExecStart=` + dockerGuardScript + ` early

[Install]
WantedBy=docker.service
`

const dockerGuardUnitText = `# Managed by keelbox.
[Unit]
Description=keelbox: drop inbound connections to system Docker containers from public interfaces
After=docker.service
PartOf=docker.service

[Service]
Type=oneshot
TimeoutStartSec=140
RemainAfterExit=yes
ExecStart=` + dockerGuardScript + `

[Install]
WantedBy=docker.service
`

func dockerGuardSteps(c *config.Config) []engine.Step {
	rerun := func(ctx context.Context, e *engine.Env) error {
		// Also discover before the first restart of a daemon being adopted.
		if !dockerRunning(ctx, e.X) {
			return nil // the service step starts the guard after Docker
		}
		_, err := e.X.Run(ctx, system.C("systemctl", "restart", dockerGuardName))
		return err
	}
	return []engine.Step{
		unitFileStep("docker-guard-unit", dockerGuardName, dockerGuardUnitText, false),
		engine.FileStep("docker-guard-script", engine.File{Path: dockerGuardScript, Content: []byte(dockerGuardScriptText(c)), Mode: 0o755, OnChange: rerun}),
		unitFileStep("docker-guard-early-unit", dockerGuardEarly, dockerGuardEarlyText, false),
		unitEnabledStep("docker-guard-early-service", dockerGuardEarly),
	}
}

var bridgeName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,15}$`)

func customBridges(names string) []string {
	var bridges []string
	for name := range strings.SplitSeq(names, "\n") {
		if bridgeName.MatchString(name) && !strings.HasPrefix(name, "docker") && !strings.HasPrefix(name, "br-") {
			bridges = append(bridges, name)
		}
	}
	return bridges
}

// Both filters inspect the same system daemon. They cover different
// prefixes, so keep the raw names until each has checked them.
func dockerBridgeNames(ctx context.Context, x system.Executor) (string, error) {
	list := system.C("docker", "-H", inventory.DockerSocket, "network", "ls", "-q", "--no-trunc", "--filter", "driver=bridge")
	list.Timeout = 20 * time.Second
	ids, err := system.Output(ctx, x, list)
	if err != nil || ids == "" {
		return "", err
	}
	args := []string{"-H", inventory.DockerSocket, "network", "inspect", "--format", bridgeFormat}
	inspect := system.C("docker", append(args, strings.Fields(ids)...)...)
	inspect.Timeout = 20 * time.Second
	r, err := x.Run(ctx, inspect)
	return r.Stdout, err
}

// Review uses the same system daemon, bridge option and fallback as the script.
func reviewBridges(ctx context.Context, x system.Executor, running bool) []string {
	return customBridges(reviewBridgeNames(ctx, x, running))
}

func reviewBridgeNames(ctx context.Context, x system.Executor, running bool) string {
	if running {
		if names, err := dockerBridgeNames(ctx, x); err == nil {
			return names
		}
	}
	data, _ := x.ReadFile(dockerBridges)
	return string(data)
}

func dockerRunning(ctx context.Context, x system.Executor) bool {
	return system.Succeeds(ctx, x, system.C("systemctl", "is-active", "--quiet", "docker.service"))
}

func dockerMissing(ctx context.Context, x system.Executor) bool {
	state, _ := system.Output(ctx, x, system.C("systemctl", "show", "-p", "LoadState", "--value", "docker.service"))
	return state == "not-found"
}

func dockerGuardEnabled(ctx context.Context, x system.Executor) bool {
	return system.Succeeds(ctx, x, system.C("systemctl", "is-enabled", "--quiet", dockerGuardName))
}

func guardReturns(dev string, bridges []string) bool {
	if slices.Contains(bridges, dev) {
		return false
	}
	for _, pattern := range routedInterfaces {
		prefix, wildcard := strings.CutSuffix(pattern, "+")
		if dev == prefix || wildcard && strings.HasPrefix(dev, prefix) {
			return true
		}
	}
	return false
}

// iptables-nft rejects a whole table for native rules in unrelated chains.
// An empty slice means a missing chain, nil an unavailable IPv6 filter.
func dockerFilter(ctx context.Context, e *engine.Env, ipt, chain string) ([]string, error) {
	cmd := system.C(ipt, "-w", "10", "-S", chain)
	r, err := e.X.Run(ctx, cmd)
	if err == nil {
		return strings.Split(r.Stdout, "\n"), nil
	}
	if r.ExitCode != 4 && !strings.Contains(r.Stderr, "incompatible") {
		if chain != "FORWARD" {
			if forward, err := dockerFilter(ctx, e, ipt, "FORWARD"); err != nil || forward == nil {
				return nil, err
			}
			return []string{}, nil
		}
		if ipt == "ip6tables" {
			return nil, nil
		}
	}
	return nil, fmt.Errorf("could not read %s %s. Check %s", ipt, chain, adminCommand(e, "sudo "+cmd.String()))
}

func ipv6Disabled(x system.Executor) bool {
	disabled := func(path string) bool {
		b, err := x.ReadFile(path)
		return err == nil && strings.TrimSpace(string(b)) == "1"
	}
	if disabled("/sys/module/ipv6/parameters/disable") {
		return true
	}
	// An interface can turn IPv6 back on without changing conf/all.
	if !disabled("/proc/sys/net/ipv6/conf/all/disable_ipv6") {
		return false
	}
	addrs, err := x.ReadFile("/proc/net/if_inet6")
	return err == nil && len(addrs) == 0
}

func missingBridgeDrop(rules, bridges []string) string {
	for _, dev := range bridges {
		if !slices.Contains(rules, "-A KEELBOX-DOCKER -o "+dev+" -m conntrack --ctstate NEW -j DROP") {
			return dev
		}
	}
	return ""
}

// An active oneshot may predate a network. Restarting just the guard
// discovers the new names and updates both the rules and the early cache.
func dockerGuardServiceStep() engine.Step {
	s := engine.ServiceStep("docker-guard-service", dockerGuardName)
	s.VerifiedSeparately = true // verifyDockerGuard already inspects live networks.
	check := s.Check
	s.Check = func(ctx context.Context, e *engine.Env) (engine.Status, error) {
		st, err := check(ctx, e)
		if err != nil || !st.OK {
			return st, err
		}
		bridges := reviewBridges(ctx, e.X, dockerRunning(ctx, e.X))
		if len(bridges) == 0 {
			return st, nil
		}
		for _, ipt := range []string{"iptables", "ip6tables"} {
			rules, err := dockerFilter(ctx, e, ipt, "KEELBOX-DOCKER")
			if err != nil {
				return engine.Status{}, err
			}
			if rules == nil {
				continue
			}
			if dev := missingBridgeDrop(rules, bridges); dev != "" {
				return engine.Pending("refresh %s for %s bridge %s", dockerGuardName, ipt, dev), nil
			}
		}
		return st, nil
	}
	s.Apply = func(ctx context.Context, e *engine.Env) error {
		if !dockerGuardEnabled(ctx, e.X) {
			if _, err := e.X.Run(ctx, system.C("systemctl", "enable", dockerGuardName)); err != nil {
				return err
			}
		}
		_, err := e.X.Run(ctx, system.C("systemctl", "restart", dockerGuardName))
		return err
	}
	return s
}

// iptables -S puts a direct verdict last. A policy or a jump (including
// ts-forward) is not itself an ACCEPT. Comments do not narrow a rule.
var forwardComment = regexp.MustCompile(` -m comment --comment ("([^"\\]|\\.)*"|[^ ]+)`)
var returnTraffic = regexp.MustCompile(` -m (conntrack --ctstate|state --state) (RELATED,ESTABLISHED|ESTABLISHED,RELATED) `)

func verifyDockerGuard(ctx context.Context, e *engine.Env) engine.Finding {
	const check = "docker-inbound-guard"
	broken := func(reason, unit string) engine.Finding {
		return fail("runtime", check, reason+". Published ports may be public. Run "+adminCommand(e, "sudo systemctl restart "+unit))
	}
	running := dockerRunning(ctx, e.X)
	if !e.Cfg.Docker() && !running && dockerMissing(ctx, e.X) {
		// 0.7.0 ignored "remove" and would reinstall the blanket drop.
		detail := "docker.service is missing. "
		if script, _ := e.X.ReadFile(dockerGuardScript); string(script) != dockerGuardScriptText(e.Cfg) {
			detail += "First update the guard with keelbox apply " + e.Cfg.Box + ". "
		}
		remove := "sudo systemctl disable --now " + dockerGuardName + " " + dockerGuardEarly +
			" && sudo " + dockerGuardScript + " remove && sudo rm -f " + dockerGuardScript
		return warn("runtime", check, detail+"If you removed Docker, remove the guard with "+adminCommand(e, remove))
	}
	data, readErr := e.X.ReadFile(dockerDaemon)
	cfg, err := parseDaemonJSON(dockerDaemon, data)
	if err != nil || readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
		return warn("runtime", check, "Cannot check Docker's firewall settings. Correct the file with "+adminCommand(e, "sudoedit "+dockerDaemon))
	}
	if cfg["firewall-backend"] == "nftables" {
		return warn("runtime", check, "The Docker guard does not apply to the native nftables backend. Filter published ports yourself or set \"firewall-backend\" to \"iptables\" with "+adminCommand(e, "sudoedit "+dockerDaemon))
	}
	bridges := append([]string{"docker+", "br-+"}, reviewBridges(ctx, e.X, running)...)
	var guarded, details []string
	var unavailableIPv6 bool
	var earlyAccept string
	for _, ipt := range []string{"iptables", "ip6tables"} {
		family := "IPv4"
		if ipt == "ip6tables" {
			family = "IPv6"
		}
		if cfg[ipt] == false {
			details = append(details, family+" unguarded (\""+ipt+"\": false in "+dockerDaemon+")")
			continue
		}
		if ipt == "ip6tables" && ipv6Disabled(e.X) {
			details = append(details, "IPv6 disabled on the host")
			continue
		}
		rules, err := dockerFilter(ctx, e, ipt, "FORWARD")
		if err != nil {
			return fail("runtime", check, err.Error())
		}
		if rules == nil {
			unavailableIPv6 = true
			continue
		}
		user := slices.Index(rules, "-A FORWARD -j DOCKER-USER")
		docker := slices.Index(rules, "-A FORWARD -j DOCKER-FORWARD")
		if user < 0 || docker >= 0 && docker < user {
			if !running {
				return fail("runtime", check, ipt+" FORWARD lacks Docker's jump and docker.service is inactive. Check "+adminCommand(e, "sudo systemctl status docker.service"))
			}
			return broken(ipt+" FORWARD lacks a jump to DOCKER-USER before Docker's forwarding rules. Restarting Docker stops containers without a restart policy", "docker.service")
		}
		for _, rule := range rules[:user] {
			if !strings.HasPrefix(rule, "-A FORWARD ") || !strings.HasSuffix(rule, " -j ACCEPT") {
				continue
			}
			plain := forwardComment.ReplaceAllString(rule, "")
			if returnTraffic.MatchString(plain) {
				continue
			}
			fix := ". Move the rule after DOCKER-USER where it is installed. Restarting Docker stops containers without a restart policy. To put Docker's jump first now, run " + adminCommand(e, "sudo systemctl restart docker.service")
			if plain == "-A FORWARD -j ACCEPT" {
				return fail("runtime", check, ipt+" "+rule+" accepts all traffic before DOCKER-USER"+fix)
			}
			if earlyAccept == "" {
				earlyAccept = ipt + " " + rule + " accepts matching traffic before DOCKER-USER" + fix
			}
		}
		rules, err = dockerFilter(ctx, e, ipt, "DOCKER-USER")
		if err != nil {
			return fail("runtime", check, err.Error())
		}
		first := slices.IndexFunc(rules, func(line string) bool { return strings.HasPrefix(line, "-A DOCKER-USER ") })
		if first < 0 || rules[first] != "-A DOCKER-USER -j KEELBOX-DOCKER" {
			return broken(ipt+" DOCKER-USER does not jump to KEELBOX-DOCKER first", dockerGuardName)
		}
		rules, err = dockerFilter(ctx, e, ipt, "KEELBOX-DOCKER")
		if err != nil {
			return fail("runtime", check, err.Error())
		}
		if dev := missingBridgeDrop(rules, bridges); dev != "" {
			return broken(ipt+" KEELBOX-DOCKER lacks the drop for "+dev, dockerGuardName)
		}
		if !slices.Contains(rules, "-A KEELBOX-DOCKER -m conntrack --ctstate NEW -m conntrack --ctstate DNAT -j DROP") {
			return broken(ipt+" KEELBOX-DOCKER lacks the DNAT drop", dockerGuardName)
		}
		guarded = append(guarded, family)
	}
	if system.Succeeds(ctx, e.X, system.C("systemctl", "is-failed", "--quiet", dockerGuardEarly)) {
		return broken("The early Docker guard failed at startup", dockerGuardEarly+" && sudo systemctl restart "+dockerGuardName)
	}
	if earlyAccept != "" {
		if unavailableIPv6 {
			earlyAccept = "IPv6 unguarded. " + earlyAccept
		}
		return warn("runtime", check, earlyAccept)
	}
	if unavailableIPv6 {
		return warn("runtime", check, "IPv6 unguarded. Published ports may be public. Check "+adminCommand(e, "sudo ip6tables -w 10 -S FORWARD"))
	}
	if e.Cfg.Docker() {
		if st, _ := engine.ServiceStep("docker-guard-service", dockerGuardName).Check(ctx, e); !st.OK {
			return warn("runtime", check, "To "+st.Detail+", run keelbox apply "+e.Cfg.Box)
		}
	}
	if len(guarded) > 0 {
		details = append(details, "DOCKER-USER jumps first to KEELBOX-DOCKER with bridge and DNAT drops for "+strings.Join(guarded, " and "))
	}
	return ok("runtime", check, strings.Join(details, ". "))
}
