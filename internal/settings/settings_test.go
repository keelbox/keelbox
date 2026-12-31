package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/modules"
)

func put(t *testing.T, home, rel, s string) string {
	t.Helper()
	p := filepath.Join(home, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSettingsRefuseDriftAndLinks(t *testing.T) {
	home := t.TempDir()
	p := put(t, home, claude, `{"language":"English"}`)
	c := Change{Path: claude, Suffix: "abc", Version: Read(home, home, true).Versions[claude], Items: []Item{{Name: "language", Value: `"French"`}}}
	put(t, home, claude, `{"language":"Dutch"}`)
	if c.Write(home) == nil {
		t.Fatal("overwrote a concurrent edit")
	}
	if b, _ := os.ReadFile(p); string(b) != `{"language":"Dutch"}` {
		t.Fatal(string(b))
	}
	if err := os.Symlink(p, filepath.Join(home, global)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(p), filepath.Join(home, ".codex")); err != nil {
		t.Fatal(err)
	}
	in := Read(home, home, true)
	if in.Versions[global] != Blocked || in.Versions[codex] != Blocked {
		t.Fatal(in.Versions)
	}
	c.Path, c.Version = global, ""
	if c.Write(home) == nil {
		t.Fatal("overwrote a link")
	}
	if err := os.Remove(filepath.Join(home, ".codex")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(modules.PrimerPath, filepath.Join(home, agents)); err != nil {
		t.Fatal(err)
	}
	if Read(home, home, true).Versions[agents] != Primer || Read(home, home, false).Versions[agents] != Blocked {
		t.Fatal("primer link handling")
	}
}

func TestMCPPathsAndCredentials(t *testing.T) {
	src := object{"command": "/Users/al/bin/tool", "args": []any{"-y", "@modelcontextprotocol/server-filesystem", "/Users/al", "/Users/al/repo", "/Users/alice/repo", "/Users/al/../bob", "https://example.org/Users/al", "--api-key", "tiny", "--header", "X-Auth: private", "--value=private", "ghp_123456abcdef", "abcdef1234567890", "postgres://u:pw@host", "https://example.org/?x=private", "--host", "127.0.0.1"}, "env": object{"USER": "not-sent"}, "unknown": "not-sent"}
	i := Item{Name: "tool", Tool: "claude"}
	if !i.server(src, "/Users/al", "/home/agent") {
		t.Fatal("not recognised")
	}
	for _, s := range []string{"/home/agent/bin/tool", `"/home/agent"`, "/home/agent/repo", "/Users/alice/repo", "/Users/al/../bob", "https://example.org/Users/al", "@modelcontextprotocol/server-filesystem", "KEELBOX_TOOL_ENV_USER", "macOS", "localhost"} {
		if !strings.Contains(i.Value+strings.Join(i.Notes, " "), s) {
			t.Errorf("missing %s in %s", s, encode(i))
		}
	}
	for _, s := range []string{"private", "tiny", "ghp_", "abcdef", "not-sent", "u:pw", "?x="} {
		if strings.Contains(encode(i), s) {
			t.Errorf("leaked %s", s)
		}
	}
}

func TestTOMLEditPreservesOtherTables(t *testing.T) {
	const other = `[projects."/work"]
trust_level = "trusted"
[mcp_servers.other]
url = "https://example.org/mcp"
[[hooks.Stop]]
command = "echo kept"
`
	const before = `model = "old" # keep
[mcp_servers."a.b"]
command = "tool"
args = [
 "one", # comment
 "two",
]
[mcp_servers."a.b".env]
A = "value"
` + other
	out, err := merge(codex, before, Item{Name: "a.b", Kind: "mcp", Value: `{"command":"new","args":["one","two"],"env":{"A":"KEELBOX_A_B_ENV_A"}}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, other) || !strings.Contains(out, `model = "old" # keep`) || strings.Contains(out, `"value"`) {
		t.Fatal(out)
	}
	d, err := parseTOML(out)
	if err != nil || str(obj(obj(d.root, "mcp_servers"), "a.b"), "command") != "new" {
		t.Fatal(out)
	}
	for _, bad := range []string{"model = [", "[mcp_servers.a", "[plugins.x]\nbad input", "model = \"bad\n", "[[mcp_servers.a]]"} {
		if _, err := parseTOML(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestNeverOfferHooksPermissionGrantsOrKeyMaterial(t *testing.T) {
	home := t.TempDir()
	for n, content := range []string{"---\n\"hooks\": {}\n---\nRun", "---\nallowed-tools: Bash\n---\nRun", "---\npermissionMode: bypassPermissions\n---\nRun", "https://example.org/?credential=abc", "Use this: !`date`", "-----BEGIN OPENSSH PRIVATE KEY-----", "sk-ant-oat02-example", "API_KEY=short", "token: tiny"} {
		put(t, home, ".claude/commands/"+string(rune('a'+n))+".md", content)
	}
	put(t, home, ".codex/agents/a.toml", `name = "helper"
description = "Test."
developer_instructions = "Test."
[[hooks.Stop]]
command = "run"`)
	put(t, home, global, `{"mcpServers":{"sk-ant-oat02-example":{"command":"tool"}}}`)
	put(t, home, codex, `[mcp_servers.one]
command = "bad
[plugins."bad@desk"]
enabled = true`)
	in := Read(home, "/home/agent", false)
	for id, i := range in.Items {
		if !i.Review || i.Value != "" || i.Plain() {
			t.Fatalf("offered %s without review", id)
		}
	}
	if len(in.Items) != 5 || len(in.Skipped) == 0 || strings.Contains(encode(in), "sk-ant") {
		t.Fatal("offered suspect settings", sorted(in.Items), in.Skipped)
	}
}

func TestPreferencesRefuseByteOrderMark(t *testing.T) {
	for rel, body := range map[string]string{codex: `model = "old"`, claude: `{"model":"old"}`} {
		home := t.TempDir()
		old := "\ufeff" + body
		p := put(t, home, rel, old)
		if Read(home, home, true).Versions[rel] != Blocked {
			t.Errorf("offered %s for editing", rel)
		}
		_, version := read(home, rel, true)
		change := Change{Path: rel, Version: version, Suffix: "test", Items: []Item{{Kind: "preference", Name: "model", Value: `"new"`}}}
		if change.Write(home) == nil {
			t.Errorf("edited %s", rel)
		}
		if got, err := os.ReadFile(p); err != nil || string(got) != old {
			t.Errorf("changed %s: %q, %v", rel, got, err)
		}
	}
}
