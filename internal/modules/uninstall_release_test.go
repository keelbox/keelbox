package modules

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/agentcli"
	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/system"
)

func removalPlan(t *testing.T, e *engine.Env) *RemovalPlan {
	t.Helper()
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestUninstallBasics(t *testing.T) {
	for _, tailnet := range []bool{false, true} {
		start := config.Starter{Box: "lab", Keys: []string{adminKey}, Agents: agentcli.IDs(), Basics: true, NoTailscale: !tailnet, Outbound: config.InternetOnly}
		data, err := start.Render()
		if err != nil {
			t.Fatal(err)
		}
		c, err := config.Parse([]byte(data), "lab.yaml")
		if err != nil {
			t.Fatal(err)
		}
		s := newNetworkSim(t)
		e := simEnv(t, s, c)
		if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
			t.Fatal(err, res.Failed)
		}
		// A watch refresh left rules live with no running boot unit.
		s.units[agentNetName] = false
		delete(s.Files, engine.OriginalPath(agentNetRules))
		before := maps.Clone(s.Files)
		p := removalPlan(t, e)
		if len(p.Remaining) > 0 || !maps.Equal(before, s.Files) {
			t.Fatal(p)
		}
		for _, absent := range []string{"Docker", "DOCKER_HOST", "GitHub CLI", "mise/", "pnpm", "watchdog", "Alerts", "Scheduled backups", "Remote Control", "at boot", "runtime.dev_tools", PrimerPath} {
			if strings.Contains(p.String(), absent) {
				t.Errorf("plan claims %s on basics:\n%s", absent, p)
			}
		}
		if strings.Contains(p.String(), "Tailscale") != tailnet {
			t.Fatal(p)
		}
		for _, want := range []string{"internet-only", "keelbox_agent", "keelbox-watch.timer", "keelbox-doctor.timer", "keelbox-install.path", accountPath("agent"), accountPath("admin"), "comment 'keelbox ssh'", needrestartPath} {
			if !strings.Contains(p.String(), want) {
				t.Errorf("missing %s", want)
			}
		}
		s.Calls = nil
		if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		if s.nftLoaded != "" || s.has(agentNetRules) || s.has(needrestartPath) || s.has(agentNetUnit) || !s.has(accountPath("agent")) || s.Ran("ufw ") {
			t.Fatal("incorrect cleanup", s.Commands())
		}
		if !s.Ran("nft delete table inet keelbox_agent") || s.units["keelbox-watch.timer"] {
			t.Fatal(s.Commands())
		}
	}
}

func TestUninstallBeforeInstallAndSocketPorts(t *testing.T) {
	s, e := installedBox(t)
	s.AddFile(sshdDropIn, string(initialSSHFile("agent").Content), 0644)
	delete(s.Files, engine.OriginalPath(sshdDropIn))
	s.AddFile(sshdTailnetOnly, sshdTailnetLANConfig, 0644)
	e.Cfg.Host.Firewall.PublicSSH = config.PublicSSHLAN
	s.OK("systemctl show -p Listen -p ActiveState ssh.socket", "Listen=[::]:2222 (Stream)\nActiveState=active")
	s.ufw["ssh"] = false
	s.ufwAdded = append(s.ufwAdded, "ufw allow 2222/tcp comment 'keelbox ssh'", "ufw limit 22/tcp comment 'mine'")
	kept := slices.Clone(s.ufwAdded)
	p := removalPlan(t, e)
	if !strings.Contains(p.String(), "port 22, 2222") || !strings.Contains(p.String(), "limit 22/tcp") {
		t.Fatal(p)
	}
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if s.has(sshdDropIn) || s.has(sshdTailnetOnly) || !slices.Equal(kept, s.ufwAdded) {
		t.Fatal("lost rules or left drop-ins")
	}
}

func TestUninstallKeepsPersonalSettings(t *testing.T) {
	s := newSim(t)
	stageNotify(s)
	e := simEnv(t, s, testConfig(t, "agents: [claude-code, codex, antigravity, opencode]\n"+notifyConfig))
	if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
		t.Fatal(err, res.Failed)
	}
	u := e.AgentUser()
	h := u.Home
	settings := (engine.Block{ID: "settings", Content: "personal\n@" + PrimerPath}).Render("") + "last line"
	owner := func(file, data string) {
		t.Helper()
		s.Files[h+file] = &system.FakeFile{Data: []byte(data), Mode: 0600, Owner: u.Name, Group: u.Name}
	}
	owner("/.claude/CLAUDE.md", "@"+PrimerPath+"\n"+settings)
	owner("/.codex/AGENTS.md", PrimerBlock(s.content(PrimerPath)).Render("")+settings)
	owner("/.gemini/AGENTS.md", PrimerBlock("edited").Render("")+settings)
	owner("/.codex/config.toml", "personal")
	owner("/.agents/skills/work/SKILL.md", "personal")
	owner("/.codex/AGENTS.md.keelbox-1.bak", "backup")
	owner(agyHooksPath, `{"personal": {"number":9007199254740993}, "Managed by keelbox":`+string(agyHook)+`}`)
	s.AddFile(logbook.Path, "history", 0644)
	s.AddFile(backup.StatusPath, "partial", 0600)
	p := removalPlan(t, e)
	if len(p.Remaining) != 0 {
		t.Fatal(p)
	}
	for _, want := range []string{"settings blocks", "copied skills", agyLauncherPath, agyHooksPath, openCodePluginPath, ghKeyring, logbook.Path, backup.StatusPath, "runtime.dev_tools"} {
		if !strings.Contains(p.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{h + agyLauncherPath, h + openCodePluginPath, h + "/.config/opencode/AGENTS.md", PrimerPath, BinaryPath} {
		if s.has(file) {
			t.Errorf("left %s", file)
		}
	}
	for _, file := range []string{h + agyDir + "/agy", h + "/.opencode/bin/opencode", h + "/.local/bin/opencode", h + "/.agents/skills/work/SKILL.md", h + "/.codex/config.toml", h + "/.codex/AGENTS.md.keelbox-1.bak", ghKeyring, logbook.Path, backup.StatusPath} {
		if !s.has(file) {
			t.Errorf("lost %s", file)
		}
	}
	if s.content(h+agyHooksPath) != `{"personal": {"number":9007199254740993}}` || s.content(h+"/.codex/AGENTS.md") != settings || s.content(h+"/.claude/CLAUDE.md") != settings || s.content(h+"/.gemini/AGENTS.md") != PrimerBlock("edited").Render("")+settings {
		t.Fatal("lost personal content", p)
	}
}

func TestUninstallEditedAgentHooksKeepBinary(t *testing.T) {
	for _, rel := range []string{agyHooksPath, openCodePluginPath} {
		s, e := installedBox(t)
		file := e.AgentUser().Home + rel
		data := "edited " + BinaryPath
		s.Files[file] = &system.FakeFile{Data: []byte(data), Mode: 0600, Owner: "agent", Group: "agent"}
		p := removalPlan(t, e)
		if !slices.Contains(p.Remaining, file) || !slices.Contains(p.Remaining, BinaryPath) {
			t.Fatal(p)
		}
		if err := p.Run(t.Context(), e, func() error { return nil }); err != nil || !s.has(BinaryPath) || s.content(file) != data {
			t.Fatal(err, p)
		}
	}
}

func TestUninstallRefusesReplacementAgent(t *testing.T) {
	s, e := installedBox(t)
	s.AddUser("agent", 1500)
	if _, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin", RemoveAgent: true}); err == nil || !strings.Contains(err.Error(), accountPath("agent")) {
		t.Fatal(err)
	}
}

func TestUninstallKeepsMasksWithoutEvidence(t *testing.T) {
	for _, damage := range []string{"missing", "writable", "changed after plan"} {
		t.Run(damage, func(t *testing.T) {
			s, e := installedBox(t)
			switch damage {
			case "missing":
				delete(s.Files, BeforePath)
			case "writable":
				s.Files[BeforePath].Mode = 0666
			}
			p := removalPlan(t, e)
			if damage == "changed after plan" {
				delete(s.Files, BeforePath)
			} else if !strings.Contains(p.String(), "Sleep masks") {
				t.Fatal(p)
			}
			err := p.Run(t.Context(), e, func() error { return nil })
			if (err != nil) != (damage == "changed after plan") {
				t.Fatal(err)
			}
			for _, target := range SleepTargets {
				if !s.units["masked:"+target] {
					t.Errorf("unmasked %s", target)
				}
			}
		})
	}
}

func TestUninstallSharedHookJSON(t *testing.T) {
	managed := `"Managed by keelbox":` + string(agyHook)
	const personal = `"other": {"id":9007199254740993}`
	for _, tc := range []struct {
		before, after string
		match         bool
	}{
		{"{" + managed + "}", "", true},
		{"{" + managed + ", " + personal + "}", "{ " + personal + "}", true},
		{"{" + personal + ", " + managed + ", " + personal + "}", "{" + personal + ", " + personal + "}", true},
		{"{" + personal + ", " + managed + "}", "{" + personal + "}", true},
		{"{" + managed + ", " + managed + "}", "", false},
		{"{" + personal + "}", "", false},
		{"{" + managed, "", false},
	} {
		if got, ok := withoutAgyHook([]byte(tc.before)); ok != tc.match || string(got) != tc.after {
			t.Errorf("removing from %q gave %q, match %v", tc.before, got, ok)
		}
	}
}

func TestUninstallUpgradeWithFeaturesOff(t *testing.T) {
	for _, off := range []string{"docker", "previews", "backup", "recovery", "all"} {
		t.Run(off, func(t *testing.T) {
			s, e := oldBox(t)
			c := e.Cfg
			if off == "docker" || off == "all" {
				c.Runtime.Docker = new(false)
			}
			if off == "previews" || off == "all" {
				c.Previews.Enabled = new(false)
			}
			if off == "backup" || off == "all" {
				c.Backup = config.Backup{}
			}
			if off == "recovery" || off == "all" {
				c.Sessions.Recovery = new(false)
			}
			if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
				t.Fatal(err, res.Failed)
			}
			before := c.Hash()
			p := removalPlan(t, e)
			if len(p.Remaining) != 0 || before != c.Hash() || !strings.Contains(p.String(), "past UFW") {
				t.Errorf("remaining %v, config changed %t, guard warning %t", p.Remaining, before != c.Hash(), strings.Contains(p.String(), "past UFW"))
			}
			if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			for file, phase := range removalRules(e) {
				if isUnit(file) && s.has(file) && phase != keep {
					t.Errorf("left %s", file)
				}
			}
		})
	}
}

func TestUninstallWarnsWhenStoppingEditedGuard(t *testing.T) {
	s, e := oldBox(t)
	e.Cfg.Runtime.Docker = new(false)
	delete(s.Files, dockerGuardScript)
	s.Files[dockerGuardUnit].Data = append(s.Files[dockerGuardUnit].Data, "# my edit\n"...)
	p := removalPlan(t, e)
	if strings.Contains(p.String(), "keelbox apply ") {
		t.Error("apply would leave the disabled feature alone")
	}
	if !slices.Contains(p.Remaining, dockerGuardUnit) || !strings.Contains(p.String(), "past UFW") || !strings.Contains(p.String(), "Docker restart") {
		t.Fatal("missing warning about disabling the edited guard")
	}
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil || !s.has(dockerGuardUnit) || !s.Ran("systemctl disable --now "+dockerGuardName) {
		t.Fatal("edited guard should be disabled and kept", err)
	}
}

func TestUninstallLockedImageUser(t *testing.T) {
	s, e := installedBox(t)
	const undo = "sudo usermod --unlock ubuntu && sudo chage -E -1 ubuntu"
	p := removalPlan(t, e).String()
	if !strings.Contains(p, "ubuntu stays locked") || !strings.Contains(p, undo) {
		t.Error("no undo for the locked image account")
	}
	s.AddFile("/etc/shadow", "ubuntu:!:20000:0:99999:7:::\n", 0640)
	if strings.Contains(removalPlan(t, e).String(), undo) {
		t.Error("suggested unlocking an account which is not expired")
	}
}

func TestDockerOffWithRunningUserManager(t *testing.T) {
	for _, tmux := range []bool{true, false} {
		s, e := oldBox(t)
		u := e.AgentUser()
		e.Cfg.Runtime.Docker = new(false)
		if tmux {
			s.tmuxEnv = map[string]string{"PATH": agentEnvPath(u), "DOCKER_HOST": DockerHost(u.UID), "@keelbox-decided": "1"}
		}
		var log strings.Builder
		e.Log = &log
		for pass := range 2 {
			res, err := engine.Apply(t.Context(), e, All())
			if err != nil || len(res.Failed) > 0 || pass == 1 && len(res.Changes) > 0 {
				t.Fatalf("tmux %t, pass %d: %v, failed %v, changes %v", tmux, pass, err, res.Failed, res.Changes)
			}
			if envValue(s.userEnv, "DOCKER_HOST") != "" || s.tmuxEnv["DOCKER_HOST"] != "" {
				t.Fatalf("manager %q, tmux %v", s.userEnv, s.tmuxEnv)
			}
		}
		if strings.Count(log.String(), "DOCKER_HOST") != 1 || !strings.Contains(log.String(), "no longer get DOCKER_HOST") {
			t.Error("expected one note about the user services", log.String())
		}
	}
}

func TestDockerOffKeepsAValueSetByHand(t *testing.T) {
	s, e := oldBox(t)
	u := e.AgentUser()
	e.Cfg.Runtime.Docker = new(false)
	s.userEnvByHand = "DOCKER_HOST=" + DockerHost(u.UID)
	var log strings.Builder
	e.Log = &log
	for pass := range 2 {
		res, err := engine.Apply(t.Context(), e, All())
		if err != nil || len(res.Failed) > 0 || pass == 1 && len(res.Changes) > 0 {
			t.Fatalf("pass %d: %v, failed %v, changes %v", pass, err, res.Failed, res.Changes)
		}
	}
	if got := log.String(); strings.Contains(got, "no longer get DOCKER_HOST") || strings.Count(got, "lose DOCKER_HOST at the next restart") != 1 {
		t.Error("the note must not claim what the reload did not do", got)
	}
}

func TestEverythingToBasicsAndBack(t *testing.T) {
	s, e := installedBox(t)
	u := e.AgentUser()
	full := e.Cfg
	s.tmuxEnv = map[string]string{"PATH": agentEnvPath(u), "DOCKER_HOST": DockerHost(u.UID)}
	s.Files[u.Home+"/.local/share/docker"] = &system.FakeFile{Owner: u.Name, Dir: true}
	start := config.Starter{Box: full.Box, Keys: []string{adminKey}, Basics: true}
	data, err := start.Render()
	if err != nil {
		t.Fatal(err)
	}
	basics, err := config.Parse([]byte(data), "test.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*config.Config{basics, full} {
		e.Cfg = c
		if !c.Docker() {
			it, ok := runtimeImpactItem(impactOf(t, s, "runtime: {docker: false}\n"), "docker")
			if !ok || !strings.Contains(it.Detail, "updates") || !strings.Contains(it.Detail, "guard") {
				t.Errorf("missing change to Docker maintenance: %+v", it)
			}
		}
		if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
			t.Fatal(err, res.Failed)
		}
		for name, val := range map[string]string{"shell": s.content(u.Home + "/.bashrc"), "environment.d": s.content(u.Home + "/" + EnvironmentD)} {
			if strings.Contains(val, "DOCKER_HOST=") != c.Docker() {
				t.Errorf("%s with Docker %t: %s", name, c.Docker(), val)
			}
		}
		if got := envValue(s.userEnv, "DOCKER_HOST"); (got != "") != c.Docker() || c.Docker() && got != DockerHost(u.UID) {
			t.Errorf("manager with Docker %t: %q", c.Docker(), got)
		}
		if got := s.tmuxEnv["DOCKER_HOST"]; (got != "") != c.Docker() || c.Docker() && got != DockerHost(u.UID) {
			t.Errorf("tmux with Docker %t: %q", c.Docker(), got)
		}
		p := removalPlan(t, e)
		if len(p.Remaining) != 0 || !strings.Contains(p.String(), "System Docker and its data") || !strings.Contains(p.String(), "agent's rootless Docker data") {
			t.Errorf("Docker %t: remaining %v or missing Docker data", c.Docker(), p.Remaining)
		}
		if c.Docker() {
			if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			if s.has(dockerGuardUnit) {
				t.Fatal("left guard")
			}
		}
	}
}

func TestUninstallDockerGuard(t *testing.T) {
	for _, version := range []string{"0.7.0", "0.7.1", "current"} {
		t.Run(version, func(t *testing.T) {
			s, e := installedBox(t)
			if version != "current" {
				s, e = oldBox(t)
				if version == "0.7.0" {
					delete(s.units, "enabled:"+dockerGuardEarly)
					delete(s.units, dockerGuardEarly)
				} else {
					// 0.7.1 has the early unit and bridge cache but no receipts.
					s.AddFile(unitDir+dockerGuardEarly, dockerGuardEarlyText, 0644)
					s.AddFile(dockerGuardUnit, dockerGuardUnitText, 0644)
					s.AddFile(dockerGuardScript, dockerGuardScriptText(e.Cfg), 0755)
					s.AddFile(dockerBridges, "# Managed by keelbox.\nlxdbr7\n", 0600)
					s.AddFile(dockerMarker6, "# Managed by keelbox.\n", 0600)
				}
			}
			// A previous setup may have turned Docker management off.
			e.Cfg.Runtime.Docker = new(false)
			for _, ipt := range []string{"iptables", "ip6tables"} {
				s.On(ipt+" -w 10 -S FORWARD", system.Result{ExitCode: 1, Stderr: "table 'filter' is incompatible"})
			}
			s.Calls = nil
			p := removalPlan(t, e)
			if !strings.Contains(p.String(), "past UFW immediately") || !s.guardLoaded || s.Ran("sh -s -- remove") {
				t.Fatal("unexpected plan", p)
			}
			removed := 0
			s.OnFunc("sh -s -- remove", func(c system.Cmd) (system.Result, error) {
				removed++
				if !s.guardLoaded || !s.has(dockerGuardScript) || !s.has(dockerGuardUnit) ||
					s.units[dockerGuardName] || s.units["enabled:"+dockerGuardName] || s.units["enabled:"+dockerGuardEarly] ||
					s.nftLoaded != "" || string(c.Stdin) != dockerGuardScriptText(e.Cfg) {
					t.Error("wrong guard removal order or script", s.Commands())
				}
				return s.run(c)
			})
			for range 2 {
				if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				p = removalPlan(t, e)
			}
			if removed != 1 || s.guardLoaded || !s.units["docker.service"] || s.Ran("systemctl restart docker") ||
				s.Ran("systemctl stop docker") || s.Ran(dockerGuardScript) || s.Ran("ufw disable") {
				t.Fatal("expected one cleanup without touching Docker or UFW", s.Commands())
			}
			for _, file := range []string{dockerGuardUnit, unitDir + dockerGuardEarly, dockerGuardScript, dockerBridges, dockerMarker4, dockerMarker6} {
				if s.has(file) || slices.Contains(p.Remaining, file) {
					t.Errorf("left %s", file)
				}
			}
			for _, ipt := range []string{"iptables", "ip6tables"} {
				if !s.Ran(ipt+" -w 10 -S KEELBOX-DOCKER") || s.Ran(ipt+" -w 10 -S FORWARD") {
					t.Errorf("expected only a %s guard chain check", ipt)
				}
			}
		})
	}
}

func TestUninstallDockerGuardMissingCommand(t *testing.T) {
	s, e := installedBox(t)
	var log strings.Builder
	e.Log = &log
	s.On("iptables", system.Result{ExitCode: -1})
	if err := removalPlan(t, e).Run(t.Context(), e, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if !s.Ran("ip6tables -w 10 -S KEELBOX-DOCKER") || s.has(dockerGuardScript) ||
		!strings.Contains(log.String(), "iptables") || !strings.Contains(log.String(), "next reboot") {
		t.Fatal("missing command should warn and continue", log.String())
	}
}

func TestUninstallDockerGuardEdits(t *testing.T) {
	s, e := installedBox(t)
	for _, file := range []string{dockerBridges, dockerMarker4, dockerMarker6} {
		delete(s.Files, file)
	}
	const edited = "#!/bin/sh\n# Owner's replacement\nexit 1\n"
	s.Files[dockerGuardScript].Data = []byte(edited)
	for _, unit := range []string{dockerGuardUnit, unitDir + dockerGuardEarly} {
		s.Files[unit].Data = append(s.Files[unit].Data, "# edited\n"...)
	}
	p := removalPlan(t, e)
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if s.content(dockerGuardScript) != edited || s.Ran(dockerGuardScript) || !s.Ran("sh -s -- remove") || s.guardLoaded {
		t.Fatal("expected cleanup without running or deleting the edited script")
	}
	for _, file := range []string{dockerGuardScript, dockerGuardUnit, unitDir + dockerGuardEarly} {
		if !s.has(file) || !strings.Contains(p.String(), file+" (edited") {
			t.Errorf("expected %s to stay and be named", file)
		}
	}
}

func TestUninstallDockerGuardState(t *testing.T) {
	for _, file := range []string{dockerBridges, dockerMarker4, dockerMarker6} {
		s, e := installedBox(t)
		p := removalPlan(t, e)
		s.Files[file].Data = []byte("changed after confirmation\n")
		if _, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"}); err == nil ||
			!strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "keelbox uninstall "+e.Cfg.Box) || s.nftLoaded == "" {
			t.Errorf("planning with unverified %s: %v", file, err)
		}
		if err := p.Run(t.Context(), e, func() error { return nil }); err == nil || !s.has(file) || s.Ran("sh -s -- remove") || !s.guardLoaded {
			t.Errorf("expected a change to %s to stop guard removal", file)
		}
	}
}

func TestUninstallDockerGuardFailure(t *testing.T) {
	for _, tc := range []struct {
		cmd string
		res system.Result
	}{
		{"systemctl disable --now " + dockerGuardEarly, system.Result{ExitCode: 1}},
		{"systemctl disable --now " + dockerGuardName, system.Result{ExitCode: 1}},
		{"sh -s -- remove", system.Result{ExitCode: 1}},
		{"ip6tables -w 10 -S KEELBOX-DOCKER", system.Result{Stdout: simDockerGuard}},
		{"iptables -w 10 -S KEELBOX-DOCKER", system.Result{ExitCode: 4}},
		{"ip6tables -w 10 -S KEELBOX-DOCKER", system.Result{ExitCode: 1, Stderr: "table 'filter' is incompatible"}},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			s, e := installedBox(t)
			p := removalPlan(t, e)
			s.On(tc.cmd, tc.res)
			if err := p.Run(t.Context(), e, func() error { return nil }); err == nil {
				t.Fatal("uninstall succeeded with a guard left")
			}
			if !s.has(dockerGuardScript) || !s.has(dockerGuardUnit) || !s.units["docker.service"] ||
				strings.HasPrefix(tc.cmd, "systemctl") && (!s.guardLoaded || s.Ran("sh -s -- remove")) {
				t.Fatal("cleanup ran too soon or removed files needed for retry")
			}
			s.OnFunc(tc.cmd, s.run)
			if err := removalPlan(t, e).Run(t.Context(), e, func() error { return nil }); err != nil || s.guardLoaded || s.has(dockerGuardScript) {
				t.Fatal("retry failed", err)
			}
		})
	}
}
