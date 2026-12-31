package modules

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/system"
)

// UFW matches by endpoints, regardless of the action or comment. Adding
// an allow can therefore REPLACE a limit or deny. Only manage rules whose
// shape and comment are ours.
type ufwState struct {
	active, denyIn, allowOut, tailnet, unreadable bool
	ipv6, globalIPv6                              bool
	ssh                                           []int
	rules                                         []inventory.Inbound
	added, iface                                  string
	local                                         []netip.Prefix
}

var managedSSH = regexp.MustCompile(`^ufw allow ([0-9]+)/tcp comment 'keelbox ssh'$`)

// Read the same IPv6 setting for SSH admission and LAN exceptions.
func ufwDefaults(e *engine.Env) (defaults map[string]string, ipv6 bool, err error) {
	data, err := e.X.ReadFile("/etc/default/ufw")
	defaults = engine.ParseEnvFile(string(data))
	// ufw-init accepts these two spellings.
	return defaults, err == nil && (defaults["IPV6"] == "yes" || defaults["IPV6"] == "YES"), err
}

func firewallConnection(e *engine.Env) string {
	if e.SSHConnection != "" {
		return e.SSHConnection
	}
	return e.LocalSSHConnection
}

func readUFW(ctx context.Context, e *engine.Env) (ufwState, error) {
	s, err := readUFWRules(ctx, e)
	if err != nil {
		return s, err
	}
	// Even with IPV6=yes, an existing allow may cover only IPv4.
	checkIPv6 := e.SSHConnection == "" && s.tightening()
	if checkIPv6 || slices.ContainsFunc(s.rules, func(r inventory.Inbound) bool {
		return r.Interface != "" || !anyAddr(r.From)
	}) {
		s.readInterfaces(ctx, e)
	}
	return s, nil
}

func (s ufwState) tightening() bool { return !s.active || !s.denyIn }

func readUFWRules(ctx context.Context, e *engine.Env) (ufwState, error) {
	var s ufwState
	defs, ipv6, defaultsErr := ufwDefaults(e)
	s.ipv6 = ipv6
	unreadable := func() (ufwState, error) {
		return ufwState{unreadable: true}, fmt.Errorf("cannot read UFW rules. Check sudo ufw status verbose and sudo ufw show added, then keelbox apply %s", e.Cfg.Box)
	}
	out, err := system.Output(ctx, e.X, system.C("ufw", "status", "verbose"))
	if err != nil {
		have, pkgErr := engine.InstalledPackages(ctx, e, []string{"ufw"})
		if st, err := e.X.Stat("/usr/sbin/ufw"); err == nil && !st.Exists && pkgErr == nil && !have["ufw"] {
			// The package supplies IPV6=yes. Check again after installation
			// before enabling UFW. A retained defaults file still applies.
			s.unreadable = true
			s.ipv6 = ipv6 || errors.Is(defaultsErr, fs.ErrNotExist)
			return s, nil
		}
		return unreadable()
	}
	s.active = strings.HasPrefix(out, "Status: active")
	if !s.active && !strings.HasPrefix(out, "Status: inactive") {
		return unreadable()
	}
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(line, "Default:") {
			s.denyIn = strings.Contains(line, "deny (incoming)") || strings.Contains(line, "reject (incoming)")
			s.allowOut = strings.Contains(line, "allow (outgoing)")
		}
	}
	if !s.active {
		if defaultsErr == nil {
			s.denyIn = defs["DEFAULT_INPUT_POLICY"] == "REJECT" || defs["DEFAULT_INPUT_POLICY"] == "DROP"
			if v := defs["DEFAULT_OUTPUT_POLICY"]; v != "" && v != "ACCEPT" {
				return s, outgoingError(e)
			}
		} else if !errors.Is(defaultsErr, fs.ErrNotExist) {
			return unreadable()
		}
	}
	added, err := system.Output(ctx, e.X, system.C("ufw", "show", "added"))
	if err != nil {
		return unreadable()
	}
	if strings.TrimSpace(added) == "" || !strings.Contains(added, "ufw ") && !strings.Contains(added, "(None)") {
		return unreadable()
	}
	if !strings.HasPrefix(added, "ufw ") && !strings.Contains(added, "\nufw ") && strings.Contains(out, " IN ") {
		return unreadable()
	}
	s.added = added
	s.rules = inventory.InboundRules(ctx, e.X, added)
	for line := range strings.SplitSeq(added, "\n") {
		line = strings.TrimSpace(line)
		if m := managedSSH.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[1])
			s.ssh = append(s.ssh, n)
		}
	}
	s.tailnet = slices.ContainsFunc(s.rules, func(r inventory.Inbound) bool {
		return r.Interface != "" && interfaceMatches(r.Interface, "tailscale0")
	})
	return s, nil
}

func outgoingError(e *engine.Env) error {
	return fmt.Errorf("UFW restricts outgoing traffic needed for DNS and downloads. Review sudo ufw status verbose, allow the required destinations and manage UFW yourself with host.firewall.enabled: false, then keelbox apply %s", e.Cfg.Box)
}

// show added merges identical IPv4 and IPv6 rules in IPv4 order. Use
// UFW's saved tuples for the peer's family when available. Their ports
// are already expanded, even for application profiles.
func (s ufwState) peerRules(e *engine.Env, v6 bool) []inventory.Inbound {
	path := "/etc/ufw/user.rules"
	if v6 {
		path = "/etc/ufw/user6.rules"
	}
	data, err := e.X.ReadFile(path)
	if err != nil {
		return s.rules
	}
	var rules []inventory.Inbound
	for line := range strings.SplitSeq(string(data), "\n") {
		tuple, ok := strings.CutPrefix(line, "### tuple ### ")
		if !ok {
			continue
		}
		tuple, comment, _ := strings.Cut(tuple, " comment=")
		f := strings.Fields(tuple)
		if len(f) < 6 || len(f) > 9 {
			return s.rules
		}
		action, _, _ := strings.Cut(f[0], "_")
		if strings.HasPrefix(action, "route:") {
			continue
		}
		direction := "in"
		if len(f)%2 == 1 {
			direction = f[len(f)-1]
		}
		dir, iface, _ := strings.Cut(direction, "_")
		if dir != "in" {
			continue
		}
		text, _ := hex.DecodeString(comment)
		rules = append(rules, inventory.Inbound{Action: action, Proto: f[1], Port: f[2], To: f[3], SourcePort: f[4], From: f[5], Interface: iface, Comment: string(text)})
	}
	return rules
}

// Before enabling UFW or tightening its default locally, check each
// family separately. Elsewhere keep using the policy from show added.
func (s ufwState) sshPolicies(e *engine.Env) []ufwState {
	if e.SSHConnection != "" || !s.tightening() || !s.globalIPv6 || !s.ipv6 {
		return []ufwState{s}
	}
	return []ufwState{s.sshFamily(e, false), s.sshFamily(e, true)}
}

func (s ufwState) sshFamily(e *engine.Env, v6 bool) ufwState {
	s.rules = slices.Clone(s.peerRules(e, v6))
	s.ssh = nil
	for i := range s.rules {
		r := &s.rules[i]
		// Match the spelling of unrestricted endpoints in show added.
		if r.Port == "any" {
			r.Port = ""
		}
		if anyAddr(r.From) {
			r.From = "any"
		}
		if anyAddr(r.To) {
			r.To = "any"
		}
		if r.Comment == "keelbox ssh" && managedInbound(*r) {
			if port, err := strconv.Atoi(r.Port); err == nil {
				s.ssh = append(s.ssh, port)
			}
		}
	}
	return s
}

// One "ufw allow" writes both families. An owner policy in either
// prevents us from adding or repairing a public exception.
func needsSSHRule(policies []ufwState, port int) bool {
	missing := false
	for _, policy := range policies {
		if policy.ownerSSH(port) {
			return false
		}
		if !slices.Contains(policy.ssh, port) {
			missing = true
		}
	}
	return missing
}

func addressMatch(spec string, addr netip.Addr) bool {
	if spec == "" || spec == "any" {
		return true
	}
	if prefix, err := netip.ParsePrefix(spec); err == nil {
		return prefix.Contains(addr)
	}
	ip, err := netip.ParseAddr(spec)
	return err == nil && ip.Unmap() == addr
}

// Only a source wholly within a local subnet is local. A wider prefix
// can also admit a computer on another network.
func (s ufwState) localOnly(r inventory.Inbound) bool {
	if localInterface(r.Interface) {
		return true
	}
	if anyAddr(r.From) {
		return false
	}
	src, err := netip.ParsePrefix(r.From)
	if err != nil {
		ip, err := netip.ParseAddr(r.From)
		if err != nil {
			return false
		}
		src = netip.PrefixFrom(ip, ip.BitLen())
	}
	return src.Masked().Addr().IsLoopback() || slices.ContainsFunc(s.local, func(p netip.Prefix) bool {
		return src.Bits() >= p.Bits() && p.Contains(src.Addr())
	})
}

func localInterface(name string) bool {
	if name == "lo" {
		return true
	}
	for _, prefix := range []string{"docker", "br-", "veth", "virbr", "lxdbr", "incusbr", "podman", "cni", "flannel"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// Find the session interface, local subnets and global IPv6 addresses.
// Ambiguous bindings stay unknown.
func (s *ufwState) readInterfaces(ctx context.Context, e *engine.Env) {
	out, err := system.Output(ctx, e.X, system.C("ip", "-o", "addr", "show"))
	if err != nil {
		return
	}
	_, server, _ := parseSSHConnection(firewallConnection(e))
	local, _ := netip.ParseAddr(server)
	ambiguous := false
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		p, err := netip.ParsePrefix(f[3])
		if err != nil {
			continue
		}
		name, _, _ := strings.Cut(f[1], "@")
		if localInterface(name) {
			s.local = append(s.local, p)
		} else if p.Addr().Is6() && p.Addr().IsGlobalUnicast() {
			s.globalIPv6 = true
		}
		if p.Addr() == local {
			ambiguous = ambiguous || s.iface != "" && s.iface != name
			s.iface = name
		}
	}
	if ambiguous {
		s.iface = ""
	}
}

func interfaceMatches(pattern, iface string) bool {
	prefix, wildcard := strings.CutSuffix(pattern, "+")
	return pattern == iface || wildcard && strings.HasPrefix(iface, prefix)
}

// Check the path that will remain after applying the plan. An unknown
// allow proves nothing. Only a possible refusal before the first matching
// allow or limit can prevent an appended rule from admitting us.
func (s ufwState) admits(e *engine.Env, port int, closed, tail, appended bool) (allowed, limited bool) {
	client, server, _ := parseSSHConnection(firewallConnection(e))
	peer, _ := netip.ParseAddr(client)
	local, _ := netip.ParseAddr(server)
	if peer.IsLoopback() && local.IsLoopback() {
		return true, false
	}
	if peer.Is6() && !s.ipv6 {
		return false, false
	}
	rules := s.peerRules(e, peer.Is6())
	iface := s.iface
	if tail {
		iface = "tailscale0"
	}
	for _, r := range rules {
		if !r.TCP(port) || !addressMatch(r.From, peer) || !addressMatch(r.To, local) {
			continue
		}
		if r.Interface != "" && !interfaceMatches(r.Interface, iface) && (iface != "" || r.Interface == "tailscale0") {
			continue
		}
		if managedInbound(r) {
			if closed && r.Comment == "keelbox ssh" {
				continue
			}
			// Old service exceptions go. A configured LAN rule can
			// still be the only way in from this computer.
			if strings.HasPrefix(r.Comment, "keelbox allow ") && !slices.ContainsFunc(wantAllow(e, port), func(a allowRule) bool {
				return r.Comment == "keelbox allow "+a.label && a.proto == r.Proto && a.src == r.From && a.port.Colon() == r.Port
			}) {
				continue
			}
		}
		if r.Unknown || r.Interface != "" && iface == "" || r.SourcePort != "" && r.SourcePort != "any" {
			if r.Action == "allow" {
				continue
			}
			return false, false
		}
		return r.Action == "allow" || r.Action == "limit", r.Action == "limit"
	}
	return appended, false
}

// The plan always ends with incoming denied. A general source or
// interface permission can then be the entire SSH policy.
func (s ufwState) ownerSSH(port int) bool {
	for _, r := range s.rules {
		if r.Unknown || !r.TCP(port) || managedInbound(r) {
			continue
		}
		if r.Action == "allow" || r.Action == "limit" {
			if r.Port != "" || !s.localOnly(r) {
				return true
			}
		} else if r.Port != "" && r.Interface == "" && (r.From == "" || r.From == "any") && (r.To == "" || r.To == "any") {
			return true
		}
	}
	return false
}

// The first rule covering everyone ends the search. Narrower rules
// before it can still admit or refuse individual networks.
func (s ufwState) inboundScopes(port int, proto string, lan bool) (permits, refusals []string, all string) {
	for _, r := range s.rules {
		if !r.Matches(port, proto) {
			continue
		}
		if r.Unknown {
			// An unresolved profile can shadow a later allow, but
			// cannot prove that a client gets in.
			if r.Action != "allow" {
				refusals = append(refusals, "unresolved UFW rule")
			}
			continue
		}
		scope := r.Scope()
		if scope == "" {
			return permits, refusals, r.Action
		}
		if r.Action == "allow" || r.Action == "limit" {
			if lan && r.Interface != "tailscale0" && !s.localOnly(r) && (anyAddr(r.From) || lanSource(r.From)) {
				return permits, refusals, r.Action
			}
			permits = append(permits, scope)
		} else {
			refusals = append(refusals, scope)
		}
	}
	return permits, refusals, ""
}

// The default after apply is deny. When reviewing a transition, report
// only new losses. An active firewall already enforces explicit refusals.
func (s ufwState) sshRestriction(ports []int, lan bool) string {
	var notes []string
	for _, port := range ports {
		permits, refusals, all := s.inboundScopes(port, "tcp", lan)
		var who string
		switch {
		case s.active && !s.denyIn && all != "":
			continue
		case all == "allow" || all == "limit":
			if s.active || len(refusals) == 0 {
				continue
			}
			who = "for connections matching the refusal rules (" + strings.Join(refusals, ", ") + ")."
		case len(permits) == 0:
			who = "from all networks."
		default:
			who = "outside the permitted sources (" + strings.Join(permits, ", ") + "). No rule admits other networks."
		}
		notes = append(notes, fmt.Sprintf("UFW blocks SSH on %d/tcp %s To keep access for another computer, replace ADDRESS with its address in %s.", port, who, allowClient("ADDRESS", port)))
	}
	return strings.Join(notes, " ")
}

func plannedSSHRestriction(policies []ufwState, ports, checkPorts []int, unknown bool) string {
	restriction := func(s ufwState, port int) string {
		// An extra listener gets no new rule. Require general admission
		// even when UFW already enforces some of the saved rules.
		if !slices.Contains(ports, port) {
			s.active = false
		}
		note := s.sshRestriction([]int{port}, false)
		if unknown && s.tightening() && note != "" {
			// Allowing one address cannot resolve an unknown client.
			return fmt.Sprintf("UFW restricts SSH on %d/tcp.", port)
		}
		return note
	}
	var notes []string
	for _, port := range checkPorts {
		v4 := restriction(policies[0], port)
		v6 := v4
		if len(policies) == 2 {
			v6 = restriction(policies[1], port)
		}
		switch {
		case v4 == v6:
			if v4 != "" {
				notes = append(notes, v4)
			}
		case v4 == "" || v6 == "":
			family, loss := "IPv6", v6
			if v6 == "" {
				family, loss = "IPv4", v4
			}
			notes = append(notes, family+" SSH clients lose access. For "+family+", "+loss+" "+restoreSSHRule(port))
		default:
			notes = append(notes, "For IPv4, "+v4, "For IPv6, "+v6)
		}
	}
	return strings.Join(notes, " ")
}

func restoreSSHRule(port int) string {
	return fmt.Sprintf("Set IPV6=yes in /etc/default/ufw, then re-add your SSH rule. For an open rule, run sudo ufw allow %d/tcp.", port)
}

func anyAddr(s string) bool {
	return s == "" || s == "any" || s == "0.0.0.0/0" || s == "::/0"
}

func managedInbound(r inventory.Inbound) bool {
	if r.Action != "allow" || !anyAddr(r.To) || r.SourcePort != "" && r.SourcePort != "any" {
		return false
	}
	if r.Interface != "" {
		return r.Interface == "tailscale0" && r.Comment == "keelbox tailnet" && anyAddr(r.From) && (r.Port == "" || r.Port == "any")
	}
	if r.Port == "" || r.Port == "any" || r.Proto != "tcp" {
		return false
	}
	return r.Comment == "keelbox ssh" && anyAddr(r.From) || strings.HasPrefix(r.Comment, "keelbox allow ") && r.From != ""
}

func allowClient(client string, port int) string {
	return fmt.Sprintf("sudo ufw prepend allow from %s to any port %d proto tcp", client, port)
}

type ufwPlan struct {
	prior       ufwState
	policyFault bool // doctor already reports this in firewall-active
	reported    bool // the firewall step and its live check report it too
	cmds        [][]string
	note        string
	cut         string
}

func (p ufwPlan) consent(ctx context.Context, e *engine.Env) error {
	if e.Adopt || e.AcceptImpact {
		return nil
	}
	// A previous apply may have left UFW off. Check again before
	// enabling it, even when the first-apply review no longer runs.
	if e.Cfg.FirewallEnabled() && !p.prior.active {
		if item := routingImpact(ctx, e, false); item != nil && item.Gate {
			p.cut = strings.TrimSpace(p.cut + " " + item.Detail)
			if item.Hint != "" {
				p.cut += " " + item.Hint + "."
			}
		}
	}
	if p.cut != "" {
		return &AccessConsent{fmt.Sprintf("%s%s To accept the change, run keelbox apply %s --adopt", p.cut, accessReview(e), e.Cfg.Box)}
	}
	return nil
}

func admissionError(e *engine.Env, client string, port int) error {
	return fmt.Errorf("cannot confirm UFW admits SSH on %d/tcp. Review sudo ufw show added. If this client should have access, run %s, then keelbox apply %s", port, allowClient(client, port), e.Cfg.Box)
}

func unknownClientError(e *engine.Env, detail string) error {
	why := strings.TrimSpace(detail + " UFW could block SSH clients and yours is unknown.")
	return fmt.Errorf("%s Retry without sudo in a fresh OpenSSH shell outside tmux, screen, zellij and your editor. "+
		"Allowing only your address does not clear this here. At a desktop, use a text console (Ctrl+Alt+F3). In all cases, including a web terminal, ssh localhost, a systemd unit, "+
		"cron, Ansible or cloud-init, use another computer to run keelbox apply %s", why, e.Cfg.Box)
}

// Repeat applies can skip the inventory. Check the live listeners then,
// without adding any of their ports to the rules keelbox opens.
func sshListeners(ctx context.Context, e *engine.Env, ports []int) ([]inventory.Listener, error) {
	listeners := e.Listeners
	if listeners == nil {
		out, err := system.Output(ctx, e.X, system.C("ss", "-Hltunp"))
		if err != nil {
			return nil, fmt.Errorf("cannot check SSH listeners. Check sudo ss -Hltunp (package iproute2), then run keelbox apply %s", e.Cfg.Box)
		}
		listeners = inventory.ParseListeners(strings.Split(out, "\n"), nil, ports...)
	}
	var ssh []inventory.Listener
	for _, l := range listeners {
		if l.Proto == "tcp" && (l.Process == "sshd" || l.Process == "dropbear") {
			ssh = append(ssh, l)
		}
	}
	return ssh, nil
}

// A previous connection can have supplied a port outside sshd -T or
// ssh.socket. A second daemon can still be using it.
func retiredSSH(ctx context.Context, e *engine.Env, ports, removed []int) (string, error) {
	var listeners []inventory.Listener
	var cuts []string
	for _, port := range removed {
		if slices.Contains(ports, port) {
			continue // deliberate public SSH closure
		}
		if listeners == nil {
			var err error
			listeners, err = sshListeners(ctx, e, ports)
			if err != nil {
				return "", err
			}
			if len(listeners) == 0 {
				break
			}
		}
		for _, l := range listeners {
			if l.Port == port {
				cuts = append(cuts, fmt.Sprintf("Removing the public SSH rule for %d/tcp can block %s, which still listens there. To keep access from one computer, replace ADDRESS with its address in %s.", port, l.Process, allowClient("ADDRESS", port)))
			}
		}
	}
	return strings.Join(cuts, " "), nil
}

func firewallPlan(ctx context.Context, e *engine.Env, ports []int) (ufwPlan, error) {
	var plan ufwPlan
	for _, a := range e.Cfg.AllowRules() {
		for _, p := range ports {
			if a.Protocol() == "tcp" && a.Port.Contains(p) {
				return plan, fmt.Errorf("%d/tcp is SSH. Remove %s from host.firewall.allow and run keelbox apply %s", p, a.Label(), e.Cfg.Box)
			}
		}
	}
	s, err := readUFW(ctx, e)
	plan.prior = s
	plan.policyFault = s.unreadable
	if err != nil {
		return plan, err
	}
	if s.active && !s.allowOut {
		return plan, outgoingError(e)
	}
	closed := planPublicSSH(ctx, e).closed
	var opened, removed []int
	for _, p := range s.ssh {
		if closed || !slices.Contains(ports, p) {
			removed = append(removed, p)
		}
	}
	conn := firewallConnection(e)
	client, server, hasClient := parseSSHConnection(conn)
	var current int
	if hasClient {
		current, _ = strconv.Atoi(strings.Fields(conn)[3])
	}
	unknown := e.SSHClientUnknown || conn != "" && (!hasClient || current <= 0 || current > 65535)
	// Only public SSH rules and the numeric rules in firewall-allow
	// can be deleted. A replacement can expose a deny earlier in the
	// chain, even if a later rule allows the port for everyone.
	_, drop := allowDiff(wantAllow(e, ports...), managedAllows(s.added))
	withdrawSSH := len(removed) > 0
	var withdrawal string
	if withdrawSSH {
		withdrawal = fmt.Sprintf(`This apply would remove the UFW rule "keelbox ssh" for %s.`, sshPortList(removed))
	}
	losesRule := func(port int) bool {
		for _, r := range drop {
			if r.proto != "udp" && r.port.Contains(port) {
				withdrawal = fmt.Sprintf("This apply would remove the UFW rule %q from %s covering SSH on %d/tcp.", "keelbox allow "+r.label, r.src, port)
				return true
			}
		}
		return false
	}
	if e.LocalSSHConnection != "" || unknown {
		withdrawSSH = withdrawSSH || losesRule(current) || slices.ContainsFunc(ports, losesRule)
	}
	checkPorts := slices.Clip(ports)
	if unknown && !withdrawSSH {
		checkPort := func(port int) {
			withdrawSSH = withdrawSSH || losesRule(port)
			if s.tightening() && !slices.Contains(checkPorts, port) {
				checkPorts = append(checkPorts, port)
			}
		}
		if p := e.InheritedSSHPort; p > 0 && p <= 65535 {
			checkPort(p)
		}
		if !withdrawSSH && (s.tightening() || slices.ContainsFunc(drop, func(r allowRule) bool { return r.proto != "udp" })) {
			listeners, err := sshListeners(ctx, e, ports)
			if err != nil {
				return plan, err
			}
			for _, l := range listeners {
				checkPort(l.Port)
			}
		}
	}
	closing := closed && !PublicSSHClosed(e)
	checkClient := e.SSHConnection != "" || s.tightening() || closing || withdrawSSH
	// Only tailscaled itself intercepts port 22. An OpenSSH login on
	// tailscale0 still needs the ordinary admission check.
	tailscaleSSH := e.SSHConnection == "" && e.LocalTailscaleSSH && current == 22
	addTail := e.Cfg.Tailscale() && !s.tailnet
	if addTail {
		plan.cmds = append(plan.cmds, []string{"allow", "in", "on", "tailscale0", "comment", "keelbox tailnet"})
	}
	if hasClient && !tailscaleSSH {
		peer, _ := netip.ParseAddr(client)
		if checkClient && peer.Is6() && !s.ipv6 {
			if unknown {
				return plan, unknownClientError(e, "UFW has IPv6 disabled. Set IPV6=yes in /etc/default/ufw or reconnect over IPv4.")
			}
			if e.SSHConnection == "" && slices.Contains(ports, current) && s.ownerSSH(current) {
				return plan, fmt.Errorf("UFW would drop this IPv6 SSH connection. %s Otherwise reconnect over IPv4. Then run keelbox apply %s", restoreSSHRule(current), e.Cfg.Box)
			}
			return plan, fmt.Errorf("UFW would drop this IPv6 SSH connection. Set IPV6=yes in /etc/default/ufw or reconnect over IPv4, then run keelbox apply %s", e.Cfg.Box)
		}
		// A local shell can report a port missing from the listeners.
		// Check it without granting a new exception on that port.
		if checkClient && current > 0 && current <= 65535 && !slices.Contains(ports, current) {
			if allowed, _ := s.admits(e, current, true, false, false); !allowed {
				return plan, admissionError(e, client, current)
			}
		}
	}
	policies := s.sshPolicies(e)
	var refusal error
	for _, p := range ports {
		addSSH := !closed && needsSSHRule(policies, p)
		var limited bool
		if p == current && !tailscaleSSH {
			tail := e.Cfg.Tailscale() && readTailnetFacts(ctx, e).isTailnetAddr(server)
			var allowed bool
			allowed, limited = s.admits(e, p, closed, tail, addSSH || tail && addTail)
			if checkClient && (!closed || tail || e.SSHConnection == "") && !allowed {
				refusal = admissionError(e, client, p)
			}
		} else if !hasClient {
			limited = slices.ContainsFunc(s.rules, func(r inventory.Inbound) bool { return r.Action == "limit" && r.TCP(p) })
		}
		if limited && plan.note == "" {
			plan.note = "UFW refuses the sixth new connection from one address in 30 seconds. Setup can reach that limit. "
			if !hasClient {
				client = "ADDRESS"
				plan.note += "Replace ADDRESS with the connecting computer's address. "
			}
			plan.note += "To exempt this computer, run " + allowClient(client, p) + "."
		}
		if addSSH {
			opened = append(opened, p)
			plan.cmds = append(plan.cmds, []string{"allow", strconv.Itoa(p) + "/tcp", "comment", "keelbox ssh"})
		}
	}
	var restriction string
	if closed && e.Cfg.PublicSSHMode() != config.PublicSSHLAN && slices.ContainsFunc(drop, func(r allowRule) bool {
		return r.lanSSH(ports) && !e.Cfg.CoversAllow(config.Allow{Port: r.port, From: r.src})
	}) {
		plan.cut = lanSSHCut
	}
	if !closed {
		for i := range policies {
			after := &policies[i]
			after.rules = after.remainingRules(drop)
			if addTail {
				after.rules = append(after.rules, inventory.Inbound{Action: "allow", Interface: "tailscale0"})
			}
			for _, p := range opened {
				after.rules = append(after.rules, inventory.Inbound{Action: "allow", Proto: "tcp", Port: strconv.Itoa(p)})
			}
		}
		restriction = plannedSSHRestriction(policies, ports, checkPorts, unknown)
		if s.tightening() {
			plan.cut = restriction
		} else {
			plan.note = strings.TrimSpace(plan.note + " " + restriction)
		}
	}
	losesIPv6 := e.SSHConnection == "" && s.tightening() && !s.ipv6 && (s.globalIPv6 || unknown && e.InheritedSSHIPv6)
	if losesIPv6 {
		fix := "Set IPV6=yes in /etc/default/ufw."
		if i := slices.IndexFunc(ports, s.ownerSSH); i >= 0 {
			fix = restoreSSHRule(ports[i])
		}
		plan.cut = strings.TrimSpace(plan.cut + " IPv6 SSH clients lose access. " + fix)
	}
	// One answer to the review must not lock out the person giving it.
	// Without the client's address nobody can say whether it would.
	if unknown && checkClient && (closed || withdrawSSH || restriction != "" || losesIPv6) {
		return plan, unknownClientError(e, firstNonEmptyString(plan.cut, withdrawal))
	}
	if tailscaleSSH {
		const note = "Tailscale SSH bypasses UFW's port 22 rules while tailscaled handles the session. Check another way in before stopping Tailscale."
		if plan.cut != "" {
			plan.cut = note + " These restrictions apply to the host SSH server. " + plan.cut
		} else {
			plan.note = strings.TrimSpace(note + " " + plan.note)
		}
	}
	if refusal != nil {
		if len(policies) > 1 && plan.cut != "" {
			return plan, fmt.Errorf("%s %w", plan.cut, refusal)
		}
		return plan, refusal
	}
	cut, err := retiredSSH(ctx, e, ports, removed)
	if err != nil {
		return plan, err
	}
	plan.cut = strings.TrimSpace(plan.cut + " " + cut)
	// Open the new path before removing a stale rule or tightening defaults.
	for _, p := range removed {
		plan.cmds = append(plan.cmds, []string{"delete", "allow", strconv.Itoa(p) + "/tcp"})
	}
	if !s.denyIn {
		plan.cmds = append(plan.cmds, []string{"default", "deny", "incoming"})
	}
	if !s.active {
		if len(s.rules) == 0 {
			plan.cmds = append(plan.cmds, []string{"default", "allow", "outgoing"})
		}
		plan.cmds = append(plan.cmds, []string{"--force", "enable"})
	}
	if len(opened) > 0 && (requireAdmin(e) != nil || e.Cfg.Target.SSH.User == "root") {
		if eff, _ := system.SSHDConfig(ctx, e.X); inventory.ParseSSHD(eff).PasswordAuth || strings.Contains(eff, "kbdinteractiveauthentication yes") {
			fix := "To finish, " + adminApply(e)
			if e.Cfg.Target.SSH.User == "root" {
				fix = switchLogin(e)
			}
			plan.note = strings.TrimSpace(plan.note + " UFW adds an allow rule from anywhere for " + sshPortList(opened) + " while SSH password login can still work. " + fix + ".")
		}
	}
	plan.policyFault = !s.active || !s.denyIn
	return plan, nil
}

func ufwAtBoot(ctx context.Context, e *engine.Env) bool {
	state, err := system.Output(ctx, e.X, system.C("systemctl", "is-enabled", "ufw.service"))
	return err == nil && state == "enabled"
}

func firewallStep() engine.Step {
	plan := func(ctx context.Context, e *engine.Env) (ufwPlan, error) {
		ports, err := sshPorts(ctx, e)
		if err != nil {
			return ufwPlan{}, err
		}
		return firewallPlan(ctx, e, ports)
	}
	return engine.Step{
		Name: "firewall",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			p, err := plan(ctx, e)
			boot := ufwAtBoot(ctx, e)
			if err != nil || len(p.cmds) == 0 && boot {
				return engine.Status{OK: true, Detail: p.note, ReportedByVerify: p.policyFault}, err
			}
			var lines []string
			for _, cmd := range p.cmds {
				lines = append(lines, strings.Join(cmd, " "))
			}
			if !boot {
				lines = append(lines, "systemctl enable ufw.service")
			}
			st := engine.Pending("ufw: %s", strings.TrimSpace(strings.Join(lines, ", ")+". "+strings.TrimSpace(p.note+" "+p.cut)))
			st.ReportedByVerify = p.policyFault || !boot
			return st, nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			p, err := plan(ctx, e)
			if err != nil {
				return err
			}
			if err := p.consent(ctx, e); err != nil {
				return err
			}
			if err := noteUFW(e, p.prior); err != nil {
				return err
			}
			for _, cmd := range p.cmds {
				if _, err := e.X.Run(ctx, system.C("ufw", cmd...)); err != nil {
					return fmt.Errorf("%w. Check sudo ufw status verbose, then keelbox apply %s", err, e.Cfg.Box)
				}
			}
			if !ufwAtBoot(ctx, e) {
				if _, err := e.X.Run(ctx, system.C("systemctl", "enable", "ufw.service")); err != nil {
					return fmt.Errorf("%w. Check sudo systemctl status ufw.service, then run sudo systemctl unmask ufw.service && sudo systemctl enable ufw.service and retry keelbox apply %s", err, e.Cfg.Box)
				}
			}
			return nil
		},
	}
}

func (s ufwState) finding(e *engine.Env, mod, check string) engine.Finding {
	fix := ", so run keelbox apply " + e.Cfg.Box
	switch {
	case s.unreadable:
		return fail(mod, check, "could not read the firewall policy with ufw status verbose"+fix)
	case !s.active:
		return fail(mod, check, "ufw is inactive"+fix)
	case !s.denyIn:
		return fail(mod, check, "ufw does not deny incoming traffic by default"+fix)
	}
	return ok(mod, check, "ufw active, default deny incoming")
}
