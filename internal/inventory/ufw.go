package inventory

import (
	"context"
	"regexp"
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
	if r.Proto != "" && r.Proto != "tcp" && r.Proto != "any" {
		return false
	}
	if r.Port == "" || r.Port == "any" {
		return true
	}
	for part := range strings.SplitSeq(r.Port, ",") {
		lo, hi, ranged := strings.Cut(part, ":")
		if !ranged {
			hi = lo
		}
		if port >= atoi(lo) && port <= atoi(hi) {
			return true
		}
	}
	return false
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

func admitted(rules []Inbound) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range rules {
		if r.Action != "allow" && r.Action != "limit" || r.Unknown || r.Port == "" || r.Interface != "" {
			continue
		}
		for port := range strings.SplitSeq(r.Port, ",") {
			for _, proto := range []string{"tcp", "udp"} {
				if r.Proto != "" && r.Proto != proto {
					continue
				}
				if k := port + "/" + proto; !seen[k] {
					seen[k] = true
					out = append(out, k)
				}
			}
		}
	}
	return out
}
