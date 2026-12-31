package config

import (
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/keelbox/keelbox/internal/plain"
	"go.yaml.in/yaml/v3"
)

const (
	OutboundOpen = "open"
	InternetOnly = "internet-only"
	CGNAT        = "100.64.0.0/10"
)

// PrivateRanges includes the tailnet as well as the LAN.
var PrivateRanges = append(append([]string{}, LANRanges...), CGNAT)

// AppliedOutbound checks the saved limit before apply replaces the copy.
// 0.7.0 accepted arbitrary directories with Remote Control disabled.
// Ignore just that unused path here, never in a config we will apply.
func AppliedOutbound(data []byte) (string, error) {
	c, err := decode(data, "")
	if err != nil {
		return "", err
	}
	if rc := &c.Sessions.RemoteControl; rc.Enabled != nil && !*rc.Enabled {
		rc.Directory = ""
	}
	return c.Host.Firewall.Outbound, c.Validate()
}

// RollbackKeys reads the keys and agent names checked by older releases,
// including explicit defaults that disappear on a round trip through Config.
func RollbackKeys(data []byte) (mode, allow, devTools bool, agents []string) {
	var doc struct {
		Agents  []string
		Runtime map[string]yaml.Node
		Host    struct {
			Firewall map[string]yaml.Node
		}
	}
	if yaml.Unmarshal(data, &doc) == nil {
		_, mode = doc.Host.Firewall["outbound"]
		_, allow = doc.Host.Firewall["outbound_allow"]
		_, devTools = doc.Runtime["dev_tools"]
	}
	return mode, allow, devTools, doc.Agents
}

// OutboundAllow grants one destination to every account. An omitted port
// allows all protocols. An explicit zero would be a mistake.
type OutboundAllow struct {
	To   string     `yaml:"to" json:"to"`
	Port *PortRange `yaml:"port,omitempty" json:"port,omitempty"`
	Why  string     `yaml:"why" json:"why"`
}

// Destination is the canonical spelling, also used to match --remove.
func Destination(to string) (string, error) {
	if a, err := netip.ParseAddr(to); err == nil && !a.Is4In6() && a.Zone() == "" {
		return a.String(), nil
	}
	p, err := netip.ParsePrefix(to)
	if err != nil || p.Addr().Is4In6() || p != p.Masked() {
		return "", fmt.Errorf("give an IP address or network, for example to: 192.168.1.5 or to: 192.168.1.0/24")
	}
	for _, cidr := range PrivateRanges {
		r := netip.MustParsePrefix(cidr)
		if p.Bits() <= r.Bits() && p.Contains(r.Addr()) {
			return "", fmt.Errorf("this covers all of %s. Choose a narrower destination, for example to: 192.168.1.5", cidr)
		}
	}
	if p.IsSingleIP() {
		return p.Addr().String(), nil
	}
	return p.String(), nil
}

func (a OutboundAllow) Target() string {
	to, _ := Destination(a.To)
	if a.Port == nil {
		return to
	}
	return net.JoinHostPort(to, a.Port.String())
}

func (f Firewall) validateOutbound(add func(string, ...any)) {
	if f.Outbound != OutboundOpen && f.Outbound != InternetOnly {
		add("host.firewall.outbound: use outbound: open or outbound: internet-only")
	}
	seen := map[string]bool{}
	for i, a := range f.OutboundAllow {
		key := fmt.Sprintf("host.firewall.outbound_allow[%d]", i)
		if _, err := Destination(a.To); err != nil {
			add("%s.to: %v", key, err)
		} else if seen[a.Target()] {
			add("%s: remove the duplicate entry for %s", key, a.Target())
		} else {
			seen[a.Target()] = true
		}
		if a.Port != nil && (a.Port.IsRange() || a.Port.First < 1 || a.Port.First > 65535) {
			add("%s.port: give one port from 1 to 65535, for example port: 443", key)
		}
		if strings.TrimSpace(a.Why) == "" || len(a.Why) > 256 || !plain.Safe(a.Why) {
			add("%s.why: give one printable line of up to 256 bytes, for example why: Local git server", key)
		}
	}
}
