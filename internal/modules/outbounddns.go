package modules

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// resolved accepts address[:port][%interface][#server-name], with
// brackets around IPv6 when a port is given. Only numbers enter nft.
func resolverEndpoint(word string) netip.AddrPort {
	word, _, _ = strings.Cut(word, "#")
	word, _, _ = strings.Cut(word, "%")
	if a, err := netip.ParseAddr(strings.Trim(word, "[]")); err == nil {
		return netip.AddrPortFrom(a.Unmap(), 53)
	}
	if ep, err := netip.ParseAddrPort(word); err == nil && ep.Port() != 0 {
		return netip.AddrPortFrom(ep.Addr().Unmap(), ep.Port())
	}
	return netip.AddrPort{}
}

func boxResolvers(ctx context.Context, e *engine.Env) ([]netip.AddrPort, error) {
	var out []netip.AddrPort
	stub := false
	for _, ep := range resolverEntries(readResolvConf(e.X)) {
		a := ep.Addr()
		if a.String() == "127.0.0.53" || a.String() == "127.0.0.54" {
			stub = true
		} else if !a.IsLoopback() {
			out = append(out, ep)
		}
	}
	if stub {
		servers, err := system.Output(ctx, e.X, system.C("resolvectl", "dns"))
		if err != nil {
			return nil, networkIssue(fmt.Sprintf("Cannot read the stub resolver's upstream servers. Check resolvectl dns and run keelbox apply %s", e.Cfg.Box))
		}
		modes, err := system.Output(ctx, e.X, system.C("resolvectl", "dnsovertls"))
		if err != nil {
			return nil, networkIssue(fmt.Sprintf("Cannot check DNS over TLS. Check resolvectl dnsovertls and run keelbox apply %s", e.Cfg.Box))
		}
		tls := map[string]bool{}
		for line := range strings.SplitSeq(modes, "\n") {
			key, value, _ := strings.Cut(line, ":")
			mode := strings.TrimSpace(value)
			tls[key] = mode == "yes" || mode == "opportunistic"
		}
		for line := range strings.SplitSeq(servers, "\n") {
			key, values, _ := strings.Cut(line, ":")
			on, ok := tls[key]
			if !ok {
				on = tls["Global"]
			}
			for _, word := range strings.Fields(values) {
				ep := resolverEndpoint(word)
				if !ep.IsValid() || ep.Addr().IsLoopback() {
					continue
				}
				out = append(out, ep)
				if on && ep.Port() == 53 {
					out = append(out, netip.AddrPortFrom(ep.Addr(), 853))
				}
			}
		}
	}
	slices.SortFunc(out, netip.AddrPort.Compare)
	return slices.Compact(out), nil
}

// Use the same ordinary non-root path as the agent. Exclude every UID
// the agent can signal and accounts with exceptions in either table.
func dnsAccount(e *engine.Env, live string) string {
	exclude, err := agentUIDs(e.X, e.Cfg.Users.Agent.Name)
	if err != nil {
		return ""
	}
	allowed, err := linkLocalUIDs(e.X, exclude, e.Cfg.Host.Firewall.LinkLocalAccounts)
	if err != nil {
		return ""
	}
	for _, a := range allowed {
		exclude = append(exclude, uidRange{a.uid, a.uid})
	}
	for line := range strings.SplitSeq(live, "\n") {
		if uids, negated, ok := listedSkuid(e.X, ruleFields(line)); ok && !negated {
			exclude = append(exclude, uids...)
		}
	}
	for _, name := range []string{"_apt", "daemon"} {
		u, err := e.X.LookupUser(name)
		if err == nil && u.UID > 0 && u.UID < 1000 && !inUIDs(exclude, uint32(u.UID)) {
			return name
		}
	}
	return ""
}

type dnsResult int

const (
	dnsUnchecked dnsResult = iota
	dnsResolved
	dnsMissing
)

// Two names: a forwarder on the box caches the first answer, so asking
// for it again after the change would hide a lost upstream.
const (
	dnsName      = "archive.ubuntu.com"
	dnsNameAfter = "security.ubuntu.com"
	dnsLimit     = 15 * time.Second
)

// Exit 2 covers both a negative answer and a resolver timeout. runuser
// also returns non-zero when the command could not start or was killed.
func dnsAttempt(ctx context.Context, e *engine.Env, user, name string, limit time.Duration) dnsResult {
	if user == "" {
		return dnsUnchecked
	}
	c := system.As(user, "/usr/bin/getent", "ahosts", name+".")
	c.Dir = "/" // A system account's home may not exist.
	attempt, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	r, err := e.X.Run(attempt, c)
	if attempt.Err() != nil {
		return dnsUnchecked
	}
	if err == nil {
		return dnsResolved
	}
	var exit *system.ExitError
	if errors.As(err, &exit) && r.ExitCode == 2 {
		return dnsMissing
	}
	return dnsUnchecked
}

// When changing rules, wait out both five-second resolver attempts.
// Only retry a check that could not finish.
func lookupDNS(ctx context.Context, e *engine.Env, user, name string) dnsResult {
	for range 2 {
		if result := dnsAttempt(ctx, e, user, name, dnsLimit); result != dnsUnchecked {
			return result
		}
	}
	return dnsUnchecked
}

func verifyOutboundDNS(ctx context.Context, e *engine.Env) engine.Finding {
	const check = "outbound-dns"
	live, _ := liveNet(ctx, e)
	user := dnsAccount(e, live)
	if user == "" {
		return warn("host", check, "Neither _apt nor daemon is available for the DNS check. Check host.firewall.link_local_accounts and run keelbox doctor "+e.Cfg.Box)
	}
	fix := " Check the resolver and run keelbox doctor " + e.Cfg.Box
	// A cached mirror alone can hide a silent forwarder. Allow time for
	// one five-second retransmission but stop short of the ten seconds
	// after which a silent resolver also gives exit 2 (ADR 0134).
	const freshLimit = 8 * time.Second
	var result dnsResult
	for range 2 {
		name := strings.ToLower(rand.Text()) + "." + dnsName
		result = dnsAttempt(ctx, e, user, name, freshLimit)
		if result != dnsUnchecked {
			break
		}
	}
	if result == dnsUnchecked {
		return flaky(warn("host", check, "The DNS check for a fresh name under "+dnsName+" did not finish in time."+fix))
	}
	// A quick refusal or a wildcard answer is insufficient on its own.
	for range 2 {
		if dnsAttempt(ctx, e, user, dnsName, dnsLimit) == dnsResolved {
			return ok("host", check, "DNS resolved "+dnsName+" as "+user+".")
		}
	}
	return flaky(warn("host", check, "DNS could not resolve "+dnsName+" as "+user+"."+fix))
}

// Only treat the live rules as empty if the table is absent.
func existingNet(ctx context.Context, e *engine.Env) (string, error) {
	live, err := liveNet(ctx, e)
	if err == nil && live != "" {
		return live, nil
	}
	tables, listErr := system.Output(ctx, e.X, nft("list", "tables"))
	if listErr != nil || strings.Contains(tables, "table inet keelbox_agent") {
		return "", networkIssue("Cannot save the live network rules. Check sudo nft list tables")
	}
	return "", nil
}

// Keep a complete replacement ready. Even a first load must retain the
// SSH and link-local limits if the new rules break name resolution.
func netRecovery(ctx context.Context, e *engine.Env) (rules, description string, err error) {
	live, err := existingNet(ctx, e)
	if err != nil {
		return "", "", err
	}
	if live != "" {
		mode := listedNetwork(e.X, live).Outbound
		return "delete table inet keelbox_agent\n" + live + "\n", "restored the previous live rules (mode " + mode + ")", nil
	}
	base, _, err := netRules(ctx, e, e.Cfg.Users.Agent.Name, config.OutboundOpen)
	return base, "loaded the base rules in open mode because there was no previous table", err
}

// Only a successful restore can suggest changing the saved policy.
type dnsRestored string

func (d dnsRestored) Error() string { return string(d) }

// Replace the live table in one transaction even if the boot unit is
// inactive. FileStep restores the boot file on a validation failure.
func loadNet(ctx context.Context, e *engine.Env) error {
	if _, err := e.X.Run(ctx, nft("--check", "-f", agentNetRules)); err != nil {
		return err
	}
	load := nft("-f", agentNetRules)
	if e.Cfg.Host.Firewall.Outbound != config.InternetOnly {
		_, err := e.X.Run(ctx, load)
		return err
	}
	previous, restored, err := netRecovery(ctx, e)
	if err != nil {
		return err
	}
	user := dnsAccount(e, previous)
	if user == "" {
		return networkIssue("Live rules unchanged because neither _apt nor daemon is available for the DNS check. Check host.firewall.link_local_accounts")
	}
	before := lookupDNS(ctx, e, user, dnsName)
	if before == dnsUnchecked {
		return networkIssue("The DNS check could not finish, so the live rules are unchanged. Check the resolver and getent as " + user)
	}
	if _, err := e.X.Run(ctx, load); err != nil {
		return err
	}
	after := lookupDNS(ctx, e, user, dnsNameAfter)
	if after == dnsResolved {
		return nil
	}
	if before == dnsMissing && after == dnsMissing {
		e.Printf("  warning  DNS failed before and after the change. The new internet-only rules are live. Check the resolver and run keelbox doctor %s\n", e.Cfg.Box)
		return nil
	}
	problem := "DNS stopped working"
	if after == dnsUnchecked {
		problem = "The DNS check could not finish after loading the internet-only rules"
	}
	rollback := nft("-f", "-")
	rollback.Stdin = []byte(previous)
	if _, err := e.X.Run(context.WithoutCancel(ctx), rollback); err != nil {
		return fmt.Errorf("%s and restoring the live rules failed. The new internet-only rules may still be live: %w", problem, err)
	}
	return dnsRestored(problem + ", so keelbox " + restored)
}
