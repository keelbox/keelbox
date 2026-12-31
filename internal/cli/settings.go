package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/settings"
)

// The installed binary runs as the agent at both stages. Send only the
// filtered inventory back, never a raw file or a parser's diagnostic.
func settingsHere(action string, in io.Reader, out io.Writer) int {
	return settingsAs(os.Geteuid(), action, in, out)
}

func settingsAs(uid int, action string, in io.Reader, out io.Writer) int {
	home, err := os.UserHomeDir()
	if err != nil || uid == 0 {
		return 1
	}
	switch action {
	case "list":
		if json.NewEncoder(out).Encode(settings.Read(home, home, true)) == nil {
			return 0
		}
	case "check":
		// Test availability without executing a server or putting its
		// command in the SSH client's argument list.
		cmd, err := io.ReadAll(io.LimitReader(in, 4097))
		if err == nil && len(cmd) <= 4096 {
			if file, ok := strings.CutPrefix(string(cmd), "file:"); ok {
				if filepath.IsAbs(file) {
					if _, err := os.Stat(file); err == nil {
						return 0
					}
				}
				return 1
			}
			if _, err := exec.LookPath(string(cmd)); err == nil {
				return 0
			}
		}
	case "write":
		var c settings.Change
		if json.NewDecoder(io.LimitReader(in, 16<<20)).Decode(&c) != nil {
			return notWritten
		}
		switch err := c.Write(home); {
		case err == nil:
			return 0
		case errors.Is(err, settings.ErrNotWritten):
			return notWritten
		}
	}
	return 1
}

// notWritten is the exit code for a write that left its file as it was.
const notWritten = 3

// writeOutcome reads it back. Any other failure, such as a lost connection,
// can come after the file changed. 126 and 127 are a helper that never ran.
func writeOutcome(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) && slices.Contains([]int{notWritten, 126, 127}, exit.ExitCode()) {
		return "Nothing was written to it. The file may have been edited there since the comparison, or the agent cannot write it."
	}
	return "It may have changed."
}

const settingsChecks = "To compare settings, keelbox sends command names and referenced paths to the box to check whether they exist."
const settingsNotice = readWhatYouSend + " Hooks and permission rules stay here. Select flagged files individually after reviewing them."

type settingRow struct {
	ID       string   `json:"id"`
	State    string   `json:"state"`
	Selected bool     `json:"selected"`
	Diff     string   `json:"diff,omitempty"`
	Run      string   `json:"run,omitempty"`
	Backup   string   `json:"backup,omitempty"`
	Notes    []string `json:"notes,omitempty"`
	Needs    []string `json:"needs,omitempty"`
}
type settingsPlan struct {
	Box     string       `json:"box"`
	Notice  string       `json:"notice"`
	Skipped []string     `json:"skipped,omitempty"`
	Items   []settingRow `json:"items"`
}

func offerSettings(ctx context.Context, cfg *config.Config, o options, p *prompt.Prompter, out, stderr io.Writer, home string) {
	if local := settings.Read(home, home, false); len(local.Items) == 0 && len(local.Skipped) == 0 {
		return
	}
	fmt.Fprintf(out, "\nChoose individual settings later with keelbox settings %s.\n", cfg.Box)
	// A yes to creating the box never accepts a settings change.
	o.inUp, o.yes, o.all, o.only, o.json, o.dryRun = true, false, false, "", false, false
	cmdSettings(ctx, cfg, o, p, out, stderr)
}

func cmdSettings(ctx context.Context, cfg *config.Config, o options, p *prompt.Prompter, out, stderr io.Writer) int {
	box := cfg.Box
	retry := "keelbox settings " + box
	if o.all && (o.set["only"] || o.only != "") || (o.set["only"] || o.yes && !o.all) && strings.TrimSpace(o.only) == "" {
		failf(stderr, "Choose --all or give IDs with --only. List them with %s --dry-run", retry)
		return 2
	}
	home, err := skillHome()
	if err != nil {
		failf(stderr, "Set HOME to your home directory, then run %s", retry)
		return 1
	}
	sh, err := boxShell(ctx, cfg, o, cfg.Users.Agent.Name, stderr, stderr)
	if err != nil {
		fail(stderr, err)
		return 1
	}
	res, err := sh.output(ctx, quoteSh(boxBinary)+" __settings list")
	if problem := sh.connectionError(ctx, cfg, err); problem != nil {
		fail(stderr, problem)
		return 1
	}
	var there settings.Inventory
	if err != nil || json.Unmarshal([]byte(res), &there) != nil || !filepath.IsAbs(there.Home) || !plain.Safe(there.Home) || filepath.Clean(there.Home) != there.Home || there.Items == nil || there.Versions == nil {
		failf(stderr, "Could not read settings as the agent on %s. Check access with keelbox ssh %s and bring the box up to date with keelbox update %s", box, box, box)
		return 1
	}
	here := settings.Read(home, there.Home, false)
	if !o.json {
		fmt.Fprintln(out, p.Style().Plain(settingsChecks, 0))
	}
	plan := compareSettings(ctx, sh, cfg, here, there)
	if !o.all {
		plan.Items = slices.DeleteFunc(plan.Items, func(r settingRow) bool { return r.State == "both" || r.State == "box only" })
	}
	picker := p.Interactive() && !o.json && !o.dryRun && !o.inUp && !o.all && o.only == ""

	if !o.json {
		fmt.Fprintln(out, p.Style().Plain(settingsNotice, 0))
		for _, msg := range plan.Skipped {
			fmt.Fprintln(out, plain.Line(msg))
		}
		for _, r := range plan.Items {
			if !picker || r.State == "unavailable" {
				item, local := here.Items[r.ID]
				if !local {
					item = there.Items[r.ID]
				}
				fmt.Fprintf(out, "  %-19s %s  %s\n", stateLabel(r.State), plain.Line(settingLabel(item)), plain.Line(r.ID))
			}
			for _, note := range r.Notes {
				if picker && r.State != "unavailable" && !here.Items[r.ID].Review {
					continue
				}
				fmt.Fprintln(out, "   ", plain.Line(note))
			}
		}
		if len(plan.Items) == 0 {
			fmt.Fprintln(out, "No changes to show.")
		}
	}
	if err := plan.selectSettings(o, p, here, picker); err != nil {
		if errors.Is(err, prompt.ErrInterrupted) {
			return exitInterrupted
		}
		failf(stderr, "Choose available settings by ID. List them with %s --all --dry-run", retry)
		return 2
	}
	changes := plan.preview(here, there)
	var preview bytes.Buffer
	if o.json {
		if err := json.NewEncoder(&preview).Encode(plan); err != nil {
			return 1
		}
	} else {
		for _, r := range plan.Items {
			if picker && r.Selected && !here.Items[r.ID].Review {
				for _, note := range r.Notes {
					fmt.Fprintln(&preview, plain.Line(note))
				}
			}
			if r.Diff != "" {
				fmt.Fprint(&preview, plain.Text(r.Diff))
			}
			for _, msg := range r.Needs {
				fmt.Fprintln(&preview, msg)
			}
			if r.Backup != "" {
				fmt.Fprintln(&preview, "Keep a copy at", r.Backup)
			}
			if r.Run != "" {
				fmt.Fprintln(&preview, "The agent on "+box+" will run", r.Run)
			}
		}
	}
	if _, err = io.Copy(out, &preview); err != nil {
		failf(stderr, "Could not display the changes. Try %s --dry-run", retry)
		return 1
	}
	runs := slices.ContainsFunc(plan.Items, func(r settingRow) bool { return r.Run != "" })
	if o.dryRun || len(changes) == 0 && !runs || o.json && !o.yes {
		return 0
	}
	if !o.yes {
		if !p.Interactive() || o.json {
			failf(stderr, "Review %s --all --dry-run first. To confirm specific changes, run %s --only %s --yes", retry, retry, plan.first())
			return 2
		}
		q := "Copy the settings shown to " + box + "?"
		if runs || slices.ContainsFunc(plan.Items, func(r settingRow) bool { return r.Selected && here.Items[r.ID].Kind == "mcp" }) {
			q = "MCP servers and plugins run programs as the agent, and plugins can bring hooks. Proceed on " + box + "?"
		}
		remind(p, out)
		yes, err := p.Confirm(q, false)
		if errors.Is(err, prompt.ErrInterrupted) {
			return exitInterrupted
		}
		if err != nil {
			failf(stderr, "Could not read confirmation. Run %s", retry)
			return 1
		}
		if !yes {
			return 0
		}
	}
	paths := slices.Sorted(maps.Keys(changes))
	var commands []string
	for _, r := range plan.Items {
		if r.Run != "" {
			commands = append(commands, r.Run)
		}
	}
	untried := func(rest []string) {
		if len(rest) > 0 {
			fmt.Fprintln(stderr, "Not tried on "+box+".", plain.Line(strings.Join(rest, ", ")))
		}
	}
	for n, path := range paths {
		c := changes[path]
		for j, i := range c.Items {
			resolved, err := here.Resolve(i)
			if err != nil {
				untried(append(paths[n:], commands...))
				failf(stderr, "~/%s has changed on this computer. Review it with %s", path, retry)
				return 1
			}
			c.Items[j] = resolved
		}
		data, err := json.Marshal(c)
		if err != nil {
			untried(append(paths[n:], commands...))
			fail(stderr, err)
			return 1
		}
		if err := sh.pipe(ctx, quoteSh(boxBinary)+" __settings write", bytes.NewReader(data)); err != nil {
			untried(append(paths[n+1:], commands...))
			failf(stderr, "Could not update ~/%s on %s. %s Check the file with keelbox ssh %s, then run %s", path, box, writeOutcome(err), box, retry)
			return 1
		}
		if !o.json {
			fmt.Fprintln(out, "Updated ~/"+path)
		}
	}

	// Marketplace IDs sort before plugins of the same vendor.
	for n, cmd := range commands {
		result, err := sh.output(ctx, cmd+" 2>&1")
		if err != nil {
			untried(commands[n+1:])
			if reason := settings.PluginReason(result); reason != "" {
				fmt.Fprintln(stderr, "Plugin output |", reason)
			}
			failf(stderr, "The plugin command failed. Run keelbox ssh %s, then %s", box, cmd)
			return 1
		}
	}
	return 0
}

func stateLabel(state string) string {
	switch state {
	case "both":
		return "same on both"
	case "box only":
		return "only on the box"
	default:
		return state
	}
}

func settingLabel(i settings.Item) string {
	tool := "Claude Code"
	if i.Tool == "codex" {
		tool = "Codex"
	}
	kind := map[string]string{"instructions": "Instructions", "command": "Command", "subagent": "Subagent", "import": "Imported file", "preference": "Preference", "mcp": "MCP server", "marketplace": "Marketplace", "plugin": "Plugin"}[i.Kind]
	if kind == "" {
		return ""
	}
	if i.Kind == "command" && i.Tool == "codex" {
		kind = "Prompt"
	}
	return strings.TrimSpace(kind+" "+i.Name) + " (" + tool + ")"
}

func compareSettings(ctx context.Context, sh *shell, cfg *config.Config, here, there settings.Inventory) *settingsPlan {
	box := cfg.Box
	plan := &settingsPlan{Box: box, Notice: settingsChecks + " " + settingsNotice, Items: []settingRow{}}
	// Remove these before checking paths or commands. --only also looks
	// up IDs in the local inventory, so hiding the rows alone is not enough.
	var omitted []string
	for _, tool := range []string{"claude", "codex"} {
		agent, _ := signInName(tool)
		if cfg.HasAgent(agent) {
			continue
		}
		before := len(here.Items) + len(there.Items)
		matches := func(_ string, i settings.Item) bool { return i.Tool == tool }
		maps.DeleteFunc(here.Items, matches)
		maps.DeleteFunc(there.Items, matches)
		if len(here.Items)+len(there.Items) < before {
			omitted = append(omitted, signInTitle(agent))
		}
	}
	if len(omitted) > 0 {
		plan.Skipped = append(plan.Skipped, "Left out "+strings.Join(omitted, " and ")+" settings because the config for "+box+" lists no matching agent.")
	}
	for _, msg := range here.Skipped {
		plan.Skipped = append(plan.Skipped, "This computer. "+plain.Line(msg))
	}
	for _, msg := range there.Skipped {
		plan.Skipped = append(plan.Skipped, box+". "+plain.Line(msg))
	}
	available := map[string]bool{}
	present := func(check string) bool {
		if _, checked := available[check]; !checked {
			available[check] = sh.pipe(ctx, quoteSh(boxBinary)+" __settings check", strings.NewReader(check)) == nil
		}
		return available[check]
	}
	all := maps.Clone(there.Items)
	maps.Copy(all, here.Items)
	for _, id := range slices.Sorted(maps.Keys(all)) {
		i, local := here.Items[id]
		old, remote := there.Items[id]
		r := settingRow{ID: id, Notes: i.Notes}
		switch {
		case !local:
			r.State = "box only"
			r.Notes = old.Notes
		case i.Kind == "import" && present("file:"+filepath.Join(there.Home, i.Path)):
			r.State = "unavailable"
			r.Notes = append(r.Notes, "The imported file already exists on the box. Review it with keelbox ssh "+box+".")
		case i.Kind == "marketplace" && remote && old.Value != i.Value:
			r.State = "unavailable"
			r.Notes = append(r.Notes, "The box has a different marketplace under this name. Check its source before installing plugins.")
		case i.Locked || there.Versions[i.Path] == settings.Blocked || old.Locked:
			r.State = "unavailable"
			if old.Locked {
				r.Notes = append(r.Notes, old.Notes...)
				r.Notes = append(r.Notes, "The box has a disabled item or values that must stay there.")
			}
		case remote && !i.Review && (i.Code() || old.Value == i.Value) && there.Versions[i.Path] != settings.Primer:
			r.State = "both"
		case remote || there.Versions[i.Path] == settings.Primer:
			r.State = "different"
		default:
			r.State = "this computer"
		}
		if local && there.Versions[i.Path] == settings.Primer {
			r.Notes = append(r.Notes, "The primer link becomes a marked block above your instructions. It updates on apply, network changes and resizes.")
		}
		cmd := i.Command
		if i.Code() {
			cmd = i.Tool
		}
		if cmd != "" && !present(cmd) {
			r.Notes = append(r.Notes, cmd+" is not installed or is outside the agent's PATH.")
		}
		for _, ref := range i.Paths {
			file := strings.TrimPrefix(ref, "@")
			switch {
			case strings.HasPrefix(file, "~/"):
				file = filepath.Join(there.Home, file[2:])
			case !filepath.IsAbs(file):
				file = filepath.Join(there.Home, filepath.Dir(i.Path), file)
			}
			if !present("file:" + file) {
				r.Notes = append(r.Notes, ref+" was not found on the box.")
			}
		}
		plan.Items = append(plan.Items, r)
	}
	for n, r := range plan.Items {
		i := here.Items[r.ID]
		if i.Kind != "plugin" || r.State != "this computer" {
			continue
		}
		_, market, _ := strings.Cut(i.Name, "@")
		if slices.ContainsFunc(plan.Items, func(m settingRow) bool { return m.ID == i.Tool+":marketplace:"+market && m.State == "unavailable" }) {
			plan.Items[n].State = "unavailable"
			plan.Items[n].Notes = append(r.Notes, "Resolve the marketplace source on the box first.")
		}
	}
	return plan
}

func (plan *settingsPlan) selectSettings(o options, p *prompt.Prompter, here settings.Inventory, interactive bool) error {
	wanted := map[string]bool{}
	if o.only != "" {
		for _, id := range strings.Split(o.only, ",") {
			id = strings.TrimSpace(id)
			i, ok := here.Items[id]
			if !ok || i.Locked {
				return errors.New("unknown setting")
			}
			wanted[id] = true
		}
	}
	var choices []prompt.Choice
	var indexes, defaults []int

	for n := range plan.Items {
		r := &plan.Items[n]
		i, ok := here.Items[r.ID]
		if !ok || r.State == "unavailable" {
			if wanted[r.ID] {
				return errors.New("blocked setting")
			}
			continue
		}
		if r.State == "both" {
			continue
		}
		if interactive {
			if i.Plain() {
				defaults = append(defaults, len(choices))
			}
			view := strings.Join(append([]string{r.ID}, r.Notes...), "\n") + "\n" + i.Value
			label := settingLabel(i)
			if i.Review {
				label += " [review file]"
			}
			choices = append(choices, prompt.Choice{Label: label, View: plain.Text(view), Individual: i.Review})
			indexes = append(indexes, n)
		} else {
			r.Selected = o.all && !i.Review || wanted[r.ID] || o.only == "" && i.Plain()
		}
	}
	if len(choices) > 0 {
		idx, err := p.MultiChooseWithDefaults("Which settings do you want on "+plan.Box+"?", choices, defaults)
		if err != nil {
			return err
		}
		for _, j := range idx {
			plan.Items[indexes[j]].Selected = true
		}
	}
	for n := range plan.Items {
		r := &plan.Items[n]
		i := here.Items[r.ID]
		if !r.Selected || i.Kind != "plugin" {
			continue
		}
		_, market, _ := strings.Cut(i.Name, "@")
		for j, m := range plan.Items {
			if m.ID == i.Tool+":marketplace:"+market && m.State == "this computer" {
				plan.Items[j].Selected = true
			}
		}
	}
	return nil
}

func (plan *settingsPlan) first() string {
	for _, r := range plan.Items {
		if r.Selected {
			return r.ID
		}
	}
	return ""
}

func (plan *settingsPlan) preview(here, there settings.Inventory) map[string]*settings.Change {
	changes := map[string]*settings.Change{}
	suffix := time.Now().UTC().Format("2006-01-02_15-04-05.000Z")
	for n := range plan.Items {
		r := &plan.Items[n]
		i := here.Items[r.ID]
		if r.Selected || r.State == "both" {
			for _, field := range i.Needs {
				r.Needs = append(r.Needs, "MCP server "+i.Name+" field "+field+" needs a value on the box. Run keelbox ssh "+plan.Box+", then editor ~/"+i.Path)
			}
		}
		if !r.Selected {
			continue
		}
		if i.Code() {
			args := []string{i.Tool, "plugin"}
			switch {
			case i.Kind == "marketplace":
				args = append(args, "marketplace", "add", i.Value)
			case i.Tool == "codex":
				args = append(args, "add", i.Name)
			default:
				args = append(args, "install", i.Name)
			}
			r.Run = shellWords(args)
			continue
		}
		c := changes[i.Path]
		if c == nil {
			c = &settings.Change{Path: i.Path, Version: there.Versions[i.Path], Suffix: suffix}
			changes[i.Path] = c
			if c.Version != "" {
				r.Backup = "~/" + i.Path + ".keelbox-" + suffix + ".bak"
			}
		}
		i.Version = there.Items[r.ID].Version
		c.Items = append(c.Items, i)
		old := there.Items[r.ID].Value
		r.Diff = "--- ~/" + i.Path + " on " + plan.Box + "\n+++ ~/" + i.Path + " (" + r.ID + ")\n"
		if c.Version == settings.Primer {
			r.Diff += "-link to /etc/keelbox/AGENTS.md\n+automatically updated primer block\n"
		}
		if i.Review {
			r.Diff += "+[Entire file, including flagged text. Contents withheld.]\n"
		} else if i.Kind == "instructions" && old == "" {
			r.Diff += markedLines("+", "# >>> keelbox settings >>>\n"+i.Value+"# <<< keelbox settings <<<")
		} else {
			if old != "" {
				r.Diff += markedLines("-", old)
			}
			r.Diff += markedLines("+", i.Value)
		}
	}
	return changes
}

func markedLines(mark, value string) string {
	return mark + strings.ReplaceAll(strings.TrimSuffix(value, "\n"), "\n", "\n"+mark) + "\n"
}
