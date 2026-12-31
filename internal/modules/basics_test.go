package modules

import (
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/agentcli"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
)

func TestBasicsConverges(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		tailscale bool
	}{
		{config.InternetOnly, false},
		{config.OutboundOpen, true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			start := config.Starter{
				Box: "acme", Keys: []string{adminKey}, Agents: agentcli.IDs(),
				Basics: true, NoTailscale: !tc.tailscale, Outbound: tc.mode,
			}
			text, err := start.Render()
			if err != nil {
				t.Fatal(err)
			}
			c, err := config.Parse([]byte(text), "acme.yaml")
			if err != nil {
				t.Fatal(err)
			}
			if !c.Tmux() || !c.FirewallEnabled() || !c.UnattendedUpgrades() || c.DoctorSchedule() != "hourly" ||
				c.Tailscale() != tc.tailscale || c.Host.Firewall.Outbound != tc.mode || !slices.Equal(c.Agents, agentcli.IDs()) {
				t.Fatal(text)
			}
			if c.Docker() || c.GH() || c.Node() || c.DevTools() || c.PrimerEnabled() || c.PreviewsEnabled() ||
				c.BackupEnabled() || len(c.Notify.Channels) > 0 || c.ReportsEnabled() || c.RemoteControl() ||
				c.TmuxRecovery() || c.TmuxStartOnBoot() || c.SessionWelcome() || c.Watchdog() || c.RebootsItself() {
				t.Fatal(text)
			}

			s := newSim(t)
			s.tmuxEnv = map[string]string{"PATH": "/usr/bin"}
			s.netLinks = `[{"ifname":"eth0","addr_info":[{"local":"10.0.0.5","prefixlen":24}]}]`
			s.AddFile(resolvConfPath, "nameserver 10.0.0.1\n", 0644)
			e := simEnv(t, s, c)
			ctx := t.Context()
			for _, it := range engine.Plan(ctx, e, All()) {
				if it.Err != nil {
					t.Errorf("plan %s/%s: %v", it.Module, it.Step, it.Err)
				}
				if it.OK {
					continue
				}
				switch it.Module {
				case "previews", "backup", "notify", "primer":
					t.Errorf("unexpected %s/%s", it.Module, it.Step)
				case "access":
					if !tc.tailscale {
						t.Errorf("unexpected %s", it.Step)
					}
				}
				for _, prefix := range []string{"swap", "sysctl", "docker", "agent-docker", "gh-", "mise", "tmux-boot", "tmux-restore", "tmux-resurrect", "claude-remote", "reports-dir", "conversations-", "agent-events-dir", "events-service-", "events-path", "agent-oom-policy-"} {
					if strings.HasPrefix(it.Step, prefix) {
						t.Errorf("unexpected %s/%s: %s", it.Module, it.Step, it.Detail)
					}
				}
			}
			for i := range 2 {
				res, err := engine.Apply(ctx, e, All())
				if err != nil || len(res.Failed) > 0 || i == 1 && len(res.Changes) > 0 {
					t.Fatalf("apply %d: %v, failures %v, changes %v", i+1, err, res.Failed, res.Changes)
				}
			}
			for _, file := range []string{unitDir + dockerGuardEarly, dockerGuardUnit, dockerGuardScript, dockerBridges, dockerMarker4, dockerMarker6} {
				if s.has(file) {
					t.Errorf("basics installed %s", file)
				}
			}
			if s.guardLoaded || s.units["enabled:"+dockerGuardEarly] || s.units["enabled:"+dockerGuardName] {
				t.Error("basics enabled the Docker guard")
			}
			for _, it := range engine.Plan(ctx, e, All()) {
				if !it.OK || it.Err != nil {
					t.Errorf("still pending: %+v", it)
				}
			}
			for _, file := range []string{"/home/agent/.bashrc", "/home/agent/" + EnvironmentD} {
				if strings.Contains(s.content(file), "DOCKER_HOST") {
					t.Errorf("Docker is off but %s sets DOCKER_HOST", file)
				}
			}
			if _, set := s.tmuxEnv["DOCKER_HOST"]; set || strings.Contains(s.userEnv, "DOCKER_HOST") {
				t.Error("Docker is off but the running environment sets DOCKER_HOST")
			}
			for _, pkg := range []string{"build-essential", "pkg-config", "jq", "zip", "unzip", "htop", "ncdu", "fd-find", "python3-pil", "docker-ce", "gh"} {
				if s.pkgs[pkg] != "" {
					t.Errorf("installed %s", pkg)
				}
			}
			if s.pkgs["tmux"] == "" || !s.units["keelbox-doctor.timer"] || !s.has(sshdDropIn) || !s.has("/home/agent/.ssh/authorized_keys") || !s.has("/home/admin/.ssh/authorized_keys") {
				t.Error("missing tmux, hourly check or key-only SSH")
			}
			checked := map[string]bool{}
			for _, f := range engine.Doctor(ctx, e, All()) {
				if f.Level == engine.LevelFail {
					t.Errorf("doctor %s/%s: %s", f.Module, f.Check, f.Detail)
				}
				if f.Module == "agents" && f.Level == engine.LevelOK {
					checked[f.Check] = true
				}
			}
			for _, id := range agentcli.IDs() {
				if !checked[id] {
					t.Errorf("doctor did not verify %s", id)
				}
			}

			// A channel needs the agent event reader even with reports off.
			// Turning development tools back on should work independently.
			c.Notify.Channels = []config.Channel{{Name: "phone", Type: "ntfy", TopicFile: "/root/ntfy.topic"}}
			c.Runtime.DevTools = nil
			s.AddFile("/root/ntfy.topic", "example", 0600)
			res, err := engine.Apply(ctx, e, All())
			if err != nil || len(res.Failed) > 0 || !s.units[eventsPath] || s.pkgs["build-essential"] == "" || !s.has(sysctlFile) || c.Docker() || c.Node() {
				t.Fatalf("adding notifications and tools: %v, failures %v, changes %v", err, res.Failed, res.Changes)
			}
		})
	}
}
