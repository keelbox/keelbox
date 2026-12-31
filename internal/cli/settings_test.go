package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/ui"
)

func putSetting(t *testing.T, home, name, body string) {
	t.Helper()
	p := filepath.Join(home, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func settingText(t *testing.T, home, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Execute the real helper as a subprocess in an isolated home. Record
// both directions of the pipe and the arguments visible to each program.
func settingsHomes(t *testing.T) (here, box, log string) {
	t.Helper()
	here, box, log = t.TempDir(), os.Getenv("HOME"), t.TempDir()
	old, bin := skillHome, boxBinary
	t.Cleanup(func() { skillHome, boxBinary = old, bin })
	skillHome = func() (string, error) { return here, nil }
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	boxBinary = filepath.Join(log, "helper")
	t.Setenv("KB_LOG", log)
	t.Setenv("KB_EXE", exe)
	for _, name := range []string{"helper", "claude", "codex"} {
		body := `echo "${0##*/} $*" >> "$KB_LOG/args"
`
		if name == "helper" {
			body += `case "$2" in
list) "$KB_EXE" "$@" >"$KB_LOG/list" && cat "$KB_LOG/list" ;;
check|write) tee -a "$KB_LOG/writes" | "$KB_EXE" "$@" ;;
esac`
		}
		if err := os.WriteFile(filepath.Join(log, name), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", log+":"+os.Getenv("PATH"))
	t.Setenv("TMPDIR", log)
	return here, box, log
}

func TestSettingsRoundTrip(t *testing.T) {
	cfg, _ := fakeVendors(t)
	here, box, log := settingsHomes(t)
	putSetting(t, here, ".claude/CLAUDE.md", "Use British English.\n")
	putSetting(t, here, ".codex/AGENTS.md", "Run tests first.\n")
	putSetting(t, here, ".claude/commands/team/lint.md", "Look for lint errors.\n")
	putSetting(t, here, ".claude/agents/reviewer.md", "---\nname: reviewer\ndescription: Reviews code.\n---\nReview.\n")
	putSetting(t, here, ".claude/output-styles/terse.md", "Be brief.\n")
	putSetting(t, here, ".codex/prompts/plan.md", "Plan.\n")
	putSetting(t, here, ".codex/agents/reader.toml", `name = "reader"
description = 'Reads code.'
developer_instructions = """
Inspect the tests.
"""
`)
	putSetting(t, here, ".claude/settings.json", `{"alwaysThinkingEnabled":true,"language":"French","hooks":{"a":"not-for-box"},"permissions":{"allow":["not-for-box"]},"env":{"ABC":"planted-env"},"enabledPlugins":{"paint@studio":true},"extraKnownMarketplaces":{"studio":{"source":{"source":"github","repo":"team/studio"}}}}`)
	putSetting(t, here, ".claude.json", `{"account":"private-account","projects":{"/tmp":{"mcpServers":{"project":{"command":"not-for-box"}}}},"mcpServers":{
	"local":{"command":"kb-missing-test-command","args":["/opt/homebrew/bin/tool","--token","short-value","--password=more-private","https://u:password@example.org","https://example.org/mcp?a=query-value","sk-ant-secretValue1234"],"env":{"KEY":"planted-env"}},
	"remote":{"type":"http","url":"http://localhost:8787/mcp","headers":{"Authorization":"Bearer planted-header"}}
	}}`)
	putSetting(t, here, ".codex/config.toml", `model_reasoning_effort = "high"
approval_policy = "never"
[mcp_servers.docs]
command = 'node'
args = ["--token", "short-value", "server.js"]
[mcp_servers.docs.env]
SECRET="planted-env"
[mcp_servers.web]
url = "https://localhost:9040/?x=query-value"
http_headers = { Authorization = "Bearer planted-header" }
bearer_token_env_var = "HIDDEN_ENV_NAME"
[plugins."review@tools"]
enabled = true
[marketplaces.tools]
source_type="git"
source="https://example.org/tools.git"
[[hooks.Stop]]
command = "not-for-box"
`)
	for _, rel := range []string{".claude/.credentials.json", ".codex/auth.json", ".claude/plugins/cache/paint/code.js", ".claude/commands/token.md", ".codex/agents/auth.toml"} {
		putSetting(t, here, rel, "credential-file")
	}
	putSetting(t, here, ".claude/agents/run.md", "---\nhooks:\n  Stop: not-for-box\n---\n")
	putSetting(t, here, ".codex/prompts/bad.md", "TOKEN=short-value")
	if err := os.Symlink(filepath.Join(here, ".codex/auth.json"), filepath.Join(here, ".codex/prompts/link.md")); err != nil {
		t.Fatal(err)
	}
	const old = "My own notes.\n@/etc/keelbox/AGENTS.md\n"
	putSetting(t, box, ".claude/CLAUDE.md", old)
	putSetting(t, box, ".claude/commands/team/lint.md", "Old command.\n")
	putSetting(t, box, ".codex/prompts/box.md", "Only on the box.")
	putSetting(t, box, ".claude/settings.json", `{"language":"German", "permissions": {"ask":["box"]}}`)
	putSetting(t, box, ".claude.json", `{"account":"box-account","mcpServers":{"keep":{"command":"other","env":{"A":"box-secret"}}}}`)
	putSetting(t, box, ".codex/config.toml", `# Local choices
model_reasoning_effort = "low" # preserve
[projects."/tmp"]
trust_level = "trusted"
`)
	runSettings := func(o options, tty bool, input string, want int) string {
		t.Helper()
		var out bytes.Buffer
		p := prompt.New(strings.NewReader(input), &out, tty)
		if code := cmdSettings(context.Background(), cfg, o, p, &out, &out); code != want {
			t.Fatalf("exit %d, want %d\n%s", code, want, out.String())
		}
		return out.String()
	}
	dry := runSettings(options{all: true, dryRun: true, json: true}, false, "", 0)
	var plan settingsPlan
	if err := json.Unmarshal([]byte(dry), &plan); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"codex:command:box", "box only", "claude:subagent:reviewer", "codex:subagent:reader", "-Old command.", "+Look for lint errors.", "-\\\"German\\\"", "macOS path", "is not installed", "localhost", "KEELBOX_LOCAL_ENV_KEY", "needs a value on the box", "keelbox ssh lab, then editor ~/.codex/config.toml", "plugin marketplace add", "codex plugin add review@tools"} {
		if !strings.Contains(dry, want) {
			t.Errorf("missing %s in %s", want, dry)
		}
	}
	if strings.Contains(dry, "claude:style:terse") {
		t.Fatal("offered an output style")
	}
	decline := runSettings(options{}, true, "a\nn\n", 0)
	runSettings(options{only: "unknown"}, false, "", 2)
	runSettings(options{all: true}, false, "", 2)
	if strings.Contains(settingText(t, log, "args"), "plugin ") || settingText(t, box, ".claude/CLAUDE.md") != old || strings.Contains(settingText(t, log, "args"), " write") {
		t.Fatal("changed before confirmation")
	}
	applied := runSettings(options{all: true, yes: true}, false, "", 0)
	for rel, want := range map[string]string{
		".claude/CLAUDE.md":             old + "# >>> keelbox settings >>>\nUse British English.",
		".claude/commands/team/lint.md": "Look for lint errors.",
		".codex/AGENTS.md":              "Run tests first.",
		".claude/settings.json":         `"permissions": {"ask":["box"]}`,
		".claude.json":                  "KEELBOX_REMOTE_HEADERS_AUTHORIZATION",
		".codex/config.toml":            `"high" # preserve`,
		".codex/agents/reader.toml":     "Inspect the tests.",
	} {
		if got := settingText(t, box, rel); !strings.Contains(got, want) {
			t.Errorf("%s missing %q in %s", rel, want, got)
		}
	}
	for _, rel := range []string{".claude.json", ".claude/settings.json"} {
		if !json.Valid([]byte(settingText(t, box, rel))) {
			t.Errorf("invalid %s", rel)
		}
	}
	backup, _ := filepath.Glob(filepath.Join(box, ".claude/CLAUDE.md.keelbox-*.bak"))
	if len(backup) != 1 || settingText(t, "", backup[0]) != old {
		t.Fatal("missing original")
	}
	stamp := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(backup[0]), "CLAUDE.md.keelbox-"), ".bak")
	if _, err := time.Parse("2006-01-02_15-04-05.000Z", stamp); err != nil {
		t.Errorf("backup name: %v", err)
	}
	calls := settingText(t, log, "args")
	for _, pair := range [][2]string{{"claude plugin marketplace add team/studio", "claude plugin install paint@studio"}, {"codex plugin marketplace add https://example.org/tools.git", "codex plugin add review@tools"}} {
		if !strings.Contains(calls, pair[0]) || strings.Index(calls, pair[0]) >= strings.Index(calls, pair[1]) {
			t.Errorf("wrong order: %s", calls)
		}
	}
	again := runSettings(options{only: "claude:instructions,claude:mcp:local,claude:mcp:remote,codex:mcp:web,codex:mcp:docs,codex:preference:model_reasoning_effort", yes: true}, false, "", 0)
	if strings.Contains(again, "Updated") {
		t.Fatal("second copy changed files")
	}
	check := func(where, s string) {
		for _, secret := range []string{"credential-file", "planted-env", "planted-header", "HIDDEN_ENV_NAME", "short-value", "more-private", "u:password", "query-value", "sk-ant-secretValue1234", "not-for-box", "private-account"} {
			if strings.Contains(s, secret) {
				t.Errorf("planted value leaked into %s", where)
			}
		}
	}
	check("terminal", dry+applied+decline+again)
	for _, dir := range []string{box, log} {
		if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				check(path, settingText(t, "", path))
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(dry+applied+decline+again+settingText(t, log, "list")+settingText(t, log, "writes"), "box-secret") {
		t.Fatal("box credential travelled")
	}
}

func TestSettingsDefaultsAndOffer(t *testing.T) {
	cfg, _ := fakeVendors(t)
	here, box, log := settingsHomes(t)
	putSetting(t, here, ".claude/settings.json", `{"language":"French","enabledPlugins":{"paint@studio":true}}`)
	putSetting(t, here, ".claude.json", `{"mcpServers":{"tools":{"command":"node"}}}`)
	var out bytes.Buffer
	p := prompt.New(strings.NewReader("n\n"), &out, true)
	realRunner{}.skills(context.Background(), cfg, options{yes: true}, p, &out, &out)
	if strings.Count(out.String(), "?") != 1 || strings.Contains(settingText(t, log, "args"), "write") {
		t.Fatal(out.String())
	}
	p = prompt.New(strings.NewReader("\ny\n"), &out, true)
	if cmdSettings(context.Background(), cfg, options{}, p, &out, &out) != 0 {
		t.Fatal(out.String())
	}
	if !strings.Contains(settingText(t, box, ".claude/settings.json"), "French") || strings.Contains(settingText(t, log, "args"), "plugin ") || exists(filepath.Join(box, ".claude.json")) {
		t.Fatal(out.String())
	}
}

func TestSettingsPluginSourcesAndScript(t *testing.T) {
	cfg, _ := fakeVendors(t)
	here, box, log := settingsHomes(t)
	putSetting(t, here, ".claude/plugins/known_marketplaces.json", `{"desk":{"source":{"source":"github","repo":"studio/desk"}}}`)
	putSetting(t, here, ".claude/plugins/installed_plugins.json", `{"plugins":{"format@desk":[{"scope":"user"}],"project@desk":[{"scope":"project"}]}}`)
	putSetting(t, here, ".claude/CLAUDE.md", "Leave this file here.\n")
	putSetting(t, box, ".claude/plugins/known_marketplaces.json", `{"desk":{"source":{"source":"github","repo":"other/desk"}}}`)
	p := prompt.New(strings.NewReader(""), nil, false)
	var out, errs bytes.Buffer
	if cmdSettings(t.Context(), cfg, options{dryRun: true, all: true}, p, &out, &errs) != 0 || !strings.Contains(out.String(), "different marketplace") || strings.Contains(out.String(), "plugin install") || strings.Contains(out.String(), "project@desk") {
		t.Fatal(out.String(), errs.String())
	}
	putSetting(t, box, ".claude/plugins/known_marketplaces.json", "{}")
	o, _, err := parse("settings", []string{"lab", "--only", "claude:plugin:format@desk", "--json", "--yes"}, &errs)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if cmdSettings(t.Context(), cfg, o, p, &out, &errs) != 0 || !json.Valid(out.Bytes()) || errs.Len() != 0 {
		t.Fatal(out.String(), errs.String())
	}
	args := settingText(t, log, "args")
	if !strings.Contains(args, "claude plugin marketplace add studio/desk\nclaude plugin install format@desk") || strings.Contains(args, " write") {
		t.Fatal(args)
	}
}

func TestSettingsIntroductionWraps(t *testing.T) {
	cfg, _ := fakeVendors(t)
	settingsHomes(t)
	for _, live := range []bool{true, false} {
		st := ui.Style{Width: 42, Live: live, UTF8: live}
		var out bytes.Buffer
		p := prompt.New(strings.NewReader(""), &out, false).WithStyle(st)
		if code := cmdSettings(t.Context(), cfg, options{style: st, dryRun: true}, p, &out, &out); code != 0 {
			t.Fatal(out.String())
		}
		words := strings.Join(strings.Fields(out.String()), " ")
		if !fits(out.String(), st.Cols()) || !strings.Contains(words, settingsChecks) || !strings.Contains(words, settingsNotice) {
			t.Errorf("at %d columns:\n%s", st.Width, out.String())
		}
	}
}
