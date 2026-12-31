package modules

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/system"
)

// host.firewall.allow: ports, ranges and services kept open to the LAN through UFW (and SSH, for
// host.firewall.public_ssh: lan), and the same
// exception in the guard for system Docker containers' published ports
// (dockerGuardScript), since those bypass UFW. keelbox owns the UFW rules
// commented "keelbox allow ..." and removes them when the entry goes; other
// rules are left alone.

// allowRule is one UFW rule: one port or range, protocol and source network.
type allowRule struct {
	src, proto, label string
	port              config.PortRange
}

func (r allowRule) args() []string {
	return []string{"from", r.src, "to", "any", "port", r.port.Colon(), "proto", r.proto}
}

// UFW displays a /32 or /128 as a single address.
func ufwSource(src string) string {
	if p, err := netip.ParsePrefix(src); err == nil && p.IsSingleIP() {
		return p.Addr().String()
	}
	return src
}

func (r allowRule) key() string { return fmt.Sprintf("%s %s/%s", ufwSource(r.src), r.port, r.proto) }

func (r allowRule) v6() bool {
	p, err := netip.ParsePrefix(r.src)
	return err == nil && p.Addr().Is6()
}

// wantAllow is the UFW rules the config asks for. IPv6 sources are left
// out when UFW has IPv6 off, which would refuse them.
func wantAllow(e *engine.Env, ports ...int) []allowRule {
	_, ipv6, _ := ufwDefaults(e)
	var out []allowRule
	seen := map[string]bool{}
	rules := e.Cfg.AllowRules()
	if e.Cfg.PublicSSHMode() == config.PublicSSHLAN && e.Cfg.Tailscale() {
		// public_ssh: lan keeps SSH open to the LAN once the public rule
		// goes (publicssh.go); while it is open, the public rule covers it.
		for _, p := range ports {
			rules = append(rules, config.Allow{Name: "ssh-lan", Port: config.Port(p)})
		}
	}
	for _, a := range rules {
		for _, src := range a.Sources() {
			r := allowRule{src: src, proto: a.Protocol(), port: a.Port, label: a.Label()}
			if (r.v6() && !ipv6) || seen[r.key()] {
				continue
			}
			seen[r.key()] = true
			out = append(out, r)
		}
	}
	return out
}

var addedAllowRe = regexp.MustCompile(`^ufw allow from (\S+) to any port (\d+)(?::(\d+))? proto (tcp|udp) comment 'keelbox allow ([^']*)'$`)

// managedAllows reads our LAN rules from ufw show added.
func managedAllows(out string) []allowRule {
	var rules []allowRule
	for _, l := range strings.Split(out, "\n") {
		m := addedAllowRe.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil {
			continue
		}
		first, _ := strconv.Atoi(m[2]) // the pattern has digits only
		last := first
		if m[3] != "" {
			last, _ = strconv.Atoi(m[3])
		}
		rules = append(rules, allowRule{src: m[1], port: config.Ports(first, last), proto: m[4], label: m[5]})
	}
	return rules
}

// allowDiff is what to add and what to remove.
func allowDiff(want, have []allowRule) (add, remove []allowRule) {
	h := map[string]allowRule{}
	for _, r := range have {
		h[r.key()+" "+r.label] = r
	}
	w := map[string]bool{}
	for _, r := range want {
		k := r.key() + " " + r.label
		w[k] = true
		if _, ok := h[k]; !ok {
			add = append(add, r)
		}
	}
	for k, r := range h {
		if !w[k] {
			remove = append(remove, r)
		}
	}
	sort.Slice(remove, func(i, j int) bool { return remove[i].key() < remove[j].key() })
	return add, remove
}

// Restriction text describes the rules left after firewall-allow. Keep
// the original rules intact for admission checks and the UFW record.
func (s ufwState) remainingRules(drop []allowRule) []inventory.Inbound {
	return slices.DeleteFunc(slices.Clone(s.rules), func(r inventory.Inbound) bool {
		return managedInbound(r) && slices.ContainsFunc(drop, func(a allowRule) bool {
			return r.Comment == "keelbox allow "+a.label && r.Proto == a.proto &&
				ufwSource(r.From) == ufwSource(a.src) && r.Port == a.port.Colon()
		})
	})
}

const lanSSHCut = "Computers on your home network lose SSH access. To keep it, set host.firewall.public_ssh: lan."

func (r allowRule) lanSSH(ports []int) bool {
	return r.label == "ssh-lan" && r.proto == "tcp" && slices.Contains(ports, r.port.First)
}

// AppliedAllow returns only the firewall entries from root's applied
// config for this box. An unreadable copy leaves the live rules for review.
func AppliedAllow(e *engine.Env) []config.Allow {
	raw, _ := rootRecord(e, ConfigPath)
	if !strings.HasPrefix(raw, appliedHeader) {
		return nil
	}
	old, err := config.Parse([]byte(raw), ConfigPath)
	if err != nil || old.Box != e.Cfg.Box {
		return nil
	}
	return old.Host.Firewall.Allow
}

// Review the same removals as firewall-allow, even on a default-deny
// firewall or when nothing is currently listening on the port.
func removedAllowImpact(e *engine.Env, inv *inventory.Inventory) []engine.ImpactItem {
	want := wantAllow(e, inv.SSHD.Ports...)
	_, removed := allowDiff(want, managedAllows(inv.UFW.Added))
	var lost []config.Allow
	for _, r := range removed {
		if r.lanSSH(inv.SSHD.Ports) {
			continue // firewallPlan reviews all LAN ranges as one SSH access change.
		}
		a := config.Allow{Port: r.port, Proto: r.proto, From: r.src}
		if addr, err := netip.ParseAddr(r.src); err == nil {
			a.From = netip.PrefixFrom(addr, addr.BitLen()).String()
		}
		if r.label != a.Label() {
			a.Name = r.label
		}
		if !e.Cfg.CoversAllow(a) { // A change of label alone cuts nothing off.
			lost = append(lost, a)
		}
	}

	// Collapse the private ranges only when the whole LAN permission
	// goes. Otherwise suggest just the original CIDR, never a wider one.
	var out []engine.ImpactItem
	for _, a := range lost {
		if slices.Contains(config.LANRanges, a.From) {
			all := true
			for _, src := range config.LANRanges {
				b := a
				b.From = src
				if !slices.Contains(lost, b) {
					all = false
					break
				}
			}
			if all {
				if a.From != config.LANRanges[0] {
					continue
				}
				a.From = ""
			}
		}
		detail := "Removing this keelbox rule cuts off access from " + fromWhere(a) + "."
		if e.SSHClientUnknown && a.Protocol() == "tcp" && !slices.ContainsFunc(inv.Listeners, func(l inventory.Listener) bool {
			return l.Proto == "tcp" && a.Port.Contains(l.Port) && l.Process != ""
		}) {
			detail += " Your SSH session might use " + a.Key() + "."
		}
		out = append(out, engine.ImpactItem{Group: engine.ImpactCuts, Gate: true, Subject: a.Key(), RemovesAllow: true, Keep: &a, Detail: detail})
	}
	return out
}

func firewallAllowStep() engine.Step {
	diff := func(ctx context.Context, e *engine.Env, applying bool) ([]allowRule, []allowRule, error) {
		ports, err := sshPorts(ctx, e)
		if err != nil {
			return nil, nil, err
		}
		s, err := readUFW(ctx, e)
		if err != nil {
			return nil, nil, err
		}
		add, remove := allowDiff(wantAllow(e, ports...), managedAllows(s.added))
		// Adding an identical endpoint can replace the owner's comment or
		// action. Other overlaps are handled in UFW order. Never suppress a
		// deletion of one of our own rules.
		add = slices.DeleteFunc(add, func(a allowRule) bool {
			if a.label == "ssh-lan" && !slices.Contains(s.ssh, a.port.First) && s.ownerSSH(a.port.First) {
				return true
			}
			for _, r := range s.rules {
				if r.Action == "allow" && strings.HasPrefix(r.Comment, "keelbox allow ") {
					continue
				}
				if r.Interface != "" || r.SourcePort != "" || r.To != "" && r.To != "any" {
					continue
				}
				if ufwSource(r.From) == ufwSource(a.src) && r.Port == a.port.Colon() && r.Proto == a.proto {
					return true
				}
			}
			return false
		})
		if applying && (len(add) > 0 || len(remove) > 0) {
			return add, remove, noteUFW(e, s)
		}
		return add, remove, nil
	}
	return engine.Step{
		Name: "firewall-allow",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			add, remove, err := diff(ctx, e, false)
			if err != nil {
				return engine.Status{}, err
			}
			var p []string
			for _, r := range add {
				p = append(p, "allow "+r.key())
			}
			for _, r := range remove {
				p = append(p, "remove "+r.key())
			}
			if len(p) > 0 {
				return engine.Pending("ufw: %s", strings.Join(p, ", ")), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			add, remove, err := diff(ctx, e, true)
			if err != nil {
				return err
			}
			for _, r := range remove {
				if _, err := e.X.Run(ctx, system.C("ufw", append([]string{"delete", "allow"}, r.args()...)...)); err != nil {
					return err
				}
			}
			for _, r := range add {
				if _, err := e.X.Run(ctx, system.C("ufw", append(append([]string{"allow"}, r.args()...), "comment", "keelbox allow "+r.label)...)); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// dockerGuardAllow is the guard's exception for each allowed port or
// range, per address family: a connection forwarded to a container whose
// published (pre-NAT) port is allowed, from an allowed network, is let
// through. rules are expanded (config.Expand).
func dockerGuardAllow(rules []config.Allow) (v4, v6 []string) {
	seen := map[string]bool{}
	for _, a := range rules {
		for _, src := range a.Sources() {
			line := fmt.Sprintf("-A KEELBOX-DOCKER -s %s -p %s -m conntrack --ctorigdstport %s -j RETURN", src, a.Protocol(), a.Port.Colon())
			if seen[line] {
				continue
			}
			seen[line] = true
			if strings.Contains(src, ":") {
				v6 = append(v6, line)
			} else {
				v4 = append(v4, line)
			}
		}
	}
	return v4, v6
}
