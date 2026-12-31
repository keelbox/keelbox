package modules

import (
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
)

func TestPrimerLinkKeepsFileCreatedAfterCheck(t *testing.T) {
	s := newSim(t)
	s.AddUser("agent", 1001)
	e := simEnv(t, s, testConfig(t, ""))
	u := e.AgentUser()
	file := u.Home + "/.codex/AGENTS.md"
	step := primerLinkStep(u, config.AgentCodex, file, RenderPrimer(e))
	if st, err := step.Check(t.Context(), e); err != nil || st.OK {
		t.Fatalf("missing file: %+v, %v", st, err)
	}
	const personal = "My instructions.\n"
	if err := e.FS(u.Name).WriteFile(file, []byte(personal), 0600, u.Name, ""); err != nil {
		t.Fatal(err)
	}
	before := s.Files[file]
	if err := step.Apply(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if s.Files[file] != before || s.content(file) != personal {
		t.Fatal("apply replaced a file created after check")
	}
	if st, err := step.Check(t.Context(), e); err != nil || !st.OK {
		t.Fatalf("personal file: %+v, %v", st, err)
	}
}

const personalInstructions = "# >>> keelbox settings >>>\nMy notes.\n# <<< keelbox settings <<<\nExtra.\n"

func TestPersonalPrimerFiles(t *testing.T) {
	for _, tc := range []struct{ agent, path string }{
		{config.AgentAntigravity, ".gemini/AGENTS.md"},
		{config.AgentOpenCode, ".config/opencode/AGENTS.md"},
		{config.AgentClaudeCode, ".claude/CLAUDE.md"},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			s := newSim(t)
			s.AddUser("agent", 1001)
			e := simEnv(t, s, testConfig(t, "agents: ["+tc.agent+"]\n"))
			file := e.AgentUser().Home + "/" + tc.path
			before := "Before.\n" + PrimerBlock("old").Render("") + personalInstructions
			want := "Before.\n" + PrimerBlock(RenderPrimer(e)).Render("") + personalInstructions
			if tc.agent == config.AgentClaudeCode {
				// Only the import belongs to keelbox in CLAUDE.md, even
				// when the person has pasted a marked block there.
				want = before + "@" + PrimerPath + "\n"
			}
			if err := e.FS("agent").WriteFile(file, []byte(before), 0600, "agent", ""); err != nil {
				t.Fatal(err)
			}
			for i := range 2 {
				r, err := engine.Apply(t.Context(), e, []engine.Module{Primer{}})
				if err != nil || len(r.Failed) != 0 || i == 1 && len(r.Changes) != 0 {
					t.Fatalf("apply %d: %v, %+v", i, err, r)
				}
				if f := s.Files[file]; f == nil || f.Owner != "agent" || f.Mode != 0600 || s.content(file) != want {
					t.Fatalf("wrong primer or changed personal instructions in %s", file)
				}
			}
		})
	}
}

func TestNetworkPrimerBlocks(t *testing.T) {
	s, e := networkBox(t)
	e.Cfg.Agents = config.KnownAgents
	files := []string{"/home/agent/.codex/AGENTS.md", "/home/agent/.gemini/AGENTS.md", "/home/agent/.config/opencode/AGENTS.md"}
	for _, file := range files {
		data := PrimerBlock(s.content(PrimerPath)).Render("") + personalInstructions
		if err := e.FS("agent").WriteFile(file, []byte(data), 0600, "agent", ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{config.OutboundOpen, config.InternetOnly} {
		e.Cfg.Host.Firewall.Outbound = mode
		s.UserWrites = nil
		if err := ApplyNetwork(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		root := s.content(PrimerPath)
		if strings.Contains(root, "Internet-only is on") != (mode == config.InternetOnly) {
			t.Fatalf("shared primer does not describe %s", mode)
		}
		for _, file := range files {
			if !slices.Contains(s.UserWrites, file) || s.content(file) != PrimerBlock(root).Render("")+personalInstructions {
				t.Errorf("%s: %s did not get the current primer as the agent", mode, file)
			}
		}
	}
	s.UserWrites = nil
	if err := ApplyNetwork(t.Context(), e); err != nil || len(s.UserWrites) != 0 {
		t.Fatalf("repeated edit: %v, writes %v", err, s.UserWrites)
	}
}

func TestNetworkPrimerFailureIsLocalToOneCLI(t *testing.T) {
	s, e := networkBox(t)
	e.Cfg.Agents = []string{config.AgentAntigravity, config.AgentOpenCode}
	e.Cfg.Host.Firewall.Outbound = config.OutboundOpen
	if err := e.FS("agent").MkdirAll("/home/agent/.config/opencode", 0700, "agent", ""); err != nil {
		t.Fatal(err)
	}
	// An unreadable file must not block the config copy or the next CLI.
	s.AddFile("/home/agent/.gemini/AGENTS.md", "private", 0600)
	const codex = "/home/agent/.codex/AGENTS.md"
	delete(s.Files, codex)
	if err := ApplyNetwork(t.Context(), e); err == nil || !strings.Contains(err.Error(), "antigravity") {
		t.Errorf("missing primer failure: %v", err)
	}
	saved, err := config.Parse([]byte(s.content(ConfigPath)), ConfigPath)
	if err != nil || saved.Host.Firewall.Outbound != config.OutboundOpen || strings.Contains(s.nftLoaded, "jump outbound") {
		t.Fatal("the network change was lost")
	}
	if f := s.Files["/home/agent/.config/opencode/AGENTS.md"]; f == nil || f.Owner != "agent" || f.Target != PrimerPath || s.has(codex) {
		t.Fatal("expected only the configured agent's missing link to be restored")
	}
}

func TestWatchResizePrimerBlock(t *testing.T) {
	s, e, _ := resizeBox(t, "")
	const file = "/home/agent/.codex/AGENTS.md"
	before := PrimerBlock(s.content(PrimerPath)).Render("") + personalInstructions
	if err := e.FS("agent").WriteFile(file, []byte(before), 0600, "agent", ""); err != nil {
		t.Fatal(err)
	}
	s.UserWrites = nil
	s.resize(8<<30, 2<<30, 6)
	watchTick(t, e)
	if s.content(file) != before {
		t.Fatal("changed the primer before confirming the resize")
	}
	watchTick(t, e)
	root := s.content(PrimerPath)
	if !strings.Contains(root, "6 CPUs and 8.0 GB") || !slices.Contains(s.UserWrites, file) ||
		s.content(file) != PrimerBlock(root).Render("")+personalInstructions {
		t.Fatal("resize did not refresh the personal primer as the agent")
	}
}
