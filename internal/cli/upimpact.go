package cli

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/services"
	"github.com/keelbox/keelbox/internal/ui"
)

// keelbox up on a machine already in use runs keelbox plan --impact there
// before its go-ahead question: the owner sees what the first apply would
// cut off, replace or restart, and what it keeps, from the same report the
// first-apply gate stops on (ADR 0038). Ports up has already asked about
// are answered; anything else the gate would stop for needs an explicit
// yes, or --adopt without a terminal. Existing accounts always need
// their own decision (ADR 0143).

// inspectImpact runs the impact report on this machine or the server.
// Without it the owner cannot review SSH access or the firewall.
func (w *wizard) inspectImpact(ctx context.Context, a *answers) error {
	if a.via != viaLocal && a.via != viaSSH {
		return nil
	}
	cfg, err := reviewConfig(a)
	if err != nil {
		return err
	}
	if w.p.Interactive() {
		if w.st.Live {
			say(w.out, w.st, w.st.Pointer(), "looking at what runs there now (nothing changes yet)...")
		} else {
			fmt.Fprintln(w.out, "\nLooking at what runs there now (nothing changes yet)...")
		}
	}
	r, err := w.run.impact(ctx, cfg, w.reviewOptions(a))
	if err != nil {
		return fmt.Errorf("could not list what is in use there (%w). Check access and retry keelbox up %s", err, cfg.Box)
	}
	// A new computer starts with the box's own entries. Keep service
	// presets, ranges and narrower sources intact. A repeat review
	// after renaming an account already used the owner's answers.
	if a.impact == nil && len(r.AppliedAllow) > 0 {
		a.starter.Allow = slices.Clone(r.AppliedAllow)
		cfg.Host.Firewall.Allow = a.starter.Allow
		r.Items = slices.DeleteFunc(slices.Clone(r.Items), func(it engine.ImpactItem) bool {
			if it.Keep == nil {
				return false
			}
			if it.RemovesAllow {
				return cfg.CoversAllow(*it.Keep)
			}
			// Do not offer to open an existing listener more widely.
			for _, rule := range config.Expand([]config.Allow{*it.Keep}) {
				if _, ok := cfg.Allowed(rule.Port.First, rule.Protocol()); !ok {
					return false
				}
			}
			return true
		})
	}
	a.impact = &r
	return nil
}

func reviewConfig(a *answers) (*config.Config, error) {
	text, err := a.starter.Render()
	if err != nil {
		return nil, err
	}
	return config.Parse([]byte(text), a.starter.Box+".yaml")
}

func (w *wizard) reviewOptions(a *answers) options {
	return options{sshUser: firstNonEmpty(w.o.sshUser, "root"), binary: w.o.binary, askSudo: a.via == viaSSH && a.facts != nil && !a.facts.Sudo}
}

func (w *wizard) showPlan(ctx context.Context, a *answers) error {
	cfg, err := reviewConfig(a)
	if err != nil {
		return err
	}
	out, err := w.run.plan(ctx, cfg, w.reviewOptions(a))
	if err != nil {
		return err
	}
	fmt.Fprint(w.out, string(out))
	return nil
}

// lanChoice is one thing up asks about keeping open to the LAN: a known
// service (internal/services), all its ports with one answer, or a port.
type lanChoice struct {
	Key         string   // the impact item's subject: "unifi" or "8096/tcp"
	Label       string   // "UniFi Network Application (container unifi)"
	Restriction string   // existing UFW permissions or refusals
	Ports       []string // the ports listening now: "8080/tcp"
	Service     string   // the preset, for a service
	l           listener // for a port
}

// keep is the host.firewall.allow entry for the choice.
func (c lanChoice) keep() config.Allow {
	if c.Service != "" {
		return config.Allow{Service: c.Service}
	}
	return allowRules([]listener{c.l})[0]
}

// lanCandidates are what up asks about keeping open to the LAN: those the
// impact report says the firewall or the Docker guard would cut off, or,
// without a report, everything the probe found listening. A service UFW
// already blocks, or already admits by a rule of its own, is not asked
// about: keelbox changes nothing for it. Known services come first, one
// choice each.
func lanCandidates(a *answers) []lanChoice {
	byKey := map[string]listener{}
	if a.facts != nil {
		for _, l := range a.facts.Listeners {
			byKey[l.Key()] = l
		}
	}
	if a.impact != nil && a.impact.Machine != nil {
		for _, l := range a.impact.Machine.Listeners { // seen as root: process names for every account
			byKey[l.Key()] = l
		}
	}
	var out []lanChoice
	if a.impact == nil {
		if a.facts == nil {
			return nil
		}
		idx := map[string]int{}
		for _, l := range a.facts.Listeners {
			if s, ok := services.Lookup(l.Service); ok && l.Service != "" && s.Has(l.Port, l.Proto) {
				if i, ok := idx[s.Name]; ok {
					out[i].Ports = append(out[i].Ports, l.Key())
					continue
				}
				idx[s.Name] = len(out)
				out = append(out, lanChoice{Key: s.Name, Label: l.Label, Ports: []string{l.Key()}, Service: s.Name})
				continue
			}
			out = append(out, lanChoice{Key: l.Key(), Label: l.Label, Ports: []string{l.Key()}, l: l})
		}
		sortChoices(out)
		return out
	}
	for _, it := range a.impact.Items {
		if it.Group != engine.ImpactCuts || it.Keep == nil || it.RemovesAllow {
			continue
		}
		var restriction string
		if it.Restricted {
			restriction = it.Detail
		}
		if svc := it.Keep.Service; svc != "" {
			s, _ := services.Lookup(svc)
			label := s.Title
			if len(it.Ports) > 0 {
				if l, ok := byKey[it.Ports[0]]; ok && l.Service == svc {
					label = l.Label
				}
			}
			out = append(out, lanChoice{Key: it.Subject, Label: label, Ports: it.Ports, Service: svc, Restriction: restriction})
			continue
		}
		l, ok := byKey[it.Subject]
		if !ok {
			l = listener{Port: it.Keep.Port.First, Proto: firstNonEmpty(it.Keep.Proto, "tcp"), Label: "container " + it.Keep.Name + " (Docker)", Name: it.Keep.Name}
		}
		if l.Container != "" || it.Module == "runtime" {
			l.Name = it.Keep.Name
		}
		out = append(out, lanChoice{Key: it.Subject, Label: l.Label, Ports: []string{l.Key()}, l: l, Restriction: restriction})
	}
	sortChoices(out)
	return out
}

// sortChoices puts services first, by name, then ports by protocol and number.
func sortChoices(cs []lanChoice) {
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if (a.Service != "") != (b.Service != "") {
			return a.Service != ""
		}
		if a.Service != "" {
			return a.Service < b.Service
		}
		if a.l.Proto != b.l.Proto {
			return a.l.Proto < b.l.Proto
		}
		return a.l.Port < b.l.Port
	})
}

// answeredPorts are the subjects up asked about: their cut is the owner's
// answer to "keep open on the LAN".
func answeredPorts(a *answers) map[string]bool {
	out := map[string]bool{}
	for _, c := range lanCandidates(a) {
		out[c.Key] = true
	}
	return out
}

// showImpact lists what the report found in use, leaving out what the
// go-ahead summary already says (the firewall, sshd, the hostname, the
// ports up asked about).
func (w *wizard) showImpact(a *answers) {
	if a.impact == nil {
		return
	}
	asked := answeredPorts(a)
	self := "" // the account up connects as: the summary says what happens to it
	if a.facts != nil {
		self = a.facts.User
	}
	st := w.st
	var card []ui.Line
	for _, g := range engine.ImpactGroups {
		var lines []ui.Line
		for _, it := range a.impact.Items {
			if it.Account != "" || it.Group != g || asked[it.Subject] && !it.RemovesAllow || (it.Subject == self && !it.Gate) || it.Subject == "sshd" || it.Subject == "hostname" || it.Subject == "ssh" {
				continue
			}
			mark := " "
			if it.Gate && (a.impact.FirstApply || accessReview(it) || it.RemovesAllow) {
				mark = st.Warn("*")
			}
			d := it.Detail
			if it.RemovesAllow && it.Keep != nil {
				d += " To keep it, add " + config.AllowYAML(*it.Keep) + " to host.firewall.allow."
			}
			if it.Hint != "" {
				d += " " + st.Dim("("+it.Hint+")")
			}
			lines = append(lines, ui.Line{Mark: mark, Key: it.Subject, Text: d})
		}
		if len(lines) == 0 {
			continue
		}
		if len(card) > 0 {
			card = append(card, ui.Blank())
		}
		card = append(card, ui.Text(st.Bold(groupTitle[g]+":")))
		card = append(card, lines...)
	}
	if len(card) > 0 {
		title := "In use there now"
		if a.via == viaLocal {
			title = "In use here now"
		}
		kw := 10 // at least, so the column stays put between cards
		for _, l := range card {
			kw = max(kw, ui.Width(l.Key))
		}
		fmt.Fprint(w.out, "\n"+st.Card(ui.Card{Title: title, Lines: card, KeyWidth: kw}))
	}
}

// openGated are the subjects the first apply would stop for that up has
// not asked about: they need the owner's yes at the go-ahead, or --adopt.
func openGated(a *answers) []string {
	if a.impact == nil {
		return nil
	}
	asked := answeredPorts(a)
	var open []string
	for _, it := range a.impact.gated() {
		if it.RemovesAllow || !asked[it.Subject] {
			open = append(open, it.Subject)
		}
	}
	return open
}

func (w *wizard) approveAccount(it engine.ImpactItem) (bool, error) {
	fmt.Fprintln(w.out, "\n"+it.Detail)
	if !w.p.Interactive() || it.Reuse == "" {
		return false, nil
	}
	return w.p.Confirm("Reuse "+it.Subject+" as the "+it.Account+" account with this access?", false)
}

// Retry with the existing config, including the owner's edits. The box
// rechecks each answer and records it as root before granting access.
func (w *wizard) resumeAccounts(ctx context.Context, cfg *config.Config, o *options) error {
	report, err := w.run.impact(ctx, cfg, *o)
	// An older apply may have retired the first login before recording
	// the accounts. Review and apply using the same working login.
	if err != nil && o.sshUser != "" && o.sshUser != cfg.Users.Admin.Name {
		o.sshUser, o.askSudo = cfg.Users.Admin.Name, false
		report, err = w.run.impact(ctx, cfg, *o)
	}
	if err != nil {
		return fmt.Errorf("could not review accounts (%w). Check access and run keelbox up %s", err, cfg.Box)
	}
	var unanswered []string
	for _, it := range report.Items {
		if !it.Gate || it.Account == "" {
			continue
		}
		account := &cfg.Users.Admin
		if it.Account == "agent" {
			account = &cfg.Users.Agent.Account
		}
		if it.Subject != account.Name || it.Account != "agent" && it.Account != "admin" {
			return fmt.Errorf("the login changed. Check %s and run keelbox up %s", displayPath(o.configFile), cfg.Box)
		}
		ok, err := w.approveAccount(it)
		if err != nil {
			return err
		}
		if !ok {
			unanswered = append(unanswered, it.Hint)
			continue
		}
		account.ReuseExisting = it.Reuse
	}
	if len(unanswered) > 0 {
		return fmt.Errorf("an unfinished setup can leave accounts without records. Review each login on a terminal with keelbox up %s or edit %s.\n%s", cfg.Box, displayPath(o.configFile), strings.Join(unanswered, "\n"))
	}
	return nil
}

// reviewAccounts asks about each login separately, even with --yes or
// --adopt. A new name may itself exist or change an sshd Match rule.
func (w *wizard) reviewAccounts(ctx context.Context, a *answers) error {
	for a.impact != nil {
		var unanswered []string
		renamed := false
		for _, it := range a.impact.Items {
			if it.Account == "" || !it.Gate {
				continue
			}
			name, reuse := &a.starter.AdminName, &a.starter.ReuseAdmin
			if it.Account == "agent" {
				name, reuse = &a.starter.AgentName, &a.starter.ReuseAgent
			}
			if *reuse != "" && *reuse == it.Reuse && firstNonEmpty(*name, it.Account) == it.Subject {
				continue
			}
			ok, err := w.approveAccount(it)
			if err != nil {
				return err
			}
			if ok {
				*reuse = it.Reuse
				continue
			}
			if !w.p.Interactive() {
				unanswered = append(unanswered, it.Hint)
				continue
			}
			alternative := "kb-" + it.Account
			for alternative == it.Subject || alternative == a.starter.AdminName || alternative == a.starter.AgentName {
				alternative += "2"
			}
			next, err := w.p.AskValid("Another name for the "+it.Account+" account", alternative, func(n string) error {
				if n == it.Subject || n == "" {
					return fmt.Errorf("choose a different name, for example %s", alternative)
				}
				*name = n
				*reuse = ""
				_, err := reviewConfig(a)
				return err
			})
			if err != nil {
				return err
			}
			*name = next
			renamed = true
			break
		}
		if len(unanswered) > 0 {
			s := a.starter
			return fmt.Errorf("each existing account needs separate approval. Run keelbox up %s on a terminal or set these choices in a config made with keelbox init %s.yaml --box %s --provider %s:\n%s", s.Box, s.Box, s.Box, a.via, strings.Join(unanswered, "\n"))
		}
		if !renamed {
			break
		}
		if err := w.inspectImpact(ctx, a); err != nil {
			return err
		}
	}
	return nil
}
