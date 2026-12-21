package modules

import (
	"context"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

const (
	agentMiseConfig   = "/home/agent/.config/mise/config.toml"
	agentMiseFragment = "/home/agent/.config/mise/conf.d/keelbox.toml"
)

// legacyMiseConfig is the config.toml keelbox wrote before the fragment.
func legacyMiseConfig(release, node, pnpm string) string {
	return "# Managed by keelbox from release " + release + `. Pin per-project versions in each
# repository's mise.toml instead of editing this file.
[tools]
node = "` + node + `"
pnpm = "` + pnpm + `"

[settings]
# Shims, not shell activation: they also work in non-interactive shells.
not_found_auto_install = false
`
}

// The agent's own global tools (mise use -g writes config.toml) survive the
// next apply: keelbox's pins live in a conf.d fragment.
func TestApplyKeepsTheAgentsGlobalMiseTools(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	frag := s.content(agentMiseFragment)
	for _, want := range []string{`node = "` + s.m.Node + `"`, `pnpm = "` + s.m.Pnpm + `"`, "not_found_auto_install = false", "Managed by keelbox"} {
		if !strings.Contains(frag, want) {
			t.Errorf("fragment lacks %q:\n%s", want, frag)
		}
	}
	if f := s.Files[agentMiseFragment]; f.Owner != "agent" || f.Mode != 0o644 {
		t.Errorf("fragment owned %s mode %o", f.Owner, f.Mode)
	}
	if _, ok := s.Files[agentMiseConfig]; ok {
		t.Errorf("apply wrote %s, the agent's own file", agentMiseConfig)
	}
	mine := "[tools]\nripgrep = \"14.1.1\"\n"
	s.Files[agentMiseConfig] = &system.FakeFile{Data: []byte(mine), Mode: 0o644, Owner: "agent", Group: "agent"}
	res, err := engine.Apply(ctx, e, All())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Changes) != 0 {
		t.Errorf("apply after mise use -g changed %v", res.Changes)
	}
	if got := s.content(agentMiseConfig); got != mine {
		t.Errorf("the agent's config.toml changed:\n%s", got)
	}
}

// A config.toml an older keelbox wrote loses keelbox's lines, which would
// otherwise override the fragment's pins, and keeps whatever the agent
// added to it.
func TestApplyMovesTheOldMiseConfigOutOfTheAgentsFile(t *testing.T) {
	for name, c := range map[string]struct{ old, want string }{
		"untouched": {legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0"), ""},
		"agent added a tool": {strings.Replace(legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0"), "pnpm = \"12.17.0\"\n", "pnpm = \"12.17.0\"\nripgrep = \"14.1.1\"\n", 1),
			"[tools]\nripgrep = \"14.1.1\"\n"},
		"agent added a setting and a table": {legacyMiseConfig("2026.11.2", "24.22.2", "12.17.0") + "experimental = true\n\n[env]\nFOO = \"bar\"\n",
			"[settings]\nexperimental = true\n\n[env]\nFOO = \"bar\"\n"},
		// mise use -g sorts [tools], so the agent's tool can come first.
		"agent tool sorted first": {strings.Replace(legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0"), "[tools]\n", "[tools]\njq = \"1.7.1\"\n", 1),
			"[tools]\njq = \"1.7.1\"\n"},
		// Lines like keelbox's in another table are the agent's, and so is
		// a table it left empty.
		"look-alikes in other tables": {legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0") + "\n[alias]\nnode = \"lts\"\n\n[env]\nnot_found_auto_install = false\n\n[tasks]\n",
			"[alias]\nnode = \"lts\"\n\n[env]\nnot_found_auto_install = false\n\n[tasks]\n"},
	} {
		s := newSim(t)
		s.Files[agentMiseConfig] = &system.FakeFile{Data: []byte(c.old), Mode: 0o644, Owner: "agent", Group: "agent"}
		e := simEnv(t, s, testConfig(t, ""))
		ctx := context.Background()
		if _, err := engine.Apply(ctx, e, All()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		f, ok := s.Files[agentMiseConfig]
		switch {
		case c.want == "" && ok:
			t.Errorf("%s: %s kept:\n%s", name, agentMiseConfig, f.Data)
		case c.want != "" && !ok:
			t.Errorf("%s: %s removed", name, agentMiseConfig)
		case c.want != "" && (string(f.Data) != c.want || f.Owner != "agent"):
			t.Errorf("%s: %s is (%s)\n%s\nwant\n%s", name, agentMiseConfig, f.Owner, f.Data, c.want)
		}
		for _, it := range engine.Plan(ctx, e, All()) {
			if !it.OK {
				t.Errorf("%s: after apply, %s/%s pending: %s", name, it.Module, it.Step, it.Detail)
			}
		}
	}
}

// The agent pins its own Node in config.toml, then a release moves the
// pin: apply installs the release's version by name and converges, rather
// than installing what the agent's config selects.
func TestMiseToolsInstallsThePinsWhateverTheAgentSelects(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	s.Files[agentMiseConfig] = &system.FakeFile{Data: []byte("[tools]\nnode = \"22\"\n"), Mode: 0o644, Owner: "agent", Group: "agent"}
	e.M.Node, e.M.Pnpm = "24.99.0", "12.99.0"
	res, err := engine.Apply(ctx, e, All())
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("apply after the bump: %v %+v", err, res.Failed)
	}
	if !s.mise["node@24.99.0"] || !s.mise["pnpm@12.99.0"] {
		t.Errorf("pins not installed: %v", s.mise)
	}
	if !s.Ran("(as agent) " + miseBin + " install --yes node@24.99.0 pnpm@12.99.0") {
		t.Error("mise install did not name the pins")
	}
	for _, it := range engine.Plan(ctx, e, All()) {
		if !it.OK {
			t.Errorf("after apply, %s/%s pending: %s", it.Module, it.Step, it.Detail)
		}
	}
	if got := s.content(agentMiseConfig); got != "[tools]\nnode = \"22\"\n" {
		t.Errorf("the agent's config.toml changed:\n%s", got)
	}
}

// A config.toml the agent cannot read (root's, mode 600) fails only the
// agent's steps: the box's own steps still apply, and the file is left.
func TestUnreadableMiseConfigFailsOnlyTheAgentsSteps(t *testing.T) {
	s := newSim(t)
	const data = "# Managed by keelbox from release 2026.11.4. root's now\n"
	s.Files[agentMiseConfig] = &system.FakeFile{Data: []byte(data), Mode: 0o600, Owner: "root", Group: "root"}
	e := simEnv(t, s, testConfig(t, ""))
	res, err := engine.Apply(context.Background(), e, All())
	if err != nil {
		t.Fatalf("apply stopped: %v", err)
	}
	var legacy bool
	for _, f := range res.Failed {
		switch {
		case f.Step == "mise-config-legacy":
			legacy = true
		case !strings.HasPrefix(f.Detail, "skipped: agent's step runtime/mise-config-legacy failed"):
			t.Errorf("a failure that is not the agent's: %+v", f)
		}
	}
	if !legacy {
		t.Errorf("mise-config-legacy did not fail: %+v", res.Failed)
	}
	if want := "then sudo chown agent: " + agentMiseConfig + ", then keelbox apply " + e.Cfg.Box; !strings.Contains(res.Failed[0].Detail, want) {
		t.Errorf("the failure does not end with the fix %q: %s", want, res.Failed[0].Detail)
	}
	if got := s.content(agentMiseConfig); got != data {
		t.Errorf("config.toml changed: %q", got)
	}
	if _, ok := s.Files["/etc/keelbox/AGENTS.md"]; !ok {
		t.Error("the primer, a box step after runtime, was not written")
	}
}

// Doctor's Node and pnpm findings name the file that selects another
// version and end with the fix.
func TestPinFindingNamesTheOverrideAndTheFix(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	box := e.Cfg.Box
	for name, c := range map[string]struct {
		have  string
		ran   bool
		sel   miseSelection
		level engine.Level
		want  string
	}{
		"override in config.toml": {"v22.24.0", true, miseSelection{"22.24.0", "/home/agent/.config/mise/config.toml", true}, engine.LevelWarn,
			"node v22.24.0 from ~/.config/mise/config.toml, release pins v24.24.0; to use the release's, run mise unuse --path ~/.config/mise/config.toml node as agent (keelbox ssh " + box + ")"},
		"override not installed": {"", false, miseSelection{"20.20.2", "/home/agent/.config/mise/config.toml", false}, engine.LevelFail,
			"mise selects node 20.20.2 from ~/.config/mise/config.toml, which is not installed; to use the release's, run mise unuse --path ~/.config/mise/config.toml node as agent (keelbox ssh " + box + ")"},
		"another file": {"v22.24.0", true, miseSelection{"22.24.0", "/home/agent/.tool-versions", true}, engine.LevelWarn,
			"node v22.24.0 from ~/.tool-versions, release pins v24.24.0; to use the release's, remove node from ~/.tool-versions"},
		"the release's, missing": {"", false, miseSelection{"24.24.0", "/home/agent/.config/mise/conf.d/keelbox.toml", false}, engine.LevelFail,
			"mise selects node 24.24.0 from ~/.config/mise/conf.d/keelbox.toml, which is not installed; keelbox apply " + box},
		"mise unreadable": {"", false, miseSelection{}, engine.LevelFail, "node not on the agent's PATH; keelbox apply " + box},
	} {
		f := pinFinding(e, "node", c.have, c.ran, "v24.24.0", c.sel)
		if f.Level != c.level || f.Detail != c.want {
			t.Errorf("%s: %v %q\nwant %v %q", name, f.Level, f.Detail, c.level, c.want)
		}
	}
}
