package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/ui"
)

func settingsRun(t *testing.T, cfg *config.Config, o options, input string, want int) string {
	t.Helper()
	var out bytes.Buffer
	p := prompt.New(strings.NewReader(input), &out, input != "")
	if got := cmdSettings(t.Context(), cfg, o, p, &out, &out); got != want {
		t.Fatalf("exit %d, wanted %d: %s", got, want, out.String())
	}
	return out.String()
}

func TestSettingsReviewConsent(t *testing.T) {
	cfg, _ := fakeVendors(t)
	here, box, log := settingsHomes(t)
	const file = ".claude/CLAUDE.md"
	putSetting(t, here, file, "Hello\n**Password**: planted\n")
	key := "AGE-SECRET-KEY-1" + strings.Repeat("Q7RW2KZ9", 7)
	putSetting(t, here, ".claude/commands/keycheck.md", key)
	putSetting(t, here, ".codex/prompts/n.md", "New\n")
	for _, o := range []options{{yes: true}, {yes: true, json: true}} {
		settingsRun(t, cfg, o, "", 2)
	}
	if exists(filepath.Join(box, ".codex/prompts/n.md")) {
		t.Fatal("yes with no selection wrote a file")
	}
	var up bytes.Buffer
	offerSettings(t.Context(), cfg, options{yes: true, all: true}, prompt.New(strings.NewReader("n\n"), &up, true), &up, &up, here)
	if !strings.Contains(up.String(), "Copy") || strings.Contains(settingText(t, log, "args"), " write") {
		t.Fatal(up.String())
	}
	out := settingsRun(t, cfg, options{yes: true, all: true}, "", 0)
	if exists(filepath.Join(box, file)) || !strings.Contains(out, "line 2") || strings.Contains(out, "planted") ||
		exists(filepath.Join(box, ".claude/commands/keycheck.md")) || strings.Contains(out+settingText(t, log, "writes"), key) {
		t.Fatal(out)
	}
	out = settingsRun(t, cfg, options{yes: true, only: "claude:instructions"}, "", 0)
	if !strings.Contains(settingText(t, box, file), "planted") || strings.Contains(out, "planted") {
		t.Fatal(out)
	}
}

func TestSettingsOnlyConfiguredAgents(t *testing.T) {
	for _, tc := range []struct {
		agent, want, skip, title string
	}{
		{config.AgentCodex, "codex", "claude", "Claude Code"},
		{config.AgentClaudeCode, "claude", "codex", "Codex"},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			cfg, _ := fakeVendors(t)
			cfg.Agents = []string{tc.agent}
			home, box, log := settingsHomes(t)
			files := map[string]string{"claude": ".claude/CLAUDE.md", "codex": ".codex/AGENTS.md"}
			putSetting(t, home, files[tc.want], "Run tests.\n")
			putSetting(t, home, files[tc.skip], "See ~/omitted/docs.\n")
			if tc.skip == "claude" {
				putSetting(t, home, ".claude/settings.json", `{"enabledPlugins":{"paint@desk":true}}`)
				putSetting(t, box, ".claude/commands/old.md", "Old.\n")
			} else {
				putSetting(t, home, ".codex/config.toml", "[mcp_servers.omitted]\ncommand='omitted'\n")
				putSetting(t, box, ".codex/prompts/old.md", "Old.\n")
			}
			out := settingsRun(t, cfg, options{all: true, yes: true, json: true}, "", 0)
			var plan settingsPlan
			if err := json.Unmarshal([]byte(out), &plan); err != nil || len(plan.Items) != 1 || plan.Items[0].ID != tc.want+":instructions" ||
				len(plan.Skipped) != 1 || !strings.Contains(plan.Skipped[0], tc.title) || !strings.Contains(plan.Skipped[0], "config") {
				t.Fatal(out)
			}
			if !exists(filepath.Join(box, files[tc.want])) || exists(filepath.Join(box, files[tc.skip])) ||
				strings.Contains(settingText(t, log, "args"), "plugin ") || strings.Contains(settingText(t, log, "writes"), "omitted") {
				t.Fatal("copied or checked settings for an agent missing from the config")
			}
			settingsRun(t, cfg, options{only: tc.skip + ":instructions", yes: true}, "", 2)
			out = settingsRun(t, cfg, options{}, "\n", 0)
			if !strings.Contains(out, tc.title+" settings") || strings.Contains(out, "Which settings") {
				t.Fatal(out)
			}
		})
	}
}

func TestSettingsNoAgents(t *testing.T) {
	cfg, _ := fakeVendors(t)
	cfg.Agents = []string{}
	home, box, _ := settingsHomes(t)
	putSetting(t, home, ".claude/CLAUDE.md", "Claude.\n")
	putSetting(t, home, ".codex/AGENTS.md", "Codex.\n")
	out := settingsRun(t, cfg, options{all: true, yes: true}, "", 0)
	if !strings.Contains(out, "Left out Claude Code and Codex settings") || exists(filepath.Join(box, ".claude")) || exists(filepath.Join(box, ".codex")) {
		t.Fatal(out)
	}
}

func TestSettingsFlaggedBoxDocumentStaysPut(t *testing.T) {
	cfg, _ := fakeVendors(t)
	home, box, log := settingsHomes(t)
	const file = ".claude/commands/review.md"
	const old = "TOKEN=planted\n"
	putSetting(t, home, file, "Review.\n")
	putSetting(t, box, file, old)
	out := settingsRun(t, cfg, options{all: true, yes: true}, "", 0)
	if !strings.Contains(out, "unavailable") || strings.Contains(out+settingText(t, log, "list"), "planted") || settingText(t, box, file) != old {
		t.Fatal(out)
	}
}

func TestSettingsJSONBoxQuestionOnStderr(t *testing.T) {
	threeBoxes(t)
	old := boxPrompt
	t.Cleanup(func() { boxPrompt = old })
	boxPrompt = func(_ context.Context, out io.Writer, _ ui.Style) *prompt.Prompter {
		return prompt.New(strings.NewReader(""), out, true)
	}
	code, out, errs := run("settings", "--json")
	if code != 2 || out != "" || !strings.Contains(errs, "Which box?") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestSettingsPickerAndPaths(t *testing.T) {
	cfg, _ := fakeVendors(t)
	here, box, _ := settingsHomes(t)
	putSetting(t, here, ".claude/CLAUDE.md", "See @~/rules/notes.md and @rules/missing.md with ~/absent/file. Notes in "+here+"/notes.\n")
	putSetting(t, here, "rules/notes.md", "Imported rules\n")
	putSetting(t, here, ".claude.json", `{"mcpServers":{"probe":{"command":"node","args":["/absent/probe.js"],"env":{"AUTH":"planted"}}}}`)
	putSetting(t, box, ".codex/prompts/there.md", "Other")
	for _, h := range []string{here, box} {
		putSetting(t, h, ".codex/prompts/same.md", "Here")
	}
	out := settingsRun(t, cfg, options{}, "v 1\na\nn\n", 0)
	for _, want := range []string{"MCP server probe (Claude Code)", "rules/notes.md", "rules/missing.md", "~/absent/file", here + "/notes was not found", "/absent/probe.js was not found", "cannot recognise every secret", "run programs as the agent", "plugins can bring hooks", "probe", "env.AUTH", "Imported rules"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %s in %s", want, out)
		}
	}
	if strings.Count(out, "MCP server probe (Claude Code)") != 1 || strings.Contains(out, "codex:command:same") || strings.Contains(out, "codex:command:there") || strings.Contains(out, "planted") {
		t.Error(out)
	}
	if exists(filepath.Join(box, "rules/notes.md")) {
		t.Fatal("copied after decline")
	}
	settingsRun(t, cfg, options{}, "a\ny\n", 0)
	if settingText(t, box, "rules/notes.md") != "Imported rules\n" {
		t.Fatal("import not copied")
	}
	putSetting(t, box, "rules/notes.md", "Own file.")
	out = settingsRun(t, cfg, options{all: true, dryRun: true}, "", 0)
	if !strings.Contains(out, "same on both") || !strings.Contains(out, "only on the box") || !strings.Contains(out, "already exists") {
		t.Error(out)
	}
	settingsRun(t, cfg, options{only: "claude:import:rules/notes.md", yes: true}, "", 2)
	if settingText(t, box, "rules/notes.md") != "Own file." {
		t.Fatal("replaced an import")
	}
}

func TestSettingsBoxLockAndEscapedDiff(t *testing.T) {
	cfg, _ := fakeVendors(t)
	here, box, log := settingsHomes(t)
	putSetting(t, here, ".claude.json", `{"mcpServers":{"x":{"command":"mine"}}}`)
	putSetting(t, box, ".claude.json", `{"mcpServers":{"x":{"command":"theirs","env":{"K":"plant"}}}}`)
	settingsRun(t, cfg, options{only: "claude:mcp:x", yes: true}, "", 2)
	putSetting(t, here, ".claude/settings.json", `{"language":"French"}`)
	putSetting(t, log, "canned", `{"Home":"/h","Items":{"claude:preference:language":{"Value":"\u001b[2J\u202eFAKE"}},"Versions":{".claude/settings.json":"x"}}`)
	putSetting(t, log, "helper", "#!/bin/sh\ncat \"$KB_LOG/canned\"\n")
	out := settingsRun(t, cfg, options{dryRun: true}, "", 0)
	if strings.ContainsAny(out, "\x1b\u202e") || !strings.Contains(out, `\x1b[2J\u202eFAKE`) || !strings.Contains(out, ".keelbox-") {
		t.Fatal(out)
	}
}

func TestSettingsReportsPluginFailure(t *testing.T) {
	cfg, _ := fakeVendors(t)
	here, _, log := settingsHomes(t)
	putSetting(t, here, ".claude/settings.json", `{"enabledPlugins":{"a@m":true,"b@m":true,"c@m":true}}`)
	putSetting(t, log, "claude", `#!/bin/sh
echo "$*" >>"$KB_LOG/tried"
case "$*" in *b@m*) echo 'needs a decision' >&2; echo 'TOKEN=plant' >&2; echo '-----BEGIN PRIVATE KEY-----' >&2; echo 'plant-body' >&2; echo '-----END PRIVATE KEY-----' >&2; exit 1;; esac
`)
	declined := settingsRun(t, cfg, options{only: "claude:plugin:a@m"}, "n\n", 0)
	if !strings.Contains(declined, "run programs as the agent") || !strings.Contains(declined, "plugins can bring hooks") || exists(filepath.Join(log, "tried")) {
		t.Fatal(declined)
	}
	out := settingsRun(t, cfg, options{all: true, yes: true}, "", 1)
	if strings.Contains(settingText(t, log, "tried"), "c@m") || !strings.Contains(out, "needs a decision") || !strings.Contains(out, "Not tried on lab. claude plugin install c@m") || strings.Contains(out, "plant") {
		t.Fatal(out)
	}
}

func TestSettingsReportsWriteFailure(t *testing.T) {
	cfg, _ := fakeVendors(t)
	here, box, log := settingsHomes(t)
	for _, name := range []string{"a", "b", "c"} {
		putSetting(t, here, ".codex/prompts/"+name+".md", name)
	}
	putSetting(t, log, "helper", `#!/bin/sh
if [ "$2" = write ]; then
  if [ -f "$KB_LOG/once" ]; then rm "$KB_LOG/once"; exit 1; fi
  touch "$KB_LOG/once"
fi
exec "$KB_EXE" "$@"
`)
	out := settingsRun(t, cfg, options{all: true, yes: true}, "", 1)
	if !strings.Contains(out, "It may have changed") || strings.Contains(out, "Nothing was written") {
		t.Error("unknown outcome:", out)
	}
	if !strings.Contains(out, "Could not update ~/.codex/prompts/b.md") || !strings.Contains(out, "Not tried on lab. .codex/prompts/c.md") || settingText(t, box, ".codex/prompts/a.md") != "a" || exists(filepath.Join(box, ".codex/prompts/c.md")) {
		t.Fatal(out)
	}
}

// The box says when it wrote nothing. A lost connection leaves it unknown.
func TestSettingsSaysNothingWasWritten(t *testing.T) {
	cfg, _ := fakeVendors(t)
	here, box, log := settingsHomes(t)
	putSetting(t, here, ".codex/prompts/a.md", "mine")
	putSetting(t, box, ".codex/prompts/a.md", "old")
	putSetting(t, log, "helper", `#!/bin/sh
if [ "$2" = write ]; then echo edited >"$HOME/.codex/prompts/a.md"; fi
exec "$KB_EXE" "$@"
`)
	out := settingsRun(t, cfg, options{all: true, yes: true}, "", 1)
	if !strings.Contains(out, "Nothing was written to it") || strings.Contains(out, "may have changed") || !strings.Contains(out, "keelbox settings lab") || settingText(t, box, ".codex/prompts/a.md") != "edited\n" {
		t.Fatal(out)
	}
}

func TestSettingsHelperDidNotRun(t *testing.T) {
	cfg, _ := fakeVendors(t)
	home, _, log := settingsHomes(t)
	putSetting(t, home, ".codex/prompts/a.md", "mine")
	for _, code := range []string{"126", "127"} {
		putSetting(t, log, "helper", "#!/bin/sh\nif [ \"$2\" = write ]; then exit "+code+"; fi\nexec \"$KB_EXE\" \"$@\"\n")
		out := settingsRun(t, cfg, options{all: true, yes: true}, "", 1)
		if !strings.Contains(out, "Nothing was written to it") || strings.Contains(out, "may have changed") {
			t.Errorf("exit %s: %s", code, out)
		}
	}
}

// The reminder is beside the last question, after a preview of any length.
func TestSettingsRemindsBesideTheQuestion(t *testing.T) {
	cfg, _ := fakeVendors(t)
	here, _, _ := settingsHomes(t)
	putSetting(t, here, ".codex/prompts/a.md", strings.Repeat("line\n", 50))
	out := settingsRun(t, cfg, options{}, "a\nn\n", 0)
	_, end, _ := strings.Cut(out, "+line\n")
	end = strings.Join(strings.Fields(strings.ReplaceAll(end, "+line", "")), " ")
	if !strings.Contains(end, "keelbox cannot recognise every secret. Read what you send. Copy the settings shown to lab?") {
		t.Fatal(end)
	}
}

func TestSettingsRootGuard(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var out bytes.Buffer
	if settingsAs(0, "list", strings.NewReader(""), &out) == 0 || out.Len() != 0 {
		t.Fatal("root read settings")
	}
}
