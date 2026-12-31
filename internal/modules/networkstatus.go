package modules

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	snap "github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/watch"
)

// Read the hooked output chain, never the boot file. An interruption can
// leave the live table, the boot file and the applied YAML all different.
func NetworkStatus(ctx context.Context, e *engine.Env) *snap.Network {
	f := e.Cfg.Host.Firewall
	live, err := liveNet(ctx, e)
	if err != nil {
		return &snap.Network{Outbound: "unknown", Configured: f.Outbound, Drift: true}
	}
	n := listedNetwork(e.X, live)
	n.Configured = f.Outbound
	if n.Outbound == "unknown" {
		n.Drift = true
		return n
	}
	want, facts, err := desiredNet(ctx, e, e.Cfg.Users.Agent.Name)
	n.Drift = err != nil || n.Outbound != f.Outbound || netListing(e.X, want) != netListing(e.X, live)
	if n.Outbound == config.InternetOnly && f.Outbound == config.OutboundOpen {
		facts, _ = outboundFacts(ctx, e)
	}
	if len(facts.skipped) > 0 {
		n.Warnings = append(n.Warnings, facts.warning(e.Cfg.Box))
	}
	return n
}

func listedNetwork(x system.Executor, live string) *snap.Network {
	n := &snap.Network{Outbound: "unknown"}
	var chain string
	var output, limited bool
	for line := range strings.SplitSeq(live, "\n") {
		fields := ruleFields(line)
		if len(fields) < 2 {
			continue
		}
		if fields[0] == "chain" {
			chain = fields[1]
			continue
		}
		if chain == "output" {
			output = output || follows(fields, "hook", "output")
			if follows(fields, "jump", "outbound") && !contains(fields, "dport") {
				uids, negated, ok := listedSkuid(x, fields)
				limited = limited || ok && negated && len(uids) == 1 && uids[0] == (uidRange{})
			}
		}
		if (chain == "destinations" || chain == "outbound") && strings.Contains(line, `comment "host.firewall.outbound_allow"`) && contains(fields, "return") {
			if target := listedTarget(fields); target != "" && !slices.Contains(n.Targets, target) {
				n.Targets = append(n.Targets, target)
			}
		}
	}
	if !output {
		return n
	}
	n.Outbound = config.OutboundOpen
	if limited {
		n.Outbound = config.InternetOnly
	} else {
		n.Targets = nil
	}
	return n
}

func listedTarget(fields []string) string {
	if len(fields) < 4 || fields[1] != "daddr" {
		return ""
	}
	to, err := config.Destination(fields[2])
	if err != nil {
		return ""
	}
	a := config.OutboundAllow{To: to}
	if i := slices.Index(fields, "dport"); i >= 0 {
		if i+1 >= len(fields) {
			return ""
		}
		p, err := strconv.ParseUint(fields[i+1], 10, 16)
		if err != nil || p == 0 {
			return ""
		}
		a.Port = new(config.Port(int(p)))
	}
	return a.Target()
}

func (n outboundNet) warning(box string) string {
	return fmt.Sprintf("Skipped broad public prefixes (%s). Check interface masks and VPN routes with keelbox ssh %s --admin -- ip address show", strings.Join(n.skipped, ", "), box)
}

func verifyOutbound(ctx context.Context, e *engine.Env) []engine.Finding {
	var out []engine.Finding
	if e.Cfg.Host.Firewall.Outbound == config.InternetOnly {
		out = append(out, verifyOutboundDNS(ctx, e))
		if n, err := outboundFacts(ctx, e); err == nil && len(n.skipped) > 0 {
			out = append(out, warn("host", "outbound", n.warning(e.Cfg.Box)))
		}
	}
	if msg := LastNetworkError(e); msg != "" {
		out = append(out, fail("host", "network-refresh", msg+" Run keelbox apply "+e.Cfg.Box))
	}
	return out
}

// LastNetworkError reports the last watch result until its next run.
func LastNetworkError(e *engine.Env) string {
	if s, ok, _ := snap.Read(e.X); ok && s.Box == e.Cfg.Box && s.Network != nil {
		return s.Network.RefreshError
	}
	return ""
}

// Only known diagnoses may go into the world-readable snapshot. An
// arbitrary command error could include the command's output.
type networkIssue string

func (i networkIssue) Error() string { return string(i) }

// NetworkFailure keeps the step's diagnosis, including DNS recovery.
// Only the original network edit can retry an interrupted merge.
func NetworkFailure(err error, box, retry string) string {
	apply := "keelbox apply " + box
	if retry != "" {
		// A later logbook error can follow the step's own apply hint.
		msg := strings.NewReplacer(". Run "+apply, "", " and run "+apply, "", apply, "the network edit").Replace(err.Error())
		return msg + "\nAfter correcting the problem, retry with\n  " + retry
	}
	var issue networkIssue
	if errors.As(err, &issue) || strings.HasSuffix(err.Error(), apply) {
		return err.Error()
	}
	return err.Error() + ". Run " + apply
}

func refreshFailure(err error) string {
	cause := "Check the keelbox-watch.service journal."
	var issue networkIssue
	var exit *system.ExitError
	switch {
	case errors.As(err, &issue):
		line, _, _ := strings.Cut(string(issue), "\n")
		cause, _, _ = strings.Cut(strings.TrimSuffix(line, "."), ". ")
		cause += "."
	case errors.As(err, &exit) && exit.Cmd.Name == "nft":
		cause = "The nft command failed."
	case errors.Is(err, context.DeadlineExceeded):
		cause = "The check timed out."
	}
	return "Network refresh failed. " + cause
}

type watchBridgesKey struct{}

type watchBridges struct {
	names []string
	err   error
}

func watchNetwork(ctx context.Context, e *engine.Env) *snap.Network {
	// One short discovery for the refresh and its snapshot. A hung Docker
	// must leave the watch unit's one-minute limit enough time to roll back
	// rules that break DNS. The next run is the retry.
	if e.Cfg.Host.Firewall.Outbound == config.InternetOnly {
		names, err := findOutboundBridges(ctx, e, 1, 10*time.Second)
		ctx = context.WithValue(ctx, watchBridgesKey{}, watchBridges{names, err})
	}
	err := RefreshOutbound(ctx, e)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	n := NetworkStatus(ctx, e)
	if err != nil {
		e.Printf("Network refresh failed. %s\n", NetworkFailure(err, e.Cfg.Box, ""))
		n.RefreshError = refreshFailure(err)
	}
	if n.Outbound == config.InternetOnly || n.Configured == config.InternetOnly {
		rows, ok := watch.Refusals(ctx, e.X)
		n.Refused, n.Unavailable = rows, !ok
	}
	return n
}
