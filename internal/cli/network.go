package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/version"
	"github.com/keelbox/keelbox/internal/watch"
)

type networkSettings struct {
	Outbound string                 `json:"outbound"`
	Allow    []config.OutboundAllow `json:"outbound_allow"`
}

func settingsOf(f config.Firewall) networkSettings {
	return networkSettings{f.Outbound, append([]config.OutboundAllow{}, f.OutboundAllow...)}
}

// The network command, runtime.dev_tools and the two extra agents arrived
// together. Probe under the apply lock before rollback writes either SSH key file.
func checkRollbackNetwork(ctx context.Context, x system.Executor, applied []byte, cfg *config.Config) error {
	mode, allow, devTools, agents := config.RollbackKeys(applied)
	var keep, remove []string
	for _, name := range agents {
		switch name {
		case config.AgentAntigravity, config.AgentOpenCode:
			remove = append(remove, name)
		case config.AgentClaudeCode, config.AgentCodex:
			keep = append(keep, name)
		}
	}
	if !mode && !allow && !devTools && len(remove) == 0 {
		return nil
	}
	probe := system.C(modules.PreviousBinary, modules.HasCommand, "network")
	probe.Timeout = 5 * time.Second
	r, err := x.Run(ctx, probe)
	if err == nil {
		return nil
	}
	// Exit 1 means unknown command, 2 predates has-command itself.
	var exit *system.ExitError
	if !errors.As(err, &exit) || r.ExitCode != 1 && r.ExitCode != 2 {
		return fmt.Errorf("could not check the previous keelbox. Check %s and run keelbox rollback %s", modules.PreviousBinary, cfg.Box)
	}
	var keys []string
	if mode {
		keys = append(keys, "host.firewall.outbound")
	}
	if allow {
		keys = append(keys, "host.firewall.outbound_allow")
	}
	if devTools {
		keys = append(keys, "runtime.dev_tools")
	}
	if len(remove) > 0 {
		keys = append(keys, strings.Join(remove, " or ")+" in agents")
	}
	// Open first so removing an exception cannot cut off a resolver still in use.
	var fix strings.Builder
	fmt.Fprintf(&fix, "The previous keelbox does not recognise %s on %s. Nothing has changed.\n", strings.Join(keys, " and "), cfg.Box)
	if devTools {
		fmt.Fprintln(&fix, "Remove runtime.dev_tools from the source config. Omitting it enables development tools.")
	}
	if len(remove) > 0 {
		fmt.Fprintf(&fix, "Remove %s from agents in the source config. The remaining list is\n  agents: [%s]\n", strings.Join(remove, " and "), strings.Join(keep, ", "))
	}
	if devTools || len(remove) > 0 {
		fmt.Fprintf(&fix, "Apply the edited config.\n  keelbox apply %s\n", cfg.Box)
	}
	if mode || allow {
		fmt.Fprintln(&fix, "These commands remove the network limits.")
		fmt.Fprintf(&fix, "  keelbox network %s --open\n", cfg.Box)
		for _, a := range cfg.Host.Firewall.OutboundAllow {
			fmt.Fprintf(&fix, "  keelbox network %s --remove %s\n", cfg.Box, shellWords([]string{a.Target()}))
		}
	}
	fmt.Fprintf(&fix, "  keelbox rollback %s", cfg.Box)
	return errors.New(fix.String())
}

type refusalRow struct {
	snapshot.Refusal
	Allow string `json:"allow_command"`
}

type networkReport struct {
	Box string `json:"box"`
	networkSettings
	Configured   string           `json:"configured,omitempty"`
	Drift        bool             `json:"drift,omitempty"`
	Warnings     []string         `json:"warnings,omitempty"`
	RefreshError string           `json:"refresh_error,omitempty"`
	Previous     *networkSettings `json:"previous,omitempty"`
	Absent       string           `json:"absent,omitempty"`
	Written      time.Time        `json:"as_of"`
	Refused      []refusalRow     `json:"refused"`
	Unavailable  bool             `json:"unavailable,omitempty"`
}

// Only the owner gets reasons, and only for matching destinations.
func (r *networkReport) live(n *snapshot.Network, saved []config.OutboundAllow) {
	r.Outbound, r.Configured, r.Drift = n.Outbound, n.Configured, n.Drift
	r.Warnings, r.RefreshError, r.Unavailable = n.Warnings, n.RefreshError, n.Unavailable
	if n.Outbound == config.OutboundOpen && !n.Drift {
		r.Allow = saved
		return
	}
	r.Allow = []config.OutboundAllow{}
	for _, target := range n.Targets {
		a, err := outboundTarget(target)
		if err != nil {
			continue
		}
		a.Why = exceptionReason(saved, target)
		r.Allow = append(r.Allow, a)
	}
}

func (r networkReport) print(out io.Writer, asJSON bool, refusals []snapshot.Refusal) int {
	if r.Refused == nil {
		r.Refused = make([]refusalRow, 0, len(refusals))
	}
	for _, row := range refusals {
		target := row.Destination
		if row.Port > 0 {
			target = net.JoinHostPort(target, strconv.Itoa(row.Port))
		}
		var cmd string
		if ip, err := netip.ParseAddr(row.Destination); err == nil && !ip.IsMulticast() && row.Destination != "255.255.255.255" {
			cmd = shellWords([]string{"keelbox", "network", r.Box, "--allow", target})
		}
		r.Refused = append(r.Refused, refusalRow{row, cmd})
	}
	if asJSON {
		if json.NewEncoder(out).Encode(r) != nil {
			return 1
		}
		return 0
	}
	if r.Previous != nil {
		fmt.Fprintf(out, "Applied network settings. Previously %s.\n", r.Previous.Outbound)
		for _, old := range r.Previous.Allow {
			if !hasException(r.Allow, old.Target()) {
				fmt.Fprintf(out, "Removed %s.\n", old.Target())
			}
		}
		for _, a := range r.Allow {
			i := slices.IndexFunc(r.Previous.Allow, func(old config.OutboundAllow) bool { return old.Target() == a.Target() })
			if i < 0 {
				fmt.Fprintf(out, "Added %s.\n", a.Target())
			} else if r.Previous.Allow[i].Why != a.Why {
				fmt.Fprintf(out, "Updated the reason for %s.\n", a.Target())
			}
		}
	}
	fmt.Fprintf(out, "%s  %s  %s\n", r.Box, r.Outbound, r.Written.Format(time.RFC3339))
	if r.Drift {
		fmt.Fprintf(out, "The live table differs from the config (%s) or could not be verified.\n", r.Configured)
	}
	if r.RefreshError != "" {
		fmt.Fprintln(out, r.RefreshError)
	}
	if r.Drift || r.RefreshError != "" {
		if r.Outbound == config.InternetOnly || r.Configured == config.InternetOnly {
			fmt.Fprintf(out, "Run keelbox network %s --internet-only\n", r.Box)
		} else {
			fmt.Fprintf(out, "Run keelbox apply %s\n", r.Box)
		}
	}
	for _, warning := range r.Warnings {
		fmt.Fprintln(out, warning)
	}
	if r.Allow != nil {
		fmt.Fprintf(out, "Exceptions (%d, active only in internet-only mode)\n", len(r.Allow))
		for _, a := range r.Allow {
			fmt.Fprintf(out, "  %s  %s\n", a.Target(), a.Why)
		}
	}
	if r.Unavailable {
		fmt.Fprintf(out, "Could not read refusals. Check the journal with keelbox ssh %s --admin -- sudo journalctl -k\n", r.Box)
		return 0
	}
	fmt.Fprintln(out, "Recent refusals (sampled packets in the last hour)")
	if len(r.Refused) == 0 {
		fmt.Fprintln(out, "  None recorded.")
	}
	for _, row := range r.Refused {
		fmt.Fprintf(out, "  %s  port %d  %s  count %d  last %s\n", row.Destination, row.Port, row.Account, row.Count, row.Last.Format(time.RFC3339))
		if row.Allow != "" {
			fmt.Fprintln(out, "   ", row.Allow)
		}
	}
	return 0
}

func (o options) editsNetwork() bool {
	return o.internetOnly || o.open || o.set["allow"] || o.set["remove"] || o.set["why"]
}

// A child receives the reason in the staged YAML, never in argv.
func (o options) networkRetry(ref string, cfg *config.Config) string {
	var args []string
	switch {
	case o.open:
		args = []string{"--open"}
	case o.internetOnly:
		args = []string{"--internet-only"}
	case o.set["remove"]:
		args = []string{"--remove", o.remove}
	default:
		args = []string{"--allow", o.allow}
		a, _ := outboundTarget(o.allow)
		if o.why == "" {
			o.why = exceptionReason(cfg.Host.Firewall.OutboundAllow, a.Target())
		}
		if o.why != "" {
			args = append(args, "--why", o.why)
		}
	}
	return "keelbox network " + ref + " " + shellWords(args)
}

// An edit captures the report to update this computer's copy. Keep
// interactive questions and connection notes visible while it waits.
func (o options) promptOutput(stdout, stderr io.Writer) io.Writer {
	if o.json && o.editsNetwork() {
		return stderr
	}
	return stdout
}

func agentNetwork(box string, o options, out, stderr io.Writer) int {
	if o.editsNetwork() {
		failf(stderr, "Network settings are read-only here. Ask the owner to run keelbox network %s", box)
		return 2
	}
	s, err := readSnapshot()
	if err != nil {
		failf(stderr, "There is no status snapshot yet. Wait two minutes and run keelbox network")
		return 1
	}
	r := networkReport{Box: s.Box, Written: s.Written}
	if s.Network == nil {
		failf(stderr, "The snapshot has no live network settings. Ask the owner to run keelbox network %s", s.Box)
		return 1
	}
	r.live(s.Network, nil)
	return r.print(out, o.json, s.Network.Refused)
}

func outboundTarget(target string) (config.OutboundAllow, error) {
	a := config.OutboundAllow{To: target}
	if host, port, err := net.SplitHostPort(target); err == nil {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return a, errors.New("give one port between 1 and 65535")
		}
		a.To, a.Port = host, new(config.Port(n))
	}
	to, err := config.Destination(a.To)
	a.To = to
	return a, err
}

var errNoException = errors.New("there is no exception")
var errLocalOnly = errors.New("exception only in the source YAML")

func changeNetwork(cfg *config.Config, o options) error {
	f := &cfg.Host.Firewall
	n := 0
	for _, on := range []bool{o.internetOnly, o.open, o.set["allow"], o.set["remove"]} {
		if on {
			n++
		}
	}
	if n != 1 || o.set["why"] && !o.set["allow"] {
		return errors.New("choose one of --internet-only, --open, --allow or --remove. Only --allow takes --why")
	}
	switch {
	case o.internetOnly:
		f.Outbound = config.InternetOnly
	case o.open:
		f.Outbound = config.OutboundOpen
	default:
		target := o.allow
		if o.set["remove"] {
			target = o.remove
		}
		a, err := outboundTarget(target)
		if err != nil {
			return err
		}
		list := slices.Clone(f.OutboundAllow)
		i := slices.IndexFunc(list, func(other config.OutboundAllow) bool { return a.Target() == other.Target() })
		if o.set["remove"] {
			if i < 0 {
				return fmt.Errorf("%w for %s", errNoException, a.Target())
			}
			list = slices.Delete(list, i, i+1)
		} else {
			a.Why = o.why
			if !o.set["why"] {
				if i >= 0 {
					return nil
				}
				a.Why = "Added with keelbox network"
			}
			if i >= 0 {
				list[i] = a
			} else {
				list = append(list, a)
			}
		}
		f.OutboundAllow = list
	}
	return cfg.Validate()
}

// Send the requested operation alongside the edited config. Reasons
// travel in the YAML, never in the SSH command or the logbook.
func cmdNetwork(ctx context.Context, cfg *config.Config, o options, path string, out, stderr io.Writer) int {
	edit := o.editsNetwork()
	ref := boxRef(cfg, path)
	target := cfg.Target.Provider
	if o.local {
		target = config.ProviderLocal
	}
	sync := edit && path != modules.ConfigPath
	source := *cfg
	boxCfg, boxPath := cfg, path
	var editErr error
	if edit {
		// Only the box can tell whether a missing exception exists.
		editErr = changeNetwork(cfg, o)
		if editErr != nil && !errors.Is(editErr, errNoException) {
			failf(stderr, "%v. Check the entries with keelbox network %s", editErr, ref)
			return 2
		}
	}
	saveEdit := func() bool {
		if err := saveNetwork(path, &source, cfg); err != nil {
			failf(stderr, "Could not edit %s (%v). Check host.firewall and retry with\n  %s", path, err, o.networkRetry(ref, cfg))
			return false
		}
		source = *cfg
		return true
	}
	// Mirror the box's mode and exceptions back to the source YAML.
	var reply bytes.Buffer
	dst, asJSON := out, o.json
	if sync {
		// A pending limit must survive a refused exception unchanged.
		// SSH stages cfg already. Give sudo a private copy too.
		switch {
		case o.set["remove"]:
			// Let the box distinguish a local-only entry from a typo.
			boxCfg = &source
		case o.needsLiveLimit(cfg):
			if target == config.ProviderLocal && os.Geteuid() != 0 {
				tmp, err := temporaryConfig(cfg)
				if err != nil {
					failf(stderr, "Could not stage the network edit (%v). Check the temporary directory and retry with\n  %s", err, o.networkRetry(ref, cfg))
					return 1
				}
				defer os.Remove(tmp)
				boxPath = tmp
			}
		case o.open || cfg.Hash() != source.Hash():
			if !saveEdit() {
				return 1
			}
		}
		delete(o.set, "why")
		dst, o.json, o.set["json"] = &reply, true, true
	}
	code, _ := runProvider(ctx, "network", boxCfg, o, boxPath, target, dst, stderr)
	fallback := code == networkNeedsApply && edit
	if fallback {
		if editErr != nil {
			failf(stderr, "%v. Check the entries with keelbox network %s", editErr, ref)
			return 1
		}
		if o.needsLiveLimit(cfg) {
			fail(stderr, o.pendingLimit(ref, cfg))
			return 1
		}
		// An older binary cannot read the new keys on the next watch run.
		// Use the ordinary guarded apply, including its binary step.
		if sync && o.set["remove"] && !saveEdit() {
			return 1
		}
		fmt.Fprintln(stderr, "This box needs a full apply for the new settings. Running it now.")
		apply := o
		apply.set = maps.Clone(o.set)
		apply.networkOpen = o.open
		apply.internetOnly, apply.open, apply.json = false, false, false
		for _, name := range []string{"open", "internet-only", "json", "allow", "why", "remove"} {
			delete(apply.set, name)
		}
		code, _ = runProvider(ctx, "apply", cfg, apply, path, target, stderr, stderr)
		if code != 0 {
			return code
		}
		// Either rejoin or startRun can have followed someone else's apply.
		// Check the resulting mode even when the caller wants text.
		apply.networkOpen = false
		apply.json, apply.set["json"] = true, true
		reply.Reset()
		code, _ = runProvider(ctx, "network", cfg, apply, path, target, &reply, stderr)
	}
	if code != 0 || !sync && !fallback {
		return code
	}
	data := reply.Bytes()
	if i := bytes.IndexByte(data, '{'); i > 0 {
		_, _ = stderr.Write(data[:i])
		data = data[i:]
	}
	var r networkReport
	if err := json.Unmarshal(data, &r); err != nil || r.Box != cfg.Box {
		failf(stderr, "Could not read the network change. Check the box with keelbox network %s", ref)
		return 1
	}
	if o.open && (r.Outbound == config.InternetOnly || r.Configured == config.InternetOnly) {
		limited := source
		limited.Host.Firewall.Outbound = config.InternetOnly
		if err := saveNetwork(path, &source, &limited); err != nil {
			fmt.Fprintf(stderr, "%s still says open (%v).\n", path, err)
		}
		failf(stderr, "The box still reports an internet-only limit. Retry with\n  %s", o.networkRetry(ref, cfg))
		return 1
	}
	if o.open && r.Outbound != config.OutboundOpen {
		failf(stderr, "The YAML says open but the box could not confirm it. Retry with\n  %s", o.networkRetry(ref, cfg))
		return 1
	}
	if !o.open && cfg.Host.Firewall.Outbound == config.InternetOnly && r.Outbound == config.OutboundOpen {
		fail(stderr, o.pendingLimit(ref, cfg))
		return 1
	}
	knownMode := r.Outbound == config.InternetOnly || r.Outbound == config.OutboundOpen
	if r.Absent != "" && o.set["remove"] {
		if !knownMode || hasException(r.Allow, r.Absent) {
			failf(stderr, "The live rules changed during the check. Retry with\n  %s", o.networkRetry(ref, cfg))
			return 1
		}
		if !saveEdit() {
			return 1
		}
		fmt.Fprintf(stderr, "Removed %s from %s. The box did not have it.\n", r.Absent, path)
	} else if !fallback && !r.Drift && knownMode {
		r.reportOmissions(stderr, ref, cfg.Host.Firewall.OutboundAllow, o)
		next := *cfg
		next.Host.Firewall.Outbound, next.Host.Firewall.OutboundAllow = r.Outbound, r.Allow
		if next.Hash() != source.Hash() {
			if err := saveNetwork(path, &source, &next); err != nil {
				failf(stderr, "The box changed but %s could not be updated (%v). Check the settings with keelbox network %s", path, err, ref)
				return 1
			}
		}
	}
	if asJSON {
		_, _ = out.Write(data)
		return 0
	}
	return r.print(out, false, nil)
}

// Keep stdout valid JSON and give the owner a command for each exception
// omitted from the source or the applied copy, except a requested removal.
func (r networkReport) reportOmissions(stderr io.Writer, ref string, wanted []config.OutboundAllow, o options) {
	seen := make(map[string]bool)
	if o.set["remove"] {
		removed, _ := outboundTarget(o.remove)
		seen[removed.Target()] = true
	}
	for _, a := range r.Allow {
		seen[a.Target()] = true
	}
	if r.Previous != nil {
		for _, a := range r.Previous.Allow {
			if why := exceptionReason(wanted, a.Target()); why != "" && why != a.Why {
				fmt.Fprintf(stderr, "The box had a different reason for %s. To restore it, run\n  keelbox network %s %s\n", a.Target(), ref, shellWords([]string{"--allow", a.Target(), "--why", a.Why}))
			}
		}
		wanted = slices.Concat(wanted, r.Previous.Allow)
	}
	for _, a := range wanted {
		target := a.Target()
		if !seen[target] {
			fmt.Fprintf(stderr, "Left out %s because it may have been removed on another computer. To restore it, run\n  keelbox network %s %s\n", target, ref, shellWords([]string{"--allow", target, "--why", a.Why}))
			seen[target] = true
		}
	}
}

func hasException(list []config.OutboundAllow, target string) bool {
	return slices.ContainsFunc(list, func(a config.OutboundAllow) bool { return a.Target() == target })
}

func exceptionReason(list []config.OutboundAllow, target string) string {
	for _, a := range list {
		if a.Target() == target {
			return a.Why
		}
	}
	return ""
}

func (o options) needsLiveLimit(cfg *config.Config) bool {
	return (o.set["allow"] || o.set["remove"]) && cfg.Host.Firewall.Outbound == config.InternetOnly
}

func (o options) pendingLimit(ref string, cfg *config.Config) error {
	if o.internetOnly {
		return fmt.Errorf("the box still reports open access. Run keelbox network %s --internet-only", ref)
	}
	return fmt.Errorf("the config requests internet-only but the limit is unconfirmed. Apply the limit, then retry the change.\n  keelbox network %s --internet-only\n  %s", ref, o.networkRetry(ref, cfg))
}

// saveNetwork verifies the entire edited document before replacing it.
// A normal mode change can keep every other byte, including comments.
func saveNetwork(path string, before, next *config.Config) error {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real == modules.ConfigPath {
		return err // The box updates its own copy under the apply lock.
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return err
	}
	actual, err := config.Parse(data, real)
	if err != nil || actual.Hash() != before.Hash() {
		return errors.New("the config changed while editing")
	}
	f := next.Host.Firewall
	var edited string
	if f.Outbound == config.InternetOnly && f.Outbound != before.Host.Firewall.Outbound && reflect.DeepEqual(f.OutboundAllow, before.Host.Firewall.OutboundAllow) {
		edited, _ = setYAMLKey(string(data), []string{"host", "firewall", "outbound"}, f.Outbound)
	}
	if edited == "" {
		var tree yaml.Node
		if err := yaml.Unmarshal(data, &tree); err != nil {
			return err
		}
		m := tree.Content[0]
		for _, part := range []string{"host", "firewall"} {
			m, err = yamlMapping(m, part)
			if err != nil {
				return err
			}
		}
		// Match Config.Marshal even when --open repeats the current mode.
		// A previous release rejects the keys regardless of their values.
		n := len(m.Content)
		if f.Outbound == config.OutboundOpen {
			removeNetworkKey(m, "outbound")
		}
		if len(f.OutboundAllow) == 0 {
			removeNetworkKey(m, "outbound_allow")
		}
		if before.Hash() == next.Hash() {
			if len(m.Content) == n {
				return nil
			}
		} else {
			prev := before.Host.Firewall
			if prev.Outbound != f.Outbound {
				if err := setNetworkField(m, prev, f); err != nil {
					return err
				}
				prev.Outbound = f.Outbound
			}
			if !reflect.DeepEqual(prev.OutboundAllow, f.OutboundAllow) {
				if err := setNetworkField(m, prev, f); err != nil {
					return err
				}
			}
		}
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(&tree); err != nil {
			return err
		}
		edited = b.String()
	}
	check, err := config.Parse([]byte(edited), real)
	if err != nil || check.Hash() != next.Hash() {
		return errors.New("the edit would change other settings")
	}
	fi, err := os.Stat(real)
	if err != nil {
		return err
	}
	return replaceFile(real, []byte(edited), fi)
}

func removeNetworkKey(m *yaml.Node, key string) {
	k, _ := yamlPair(m, key)
	if k == nil {
		return
	}
	i := slices.Index(m.Content, k)
	m.Content = slices.Delete(m.Content, i, i+2)
	// YAML attaches whole blocks of adjacent comments to a key, including
	// the notes about public SSH and link-local accounts in the starter.
	comments := strings.Trim(k.HeadComment+"\n"+k.FootComment, "\n")
	switch {
	case i > 0:
		prev := m.Content[i-2]
		prev.FootComment = strings.Trim(prev.FootComment+"\n"+comments, "\n")
	case len(m.Content) > 0:
		next := m.Content[0]
		next.HeadComment = strings.Trim(comments+"\n"+next.HeadComment, "\n")
	default:
		m.FootComment = strings.Trim(comments+"\n"+m.FootComment, "\n")
	}
}

// The starter's commented mode belongs to the preceding key's foot or
// the following key's head. Split that comment around the new key.
func networkKeyPosition(m, key *yaml.Node) int {
	if key.Value == "outbound" {
		for i := 0; i < len(m.Content); i += 2 {
			k := m.Content[i]
			for side, comment := range []*string{&k.HeadComment, &k.FootComment} {
				lines := strings.Split(*comment, "\n")
				if j := slices.Index(lines, "# outbound: open"); j >= 0 {
					key.HeadComment = strings.Join(lines[:j], "\n")
					key.FootComment = strings.Join(lines[j+1:], "\n")
					*comment = ""
					return i + 2*side
				}
			}
		}
	}
	return len(m.Content)
}

func setNetworkField(m *yaml.Node, before, next config.Firewall) error {
	key, value := "outbound", any(next.Outbound)
	switch next.Outbound {
	case before.Outbound:
		if len(next.OutboundAllow) == 0 {
			return nil
		}
		key, value = "outbound_allow", next.OutboundAllow
	case config.OutboundOpen:
		return nil
	}
	_, node := yamlPair(m, key)
	if node == nil {
		node = &yaml.Node{}
		k := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
		m.Content = slices.Insert(m.Content, networkKeyPosition(m, k), k, node)
	}
	old := *node
	if err := node.Encode(value); err != nil {
		return err
	}
	node.HeadComment, node.LineComment, node.FootComment = old.HeadComment, old.LineComment, old.FootComment
	// Preserve comments and spelling on existing exceptions. Removing
	// an entry shifts the ones after it, so match by destination.
	if prior := before.OutboundAllow; key == "outbound_allow" && len(old.Content) == len(prior) {
		for i, a := range next.OutboundAllow {
			j := slices.IndexFunc(prior, func(p config.OutboundAllow) bool { return p.Target() == a.Target() })
			if j >= 0 && prior[j].Why == a.Why {
				node.Content[i] = old.Content[j]
			}
		}
	}
	return nil
}

const networkNeedsApply = 73
const networkOpenFlag = "network-open"

// ApplyStep writes one line at a time. Keep progress out of the network
// report and send warnings to stderr even when the report is JSON.
type networkWarnings struct{ dst io.Writer }

func (w networkWarnings) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("  warning  ")) {
		return w.dst.Write(p)
	}
	return len(p), nil
}

func networkHere(ctx context.Context, e *engine.Env, o options, out, stderr io.Writer) int {
	box := e.Cfg.Box
	edit := o.editsNetwork()
	if edit {
		unlock, err := lock()
		if err != nil {
			failf(stderr, "%v. Retry with\n  %s", err, o.networkRetry(box, e.Cfg))
			return 1
		}
		defer unlock()
	}
	return networkOnBox(ctx, e, o, out, stderr)
}

func networkOnBox(ctx context.Context, e *engine.Env, o options, out, stderr io.Writer) int {
	edit := o.editsNetwork()
	box := e.Cfg.Box
	raw, err := e.X.ReadFile(modules.ConfigPath)
	if errors.Is(err, os.ErrNotExist) && edit {
		return networkNeedsApply
	}
	if err != nil {
		if edit {
			failf(stderr, "Cannot read the applied config for %s. Retry with\n  %s", box, o.networkRetry(box, e.Cfg))
		} else {
			failf(stderr, "Cannot read the applied config for %s. Run keelbox apply %s", box, box)
		}
		return 1
	}
	current, err := config.Parse(raw, modules.ConfigPath)
	if err != nil || current.Box != box {
		failf(stderr, "Cannot verify the applied config for %s. Check the destination with keelbox status %s", box, box)
		return 1
	}
	r := networkReport{Box: box, Written: time.Now().UTC()}
	if edit {
		if !system.Succeeds(ctx, e.X, system.C(modules.BinaryPath, modules.HasCommand, "network")) {
			return networkNeedsApply
		}
		if _, err := releaseGuard(e, false); err != nil {
			fail(stderr, err)
			return 1
		}
		retry := o.networkRetry(box, e.Cfg)
		prev := settingsOf(current.Host.Firewall)
		err := mergeNetworkEdit(ctx, e, current, o)
		switch {
		case errors.Is(err, errLocalOnly):
			e.Cfg = current
			a, _ := outboundTarget(o.remove)
			r.Absent = a.Target()
		case errors.Is(err, errNoException):
			failf(stderr, "%v. Check the settings with keelbox network %s", err, box)
			return 1
		case err != nil:
			fail(stderr, err)
			return 1
		default:
			r.Previous = &prev
			e.Cfg = current
			if current.Host.Firewall.Outbound == config.InternetOnly && e.Log == nil {
				e.Log = networkWarnings{stderr}
			}
			if err := applyNetworkEdit(ctx, e); err != nil {
				failf(stderr, "%s", modules.NetworkFailure(err, box, retry))
				return 1
			}
		}
	}
	requested := settingsOf(e.Cfg.Host.Firewall)
	e.Cfg = current
	live := modules.NetworkStatus(ctx, e)
	live.RefreshError = modules.LastNetworkError(e)
	if requested.Outbound != live.Configured || !slices.EqualFunc(requested.Allow, current.Host.Firewall.OutboundAllow, func(a, b config.OutboundAllow) bool { return a.Target() == b.Target() }) {
		live.Drift = true
		live.Warnings = append(live.Warnings, "The config on this computer differs from the applied config.")
	}
	r.live(live, current.Host.Firewall.OutboundAllow)
	rows, ok := watch.Refusals(ctx, e.X)
	r.Unavailable = !ok
	return r.print(out, o.json, rows)
}

// An exception is a change to one destination, never permission to
// open the network. Read the hooked chain under the same lock as the
// edit, including when the copy in /etc predates the live table.
func mergeNetworkEdit(ctx context.Context, e *engine.Env, current *config.Config, o options) error {
	next := *current
	f := &next.Host.Firewall
	local := e.Cfg.Host.Firewall.OutboundAllow
	live := modules.NetworkStatus(ctx, e)
	switch {
	case live.Outbound == config.InternetOnly:
		// Even --open saves these exceptions for later. The applied
		// copy can lag behind both an addition and a removal.
		var r networkReport
		r.live(live, f.OutboundAllow)
		for i, a := range r.Allow {
			if a.Why == "" {
				r.Allow[i].Why = "Present in the live network rules"
			}
		}
		f.Outbound, f.OutboundAllow = config.InternetOnly, r.Allow
	case o.needsLiveLimit(e.Cfg):
		return o.pendingLimit(current.Box, e.Cfg)
	case !o.open && !o.internetOnly && (live.Outbound == "unknown" || f.Outbound == config.InternetOnly):
		return fmt.Errorf("cannot confirm the live outbound limit. Apply the limit, then retry the change.\n  keelbox network %s --internet-only\n  %s", current.Box, o.networkRetry(current.Box, e.Cfg))
	}
	if err := changeNetwork(&next, o); err != nil {
		if !errors.Is(err, errNoException) {
			return err
		}
		a, _ := outboundTarget(o.remove)
		if !hasException(current.Host.Firewall.OutboundAllow, a.Target()) {
			if hasException(local, a.Target()) {
				return errLocalOnly
			}
			return err
		}
		// The live removal succeeded but saving the applied copy failed.
	}
	// Only copy reasons for destinations retained by this edit.
	for i, a := range f.OutboundAllow {
		if why := exceptionReason(local, a.Target()); why != "" {
			f.OutboundAllow[i].Why = why
		}
	}
	*current = next
	return nil
}

// Keep reasons and command diagnostics out of the public logbook. A
// network edit cannot establish whether the rest of the box converged.
func applyNetworkEdit(ctx context.Context, e *engine.Env) error {
	err := modules.ApplyNetwork(ctx, e)
	rec := logbook.Record{Kind: logbook.KindNetwork, Keelbox: version.Version, ConfigHash: e.Cfg.Hash()}
	if err != nil {
		rec.Result, rec.Error = logbook.ResultFailed, "Could not finish applying network settings"
	} else {
		f := e.Cfg.Host.Firewall
		detail := fmt.Sprintf("applied %s with %d configured exceptions", f.Outbound, len(f.OutboundAllow))
		rec.Changes = []engine.Change{{Module: "host", Step: "agent-net-rules", Detail: detail}}
	}
	if logErr := logbook.Action(e.X, rec); logErr != nil {
		return errors.Join(err, fmt.Errorf("could not record the network edit in the logbook: %w", logErr))
	}
	return err
}
