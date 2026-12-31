package inventory

import (
	"context"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/system"
)

// Inbound is one inbound UFW rule. The empty port matches every port.
// Unknown means the rule might match, but cannot establish admission.
type Inbound struct {
	Action, Interface, From, To, SourcePort, Port, Proto, Comment string
	Unknown                                                       bool
}

func (r Inbound) TCP(port int) bool {
	return r.Matches(port, "tcp")
}

func (r Inbound) Matches(port int, proto string) bool {
	if r.Proto != "" && r.Proto != proto && r.Proto != "any" {
		return false
	}
	if r.Port == "" || r.Port == "any" {
		return true
	}
	for part := range strings.SplitSeq(r.Port, ",") {
		if lo, hi := portRange(part); port >= lo && port <= hi {
			return true
		}
	}
	return false
}

func portRange(part string) (int, int) {
	lo, hi, ranged := strings.Cut(part, ":")
	if !ranged {
		hi = lo
	}
	return atoi(lo), atoi(hi)
}

// UFW prints short rules (22/tcp or 'Nginx Full') and long ones with
// optional interface, source, destination and protocol, in that order.
var longRule = regexp.MustCompile(`^(?:in on (\S+) )?(?:log(?:-all)? )?(?:from (\S+)(?: port (\S+))? )?(?:to (\S+)(?: (?:port|app) (.+?))? )?(?:proto (\S+) )?$`)
var numericPorts = regexp.MustCompile(`^[0-9]+(?::[0-9]+)?(?:,[0-9]+(?::[0-9]+)?)*$`)

// InboundRules expands application profiles once each. Names are data,
// never shell commands. Route and outbound rules do not govern logins.
func InboundRules(ctx context.Context, x system.Executor, added string) []Inbound {
	var rules []Inbound
	profiles := map[string][]string{}
	for line := range strings.SplitSeq(added, "\n") {
		line, ok := strings.CutPrefix(strings.TrimSpace(line), "ufw ")
		if !ok {
			continue
		}
		body, comment, _ := strings.Cut(line, " comment ")
		action, args, _ := strings.Cut(body, " ")
		switch action {
		case "allow", "deny", "limit", "reject":
		default:
			continue
		}
		if args == "out" || strings.HasPrefix(args, "out ") {
			continue
		}
		r := Inbound{Action: action, Comment: strings.Trim(comment, "'")}
		if !strings.HasPrefix(args, "in on ") {
			args = strings.TrimPrefix(args, "in ")
			args = strings.TrimPrefix(strings.TrimPrefix(args, "log "), "log-all ")
		}
		// Some inputs put the protocol before the source.
		if strings.HasPrefix(args, "proto ") {
			_, args, _ = strings.Cut(args, " ")
			var proto string
			proto, args, _ = strings.Cut(args, " ")
			args += " proto " + proto
		}
		spec := args
		if m := longRule.FindStringSubmatch(args + " "); m != nil {
			r.Interface, r.From, r.SourcePort, r.To, spec, r.Proto = m[1], m[2], m[3], m[4], m[5], m[6]
			if spec == "" {
				rules = append(rules, r)
				continue
			}
		}
		specs := []string{spec}
		if port, _, _ := strings.Cut(spec, "/"); !numericPorts.MatchString(port) {
			name := strings.Trim(spec, "'")
			var known bool
			specs, known = profiles[name]
			if !known && x != nil && !strings.HasPrefix(name, "-") {
				if info, err := system.Output(ctx, x, system.C("ufw", "app", "info", name)); err == nil {
					_, ports, ok := strings.Cut(info, "Ports:")
					if !ok {
						_, ports, _ = strings.Cut(info, "Port:")
					}
					specs = strings.Fields(ports)
				}
				profiles[name] = specs
			}
		}
		if len(specs) == 0 {
			r.Unknown = true
			rules = append(rules, r)
		}
		for _, s := range specs {
			entry := r
			port, proto, _ := strings.Cut(s, "/")
			if proto != "" {
				entry.Proto = proto
			}
			if numericPorts.MatchString(port) {
				entry.Port = port
			} else {
				entry.Unknown = true
			}
			rules = append(rules, entry)
		}
	}
	return rules
}

// Scope describes restrictions other than the destination port and protocol.
func (r Inbound) Scope() string {
	var parts []string
	if r.From != "" && r.From != "any" && r.From != "0.0.0.0/0" && r.From != "::/0" {
		parts = append(parts, "from "+r.From)
	}
	if r.SourcePort != "" && r.SourcePort != "any" {
		parts = append(parts, "source port "+r.SourcePort)
	}
	if r.Interface != "" {
		parts = append(parts, "on "+r.Interface)
	}
	if r.To != "" && r.To != "any" && r.To != "0.0.0.0/0" && r.To != "::/0" {
		parts = append(parts, "to "+r.To)
	}
	return strings.Join(parts, " ")
}

// SingleSource reports whether the rule names just one client address.
func (r Inbound) SingleSource() bool {
	if r.From == "" {
		return false
	}
	if _, err := netip.ParseAddr(r.From); err == nil {
		return true
	}
	prefix, _ := netip.ParsePrefix(r.From)
	return prefix.IsSingleIP()
}

// A single blocked client does not make a generally allowed service
// unreachable. A network refusal still counts, as does a blocked port
// inside an otherwise allowed range.
func admitted(rules []Inbound) []string {
	var out []string
	seen := map[string]*matchedPorts{"tcp": {}, "udp": {}}
	for _, r := range rules {
		permit := r.Action == "allow" || r.Action == "limit"
		if permit && (r.Unknown || r.Scope() != "") {
			continue
		}
		if !permit && r.SingleSource() {
			continue
		}
		ports := r.Port
		if ports == "" || ports == "any" {
			ports = "1:65535"
		}
		for part := range strings.SplitSeq(ports, ",") {
			first, last := portRange(part)
			for _, proto := range []string{"tcp", "udp"} {
				if r.Proto == "" || r.Proto == "any" || r.Proto == proto {
					out = seen[proto].apply(out, first, last, proto, permit)
				}
			}
		}
	}
	return out
}

type matchedPorts [65536]bool

// Mark the first decision for each port. Emit only newly allowed ranges.
func (seen *matchedPorts) apply(out []string, first, last int, proto string, permit bool) []string {
	if first < 1 || last >= len(seen) {
		return out
	}
	for p := first; p <= last; {
		if seen[p] {
			p++
			continue
		}
		start := p
		for p <= last && !seen[p] {
			seen[p] = true
			p++
		}
		if permit {
			span := strconv.Itoa(start)
			if p-1 > start {
				span += ":" + strconv.Itoa(p-1)
			}
			out = append(out, span+"/"+proto)
		}
	}
	return out
}
