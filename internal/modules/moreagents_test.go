package modules

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

const (
	allAgents      = "agents: [claude-code, codex, antigravity, opencode]\n"
	agyBin         = "/home/agent" + agyDir + "/agy"
	ocBin          = "/home/agent/.opencode/bin/opencode"
	optionalAgents = "agents: [antigravity, opencode]\n"
	agyPath        = "/home/agent/.local/bin/agy"
	ocPath         = "/home/agent/.local/bin/opencode"
	googleHookPath = "/home/agent/.gemini/config/hooks.json"
	pluginPath     = "/home/agent/.config/opencode/plugins/keelbox.js"
)

func TestOptionalAgentsConverge(t *testing.T) {
	ctx := context.Background()
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			s := newSim(t)
			stageNotify(s)
			e := simEnv(t, s, testConfig(t, optionalAgents+notifyConfig))
			e.Facts.Arch = arch
			// The rest of the sim supplies amd64 tools.
			s.m.Mise.SHA256[arch] = s.m.Mise.SHA256["amd64"]
			s.m.Caddy.SHA512[arch] = s.m.Caddy.SHA512["amd64"]
			for _, item := range engine.Plan(ctx, e, All()) {
				if item.Err != nil && item.Module == "agents" {
					t.Fatal(item.Err)
				}
			}
			if s.Ran("(as agent) curl") || s.has(agyPath) || s.has(pluginPath) {
				t.Fatal("plan changed the box")
			}
			s.Calls = nil
			for i := range 2 {
				result, err := engine.Apply(ctx, e, All())
				if err != nil || len(result.Failed) != 0 || i == 1 && len(result.Changes) > 0 {
					t.Fatalf("apply %d: %v failed %v changes %v", i, err, result.Failed, result.Changes)
				}
			}
			agyVersion, _, _ := strings.Cut(e.M.Antigravity.Version, "-")
			for bin, want := range map[string]string{agyPath: agyVersion, ocPath: "opencode v" + e.M.OpenCode.Version} {
				if got, err := versionOf(ctx, e, bin); err != nil || got != want {
					t.Errorf("%s --version: got %q, %v, want %q", bin, got, err, want)
				}
			}
			for _, p := range []string{agyPath, ocPath, googleHookPath, pluginPath, agyBin} {
				if f := s.Files[p]; f == nil || f.Owner != "agent" {
					t.Errorf("missing or wrong owner: %s", p)
				}
			}
			for _, p := range []string{".gemini", ".config/opencode"} {
				if f := s.Files["/home/agent/"+p+"/AGENTS.md"]; f == nil || f.Owner != "agent" || f.Target != PrimerPath {
					t.Errorf("primer: %s", p)
				}
			}
			for _, word := range []string{"`agy`", "`opencode`", "`agy update`", "`opencode upgrade`", "permission requests"} {
				if !strings.Contains(s.content(PrimerPath), word) {
					t.Errorf("missing from primer: %s", word)
				}
			}
			if !json.Valid([]byte(s.content(googleHookPath))) || !strings.Contains(s.content(googleHookPath), "--from antigravity") || !strings.Contains(s.content(pluginPath), "permission.asked") {
				t.Fatal("missing notification hooks")
			}
			if s.Files[ocPath].Target != "/home/agent/.opencode/bin/opencode" || !s.has(s.Files[ocPath].Target) {
				t.Fatal("OpenCode is outside its updater's installation directory")
			}
			var downloads int
			for _, c := range s.Calls {
				if c.Name == "mv" && (c.Args[len(c.Args)-1] == agyBin || c.Args[len(c.Args)-1] == ocBin) && c.Args[0] != "-Tn" {
					t.Errorf("install could overwrite a concurrent update: %s", c.String())
				}
				if c.Name == "curl" && c.User == "agent" {
					url := c.Args[len(c.Args)-1]
					if url == e.M.AntigravityURL(arch) || url == e.M.OpenCodeURL(arch) {
						downloads++
					}
				}
				if strings.Contains(c.String(), "opencode") || strings.Contains(c.String(), "antigravity") || strings.Contains(c.String(), "/agy") {
					if c.User != "agent" || strings.Contains(c.String(), " login") {
						t.Errorf("unexpected agent command: %s", c.String())
					}
				}
			}
			if downloads != 2 || !s.Ran("(as agent) sha256sum ") || !s.Ran("(as agent) sha512sum ") {
				t.Fatalf("wrong installer commands, %d downloads", downloads)
			}
			for _, f := range engine.Doctor(ctx, e, All()) {
				if (f.Module == "agents" || f.Module == "agent-policy" || f.Module == "primer") && f.Level != engine.LevelOK {
					t.Errorf("doctor: %+v", f)
				}
			}
			e.Cfg.Notify.Channels = nil
			if _, err := engine.Apply(ctx, e, All()); err != nil {
				t.Fatal(err)
			}
			if s.has(googleHookPath) || strings.Contains(s.content(pluginPath), "permission.asked") {
				t.Error("notification hooks remain")
			}
			e.Cfg.Agents = []string{}
			if _, err := engine.Apply(ctx, e, All()); err != nil {
				t.Fatal(err)
			}
			if s.has(pluginPath) || !s.has(ocPath) || !s.has(agyPath) {
				t.Error("wrong files on removal")
			}
		})
	}
}

func TestOptionalAgentPermissions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node.js is required to test the OpenCode plugin. Run mise install, then make check")
	}
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, optionalAgents))
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(home+agyDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home+agyDir+"/agy", []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ mode, agy, oc string }{
		{config.PermissionsAuto, `{"toolPermission":"request-review","agentMode":"accept-edits"}`, ""},
		{config.PermissionsFull, `{"toolPermission":"always-proceed","agentMode":"accept-edits"}`, `event.effect = "allow"`},
		{config.PermissionsManual, `{"toolPermission":"strict","agentMode":""}`, `event.effect = "ask"`},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			e.Cfg.Users.Agent.Permissions = tc.mode
			result, err := engine.Apply(t.Context(), e, All())
			if err != nil || len(result.Failed) > 0 {
				t.Fatalf("%s: %v %v", tc.mode, err, result.Failed)
			}
			launcher := filepath.Join(home, "agy")
			if err := os.WriteFile(launcher, []byte(s.content(agyPath)), 0700); err != nil {
				t.Fatal(err)
			}
			for _, tcArgs := range []struct {
				session bool
				args    []string
			}{
				{true, nil}, {true, []string{"two words"}}, {true, []string{"--continue"}}, {true, []string{"-c"}},
				{true, []string{"--conversation", "id"}}, {true, []string{"--model", "model", "-p", "two words"}},
				{true, []string{"-i", "prompt"}}, {true, []string{"agentview"}},
				{true, []string{"--model=chosen", "--continue"}}, {true, []string{"--resume", "id"}},
				{false, []string{"login", "--status"}}, {false, []string{"--version"}}, {false, []string{"-h"}},
				{false, []string{"mcp", "list"}}, {false, []string{"server", "start"}}, {false, []string{"models"}},
				{false, []string{"plugin", "list"}}, {false, []string{"conversations", "list"}}, {false, []string{"usage"}},
				{false, []string{"--no-server", "agents"}}, {false, []string{"future-command"}},
				{false, []string{"--project=two words", "mcp", "list"}}, {false, []string{"--settings", "custom.json"}},
			} {
				args := tcArgs.args
				if tcArgs.session {
					args = append([]string{"--settings", tc.agy}, args...)
				}
				want := strings.Join(args, "\n") + "\n"
				if got, err := exec.Command(launcher, tcArgs.args...).CombinedOutput(); err != nil || string(got) != want {
					t.Errorf("%q: got %q, %v, want %q", tcArgs.args, got, err, want)
				}
			}
			for _, notify := range []bool{false, true} {
				js := s.content(pluginPath)
				if notify {
					js = openCodePlugin(tc.mode, true)
				}
				rule := `await ctx.permission.hook("evaluate", event => {
      if (event.effect === "deny") return
      ` + tc.oc + `
    })`
				if tc.oc == "" && strings.Contains(js, "permission.hook") || tc.oc != "" && !strings.Contains(js, rule) {
					t.Errorf("wrong rule: %s", js)
				}
				cmd := exec.Command(node, "--experimental-vm-modules", "testdata/opencode.mjs", tc.mode, strconv.FormatBool(notify))
				cmd.Stdin = strings.NewReader(js)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("plugin (notify %t): %v\n%s", notify, err, out)
				}
			}
		})
	}
}

func TestBrokenPrimerDirectoryDoesNotBlockManagedPolicy(t *testing.T) {
	s := newSim(t)
	stageNotify(s)
	e := simEnv(t, s, testConfig(t, allAgents+notifyConfig))
	s.addManagedAgent(1001)
	s.Files["/home/agent/.claude"] = &system.FakeFile{Data: []byte("mine"), Owner: "agent", Group: "agent", Mode: 0600}
	result, err := engine.Apply(t.Context(), e, All())
	if err != nil || !failedAt(result, "claude-dir") || !s.has(claudeHooksFile) || s.has("/home/agent/.local/bin/claude") || !s.has(ocBin) {
		t.Fatalf("expected only Claude Code's home steps to stop: %v %v", err, result.Failed)
	}
}

func TestBrokenCodexPolicyDoesNotBlockOtherCLIs(t *testing.T) {
	s := newSim(t)
	stageNotify(s)
	e := simEnv(t, s, testConfig(t, allAgents+notifyConfig))
	s.Files["/etc/codex"] = &system.FakeFile{Target: "/home/agent", Owner: "root", Group: "root"}
	result, err := engine.Apply(t.Context(), e, All())
	if err != nil || !failedAt(result, "codex-requirements") || s.has("/home/agent/.local/bin/codex") {
		t.Fatalf("expected a Codex policy failure: %v %v", err, result.Failed)
	}
	for _, bin := range []string{"/home/agent/.local/bin/claude", agyBin, ocBin} {
		if !s.has(bin) {
			t.Errorf("Codex policy blocked %s", bin)
		}
	}
}

func TestOptionalAgentFileConflicts(t *testing.T) {
	for p, blocked := range map[string]string{googleHookPath: agyBin, pluginPath: ocBin, agyPath: agyBin} {
		t.Run(filepath.Base(p), func(t *testing.T) {
			s := newSim(t)
			stageNotify(s)
			e := simEnv(t, s, testConfig(t, allAgents+notifyConfig))
			s.addManagedAgent(1001)
			if err := e.FS("agent").WriteFile(p, []byte("mine"), 0600, "agent", "agent"); err != nil {
				t.Fatal(err)
			}
			result, err := engine.Apply(t.Context(), e, All())
			if err != nil || len(result.Failed) == 0 || s.content(p) != "mine" || !strings.Contains(result.Failed[0].Detail, "keelbox apply testbox") {
				t.Fatalf("did not preserve %s: %v %v", p, result.Failed, err)
			}
			for _, bin := range []string{"/home/agent/.local/bin/claude", "/home/agent/.local/bin/codex", agyBin, ocBin} {
				if s.has(bin) != (bin != blocked) {
					t.Errorf("after conflict at %s: installed %s = %v", p, bin, s.has(bin))
				}
			}
		})
	}
}

func TestAntigravitySharesHooks(t *testing.T) {
	s := newSim(t)
	stageNotify(s)
	e := simEnv(t, s, testConfig(t, allAgents+notifyConfig))
	s.addManagedAgent(1001)
	const mine = `{"Stop":[{"command":"mine","type":"command"}],"id":9007199254740993}`
	original := `{"personal":` + mine + `}`
	f := e.FS("agent")
	write := func(data string) {
		t.Helper()
		if err := f.WriteFile(googleHookPath, []byte(data), 0600, "agent", "agent"); err != nil {
			t.Fatal(err)
		}
	}
	write(original)
	engine.Plan(t.Context(), e, All())
	if s.content(googleHookPath) != original {
		t.Fatal("plan changed hooks")
	}
	apply := func() map[string]json.RawMessage {
		t.Helper()
		result, err := engine.Apply(t.Context(), e, All())
		if err != nil || len(result.Failed) != 0 {
			t.Fatalf("%v %v", err, result.Failed)
		}
		var hooks map[string]json.RawMessage
		if err := json.Unmarshal([]byte(s.content(googleHookPath)), &hooks); err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(hooks["personal"]); string(got) != mine {
			t.Fatalf("personal hook changed: %s", got)
		}
		return hooks
	}
	hooks := apply()
	if !strings.Contains(string(hooks["Managed by keelbox"]), "--from antigravity") {
		t.Fatal("no Stop hook")
	}
	hooks["extra"] = json.RawMessage(`{"PreToolUse":[]}`)
	data, _ := json.Marshal(hooks)
	write(string(data))
	apply()
	if s.content(googleHookPath) != string(data) {
		t.Fatal("rewrote a reformatted file")
	}
	hooks["Managed by keelbox"] = json.RawMessage(`{}`)
	data, _ = json.Marshal(hooks)
	write(string(data))
	if !engine.Failed(engine.Doctor(t.Context(), e, []engine.Module{AgentPolicyModule{}})) {
		t.Error("doctor missed the changed Stop hook")
	}
	if got := apply(); !strings.Contains(string(got["Managed by keelbox"]), "--from antigravity") {
		t.Fatal("did not restore the hook")
	}
	e.Cfg.Notify.Channels = nil
	if got := apply(); len(got) != 2 || got["extra"] == nil || got["Managed by keelbox"] != nil {
		t.Errorf("disabled: %s", got)
	}
}

func TestAntigravityHookFormatting(t *testing.T) {
	for name, indent := range map[string]string{"compact": "", "spaces": "    ", "tabs": "\t"} {
		t.Run(name, func(t *testing.T) {
			s := newSim(t)
			s.addManagedAgent(1001)
			e := simEnv(t, s, testConfig(t, optionalAgents))
			const command = `"read < input && write > output"`
			original := `{"personal":{"command":` + command + "}}\n"
			if indent != "" {
				original = strings.ReplaceAll(`{
	"personal": {
		"command": "read < input && write > output"
	}
}
`, "\t", indent)
			}
			if err := e.FS("agent").WriteFile(googleHookPath, []byte(original), 0600, "agent", "agent"); err != nil {
				t.Fatal(err)
			}
			for _, enabled := range []bool{true, false} {
				step := agyHooksStep(e.AgentUser(), enabled)
				if err := step.Apply(t.Context(), e); err != nil {
					t.Fatal(err)
				}
				got := s.content(googleHookPath)
				if !strings.Contains(got, command) || !enabled && got != original {
					t.Errorf("changed personal hook (enabled %t):\n%s", enabled, got)
				}
				if enabled && indent != "" && !strings.Contains(got, "\n"+indent+indent+`"Stop": [`) {
					t.Errorf("wrong indentation:\n%s", got)
				}
				if mode := s.Files[googleHookPath].Mode; mode != 0600 {
					t.Errorf("mode %04o, want 0600", mode)
				}
			}
		})
	}
}

func TestAntigravityInitialisesHooks(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{"new", nil, 0600},
		{"empty", []byte{}, 0600},
		{"whitespace", []byte(" \t\r\n"), 0640},
		{"empty object", []byte("{\n}\n"), 0600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSim(t)
			s.addManagedAgent(1001)
			e := simEnv(t, s, testConfig(t, optionalAgents))
			if tc.data != nil {
				if err := e.FS("agent").WriteFile(googleHookPath, tc.data, tc.mode, "agent", "agent"); err != nil {
					t.Fatal(err)
				}
			}
			step := agyHooksStep(e.AgentUser(), true)
			if err := step.Apply(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			if st, err := step.Check(t.Context(), e); err != nil || !st.OK {
				t.Fatalf("hook did not converge: %+v, %v", st, err)
			}
			if f := s.Files[googleHookPath]; f == nil || f.Mode != tc.mode || !strings.Contains(string(f.Data), "--from antigravity") {
				t.Errorf("want Stop hook with mode %04o, got %+v", tc.mode, f)
			}
		})
	}
}

func TestAntigravityRefusesHooksSymlink(t *testing.T) {
	s := newSim(t)
	s.addManagedAgent(1001)
	e := simEnv(t, s, testConfig(t, optionalAgents))
	const target = "/home/agent/personal.json"
	if err := e.FS("agent").Symlink(target, googleHookPath); err != nil {
		t.Fatal(err)
	}
	step := agyHooksStep(e.AgentUser(), true)
	_, checkErr := step.Check(t.Context(), e)
	for _, err := range []error{checkErr, step.Apply(t.Context(), e)} {
		if err == nil || !strings.Contains(err.Error(), "hooks.json is a symlink") || !strings.Contains(err.Error(), "mv -n") || !strings.HasSuffix(err.Error(), "keelbox apply testbox") {
			t.Errorf("missing symlink recovery instructions: %v", err)
		}
	}
	if f := s.Files[googleHookPath]; f == nil || f.Target != target || s.has(target) {
		t.Error("changed the link or its target")
	}
}

func TestAgentArchiveRejectsBadChecksum(t *testing.T) {
	for _, tc := range []struct{ id, checksum, bin string }{
		{"opencode", "sha256sum", ocPath},
		{"antigravity", "sha512sum", "/home/agent" + agyDir + "/agy"},
	} {
		s := newSim(t)
		s.OK("(as agent) "+tc.checksum+" ", "bad  archive.tar.gz")
		e := simEnv(t, s, testConfig(t, "agents: ["+tc.id+"]\n"))
		result, _ := engine.Apply(context.Background(), e, All())
		if len(result.Failed) != 1 || !strings.Contains(result.Failed[0].Detail, tc.checksum) || s.Ran("(as agent) tar --no-same-owner") || s.has(tc.bin) {
			t.Errorf("unverified install of %s: %v", tc.id, result.Failed)
		}
	}
}

func TestOptionalAgentsPreservePrimer(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, optionalAgents))
	s.addManagedAgent(1001)
	for _, p := range []string{".gemini", ".config/opencode"} {
		s.Files["/home/agent/"+p+"/AGENTS.md"] = &system.FakeFile{Data: []byte("mine"), Owner: "agent", Group: "agent", Mode: 0600}
	}
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	var warnings int
	for _, f := range (Primer{}).Verify(context.Background(), e) {
		if f.Level == engine.LevelWarn && strings.Contains(f.Detail, "your own file") {
			warnings++
		}
	}
	if warnings != 2 {
		t.Errorf("got %d primer warnings", warnings)
	}
}

func TestOptionalAgentDrift(t *testing.T) {
	ctx := context.Background()
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, optionalAgents))
	apply := func() {
		t.Helper()
		if result, err := engine.Apply(ctx, e, All()); err != nil || len(result.Failed) > 0 {
			t.Fatalf("apply: %v %v", err, result.Failed)
		}
	}
	apply()
	delete(s.Files, ocPath)
	s.Files[pluginPath].Data = []byte(openCodePlugin(config.PermissionsFull, false))
	s.Files[agyPath].Data = []byte(agyLauncher(`{"toolPermission":"always-proceed"}`))
	s.Calls = nil
	var failures int
	for _, finding := range engine.Doctor(ctx, e, All()) {
		if finding.Module == "agent-policy" && finding.Level == engine.LevelFail && strings.Contains(finding.Detail, "keelbox apply "+e.Cfg.Box) {
			failures++
		}
	}
	if failures != 2 {
		t.Errorf("doctor found %d changed permission files", failures)
	}
	apply()
	if s.Ran("(as agent) curl") || !s.has(ocPath) || s.content(pluginPath) != openCodePlugin(config.PermissionsAuto, false) || s.content(agyPath) != agyLauncher(e.Cfg.AntigravitySettings()) {
		t.Error("expected to restore the link and both defaults without downloading either binary")
	}
}

func TestOpenCodeIncompatibleVersion(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, "agents: [opencode]\n"))
	s.addManagedAgent(1001)
	if err := e.FS("agent").WriteFile(ocPath, []byte("owned by user"), 0755, "agent", "agent"); err != nil {
		t.Fatal(err)
	}
	s.OK("(as agent) "+ocPath+" --version", "1.5.0")
	result, _ := engine.Apply(context.Background(), e, All())
	if len(result.Failed) != 1 || !strings.Contains(result.Failed[0].Detail, "keelbox ssh "+e.Cfg.Box+" -- opencode upgrade "+e.M.OpenCode.Version) || s.content(ocPath) != "owned by user" || s.Ran("(as agent) curl") {
		t.Fatalf("unexpected replacement or missing upgrade instruction: %v", result.Failed)
	}
}

func TestAgentArchiveRepair(t *testing.T) {
	for _, tc := range []struct{ id, bin, sum string }{
		{"antigravity", agyBin, "sha512sum"}, {"opencode", ocBin, "sha256sum"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			s := newSim(t)
			e := simEnv(t, s, testConfig(t, "agents: ["+tc.id+"]\n"))
			apply := func() {
				t.Helper()
				if r, err := engine.Apply(t.Context(), e, All()); err != nil || len(r.Failed) > 0 {
					t.Fatalf("apply: %v %v", err, r.Failed)
				}
			}
			apply()
			s.Files[tc.bin].Data = []byte("broken")
			s.Calls = nil
			found := false
			for _, item := range engine.Plan(t.Context(), e, All()) {
				if item.Step == tc.id && strings.Contains(item.Detail, "reinstall") {
					found = true
				}
			}
			if !found || !engine.Failed(engine.Doctor(t.Context(), e, All())) || s.Ran("(as agent) mv ") {
				t.Fatal("plan or doctor missed or changed the broken binary")
			}
			sum := "(as agent) " + tc.sum + " "
			s.OK(sum, "bad  archive.tar.gz")
			result, err := engine.Apply(t.Context(), e, All())
			if err != nil || len(result.Failed) != 1 || !strings.Contains(result.Failed[0].Detail, tc.sum) || s.content(tc.bin) != "broken" || s.Ran("(as agent) mv ") {
				t.Errorf("expected a checksum failure before any move: %v %v", err, result.Failed)
			}
			s.OnFunc(sum, s.run)
			apply()
			moved := false
			for _, c := range s.Calls {
				if c.Name != "mv" || c.User != "agent" {
					continue
				}
				if c.Args[0] != "-Tn" {
					t.Errorf("overwriting move: %s", c.String())
				}
				if c.Args[2] == tc.bin && s.content(c.Args[3]) == "broken" {
					moved = true
				}
			}
			if !moved || s.content(tc.bin) != tc.id || engine.Failed(engine.Doctor(t.Context(), e, All())) {
				t.Fatal("did not keep the old binary and install a working one")
			}
			s.Calls = nil
			apply()
			if s.Ran("(as agent) curl") {
				t.Error("downloaded again")
			}
		})
	}
}

func TestAgentMoveKeepsConcurrentUpdate(t *testing.T) {
	s := newSim(t)
	s.addManagedAgent(1001)
	e := simEnv(t, s, testConfig(t, optionalAgents))
	const src = "/tmp/keelbox.test/opencode"
	for path, data := range map[string]string{src: "download", ocBin: "vendor update"} {
		s.Files[path] = &system.FakeFile{Data: []byte(data), Owner: "agent", Group: "agent", Mode: 0755}
	}
	err := moveAgentBinary(t.Context(), e, src, ocBin)
	if err == nil || s.content(ocBin) != "vendor update" || s.content(src) != "download" {
		t.Fatalf("expected the move to stop at an existing file: %v", err)
	}
}

func TestCodexKeepsPersonalPrimerLink(t *testing.T) {
	const link = "/home/agent/.codex/AGENTS.md"
	s := newSim(t)
	s.addManagedAgent(1001)
	e := simEnv(t, s, testConfig(t, "agents: [codex]\n"))
	if err := e.FS("agent").Symlink("/home/agent/notes.md", link); err != nil {
		t.Fatal(err)
	}
	warned := false
	for _, f := range engine.Doctor(t.Context(), e, []engine.Module{Primer{}}) {
		if f.Check == "codex" && strings.Contains(f.Detail, "your own file") {
			warned = true
		}
	}
	if !warned {
		t.Fatal("doctor missed the user's link")
	}
	result, err := engine.Apply(t.Context(), e, All())
	if err != nil || len(result.Failed) > 0 || s.Files[link].Target != "/home/agent/notes.md" {
		t.Fatalf("apply replaced the user's link: %v %v", err, result.Failed)
	}
}

func TestSingleAgentPrimer(t *testing.T) {
	for _, id := range []string{"claude-code", "codex"} {
		for _, text := range []bool{false, true} {
			cfg := "agents: [" + id + "]\n" + strings.Replace(notifyConfig, "notify:\n", "notify:\n  agent_text: "+strconv.FormatBool(text)+"\n", 1)
			primer := strings.Join(strings.Fields(RenderPrimer(simEnv(t, newSim(t), testConfig(t, cfg)))), " ")
			for _, phrase := range []string{"cannot be changed from your home", "your own hooks run as well", "update themselves", "keelbox event"} {
				if !strings.Contains(primer, phrase) {
					t.Errorf("%s lacks %q", id, phrase)
				}
			}
			if strings.Contains(primer, "your last message") != text {
				t.Errorf("%s does not reflect agent_text %t", id, text)
			}
		}
	}
}
