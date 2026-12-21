package modules

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

const (
	agentMiseConfig   = "/home/agent/.config/mise/config.toml"
	agentMiseFragment = "/home/agent/.config/mise/conf.d/keelbox.toml"
	agentHomeMiseToml = "/home/agent/mise.toml"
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
		"headers with comments": {strings.Replace(strings.Replace(legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0"), "[tools]\n", "[tools] # pins\n", 1), "[settings]\n", "[ settings ]  # mine\nexperimental = true\n", 1),
			"[ settings ]  # mine\nexperimental = true\n"},
		// A table the migration does not know (an array of tables, a
		// quoted name) keeps every line, even one like keelbox's.
		"unknown tables": {legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0") + "\n[[hooks.enter]]\nnot_found_auto_install = false\n\n[\"tools\"]\nnode = \"22\"\n",
			"[[hooks.enter]]\nnot_found_auto_install = false\n\n[\"tools\"]\nnode = \"22\"\n"},
		// A multi-line string could hold a line like keelbox's: only the
		// header goes, and the rest stays byte for byte, blank lines too.
		"multi-line string": {legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0") + "\n\n[env]\nNOTE = '''\n[tools]\n\n\nnode = \"24.22.2\"\n'''\n",
			strings.SplitN(legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0"), "\n", 3)[2] + "\n\n[env]\nNOTE = '''\n[tools]\n\n\nnode = \"24.22.2\"\n'''\n"},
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
	if want := "then sudo chown agent:agent " + agentMiseConfig + ", then keelbox apply " + e.Cfg.Box; !strings.Contains(res.Failed[0].Detail, want) {
		t.Errorf("the failure does not end with the fix %q: %s", want, res.Failed[0].Detail)
	}
	if got := s.content(agentMiseConfig); got != data {
		t.Errorf("config.toml changed: %q", got)
	}
	if _, ok := s.Files["/etc/keelbox/AGENTS.md"]; !ok {
		t.Error("the primer, a box step after runtime, was not written")
	}
}

// An old config.toml in a directory the agent cannot write (root's) fails
// only the agent's steps, and the fix gives back the directory and the file.
func TestUnwritableMiseConfigEndsWithTheFix(t *testing.T) {
	for verb, old := range map[string]string{
		"write":  legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0") + "experimental = true\n",
		"remove": legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0"),
	} {
		unwritableMiseConfig(t, verb, old)
	}
}

func unwritableMiseConfig(t *testing.T, verb, old string) {
	t.Helper()
	s := newSim(t)
	s.Files["/home/agent/.config/mise"] = &system.FakeFile{Dir: true, Mode: 0o755, Owner: "root", Group: "root"}
	s.Files["/home/agent/.config/mise/conf.d"] = &system.FakeFile{Dir: true, Mode: 0o755, Owner: "agent", Group: "agent"}
	s.Files[agentMiseConfig] = &system.FakeFile{Data: []byte(old), Mode: 0o644, Owner: "agent", Group: "agent"}
	e := simEnv(t, s, testConfig(t, ""))
	res, err := engine.Apply(context.Background(), e, All())
	if err != nil {
		t.Fatalf("apply stopped: %v", err)
	}
	if len(res.Failed) == 0 || res.Failed[0].Step != "mise-config-legacy" {
		t.Fatalf("mise-config-legacy did not fail first: %+v", res.Failed)
	}
	for _, f := range res.Failed[1:] {
		if !strings.HasPrefix(f.Detail, "skipped: agent's step runtime/mise-config-legacy failed") {
			t.Errorf("a failure that is not the agent's: %+v", f)
		}
	}
	if want := "agent cannot " + verb + " " + agentMiseConfig; !strings.Contains(res.Failed[0].Detail, want) {
		t.Errorf("the failure does not say %q: %s", want, res.Failed[0].Detail)
	}
	if want := "then sudo chown agent:agent /home/agent/.config/mise " + agentMiseConfig + ", then keelbox apply " + e.Cfg.Box; !strings.Contains(res.Failed[0].Detail, want) {
		t.Errorf("the failure does not end with the fix %q: %s", want, res.Failed[0].Detail)
	}
	if got := s.content(agentMiseConfig); got != old {
		t.Errorf("config.toml changed: %q", got)
	}
}

// An old config.toml the agent owns but with a group it is not in (an
// admin copied it in) is migrated, and takes the agent's group: the agent
// cannot give it the old one.
func TestOldMiseConfigWithAForeignGroupMigrates(t *testing.T) {
	s := newSim(t)
	old := legacyMiseConfig("2026.11.4", "24.22.2", "12.17.0") + "experimental = true\n"
	s.Files[agentMiseConfig] = &system.FakeFile{Data: []byte(old), Mode: 0o644, Owner: "agent", Group: "admin"}
	e := simEnv(t, s, testConfig(t, ""))
	res, err := engine.Apply(context.Background(), e, All())
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("apply: %v %+v", err, res.Failed)
	}
	f := s.Files[agentMiseConfig]
	if string(f.Data) != "[settings]\nexperimental = true\n" || f.Owner != "agent" || f.Group != "agent" {
		t.Errorf("config.toml is %s:%s\n%s", f.Owner, f.Group, f.Data)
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
	unuse := func(src string) string {
		return "to use the release's, run mise unuse --path " + src + " node as agent (keelbox ssh " + box + ")"
	}
	for name, c := range map[string]struct {
		have  string
		ran   bool
		sel   miseSelection
		level engine.Level
		want  string
	}{
		"override in config.toml": {"v22.24.0", true, miseSelection{Version: "22.24.0", Source: agentMiseConfig, Installed: true}, engine.LevelWarn,
			"node v22.24.0 from ~/.config/mise/config.toml, release pins v24.24.0; " + unuse("~/.config/mise/config.toml")},
		"override not installed": {"", false, miseSelection{Version: "20.20.2", Source: agentMiseConfig}, engine.LevelFail,
			"mise selects node 20.20.2 from ~/.config/mise/config.toml, which is not installed; " + unuse("~/.config/mise/config.toml")},
		"another file": {"v22.24.0", true, miseSelection{Version: "22.24.0", Source: "/home/agent/.tool-versions", Installed: true}, engine.LevelWarn,
			"node v22.24.0 from ~/.tool-versions, release pins v24.24.0; " + unuse("~/.tool-versions")},
		"outside the home": {"v22.24.0", true, miseSelection{Version: "22.24.0", Source: "/srv/app/mise.toml", Installed: true}, engine.LevelWarn,
			"node v22.24.0 from /srv/app/mise.toml, release pins v24.24.0; " + unuse("/srv/app/mise.toml")},
		"the release's, missing": {"", false, miseSelection{Version: "24.24.0", Source: agentMiseFragment}, engine.LevelFail,
			"mise selects node 24.24.0 from ~/.config/mise/conf.d/keelbox.toml, which is not installed; keelbox apply " + box},
		"mise unreadable": {"", false, miseSelection{}, engine.LevelFail, "node not on the agent's PATH; keelbox apply " + box},
		"config.toml broken": {"", false, miseSelection{Broken: "~/.config/mise/config.toml"}, engine.LevelFail,
			"mise cannot load ~/.config/mise/config.toml, so node does not run for agent; as agent (keelbox ssh " + box + "), run mise ls to see the error, then fix or remove the file it names"},
		"a home file broken": {"", false, miseSelection{Broken: miseBrokenInHome}, engine.LevelFail,
			"mise cannot load a mise config file in the agent's home directory, so node does not run for agent; as agent (keelbox ssh " + box + "), run mise ls to see the error, then fix or remove the file it names"},
		"version not printable": {"", false, miseSelection{Source: agentMiseConfig}, engine.LevelFail,
			"mise selects node from ~/.config/mise/config.toml, which is not installed; " + unuse("~/.config/mise/config.toml")},
	} {
		f := pinFinding(e, "node", c.have, c.ran, "v24.24.0", c.sel)
		if f.Level != c.level || f.Detail != c.want {
			t.Errorf("%s: %v %q\nwant %v %q", name, f.Level, f.Detail, c.level, c.want)
		}
	}
}

// miseLsRetries counts the mise ls runs that left a config out.
func miseLsRetries(s *sim) int {
	var n int
	for _, c := range s.Calls {
		if c.Name == miseBin && len(c.Args) > 0 && c.Args[0] == "ls" && (len(c.Env) > 0 || c.Dir == "/") {
			n++
		}
	}
	return n
}

// A mise ls that times out (exit -1) or does not start is not taken for a
// broken config: doctor does not retry, and gives its ordinary finding.
func TestDoctorDoesNotRetryMiseLsThatDidNotExit(t *testing.T) {
	for name, ls := range map[string]func(system.Cmd) (system.Result, error){
		"timeout": func(c system.Cmd) (system.Result, error) {
			r := system.Result{ExitCode: -1, Stderr: "keelbox: stopped after 1m0s"}
			return r, &system.ExitError{Cmd: c, Result: r}
		},
		"did not start": func(c system.Cmd) (system.Result, error) {
			return system.Result{ExitCode: -1}, errors.New("runuser: no such file")
		},
	} {
		s := newSim(t)
		e := simEnv(t, s, testConfig(t, ""))
		if _, err := engine.Apply(context.Background(), e, All()); err != nil {
			t.Fatal(err)
		}
		delete(s.mise, "node@"+e.M.Node)
		s.miseLs = ls
		s.Calls = nil
		if sel, exited := miseSelects(context.Background(), e, "node"); exited || sel.Broken != "" {
			t.Errorf("%s: miseSelects %+v exited %v", name, sel, exited)
		}
		if f, want := nodeFinding(t, e), "node not on the agent's PATH; keelbox apply "+e.Cfg.Box; f.Level != engine.LevelFail || f.Detail != want {
			t.Errorf("%s: %v %q\nwant %q", name, f.Level, f.Detail, want)
		}
		if n := miseLsRetries(s); n != 0 {
			t.Errorf("%s: doctor retried mise ls %d times", name, n)
		}
	}
}

// nodeFinding is doctor's runtime/node finding.
func nodeFinding(t *testing.T, e *engine.Env) engine.Finding {
	t.Helper()
	for _, f := range (Runtime{}).Verify(context.Background(), e) {
		if f.Module == "runtime" && f.Check == "node" {
			return f
		}
	}
	t.Fatal("no runtime/node finding")
	return engine.Finding{}
}

// Doctor reads mise ls --current --json in mise's own shape (sim.go's
// simMiseLs) and names the file the agent's Node comes from.
func TestDoctorNamesWhereTheAgentsNodeComesFrom(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	box, pin := e.Cfg.Box, e.M.Node
	if f := nodeFinding(t, e); f.Level != engine.LevelOK || f.Detail != "node v"+pin {
		t.Errorf("release's Node: %v %q", f.Level, f.Detail)
	}
	fix := "; to use the release's, run mise unuse --path ~/.config/mise/config.toml node as agent (keelbox ssh " + box + ")"
	s.Files[agentMiseConfig] = &system.FakeFile{Data: []byte("[tools]\nnode = \"22.24.0\"\n"), Mode: 0o644, Owner: "agent", Group: "agent"}
	if f, want := nodeFinding(t, e), "mise selects node 22.24.0 from ~/.config/mise/config.toml, which is not installed"+fix; f.Level != engine.LevelFail || f.Detail != want {
		t.Errorf("override not installed: %v %q\nwant %q", f.Level, f.Detail, want)
	}
	s.mise["node@22.24.0"] = true
	if f, want := nodeFinding(t, e), "node v22.24.0 from ~/.config/mise/config.toml, release pins v"+pin+fix; f.Level != engine.LevelWarn || f.Detail != want {
		t.Errorf("override: %v %q\nwant %q", f.Level, f.Detail, want)
	}
	// A path: override is a version too, and its file is named.
	s.Files[agentMiseConfig].Data = []byte("[tools]\nnode = \"path:/usr\"\n")
	s.mise["node@path:/usr"] = true
	if f, want := nodeFinding(t, e), "from ~/.config/mise/config.toml, release pins v"+pin+fix; f.Level != engine.LevelWarn || !strings.HasSuffix(f.Detail, want) {
		t.Errorf("path: override: %v %q\nwant ...%q", f.Level, f.Detail, want)
	}
	// A version that does not look like one is not printed, but its file
	// and the fix still are.
	s.Files[agentMiseConfig].Data = []byte("[tools]\nnode = \"22.24.0\\u001b[2J\"\n")
	if f, want := nodeFinding(t, e), "mise selects node from ~/.config/mise/config.toml, which is not installed"+fix; f.Level != engine.LevelFail || f.Detail != want {
		t.Errorf("odd version: %v %q\nwant %q", f.Level, f.Detail, want)
	}
}

// A config mise cannot parse, the agent's config.toml or a mise.toml in its
// home, does not stop apply: keelbox's own mise commands skip both, the
// release's pins install, and doctor names the file and the agent's fix
// rather than keelbox apply.
func TestBrokenMiseConfigDoesNotStopApply(t *testing.T) {
	const broken = "[tools]\nnode =\n"
	for name, c := range map[string]struct {
		files   []string
		names   string
		retries int // mise ls runs miseBroken needs, for Node only
	}{
		"config.toml": {[]string{agentMiseConfig}, "~/.config/mise/config.toml", 1},
		"~/mise.toml": {[]string{agentHomeMiseToml}, miseBrokenInHome, 2},
		"both":        {[]string{agentMiseConfig, agentHomeMiseToml}, "~/.config/mise/config.toml and " + miseBrokenInHome, 3},
	} {
		s := newSim(t)
		e := simEnv(t, s, testConfig(t, ""))
		ctx := context.Background()
		if _, err := engine.Apply(ctx, e, All()); err != nil {
			t.Fatal(err)
		}
		for _, f := range c.files {
			s.Files[f] = &system.FakeFile{Data: []byte(broken), Mode: 0o644, Owner: "agent", Group: "agent"}
		}
		e.M.Node, e.M.Pnpm = "24.99.0", "12.99.0"
		s.Calls = nil
		res, err := engine.Apply(ctx, e, All())
		if err != nil || len(res.Failed) != 0 {
			t.Fatalf("%s: apply: %v %+v", name, err, res.Failed)
		}
		if !s.mise["node@24.99.0"] || !s.mise["pnpm@12.99.0"] {
			t.Errorf("%s: pins not installed: %v", name, s.mise)
		}
		var mise int
		for _, cmd := range s.Calls {
			if cmd.Name == miseBin && cmd.User == "agent" {
				mise++
				if !miseIgnores(cmd) || cmd.Dir != "/" {
					t.Errorf("%s: %s runs with the agent's config (env %v, dir %q)", name, cmd, cmd.Env, cmd.Dir)
				}
			}
		}
		if mise == 0 {
			t.Errorf("%s: apply ran no mise command as the agent", name)
		}
		for _, it := range engine.Plan(ctx, e, All()) {
			if !it.OK {
				t.Errorf("%s: after apply, %s/%s pending: %s", name, it.Module, it.Step, it.Detail)
			}
		}
		s.Calls = nil
		found := (Runtime{}).Verify(ctx, e)
		for _, tool := range []string{"node", "pnpm"} {
			want := "mise cannot load " + c.names + ", so " + tool + " does not run for agent; as agent (keelbox ssh " + e.Cfg.Box + "), run mise ls to see the error, then fix or remove the file it names"
			var got engine.Finding
			for _, f := range found {
				if f.Check == tool {
					got = f
				}
			}
			if got.Level != engine.LevelFail || got.Detail != want {
				t.Errorf("%s: doctor %s: %v %q\nwant %q", name, tool, got.Level, got.Detail, want)
			}
		}
		if n := miseLsRetries(s); n != c.retries {
			t.Errorf("%s: doctor retried mise ls %d times, want %d (once, for Node)", name, n, c.retries)
		}
		for _, f := range c.files {
			if got := s.content(f); got != broken {
				t.Errorf("%s: %s changed: %q", name, f, got)
			}
		}
	}
}
