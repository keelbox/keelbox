package modules

import (
	"context"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

var guestBridge = regexp.MustCompile(`^(lxdbr|incusbr|virbr|vmbr|lxcbr|br[0-9]|br-)`)
var vpnInterface = regexp.MustCompile(`^(wg|tun|tap|ppp|zt)`)

// A LAN bridge can be the server's own uplink in either address family.
func defaultUplinks(ctx context.Context, x system.Executor) map[string]bool {
	uplinks := map[string]bool{}
	for _, cmd := range []system.Cmd{system.C("ip", "route", "show", "default"), system.C("ip", "-6", "route", "show", "default")} {
		routes, err := system.Output(ctx, x, cmd)
		if err != nil {
			continue
		}
		fields := strings.Fields(routes)
		for i, field := range fields {
			if field == "dev" && i+1 < len(fields) {
				uplinks[fields[i+1]] = true
			}
		}
	}
	return uplinks
}

// Docker enables forwarding even on a machine with just one uplink, and
// Tailscale accepts its own forwarded traffic ahead of UFW. Skip both.
// Look for a guest or VPN network, or two other addressed interfaces.
// The switch alone says nothing about which packets actually pass.
func routingImpact(ctx context.Context, e *engine.Env, active bool) *engine.ImpactItem {
	on := func(path string) bool {
		b, err := e.X.ReadFile(path)
		return err == nil && strings.TrimSpace(string(b)) == "1"
	}
	v4, v6 := on("/proc/sys/net/ipv4/ip_forward"), on("/proc/sys/net/ipv6/conf/all/forwarding")
	if !v4 && !v6 {
		return nil
	}
	defaults, _, _ := ufwDefaults(e)
	if defaults["DEFAULT_FORWARD_POLICY"] == "ACCEPT" {
		return nil
	}
	addrs, err := system.Output(ctx, e.X, system.C("ip", "-o", "addr", "show"))
	if err != nil {
		return &engine.ImpactItem{Group: engine.ImpactChanges, Subject: "routing", Detail: "Forwarding is on. Check interfaces and routed rules with ip -o addr show and sudo ufw show added."}
	}
	docker := dockerRunning(ctx, e.X)
	bridges := outboundBridgeNames(reviewBridgeNames(ctx, e.X, docker))
	uplinks := defaultUplinks(ctx, e.X)
	tailscale := false
	var devices, guests, inputs []string
	for line := range strings.SplitSeq(addrs, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		name, _, _ := strings.Cut(f[1], "@")
		if strings.HasPrefix(name, "tailscale") {
			tailscale = true
			continue
		}
		if !bridgeName.MatchString(name) || strings.HasPrefix(name, "-") || name == "lo" || strings.HasPrefix(name, "veth") ||
			dockerBridge.MatchString(name) || slices.Contains(bridges, name) || slices.Contains(devices, name) {
			continue
		}
		p, err := netip.ParsePrefix(f[3])
		if err != nil || p.Addr().Is4() && !v4 || p.Addr().Is6() && !v6 {
			continue
		}
		guest := guestBridge.MatchString(name) && !uplinks[name]
		vpn := vpnInterface.MatchString(name)
		if !guest && !vpn && !p.Addr().IsGlobalUnicast() {
			continue
		}
		devices = append(devices, name)
		if guest {
			guests = append(guests, name)
		}
		if guest || vpn {
			inputs = append(inputs, name)
		}
	}
	gate := !active
	if len(inputs) == 0 {
		if active || len(devices) < 2 {
			return nil
		}
		// Docker or Tailscale can explain forwarding. Mention only
		// possible downstream interfaces when we know the uplinks.
		if docker || tailscale {
			devices = slices.DeleteFunc(devices, func(name string) bool { return uplinks[name] })
			if len(uplinks) == 0 || len(devices) == 0 {
				return nil
			}
			gate = false
		}
	}
	item := &engine.ImpactItem{Group: engine.ImpactCuts, Subject: "routing", Gate: gate,
		Detail: "Enabling UFW can block routed traffic on " + listAnd(devices) + " unless another rule accepts it."}
	if active {
		item.Group = engine.ImpactKeeps
		item.Detail = "UFW is already on. If routed traffic stopped on " + listAnd(devices) + ", check sudo ufw status verbose."
	}
	if len(inputs) == 0 {
		return item
	}
	var rules []string
	for _, dev := range inputs {
		rules = append(rules, "sudo ufw route allow in on "+dev)
	}
	item.Hint = "Run only the rule for each trusted incoming interface. " + strings.Join(rules, " or ")
	for _, dev := range guests {
		prefix := "sudo ufw allow in on " + dev + " to any port "
		item.Hint += ". For guest DHCP and DNS on " + dev + ", run " + prefix + "67 proto udp and " + prefix + "53"
		if v6 {
			item.Hint += ". For DHCPv6, run " + prefix + "547 proto udp"
		}
	}
	return item
}
