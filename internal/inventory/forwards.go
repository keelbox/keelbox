package inventory

import (
	"regexp"
	"strings"
)

// PortForward is a possible forwarded DNAT, with the original port(s)
// and the translated destination as printed by iptables -t nat -S.
type PortForward struct {
	Port        string `json:"port"`
	Proto       string `json:"proto"`
	Destination string `json:"destination"`
}

// A quoted comment can contain what looks like another rule.
var quotedField = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// Include user chains: a PREROUTING rule can jump to one. We cannot
// establish reachability or reconstruct the whole firewall from NAT.
func portForwards(rules string) []PortForward {
	var out []PortForward
	for line := range strings.SplitSeq(rules, "\n") {
		args := strings.Fields(quotedField.ReplaceAllString(line, ""))
		if len(args) < 4 || args[0] != "-A" || args[1] == "OUTPUT" || args[1] == "DOCKER" || strings.HasPrefix(args[1], "DOCKER-") {
			continue
		}
		f := PortForward{Port: "all", Proto: "any"}
		var target, input string
		for i := 2; i+1 < len(args); i++ {
			value := args[i+1]
			switch args[i] {
			case "-j", "--jump":
				target = value
			case "-i", "--in-interface":
				if args[i-1] != "!" {
					input = value
				}
			case "-p", "--protocol":
				f.Proto = value
			case "--dport", "--dports", "--destination-port", "--destination-ports":
				f.Port = value
			case "--to-destination", "--to":
				f.Destination = value
			}
		}
		if target == "DNAT" && f.Destination != "" && input != "tailscale0" && input != "docker0" && !strings.HasPrefix(input, "br-") {
			out = append(out, f)
		}
	}
	return out
}
