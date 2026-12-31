package modules

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/version"
)

// nft supports a trailing wildcard, so cover new br-<hex> networks as
// soon as Docker creates them. Exclude other bridges already on the box.
var dockerBridge = regexp.MustCompile(`^(docker0|docker_gwbridge|br-[a-f0-9]{12})$`)
var otherBridge = regexp.MustCompile(`^br-[a-f0-9][a-zA-Z0-9_.-]{0,11}$`)

type outboundNet struct {
	connected, skipped, other []string
	bridges                   []string
	dns                       []netip.AddrPort
	probe                     netip.Addr
}

// Internet-only also applies to an existing daemon on a basics box.
// A failed inspection must not replace a working limit with a partial one.
func outboundBridges(ctx context.Context, e *engine.Env) ([]string, error) {
	if found, ok := ctx.Value(watchBridgesKey{}).(watchBridges); ok {
		return found.names, found.err
	}
	// A network can disappear between ls and inspect. Retry both.
	return findOutboundBridges(ctx, e, 2, 20*time.Second)
}

func findOutboundBridges(ctx context.Context, e *engine.Env, tries int, limit time.Duration) ([]string, error) {
	if dockerRunning(ctx, e.X) {
		for range tries {
			attempt, cancel := context.WithTimeout(ctx, limit)
			names, err := dockerBridgeNames(attempt, e.X)
			cancel()
			if err == nil {
				return outboundBridgeNames(names), nil
			}
		}
		e.Printf("  warning  Cannot check system Docker bridges. Keeping known names. New bridges may miss internet-only limits. Check sudo docker network ls and run keelbox apply %s\n", e.Cfg.Box)
	} else if dockerMissing(ctx, e.X) {
		return nil, nil
	}
	// Never wake Docker. An interrupted change can leave different names
	// in the boot file and the live table. The guard cache omits prefixes.
	live, err := existingNet(ctx, e)
	if err != nil {
		return nil, err
	}
	names, _ := rootRecord(e, dockerBridges)
	previous, _ := rootRecord(e, agentNetRules)
	for line := range strings.Lines(previous + "\n" + live) {
		if strings.Contains(line, `comment "custom Docker bridge"`) {
			if f := ruleFields(line); len(f) >= 2 && f[0] == "iifname" {
				names += "\n" + strings.Trim(f[1], `"`)
			}
		}
	}
	return outboundBridgeNames(names), nil
}

func outboundBridgeNames(names string) []string {
	var bridges []string
	for dev := range strings.SplitSeq(names, "\n") {
		if bridgeName.MatchString(dev) && !dockerBridge.MatchString(dev) {
			bridges = append(bridges, dev)
		}
	}
	return uniqueSorted(bridges)
}

func uniqueSorted(s []string) []string {
	slices.Sort(s)
	return slices.Compact(s)
}

// A route without a gateway can be a VPN's default route in pieces.
// Apply the same upper bound to interface masks and to on-link routes.
func (n *outboundNet) prefix(p netip.Prefix, connected bool) bool {
	if !p.IsValid() {
		return false
	}
	p = p.Masked()
	for _, cidr := range config.PrivateRanges {
		r := netip.MustParsePrefix(cidr)
		if r.Bits() <= p.Bits() && r.Contains(p.Addr()) {
			return true
		}
	}
	if p.Addr().Is4() && p.Bits() < 16 || p.Addr().Is6() && p.Bits() < 48 {
		n.skipped = append(n.skipped, p.String())
		return false
	}
	if connected {
		n.connected = append(n.connected, p.String())
	}
	return connected
}

func outboundFacts(ctx context.Context, e *engine.Env) (outboundNet, error) {
	var n outboundNet
	bridges, err := outboundBridges(ctx, e)
	if err != nil {
		return n, err
	}
	n.bridges = bridges
	// Docker has its own command timeouts. Give addresses, routes and DNS
	// their full five seconds even after a slow inspection.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	n.connected = append(n.connected, config.PrivateRanges...)
	n.connected = append(n.connected, "169.254.0.0/16", "fe80::/10", "fd00:ec2::254/128")
	var links []struct {
		Ifname   string
		LinkType string `json:"link_type"`
		Flags    []string
		Info     []struct {
			Local     netip.Addr
			PrefixLen int
		} `json:"addr_info"`
	}
	out, err := system.Output(ctx, e.X, system.C("ip", "-j", "address", "show"))
	if err != nil || json.Unmarshal([]byte(out), &links) != nil || len(links) == 0 {
		return n, networkIssue(fmt.Sprintf("Cannot read interface addresses. Check ip -j address show and run keelbox apply %s", e.Cfg.Box))
	}
	lan := map[string]bool{}
	for _, l := range links {
		if dockerBridge.MatchString(l.Ifname) || l.Ifname == "lo" {
			continue
		}
		if otherBridge.MatchString(l.Ifname) {
			n.other = append(n.other, l.Ifname)
		}
		point := slices.Contains(l.Flags, "POINTOPOINT")
		lan[l.Ifname] = l.LinkType == "ether" && slices.Contains(l.Flags, "BROADCAST") && !point
		for _, a := range l.Info {
			if !a.Local.IsGlobalUnicast() {
				continue
			}
			p := netip.PrefixFrom(a.Local, a.PrefixLen)
			if n.prefix(p, !point) && !point && (!n.probe.IsValid() || n.probe.Is6() && a.Local.Is4()) && !allows(e.Cfg.Host.Firewall, a.Local, 0) {
				n.probe = a.Local
			}
		}
	}
	for _, family := range []string{"-4", "-6"} {
		var routes []struct {
			Dst, Dev, Gateway, Type, Protocol, Scope string
			Via, NHID                                json.RawMessage
		}
		out, err := system.Output(ctx, e.X, system.C("ip", "-j", family, "route", "show"))
		if err != nil || json.Unmarshal([]byte(out), &routes) != nil {
			return n, networkIssue(fmt.Sprintf("Cannot read connected networks. Check ip %s route show and run keelbox apply %s", family, e.Cfg.Box))
		}
		for _, r := range routes {
			if r.Dev == "" || r.Dev == "lo" || dockerBridge.MatchString(r.Dev) || r.Gateway != "" || r.Via != nil || r.NHID != nil || (r.Type != "" && r.Type != "unicast") {
				continue
			}
			p, _ := netip.ParsePrefix(r.Dst)
			if a, err := netip.ParseAddr(r.Dst); err == nil {
				p = netip.PrefixFrom(a, a.BitLen())
			}
			// IPv6 on-link routes can lack a scope and need not match
			// any address assigned to this interface.
			onLink6 := family == "-6" && (r.Protocol == "ra" || r.Protocol == "kernel" || r.Protocol == "static")
			n.prefix(p, lan[r.Dev] && (r.Scope == "link" || onLink6))
		}
	}
	n.connected = uniqueSorted(n.connected)
	n.other = uniqueSorted(n.other)
	n.skipped = uniqueSorted(n.skipped)
	n.dns, err = boxResolvers(ctx, e)
	return n, err
}

func allows(f config.Firewall, ip netip.Addr, port uint16) bool {
	for _, a := range f.OutboundAllow {
		if a.Port != nil && a.Port.First != int(port) {
			continue
		}
		to, _ := config.Destination(a.To)
		p, _ := netip.ParsePrefix(to)
		if to == ip.String() || p.Contains(ip) {
			return true
		}
	}
	return false
}

func daddr(to string) string {
	if strings.Contains(to, ":") {
		return "ip6 daddr " + to
	}
	return "ip daddr " + to
}

// The output jump has the socket owner test. Forwarded traffic from
// system Docker reaches the same chain before iptables' DOCKER-USER.
// Returning here leaves the inbound guard and Docker's own rules in force.
func (n outboundNet) rules(f config.Firewall, services []linkLocalUID) (local, output, chains string) {
	// Probe only the impossible TCP port before returning local traffic.
	// Both SSH checks precede this. Keep link-local DNS scoped to resolved.
	local = `		meta skuid != 0 oifname "lo" tcp dport 0 counter jump outbound comment "check the refusal path"
		fib daddr type local counter return comment "this box"
`
	var b strings.Builder
	for _, a := range services {
		if a.account == "systemd-resolve" && a.port == 53 {
			for _, ep := range n.dns {
				if ep.Addr().IsLinkLocalUnicast() && ep.Port() != 53 && (ep.Port() != 853 || a.proto == "tcp") {
					local += fmt.Sprintf("\t\tmeta skuid %d %s %s dport %d counter return comment \"systemd-resolve: DNS\"\n", a.uid, daddr(ep.Addr().String()), a.proto, ep.Port())
				}
			}
		}
		switch {
		case a.proto == "udp" && a.port != 53 && a.account != "avahi":
			fmt.Fprintf(&b, "\t\tmeta skuid %d udp dport %d counter return comment %q\n", a.uid, a.port, a.account+": "+a.what)
		case a.proto == protoICMPv6:
			fmt.Fprintf(&b, "\t\tmeta skuid %d meta l4proto ipv6-icmp counter return comment %q\n", a.uid, a.what)
		case a.account == "systemd-resolve" && a.proto == "udp" || a.account == "avahi" && a.port == 5353:
			for _, to := range []string{"224.0.0.251", "ff02::fb", "224.0.0.252", "ff02::1:3"} {
				port := 5353
				if to == "224.0.0.252" || to == "ff02::1:3" {
					if a.account != "systemd-resolve" {
						continue
					}
					port = 5355
				}
				fmt.Fprintf(&b, "\t\tmeta skuid %d %s udp dport %d counter return comment %q\n", a.uid, daddr(to), port, a.account+": multicast name service")
			}
		}
	}
	output = b.String() + "\t\tmeta skuid != 0 counter jump outbound comment \"internet-only for every account except root\"\n"
	b.Reset()
	b.WriteString(`	chain refused {
		oifname "lo" tcp dport 0 counter reject comment "local internet-only probe"
		limit rate 10/minute burst 10 packets counter log prefix "kb-refused " flags skuid comment "sample refusals"
		counter reject comment "internet-only refusal"
	}
	chain outbound {
		ip daddr 255.255.255.255 counter jump refused comment "IPv4 broadcast"
		ip daddr 224.0.0.0/4 counter jump refused comment "IPv4 multicast"
		ip6 daddr ff00::/8 counter jump refused comment "IPv6 multicast"
		ct direction reply counter return comment "reply to an incoming connection"
		ip daddr 127.0.0.0/8 counter return comment "IPv4 loopback"
		ip6 daddr ::1 counter return comment "IPv6 loopback"
`)
	var forward strings.Builder
	forward.WriteString(`	chain forward {
		type filter hook forward priority filter - 1; policy accept;
`)
	// An explicit name can also match the non-Docker exceptions below.
	// Only exempt traffic staying on that bridge. A cached name alone
	// must never give a host socket a route to a private network.
	for _, dev := range n.bridges {
		fmt.Fprintf(&forward, "\t\tiifname %q counter goto outbound comment \"custom Docker bridge\"\n", dev)
		fmt.Fprintf(&b, "\t\tiifname %q oifname %q counter return comment \"same Docker bridge\"\n", dev, dev)
	}
	for _, dev := range n.other {
		fmt.Fprintf(&forward, "\t\tiifname %q counter return comment \"non-Docker bridge\"\n", dev)
		fmt.Fprintf(&b, "\t\toifname %q counter goto destinations comment \"non-Docker bridge\"\n", dev)
	}
	bridges := []string{"docker0", "docker_gwbridge"}
	for _, c := range "0123456789abcdef" {
		bridges = append(bridges, "br-"+string(c)+"*")
	}
	for _, dev := range bridges {
		fmt.Fprintf(&forward, "\t\tiifname %q counter jump outbound comment \"system Docker before DOCKER-USER\"\n", dev)
		fmt.Fprintf(&b, "\t\toifname %q counter return comment \"container network\"\n", dev)
	}
	b.WriteString(`		counter jump destinations comment "check the destination"
	}
	chain destinations {
`)
	allow := func(to string, port int, why string) {
		if port == 0 {
			fmt.Fprintf(&b, "\t\t%s counter return comment %q\n", daddr(to), why)
			return
		}
		for _, proto := range []string{"tcp", "udp"} {
			fmt.Fprintf(&b, "\t\t%s %s dport %d counter return comment %q\n", daddr(to), proto, port, why)
		}
	}
	for _, ep := range n.dns {
		if ep.Port() == 853 {
			fmt.Fprintf(&b, "\t\t%s tcp dport 853 counter return comment \"DNS over TLS\"\n", daddr(ep.Addr().String()))
		} else {
			allow(ep.Addr().String(), int(ep.Port()), "box DNS resolver")
		}
	}
	for _, a := range f.OutboundAllow {
		to, _ := config.Destination(a.To)
		port := 0
		if a.Port != nil {
			port = a.Port.First
		}
		allow(to, port, "host.firewall.outbound_allow")
	}
	for _, cidr := range n.connected {
		p := netip.MustParsePrefix(cidr)
		if p.IsSingleIP() {
			cidr = p.Addr().String()
		}
		fmt.Fprintf(&b, "\t\t%s counter jump refused comment \"private or directly connected network\"\n", daddr(cidr))
	}
	return local, output, b.String() + "\t}\n" + forward.String() + "\t}\n"
}

var counterValues = regexp.MustCompile(`counter packets ([0-9]+) bytes [0-9]+`)
var nftSpelling = strings.NewReplacer(
	"{ fd00:ec2::254, fe80::/10 }", "{ fe80::/10, fd00:ec2::254 }",
	"l4proto icmpv6", "l4proto ipv6-icmp", "l4proto 58", "l4proto ipv6-icmp",
	"priority -1;", "priority filter - 1;", "priority 0;", "priority filter;",
)

// Compare ordered matches and verdicts, including the two hooks. The
// original SSH and link-local checks also give account-specific diagnoses.
func netListing(x system.Executor, text string) string {
	var chains []string
	var b strings.Builder
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(counterValues.ReplaceAllString(line, "counter"))
		if len(f) == 0 || f[0] == "table" || f[0] == "delete" || f[0] == "}" || strings.HasPrefix(f[0], "#") {
			continue
		}
		if f[0] == "chain" && b.Len() > 0 {
			chains = append(chains, b.String())
			b.Reset()
		}
		if uids, neg, ok := listedSkuid(x, f); ok {
			i := slices.Index(f, "skuid") + 1
			if neg {
				i++
			}
			j := i
			if f[i] == "{" {
				j = slices.Index(f, "}")
			}
			if j >= i {
				f = slices.Replace(f, i, j+1, nftUIDs(uids))
			}
		}
		b.WriteString(nftSpelling.Replace(strings.Join(f, " ")) + "\n")
	}
	// Only order within a chain affects the verdict.
	chains = append(chains, b.String())
	slices.Sort(chains)
	return strings.Join(chains, "")
}

// Binding both ends to an address of this box and the device to loopback
// keeps the packet on the box even if the address goes away. TCP port zero
// has no listener. A failed connect alone proves nothing, so also require
// the live rejection counter to advance.
const outboundProbe = `import socket, sys
ip = sys.argv[1]
s = socket.socket(socket.AF_INET6 if ':' in ip else socket.AF_INET, socket.SOCK_STREAM)
s.settimeout(1)
s.bind((ip, 0))
s.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, b'lo')
sys.exit(0 if s.connect_ex((ip, 0)) else 1)`

func rejectedProbes(listing string) uint64 {
	for _, line := range strings.Split(listing, "\n") {
		if strings.Contains(line, `reject comment "local internet-only probe"`) {
			if m := counterValues.FindStringSubmatch(line); m != nil {
				n, _ := strconv.ParseUint(m[1], 10, 64)
				return n
			}
		}
	}
	return 0
}

func proveOutbound(ctx context.Context, e *engine.Env, ip netip.Addr, listing string) bool {
	cmd := system.As(e.Cfg.Users.Agent.Name, "/usr/bin/python3", "-I", "-c", outboundProbe, ip.String())
	cmd.Timeout = 5 * time.Second
	if !system.Succeeds(ctx, e.X, cmd) {
		return false
	}
	after, err := liveNet(ctx, e)
	return err == nil && rejectedProbes(after) > rejectedProbes(listing)
}

func nft(args ...string) system.Cmd {
	c := system.C("nft", args...)
	c.Timeout = 5 * time.Second
	return c
}

func liveNet(ctx context.Context, e *engine.Env) (string, error) {
	return system.Output(ctx, e.X, nft("list", "table", "inet", "keelbox_agent"))
}

func removesLimit(e *engine.Env, live string) bool {
	return e.Cfg.Host.Firewall.Outbound == config.OutboundOpen && listedNetwork(e.X, live).Outbound == config.InternetOnly
}

// CheckOutbound protects both sides of an interrupted network change.
// Even an explicit open can be an old answer from another computer.
func CheckOutbound(ctx context.Context, e *engine.Env) error {
	if e.Cfg.Host.Firewall.Outbound != config.OutboundOpen {
		return nil
	}
	refuse := func() error {
		return fmt.Errorf("this apply would remove the internet-only limit on %[1]s. Nothing has changed. To keep it, run keelbox network %[1]s --internet-only. To open access, run keelbox network %[1]s --open", e.Cfg.Box)
	}
	if raw, present := rootRecord(e, ConfigPath); present {
		applied, err := config.AppliedOutbound([]byte(raw))
		if err != nil {
			return fmt.Errorf("could not check the applied outbound limit. Nothing has changed. %s", RepairAppliedConfig(e.Cfg.Box))
		}
		if applied == config.InternetOnly && !e.OpenNetwork {
			return refuse()
		}
	}
	live, err := liveNet(ctx, e)
	if err != nil {
		// A fresh install may have neither nft nor a keelbox table.
		tables, _ := system.Output(ctx, e.X, nft("list", "tables"))
		if strings.Contains(tables, "table inet keelbox_agent") {
			return fmt.Errorf("could not check the existing outbound limit. Nothing has changed. Check sudo nft list table inet keelbox_agent and retry keelbox apply %s", e.Cfg.Box)
		}
		return nil
	}
	if removesLimit(e, live) && !e.OpenNetwork {
		return refuse()
	}
	return nil
}

// RepairAppliedConfig gives the same recovery for an unreadable copy at
// apply and rollback. The source config must still pass the live check.
func RepairAppliedConfig(box string) string {
	return fmt.Sprintf("Check the SSH keys in your source config. Move the broken copy aside on the box.\n  sudo mv %[1]s %[1]s.bad\nFrom another computer, use this command instead.\n  keelbox ssh %[2]s --admin -- sudo mv %[1]s %[1]s.bad\nThen apply the source config.\n  keelbox apply %[2]s", ConfigPath, box)
}

// ApplyNetwork runs only the steps affected by a network edit.
// The caller holds the apply lock and merged the two keys into the box's
// applied config, so unrelated pending laptop edits stay pending.
func ApplyNetwork(ctx context.Context, e *engine.Env) error {
	for _, s := range agentNetSteps(e.Cfg.Users.Agent.Name) {
		if _, err := engine.ApplyStep(ctx, e, "host", s); err != nil {
			return err
		}
	}
	// Save the live policy before touching the agent's files. A failed
	// primer update must not leave watch enforcing the old config.
	_, err := engine.ApplyStep(ctx, e, "logbook", engine.FileStep("config-copy", engine.File{Path: ConfigPath, Content: appliedCopy(e), Mode: 0600}))
	if err != nil || !e.Cfg.PrimerEnabled() {
		return err
	}
	return refreshPrimer(ctx, e, RenderPrimer(e))
}

// RefreshOutbound follows DHCP, bridge and resolver changes on the watch
// timer. Reload missing rules even when the boot unit has stopped.
func RefreshOutbound(ctx context.Context, e *engine.Env) error {
	// In open mode restore a missing base table, but never silently
	// undo live limits left by an interrupted edit.
	if e.Cfg.Host.Firewall.Outbound != config.InternetOnly {
		tables, err := system.Output(ctx, e.X, nft("list", "tables"))
		if err != nil || strings.Contains(tables, "table inet keelbox_agent") {
			return err
		}
	}
	change, err := engine.ApplyStep(ctx, e, "host", agentNetRulesStep(e.Cfg.Users.Agent.Name))
	if err != nil || change == nil {
		return err
	}
	return logbook.Action(e.X, logbook.Record{Kind: logbook.KindWatch, Keelbox: version.Version, Changes: []engine.Change{*change}})
}
