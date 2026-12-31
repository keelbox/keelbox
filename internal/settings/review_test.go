package settings

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/modules"
)

func TestSettingsProse(t *testing.T) {
	home := t.TempDir()
	check := func(label, s string) {
		put(t, home, instructions, s)
		in := Read(home, home, false)
		i := in.Items["claude:instructions"]
		if !i.Plain() || i.Value == "" {
			t.Errorf("%s withheld: %v %v", label, in.Skipped, i.Notes)
		}
	}
	check("typography", "Use\u00a0this.\n")
	check("ordinary text", "Never commit a secret. The auth module lives in internal/auth. Keep token use low.\nSee https://example.org/x?tab=readme#here and ssh://git@github.com/a/b\nCall createUserSessionFromRequest and deploy to asia-southeast1. Set npm_config_registry.\nPin actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683\n")
	for _, file := range []string{"AGENTS.md", "README.md", "CONTEXT.md", "CONTRIBUTING.md"} {
		data, err := os.ReadFile("../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		check(file, string(data))
	}
	for _, s := range []string{
		"Passwords: plant", "tokens: plant", "credentials: plant", "**Password**: plant", "DB_PW=plant", "export DB_PASS=plant", "passcode: plant", "Passwort: plant", "jdbc:oracle:thin:admin/plant@server",
		"curl -u x:plant", "mysql -uroot -pplant", "send Authorization: Basic plant", "postgres://user:plant@host",
		"wJalrXUtnFEMI/K7MDENG/bPxRfiCYzzplantabc", "-----BEGIN PRIVATE KEY-----\nplant",
		"rk_live_plant", "whsec_plant", "hvs.plant", "dop_v1_plant", "SG.plant.x", "dp.st.dev.plant", "lin_api_plant", "sntrys_plant",
		"https://hooks.slack.com/services/a/b/plant", "https://discord.com/api/webhooks/123/plant", "https://api.telegram.org/bot123:plant/sendMessage", "bot 12345678:AAHfiqksKZ8WmR2plant",
		"`API_KEY=plant`", "https://example.org/?credential=plant",
	} {
		put(t, home, instructions, "Header\n"+s+"\n")
		in := Read(home, home, false)
		i, ok := in.Items["claude:instructions"]
		if !ok || i.Plain() || i.Locked || strings.Contains(encode(in), "plant") || !strings.Contains(strings.Join(i.Notes, " "), instructions+" line 2") {
			t.Errorf("expected an unticked file and a reason for %q", s)
		}
	}
}

func TestSettingsFilesAndFrontMatter(t *testing.T) {
	h := t.TempDir()
	for _, file := range []string{"author", "session-notes", "auth/login", "review-auth"} {
		put(t, h, ".claude/commands/"+file+".md", "ordinary")
	}
	for _, field := range []string{"permissionMode: bypassPermissions", "mcpServers: []", "allowed-tools: Bash", "hooks: {}", "tools: Bash(*)"} {
		put(t, h, ".claude/agents/"+strings.Split(field, ":")[0]+".md", "---\n"+field+"\n---\nReview.")
	}
	put(t, h, ".claude/agents/check.md", "---\ntools: Read, Glob, Grep\ndisallowedTools: [Write, Edit]\n---\nReview.")
	put(t, h, claude, `{"model":"opus[1m]","spinnerTipsEnabled":true,"outputStyle":"wordy","showTurnDuration":true}`)
	for _, f := range []string{"```!", "    ```` !bash", "~~~!sh", "!`date`", "# >>> keelbox settings >>>", "# <<< keelbox primer <<<"} {
		put(t, h, ".claude/commands/run.md", "Status\n"+f+"\n")
		in := Read(h, h, false)
		if _, ok := in.Items["claude:command:run"]; ok {
			t.Errorf("offered %q", f)
		}
	}
	put(t, h, ".claude/commands/token.md", "hidden")
	put(t, h, ".claude/commands/a.md.keelbox-xyz.bak", "old")
	put(t, h, ".claude/commands/nested/odd.zip", "other")
	put(t, h, ".codex/agents/test.toml", "name='t'\ndescription='d'\ndeveloper_instructions='abc'\n# DB_PW=plant")
	in := Read(h, h, false)
	want := "claude:command:auth/login claude:command:author claude:command:review-auth claude:command:session-notes claude:preference:model claude:subagent:check"
	if got := strings.Join(sorted(in.Items), " "); got != want {
		t.Errorf("got %s", got)
	}
	skipped := strings.Join(in.Skipped, "\n")
	for _, file := range []string{"token.md", "nested/odd.zip", "run.md", "permissionMode.md", "test.toml"} {
		if !strings.Contains(skipped, file) {
			t.Errorf("missing %s: %s", file, skipped)
		}
	}
	if strings.Contains(skipped, ".bak") || strings.Contains(encode(in), "plant") {
		t.Error("backup or private value in inventory")
	}
}

func TestMCPFlagsAndPaths(t *testing.T) {
	for _, args := range [][]any{
		{"run", "-i", "--rm", "img"}, {"--unknown", "--port", "5432"}, {"--unknown", "--stdio", "dir"},
		{"--port", "plant", "bob/plant@db", "--other", "plant", "--key=plant", "-uplant", "-pplant", "--api-key", "--verbose", "-t", "plant", "https://x.org/s/plant2a/mcp"},
	} {
		i := Item{Name: "probe"}
		if !i.server(object{"command": "docker", "args": args}, "/a", "/b") {
			t.Fatal("refused server")
		}
		if strings.Contains(encode(args), "plant") {
			if strings.Contains(encode(i), "plant") || len(i.Needs) != 8 || !strings.Contains(i.Value, "--other") || !strings.Contains(i.Value, "--verbose") {
				t.Errorf("argument handling: %s", encode(i))
			}
		} else if !strings.Contains(i.Value, encode(args)) {
			t.Errorf("damaged flags: %s", i.Value)
		}
	}
	i := Item{Name: "probe"}
	if !i.server(object{"command": "x", "args": []any{"opaqueWord_12345_with-a-long-identifier"}}, "/a", "/b") || strings.Contains(i.Value, "opaqueWord") {
		t.Error("opaque argument was left in place")
	}
	i = Item{Name: "probe"}
	if !i.server(object{"command": "x", "token": "plant"}, "/a", "/b") || len(i.Needs) != 1 {
		t.Error("no token placeholder")
	}
	for _, u := range []string{"https://site/s/a2z", "https://site/api/token", "https://site/a1b2c3d4e5f6/mcp"} {
		if i.endpoint(u, "") != "" {
			t.Errorf("accepted %s", u)
		}
	}
}

func TestSettingsLockedAndDisabled(t *testing.T) {
	h := t.TempDir()
	put(t, h, global, `{"mcpServers":{"filled":{"command":"x","env":{"K":"plant"}},"empty":{"command":"x","env":{}},"extra":{"command":"x","other":1}}}`)
	put(t, h, claude, `{"enabledPlugins":{"off@desk":false},"extraKnownMarketplaces":{"pinned":{"source":{"source":"github","repo":"o/r","ref":"branch"}}}}`)
	put(t, h, plugins, `{"plugins":{"off@desk":[{"scope":"user"}]}}`)
	put(t, h, codex, `[marketplaces.local]
source_type="local"
source="o/r"
[plugins."off@m"]
enabled=false`)
	in := Read(h, h, true)
	for _, id := range []string{"claude:mcp:filled", "claude:mcp:extra", "claude:marketplace:pinned", "claude:plugin:off@desk", "codex:plugin:off@m", "codex:marketplace:local"} {
		if !in.Items[id].Locked {
			t.Error(id)
		}
	}
	if i, ok := in.Items["claude:mcp:empty"]; !ok || i.Locked || i.Plain() {
		t.Error("empty env prevents selection or server ticked by default")
	}
}

func TestSettingsHardLinksAndSize(t *testing.T) {
	h := t.TempDir()
	p := put(t, h, instructions, "text")
	if err := os.Link(p, filepath.Join(h, "copy")); err != nil {
		t.Fatal(err)
	}
	put(t, h, agents, strings.Repeat("a", 1<<20+1))
	in := Read(h, h, false)
	if in.Versions[instructions] != Blocked || in.Versions[agents] != Blocked || len(in.Skipped) != 2 {
		t.Error(in.Versions)
	}
}

func TestSettingsGlobalTracksOnlyEditedServers(t *testing.T) {
	h := t.TempDir()
	put(t, h, global, `{"mcpServers":{"one":{"command":"a"}}}`)
	in := Read(h, h, true)
	i := in.Items["claude:mcp:one"]
	i.Value = `{"command":"b"}`
	c := Change{Path: global, Version: in.Versions[global], Suffix: "copy", Items: []Item{i}}
	put(t, h, global, `{"other":123,"mcpServers":{"one":{"command":"a"},"two":{"command":"x"}}}`)
	if err := c.Write(h); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(h, global))
	if string(data) != `{"other":123,"mcpServers":{"one":{"command":"b"},"two":{"command":"x"}}}` {
		t.Fatal(string(data))
	}
	c.Suffix = "again"
	if c.Write(h) == nil {
		t.Fatal("replaced an edited server")
	}
}

// A failed write says whether the file is as it was.
func TestSettingsWriteSaysWhatHappened(t *testing.T) {
	h := t.TempDir()
	item := []Item{{Kind: "command", Value: "new\n"}}
	file := ".codex/prompts/a.md"
	put(t, h, file, "old\n")
	c := Change{Path: file, Version: "stale", Suffix: "one", Items: item}
	if err := c.Write(h); !errors.Is(err, ErrNotWritten) {
		t.Errorf("edited since the preview: %v", err)
	}
	_, c.Version = read(h, file, true)
	put(t, h, file+".keelbox-one.bak", "taken")
	if err := c.Write(h); !errors.Is(err, ErrNotWritten) {
		t.Errorf("no room for the backup: %v", err)
	}
	put(t, h, "plain", "a file")
	if err := (Change{Path: ".claude/commands/b.md", Suffix: "two", Items: item}).Write(filepath.Join(h, "plain")); !errors.Is(err, ErrNotWritten) {
		t.Errorf("no such directory: %v", err)
	}
	err := outcome(h, file, func() error {
		put(t, h, file, "new\n")
		return errors.New("not confirmed on the disk")
	})
	if err == nil || errors.Is(err, ErrNotWritten) {
		t.Errorf("published, then failed: %v", err)
	}
}

func TestSettingsPrimerAndPublish(t *testing.T) {
	h := t.TempDir()
	saved := primerPath
	t.Cleanup(func() { primerPath = saved })
	primerPath = put(t, h, "system/primer", "Primer text.\n")
	file := filepath.Join(h, agents)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(primerPath, file); err != nil {
		t.Fatal(err)
	}
	c := Change{Path: agents, Version: Primer, Suffix: "first", Items: []Item{{Kind: "instructions", Value: "Personal.\n"}}}
	if err := c.Write(h); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(file + ".keelbox-first.bak"); err != nil || target != primerPath {
		t.Fatal("missing primer link backup")
	}
	b, _ := os.ReadFile(file)
	if string(b) != "# >>> keelbox primer >>>\n"+modules.PrimerBlockNote+"\n\nPrimer text.\n# <<< keelbox primer <<<\n# >>> keelbox settings >>>\nPersonal.\n# <<< keelbox settings <<<\n" {
		t.Fatalf("primer not kept: %s", b)
	}
	_, c.Version = read(h, agents, true)
	c.Suffix = "second"
	c.Items[0].Value = "Edit.\n"
	err := c.write(h, func(home, rel string, box bool) (string, string) {
		if _, err := os.Stat(file + ".keelbox-second.bak"); err == nil {
			put(t, h, agents, "Other edit.\n")
		}
		return read(home, rel, box)
	})
	if err == nil {
		t.Fatal("published without a recheck")
	}
	if got, _ := os.ReadFile(file); string(got) != "Other edit.\n" {
		t.Fatal("lost concurrent edit")
	}
	if bak, _ := os.ReadFile(file + ".keelbox-second.bak"); string(bak) != string(b) {
		t.Fatal("lost regular backup")
	}
}

func TestSettingsDocumentBoundary(t *testing.T) {
	h := t.TempDir()
	put(t, h, instructions, "@~/x\n@~/dir/z.txt\n@~/.ssh/config\n@~/../outside\n@~/.claude/settings.json\n@~/foo.sh\n@~/link\n")
	for _, name := range []string{"x", "dir/z.txt", ".ssh/config", "foo.sh"} {
		put(t, h, name, "Notes\n")
	}
	if err := os.Symlink("x", filepath.Join(h, "link")); err != nil {
		t.Fatal(err)
	}
	in := Read(h, h, false)
	if got := strings.Join(sorted(in.Items), " "); got != "claude:import:dir/z.txt claude:import:x claude:instructions" {
		t.Fatal(got)
	}
	for _, file := range []string{"x", ".ssh/other", "../outside", ".bashrc", "foo.sh", "bad/etc/../../../dest"} {
		c := Change{Path: file, Suffix: "abc", Items: []Item{{Kind: "import", Value: "changed"}}}
		if c.Write(h) == nil {
			t.Errorf("wrote %q", file)
		}
	}
	put(t, h, instructions, "tokens: planted\n")
	in = Read(h, h, false)
	put(t, h, instructions, "different\n")
	if _, err := in.Resolve(in.Items["claude:instructions"]); err == nil {
		t.Error("consent survived a change")
	}
}

func TestSettingsMultilineAndEncodedValues(t *testing.T) {
	for _, text := range []string{"{\n\"token\":\n \"plant\"\n}", `{"apiToken":"plant"}`, `{"\u0074oken":"plant"}`, `{"text":"ghp_\u0070lant"}`} {
		if why := TextProblem(text); why == "" || strings.Contains(why, "plant") {
			t.Errorf("missing JSON reason for %s", text)
		}
	}
}

func TestMCPPathSegments(t *testing.T) {
	i := Item{Name: "notes"}
	if !i.server(object{"url": "https://example.org/api/abc123/mcp"}, "/a", "/b") || !strings.Contains(i.Value, "https://example.org/api/KEELBOX_NOTES_") || strings.Contains(encode(i), "abc123") || !strings.Contains(i.Value, "/mcp") {
		t.Error(i.Value)
	}
}

func TestSettingsMarketplaceLocalPaths(t *testing.T) {
	h := t.TempDir()
	put(t, h, claude, `{"extraKnownMarketplaces":{"disk":{"source":{"source":"directory","path":"o/repo"}}},"enabledPlugins":{"foo@disk":true}}`)
	put(t, h, codex, `[marketplaces.disk]
source_type="local"
source="team/repo"
[marketplaces.pinned]
source="team/repo"
ref="main"
`)
	in := Read(h, h, false)
	for _, id := range []string{"claude:marketplace:disk", "codex:marketplace:disk", "codex:marketplace:pinned"} {
		if !in.Items[id].Locked {
			t.Errorf("offered %s", id)
		}
	}
}

func TestInstructionCredentials(t *testing.T) {
	home := t.TempDir()
	for label, line := range map[string]string{
		"api key":             "The API key is " + strings.Repeat("abcd", 8),
		"token":               "My staging token is w7Qa8JtL9mXc4Pq2",
		"table":               "| password | planted |",
		"table above divider": "| Password | Hunter2024x |\n|---|---|",
		"later cell":          "| Token | Description | Hunter2024x |\n|---|---|---|",
		"password column":     "| User | Password |\n|---|---|\n| admin | Hunter2024x |",
		"later table row":     "| **API key** | Owner |\r\n| :--- | ---: |\r\n| none | admin |\r\n| pL4nted | test |",
		"next line":           "api_key:\n  planted",
		"after blank":         "**Tokens:**\n  \n  pL4nted",
		"fenced":              "Password:\n```\nHunter2024x\n```",
		"fenced after blank":  "Token:\r\n\r\n  ~~~text\r\n\r\nplanted\r\n~~~",
		"fenced comment":      "Password:\n```sh\n  # staging login\nHunter2024x\n```",
		"fenced line comment": "Token:\r\n~~~\r\n// staging only\r\n\r\npL4nted\r\n~~~",
		"hash in password":    "Password:\n```\n#Hunter2024x\n```",
		"list":                "Password:\n- Hunter2024x",
		"upper-case value":    "Required secrets:\n- HUNTER2024X",
		"numbered list":       "Password:\n1. Hunter2024x",
		"quote":               "Token:\n> Hunter2024x",
		"emphasis":            "Password:\n**Hunter2024x**",
		"plain list word":     "Password:\n> - **planted**",
		"comment":             "Password:\nhunter2 # staging",
		"annotation":          "Password:\nhunter2 (staging)",
		"full stop":           "Password:\nHunter2024x.",
		"quoted":              "Key:\n  \"planted\"",
		"inline before label": "token: planted Key:",
	} {
		for _, box := range []bool{false, true} {
			doc := "Instructions\n" + line + "\n"
			if box {
				doc = "# >>> keelbox settings >>>\n" + doc + "# <<< keelbox settings <<<\n"
			}
			put(t, home, instructions, doc)
			in := Read(home, home, box)
			item := in.Items["claude:instructions"]
			if !item.Review || item.Locked != box || item.Value != "" || !strings.Contains(strings.Join(item.Notes, " "), "line 2 ") {
				t.Errorf("missing private review for %s (box %t)", label, box)
			}
		}
	}
	for _, text := range []string{"The API key is stored in 1Password.", "The token is generated by the server.", "The token is 32 characters long."} {
		if TextProblem(text) != "" {
			t.Error("ordinary prose flagged")
		}
	}
}

func TestInstructionLabels(t *testing.T) {
	for _, text := range []string{
		"| Token | Description |\n|---|---|\n| Colour | Used in the toolbar |",
		"| API key | Owner |\n|---|---|",
		"| Token | Description |\r\n  | :--- | ---: |",
		"| User | Password |\n|---|---|\n| admin2 | none |",
		"| Token | Description |\n|---|---|\n| Colour | Theme 2 |\n\n| other3 | value |",
		"Required secrets:\n- GITHUB_TOKEN", "Required secrets:\n- `STRIPE_KEY`",
		"Tokens:\n{", "Secrets:\n[",
		"Password:\n```\n# use a password manager\n```\nExample2",
		"## Auth:", "**Tokens:**", "Press a Key:\n", "Password:",
		"## Auth:\n\nUse the account on the box.", "**Tokens:**\nThese control the colour.",
		"Press a Key:\n  \n  Return to the main screen.",
	} {
		if why := TextProblem(text); why != "" {
			t.Errorf("%q: %s", text, why)
		}
	}
	if why := TextProblem("| Token | Description |\n|---|---|\n| password | planted |"); !strings.HasPrefix(why, "line 3 ") {
		t.Errorf("missed the data row: %s", why)
	}
	if why := TextProblem("| Token | ghp_planted |\n|---|---|"); why == "" {
		t.Error("missed a key in a heading")
	}
	if got := PluginReason("Failed\nKey:\nplanted"); got != "Failed" {
		t.Error("printed part of a multiline credential")
	}
}

func TestMCPPackageArguments(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		args []any
		keep bool
	}{
		{"npx", []any{"-y", "context7-mcp"}, true},
		{"npx", []any{"--yes", "context7-mcp"}, true},
		{"bunx", []any{"--package", "mcp-neo4j-cypher"}, true},
		{"uvx", []any{"--from", "x", "mcp-s3"}, true},
		{"uvx", []any{"--from", "mcp-neo4j-cypher", "mcp-s3"}, true},
		{"python", []any{"-m", "mcp_server_s3"}, true},
		{"python3", []any{"-m", "mcp_server_s3"}, true},
		{"/usr/bin/python3.13", []any{"-m", "mcp_server_s3"}, true},
		{"/usr/bin/npx", []any{"context7-mcp"}, true},
		{"uvx", []any{"mcp-neo4j-cypher"}, true},
		{"bunx", []any{"context7-mcp"}, true},
		{"pnpm", []any{"dlx", "context7-mcp"}, true},
		{"tool", []any{"--host", "db2"}, true},
		{"tool", []any{"context7-mcp"}, false},
		{"tool", []any{"-y", "q7zk2lm-p9xvt4rw"}, false},
		{"tool", []any{"--yes", "context7-mcp"}, false},
		{"run", []any{"--package", "mcp-neo4j-cypher"}, false},
		{"mytool", []any{"-m", "hunter-x7k2m9q4"}, false},
		{"python3-helper", []any{"-m", "mcp_server_s3"}, false},
		{"npx", []any{"--from", "mcp-s3"}, false},
		{"tool", []any{"--from", "planted"}, false},
		{"uvx", []any{"--from", "--stdio", "mcp-s3"}, false},
		{"uvx", []any{"--from", "x", "tool", "mcp-s3"}, false},
		{"npx", []any{"server", "context7-mcp"}, false},
		{"pnpm", []any{"run", "context7-mcp"}, false},
		{"npx", []any{"-y", "q7Zk2Lm-P9xVt4RwB8n"}, false},
		{"uvx", []any{"mcp-" + strings.Repeat("x1yz", 9)}, false},
		{"tool", []any{"--host", "q7zk2lmp9xvt4rwb8n"}, false},
		{"tool", []any{"--host", "Db2"}, false},
		{"tool", []any{"--package", "secret-mcp2"}, false},
	} {
		i := Item{Name: "test"}
		if !i.server(object{"command": tc.cmd, "args": tc.args}, "/a", "/b") ||
			strings.Contains(i.Value, encode(tc.args)) != tc.keep || (len(i.Needs) == 0) != tc.keep {
			t.Errorf("%s %v: %s", tc.cmd, tc.args, i.Value)
		}
	}
}

func TestMCPOpaqueArguments(t *testing.T) {
	i := Item{Name: "test"}
	args := []any{"--path", "q7Zk2LmP9xVt4RwB8n", "-i", "Hunter2024x", "Z1rL8ma87c"}
	kept := []any{"-y", "server", "server@2.3.4", "@scope/server2@1.7", "./tools/v2", "/tmp/dir3/run", "lib2/main.js", "--host", "db2.example.org", "127.0.0.1", "fe80::1", "--port", "8080"}
	got, ok := i.arguments(append(args, kept...), "/a", "/b")
	if !ok || len(got) != len(args)+len(kept) || len(i.Needs) != 3 || got[0] != "--path" || got[2] != "-i" {
		t.Fatal("wrong number of arguments or placeholders")
	}
	for _, n := range []int{1, 3, 4} {
		if !strings.HasPrefix(got[n], "KEELBOX_TEST_ARG_") {
			t.Errorf("argument %d passed unredacted", n)
		}
	}
	for n, want := range kept {
		if got[n+len(args)] != want {
			t.Errorf("ordinary argument %d changed", n)
		}
	}
}
