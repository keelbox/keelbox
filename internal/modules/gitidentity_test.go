package modules

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
	snap "github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
)

const gitYAML = "  agent:\n    git: {name: Ada Lovelace, email: ada@example.com}\n"

func gitFinding(t *testing.T, e *engine.Env) engine.Finding {
	t.Helper()
	for _, f := range (Runtime{}).Verify(context.Background(), e) {
		if f.Check == "git-identity" {
			return f
		}
	}
	t.Fatal("no git-identity finding")
	return engine.Finding{}
}

func TestGitIdentity(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, gitYAML))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"user.name": "Ada Lovelace", "user.email": "ada@example.com", "init.defaultBranch": "main"} {
		if got := s.gitConfig["agent "+k]; got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
	// Only as the agent, only these keys, and through git: nothing writes
	// ~/.gitconfig as a file.
	for _, c := range s.Commands() {
		if strings.Contains(c, "git config") && !strings.HasPrefix(c, "(as agent) git config ") {
			t.Errorf("git config not run as the agent: %s", c)
		}
	}
	for _, p := range s.Paths() {
		if strings.HasSuffix(p, ".gitconfig") {
			t.Errorf("keelbox wrote %s itself", p)
		}
	}
	if again, err := engine.Apply(ctx, e, All()); err != nil || len(again.Changes) != 0 {
		t.Errorf("second apply changed %v (%v)", again.Changes, err)
	}
	if f := gitFinding(t, e); f.Level != engine.LevelOK {
		t.Errorf("doctor with an identity: %+v", f)
	}
	// A changed identity is drift apply puts back; a default branch someone
	// chose stays.
	s.gitConfig["agent user.email"] = "other@example.com"
	s.gitConfig["agent init.defaultBranch"] = "trunk"
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	if s.gitConfig["agent user.email"] != "ada@example.com" || s.gitConfig["agent init.defaultBranch"] != "trunk" {
		t.Errorf("after drift: %v", s.gitConfig)
	}
}

func TestGitIdentityUnset(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	if len(s.gitConfig) != 0 || s.Ran("(as agent) git config --global user") || s.Ran("(as agent) git config --global init") {
		t.Errorf("git config written without users.agent.git: %v", s.gitConfig)
	}
	f := gitFinding(t, e)
	if f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "no git identity: commits will fail") ||
		!strings.Contains(f.Detail, "users.agent.git: {name: Your Name, email: you@example.com}") || !strings.Contains(f.Detail, "keelbox apply "+e.Cfg.Box) {
		t.Errorf("doctor without an identity: %+v", f)
	}
	// An identity the agent set itself is enough.
	s.gitConfig["agent user.name"], s.gitConfig["agent user.email"] = "Bot", "bot@example.com"
	if f := gitFinding(t, e); f.Level != engine.LevelOK || !strings.Contains(f.Detail, "not by keelbox") {
		t.Errorf("doctor with the agent's own identity: %+v", f)
	}
}

// Doctor has one finding for the agent's projects: a warning with counts
// and the command that lists them, never a failure and never a name.
func TestDoctorProjects(t *testing.T) {
	if f := verifyProjects("acme", nil); f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "keelbox ssh acme") {
		t.Errorf("no probe: %+v", f)
	}
	clean := &snap.Projects{Dir: "~/projects", Total: 1, List: []snap.Project{{Name: "site", Repo: true}}}
	if f := verifyProjects("acme", clean); f.Level != engine.LevelOK || f.Detail != "1 in ~/projects, all clean and pushed" {
		t.Errorf("clean: %+v", f)
	}
	many := &snap.Projects{Dir: "~/projects", Total: 51, List: make([]snap.Project, 50)}
	for i := range many.List {
		many.List[i].Repo = true
	}
	if f := verifyProjects("acme", many); f.Level != engine.LevelOK || !strings.Contains(f.Detail, "1 entr") {
		t.Errorf("scan limit: %+v", f)
	}
	env := &snap.Projects{Dir: "~/projects", Total: 1, List: []snap.Project{{Name: "site", Repo: true, Uncommitted: 1, Ignored: 1}}}
	if f := verifyProjects("acme", env); f.Level != engine.LevelOK {
		t.Errorf("an ignored .env file would warn for ever: %+v", f)
	}
	env.List[0].Uncommitted = 2
	if f := verifyProjects("acme", env); f.Level != engine.LevelWarn {
		t.Errorf("a stash or change beside an ignored file: %+v", f)
	}
	p := &snap.Projects{Dir: "~/projects", Total: 6, List: []snap.Project{
		{Name: "secret-name"}, {Name: "b", Repo: true, NoRemote: true, Uncommitted: 2}, {Name: "c", Repo: true, Uncommitted: 1},
		{Name: "d", Repo: true, Unpushed: 3}, {Name: "e", Repo: true, Unchecked: true}, {Name: "f", Repo: true}}}
	f := verifyProjects("acme", p)
	want := "5 of 6 in ~/projects hold work that exists only on this box (1 not a git repository, 1 with no remote, 1 with uncommitted changes, " +
		"1 with commits not pushed, 1 that could not be checked). " +
		"List them with keelbox status acme, then copy them off or commit and push from keelbox ssh acme"
	if f.Level != engine.LevelWarn || !f.Flaky || f.Module != "runtime" || f.Check != "projects" || f.Detail != want {
		t.Errorf("finding:\n got %+v\nwant %s", f, want)
	}
	if strings.Contains(f.Detail, "secret-name") {
		t.Error("a project's name in a finding that notifications carry")
	}

	// On a box: the probe runs as the agent and doctor reports it.
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, gitYAML))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	s.OK("(as agent) sh -s -- /home/agent/projects", "P 73686f70 norepo 0 0 0\nT 1\n")
	var got engine.Finding
	for _, f := range (Runtime{}).Verify(context.Background(), e) {
		if f.Check == "projects" {
			got = f
		}
	}
	if got.Level != engine.LevelWarn || !strings.Contains(got.Detail, "1 of 1 in ~/projects") || !strings.Contains(got.Detail, "keelbox status testbox") {
		t.Errorf("doctor on the box: %+v", got)
	}
}

func TestRuntimeCreatesProjectsOnce(t *testing.T) {
	for _, cfg := range []string{
		"agents: []\nruntime: {docker: false, node: false, gh: false}\n",
		"sessions: {remote_control: {enabled: true, directory: work/src}}\n",
	} {
		s := newSim(t)
		e := simEnv(t, s, testConfig(t, cfg))
		path := "/home/agent/" + e.Cfg.ProjectsDir()
		if _, err := engine.Apply(t.Context(), e, All()); err != nil {
			t.Fatal(err)
		}
		d := s.Files[path]
		if d == nil || !d.Dir || d.Owner != "agent" {
			t.Fatalf("%s: %+v", path, d)
		}
		d.Mode, d.Group = 0o750, "team"
		target := &system.FakeFile{Dir: true, Owner: "agent", Group: "team", Mode: 0o770}
		s.Files["/mnt/work"] = target
		for _, link := range []bool{false, true} {
			if link {
				d.Dir, d.Target = false, "/mnt/work"
			}
			if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Changes)+len(res.Failed) != 0 {
				t.Fatalf("existing %s: changes %v, failures %v, error %v", path, res.Changes, res.Failed, err)
			}
			if s.Files[path] != d || d.Mode != 0o750 || d.Group != "team" || s.Files["/mnt/work"] != target || target.Mode != 0o770 {
				t.Errorf("changed existing entry: %+v", s.Files[path])
			}
		}
	}
}

func TestProjectsDirectoryObstructed(t *testing.T) {
	for _, tc := range []struct{ name, link string }{
		{"file", ""}, {"dangling", "/mnt/missing"}, {"link to file", "/etc/hostname"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSim(t)
			s.addManagedAgent(1002)
			e := simEnv(t, s, testConfig(t, "sessions: {remote_control: {enabled: true}}\n"))
			const path = "/home/agent/projects"
			entry := &system.FakeFile{Owner: "agent", Mode: 0o644, Target: tc.link}
			s.Files[path] = entry
			s.tmuxEnv = map[string]string{"PATH": "/usr/bin:/bin"}
			result, err := engine.Apply(t.Context(), e, All())
			if err != nil || len(result.Failed) == 0 || result.Failed[0].Step != "agent-projects" {
				t.Fatalf("expected an account failure, got %v, %v", result.Failed, err)
			}
			msg := result.Failed[0].Detail
			if !strings.Contains(msg, path) || !strings.Contains(msg, "move") || !strings.Contains(msg, "keelbox apply testbox") {
				t.Errorf("missing path or fix: %s", msg)
			}
			if s.Files[path] != entry || entry.Target != tc.link || s.has("/mnt/missing") {
				t.Error("changed the obstruction or its target")
			}
			if !failedAt(result, "agent-environment-live: skipped") || s.tmuxEnv["PATH"] != "/usr/bin:/bin" || !s.has(ConfigPath) {
				t.Error("expected apply to skip the agent's environment and continue with the box")
			}
		})
	}
}

func TestDoctorProjectsDirectoryAccess(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, "sessions: {remote_control: {enabled: true, directory: work/src}}\n"))
	const path = "/home/agent/work/src"
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	dir := s.Files[path]
	for _, link := range []bool{false, true} {
		if link {
			s.Files["/mnt/shared"] = dir
			s.Files[path] = &system.FakeFile{Target: "/mnt/shared", Owner: "agent"}
		}
		for _, mode := range []fs.FileMode{0o555, 0o666, 0o750} {
			dir.Mode = mode
			if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Changes)+len(res.Failed) != 0 || dir.Mode != mode {
				t.Fatalf("changed directory or failed: %+v, %v", res, err)
			}
			var warned bool
			for _, f := range engine.Doctor(t.Context(), e, All()) {
				if f.Module == "runtime" && f.Check == "agent-projects" {
					warned = true
					if f.Level != engine.LevelWarn || !strings.Contains(f.Detail, path) || !strings.Contains(f.Detail, "agent") {
						t.Errorf("doctor: %+v", f)
					}
				}
			}
			if warned != (mode != 0o750) {
				t.Errorf("link %v mode %o: warning %v", link, mode, warned)
			}
		}
	}
}

func TestDoctorOmitsLooseAndHiddenEntries(t *testing.T) {
	p := &snap.Projects{Dir: "~/projects", Total: 3, List: []snap.Project{{Name: ".cache"}, {Name: ".private", Repo: true, Uncommitted: 1}, {Name: "notes", File: true}}}
	if f := verifyProjects("acme", p); f.Level != engine.LevelOK || strings.Contains(f.Detail, "only on this box") || len(p.OnlyHere()) != 3 {
		t.Errorf("Doctor should ignore these entries while destroy retains them. Got %+v.", f)
	}
	p.List = append(p.List, snap.Project{Name: "work"})
	p.Total++
	if f := verifyProjects("acme", p); f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "1 of 1 ") {
		t.Errorf("Only the visible project should count. Got %+v.", f)
	}
}
