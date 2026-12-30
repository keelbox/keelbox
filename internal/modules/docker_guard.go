package modules

import (
	"context"
	_ "embed"
	"regexp"
	"slices"
	"strings"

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
	"en+", "eth+", "wl+", "ww+", "bond+",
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
RemainAfterExit=yes
ExecStart=` + dockerGuardScript + `

[Install]
WantedBy=docker.service
`

func dockerGuardSteps(c *config.Config) []engine.Step {
	rerun := func(ctx context.Context, e *engine.Env) error {
		// Also discover before the first restart of a daemon being adopted.
		if !system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", "docker.service")) {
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

// Review uses the same system daemon, bridge option and fallback as the script.
func reviewBridges(ctx context.Context, x system.Executor, running bool) []string {
	if running {
		ids, err := system.Output(ctx, x, system.C("docker", "-H", inventory.DockerSocket, "network", "ls", "-q", "--no-trunc", "--filter", "driver=bridge"))
		if err == nil {
			if ids == "" {
				return nil
			}
			args := []string{"-H", inventory.DockerSocket, "network", "inspect", "--format", bridgeFormat}
			if r, err := x.Run(ctx, system.C("docker", append(args, strings.Fields(ids)...)...)); err == nil {
				return customBridges(r.Stdout)
			}
		}
	}
	data, _ := x.ReadFile(dockerBridges)
	return customBridges(string(data))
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

func verifyDockerGuard(ctx context.Context, e *engine.Env) engine.Finding {
	const check = "docker-inbound-guard"
	broken := func(reason, unit string) engine.Finding {
		return fail("runtime", check, reason+". Published ports may be public. Run "+adminCommand(e, "sudo systemctl restart "+unit))
	}
	data, _ := e.X.ReadFile(dockerBridges)
	bridges := append([]string{"docker+", "br-+"}, customBridges(string(data))...)
	for _, ipt := range []string{"iptables", "ip6tables"} {
		rules := func(chain string) []string {
			out, err := system.Output(ctx, e.X, system.C(ipt, "-S", chain))
			if err != nil {
				return nil
			}
			return strings.Split(out, "\n")
		}
		forward := rules("FORWARD")
		user := slices.Index(forward, "-A FORWARD -j DOCKER-USER")
		docker := slices.Index(forward, "-A FORWARD -j DOCKER-FORWARD")
		if user < 0 || docker >= 0 && docker < user {
			return broken(ipt+" FORWARD lacks a jump to DOCKER-USER before Docker's forwarding rules", "docker.service")
		}
		jumps := rules("DOCKER-USER")
		first := slices.IndexFunc(jumps, func(line string) bool { return strings.HasPrefix(line, "-A ") })
		if first < 0 || jumps[first] != "-A DOCKER-USER -j KEELBOX-DOCKER" {
			return broken(ipt+" DOCKER-USER does not jump to KEELBOX-DOCKER first", dockerGuardName)
		}
		guard := rules("KEELBOX-DOCKER")
		for _, dev := range bridges {
			if !slices.Contains(guard, "-A KEELBOX-DOCKER -o "+dev+" -m conntrack --ctstate NEW -j DROP") {
				return broken(ipt+" KEELBOX-DOCKER lacks the drop for "+dev, dockerGuardName)
			}
		}
		if !slices.Contains(guard, "-A KEELBOX-DOCKER -m conntrack --ctstate NEW -m conntrack --ctstate DNAT -j DROP") {
			return broken(ipt+" KEELBOX-DOCKER lacks the DNAT drop", dockerGuardName)
		}
	}
	if system.Succeeds(ctx, e.X, system.C("systemctl", "is-failed", "--quiet", dockerGuardEarly)) {
		return broken("The early Docker guard failed at startup", dockerGuardEarly+" && sudo systemctl restart "+dockerGuardName)
	}
	return ok("runtime", check, "IPv4 and IPv6 DOCKER-USER jump first to KEELBOX-DOCKER with bridge and DNAT drops")
}
