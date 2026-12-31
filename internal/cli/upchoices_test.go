package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
)

func TestUpNewBoxChoices(t *testing.T) {
	for _, tc := range []struct {
		setup, mode string
		input       *string
	}{
		{"Just the basics", config.InternetOnly, script("2", "2", "y", "")},
		{"Everything", config.OutboundOpen, script("", "2", "y", "y", "2")},
	} {
		t.Run(tc.setup, func(t *testing.T) {
			laptopKey(t, isolate(t))
			r := &fakeRunner{}
			code, out := upWithChoices(t, r, tc.input, "up", "lab", "--provider", "ssh", "--host", "203.0.113.7", "--ssh-user", "ubuntu", "--skip-sign-in", "--yes")
			if code != 0 {
				t.Fatalf("exit %d\n%s", code, out)
			}
			if os.Getenv("SHOW") != "" {
				t.Log(out)
			}
			cfg, st := loadBox(t, "lab")
			full := tc.setup == "Everything"
			if cfg.Host.Firewall.Outbound != tc.mode || !cfg.Tailscale() || cfg.Docker() != full || cfg.Node() != full ||
				cfg.GH() != full || cfg.PreviewsEnabled() != full || cfg.TmuxRecovery() != full || st.OfferRemoteControl || cfg.RemoteControl() {
				t.Fatal(out)
			}
			network := "The internet only. To change it, run keelbox network lab --open"
			if full {
				network = "The internet and the local network. To change it, run keelbox network lab --internet-only"
			}
			for _, want := range []string{
				"Everything", "Just the basics", "Use Tailscale to reach the box?",
				"The internet only", "The internet and the local network",
				"setup       " + tc.setup, "outbound    " + network, "Install scripts run as root.",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q:\n%s", want, out)
				}
			}
			if !full {
				_, afterSetup, ok := strings.Cut(out, "Which agents")
				if !ok {
					t.Fatal(out)
				}
				afterSetup = strings.Replace(afterSetup, "system Docker containers on bridge networks", "", 1)
				for _, unexpected := range []string{"Install the GitHub CLI", "Docker", "Node", "after the Claude Code sign-in", "previews on the tailnet"} {
					if strings.Contains(afterSetup, unexpected) {
						t.Errorf("offered %s after choosing basics:\n%s", unexpected, out)
					}
				}
			}
		})
	}
}

func TestUpChoicesBeforeAnyWork(t *testing.T) {
	for _, args := range [][]string{nil, {"--outbound="}, {"--outbound", "yes"}, {"--outbound", "open", "--setup", "small"},
		{"--outbound", "open", "--setup", "basics", "--gh"},
		{"--outbound", "open", "--setup", "basics", "--remote-control"},
	} {
		laptopKey(t, isolate(t))
		r := &fakeRunner{}
		cmd := []string{"up", "lab", "--provider", "ssh", "--host", "203.0.113.7", "--yes"}
		code, out := upWithChoices(t, r, nil, append(cmd, args...)...)
		if code != 2 || len(r.calls)+len(r.looks) != 0 || isKnown("lab") || !strings.Contains(out, "keelbox up lab --provider ssh --host 203.0.113.7 ") || !strings.Contains(out, "--outbound ") || !strings.HasSuffix(out, " --yes\n") {
			t.Errorf("%v: exit %d, %v %v\n%s", args, code, r.calls, r.looks, out)
		}
	}
}

func TestUpBasicsPending(t *testing.T) {
	laptopKey(t, isolate(t))
	r := &fakeRunner{}
	code, out := upWithChoices(t, r, nil, "up", "lab", "--provider", "cloud-init", "--yes", "--setup", "basics", "--outbound", "internet-only", "--tailscale=false")
	if code != exitNeedsYou || !strings.Contains(out, "Just the basics") || !strings.Contains(out, "The internet only") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	code, out = upWithChoices(t, r, nil, "up", "lab", "--host", "203.0.113.7", "--skip-sign-in")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	cfg, _ := loadBox(t, "lab")
	if cfg.Host.Firewall.Outbound != config.InternetOnly || cfg.Docker() || cfg.GH() || cfg.Node() || cfg.Tailscale() {
		t.Fatal(out)
	}
}

func TestUpOldConfigStillOpen(t *testing.T) {
	isolate(t)
	register(t, config.StarterFor("lab", "ssh"))
	path := boxConfigPath("lab")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(string(data), "outbound: open", "# outbound: open", 1)
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	code, out := upWithChoices(t, &fakeRunner{}, nil, "up", "lab", "--skip-sign-in")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	cfg, _ := loadBox(t, "lab")
	if cfg.Host.Firewall.Outbound != config.OutboundOpen || !cfg.Docker() || !cfg.Node() {
		t.Fatal(out)
	}
}

func TestUpNetworkDraft(t *testing.T) {
	for _, old := range []bool{true, false} {
		laptopKey(t, isolate(t))
		d := upDraft{Box: "lab", Answers: map[string]string{
			"provider": "ssh", "host": "203.0.113.7", "ssh-user": "ubuntu", "outbound": "open",
			"agents": "none", "tailscale": "false", "gh": "true", "auto-reboot": "nightly",
		}}
		input, mode := script("2", "1"), config.InternetOnly
		if !old {
			d.Answers["setup"] = "basics"
			d.Answers["auto-reboot"] = "never"
			d.Answers["gh"] = "false"
			input, mode = script(), config.OutboundOpen
		}
		if err := d.save(); err != nil {
			t.Fatal(err)
		}
		code, out := upWithChoices(t, &fakeRunner{}, input, "up", "lab", "--skip-sign-in", "--yes")
		if code != 0 || strings.Contains(out, "What may agents reach") != old || strings.Contains(out, "What should keelbox set up") != old {
			t.Fatalf("exit %d, old draft %v:\n%s", code, old, out)
		}
		cfg, _ := loadBox(t, "lab")
		if cfg.Host.Firewall.Outbound != mode || cfg.GH() || cfg.RebootsItself() || cfg.Docker() || cfg.Tailscale() || len(cfg.Agents) > 0 {
			t.Fatal(out)
		}
	}
}

func TestUpChangeSetupDraft(t *testing.T) {
	start := func(t *testing.T, input *string, flags ...string) {
		t.Helper()
		askingReboots(t)
		laptopKey(t, isolate(t))
		args := []string{"up", "lab", "--provider", "ssh", "--host", "203.0.113.7", "--ssh-user", "ubuntu",
			"--agents", "claude-code", "--tailscale=false", "--outbound", "open"}
		code, out := upWithChoices(t, &fakeRunner{}, input, append(args, flags...)...)
		if _, ok := loadDraft(); !ok || code != 0 || isKnown("lab") {
			t.Fatalf("expected a draft, exit %d\n%s", code, out)
		}
	}
	t.Run("basics to everything", func(t *testing.T) {
		start(t, script("n"), "--setup", "basics")
		code, out := upWithChoices(t, &fakeRunner{}, script("y", "2"), "up", "lab", "--setup", "everything", "--skip-sign-in", "--yes")
		if code != 0 || !strings.Contains(out, "Install the GitHub CLI") || !strings.Contains(out, "after the Claude Code sign-in") ||
			!strings.Contains(out, "When should the box restart") {
			t.Fatalf("exit %d\n%s", code, out)
		}
		cfg, _ := loadBox(t, "lab")
		if !cfg.GH() || cfg.Host.AutoReboot != config.AutoRebootWeekly {
			t.Fatal(out)
		}
	})
	t.Run("earlier basics draft", func(t *testing.T) {
		askingReboots(t)
		laptopKey(t, isolate(t))
		d := upDraft{Box: "lab", Answers: map[string]string{
			"provider": "ssh", "host": "203.0.113.7", "ssh-user": "ubuntu", "outbound": "open",
			"setup": "basics", "agents": "claude-code", "tailscale": "false",
			"gh": "false", "remote-control": "false", "auto-reboot": "never",
		}}
		if err := d.save(); err != nil {
			t.Fatal(err)
		}
		code, out := upWithChoices(t, &fakeRunner{}, script("2"), "up", "lab", "--setup", "everything", "--gh=false", "--skip-sign-in", "--yes")
		if code != 0 || strings.Contains(out, "Install the GitHub CLI") || !strings.Contains(out, "after the Claude Code sign-in") ||
			!strings.Contains(out, "When should the box restart") {
			t.Fatalf("exit %d\n%s", code, out)
		}
	})
	t.Run("everything to basics and back", func(t *testing.T) {
		start(t, script("y", "2", "n"), "--setup", "everything", "--remote-control")
		code, out := upWithChoices(t, &fakeRunner{}, script("n"), "up", "lab", "--setup", "basics")
		if code != 0 || !strings.Contains(out, "Just the basics") || !strings.Contains(out, "manually: you run keelbox reboot lab") ||
			strings.Contains(out, "the GitHub CLI") || strings.Contains(out, "claude app") {
			t.Fatalf("exit %d\n%s", code, out)
		}
		code, out = upWithChoices(t, &fakeRunner{}, new(string), "up", "lab", "--setup", "everything", "--skip-sign-in", "--yes")
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		cfg, _ := loadBox(t, "lab")
		if !cfg.GH() || !cfg.RemoteControl() || cfg.Host.AutoReboot != config.AutoRebootWeekly {
			t.Fatal(out)
		}
	})
	t.Run("current reboot flag overrides draft in basics", func(t *testing.T) {
		start(t, script("y", "1", "n"), "--setup", "everything")
		code, out := upWithChoices(t, &fakeRunner{}, new(string), "up", "lab", "--setup", "basics", "--auto-reboot", "weekly", "--skip-sign-in", "--yes")
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		if cfg, _ := loadBox(t, "lab"); cfg.Host.AutoReboot != config.AutoRebootWeekly {
			t.Fatal(out)
		}
	})
	t.Run("explicit flags", func(t *testing.T) {
		start(t, script("n"), "--setup", "basics", "--gh=false", "--auto-reboot", "never")
		code, out := upWithChoices(t, &fakeRunner{}, new(string), "up", "lab", "--setup", "everything", "--remote-control=false", "--skip-sign-in", "--yes")
		if code != 0 || strings.Contains(out, "Install the GitHub CLI") || strings.Contains(out, "after the Claude Code sign-in") {
			t.Fatalf("exit %d\n%s", code, out)
		}
		cfg, _ := loadBox(t, "lab")
		if cfg.GH() || cfg.RemoteControl() || cfg.RebootsItself() {
			t.Fatal(out)
		}
	})
}

func TestUpChoicesWithExistingAccounts(t *testing.T) {
	key := laptopKey(t, isolate(t))
	args := []string{"up", "lab", "--provider", "ssh", "--host", "203.0.113.7:2222", "--ssh-user", "ubuntu", "--ssh-key", key,
		"--agents", "none", "--tailscale=false", "--skip-sign-in", "--yes", "--adopt"}
	r := &accountRunner{}
	// Missing outbound access stops even the inspection. Supplying it
	// still does not give consent to either existing account.
	for _, tc := range []struct {
		extra []string
		want  string
	}{
		{nil, "--outbound"},
		{[]string{"--setup", "basics", "--outbound", "internet-only"}, "users.agent.reuse_existing:"},
	} {
		code, out := upWithChoices(t, r, nil, append(args, tc.extra...)...)
		if code != 2 || !strings.Contains(out, tc.want) || len(r.calls) != 0 || isRegistered("lab") {
			t.Fatalf("unattended setup exited %d with calls %v\n%s", code, r.calls, out)
		}
	}
	code, out := upWithChoices(t, r, script("2", "", "n", "owner", "y"), args...)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	rest := out
	for _, want := range []string{"What should keelbox set up?", "What may agents reach from this box?", "Reuse admin", "Reuse agent", "sets up the owner and agent accounts and installs tmux."} {
		var found bool
		_, rest, found = strings.Cut(rest, want)
		if !found {
			t.Fatalf("missing or misplaced %q\n%s", want, out)
		}
	}
	c, _ := loadBox(t, "lab")
	if c.Target.SSH.User != "owner" || c.Target.SSH.Port != 2222 || c.Users.Admin.ReuseExisting != "" || c.Users.Agent.ReuseExisting == "" ||
		c.Docker() || c.DevTools() || c.Host.Firewall.Outbound != config.InternetOnly {
		t.Fatal(out)
	}
}

func TestUpConfiguredFlags(t *testing.T) {
	isolate(t)
	cmd, _ := findCmd("up")
	keys := map[string]string{
		"agent-permissions": "users.agent.permissions", "gh": "runtime.gh", "auto-reboot": "host.auto_reboot",
		"git-name": "users.agent.git.name", "git-email": "users.agent.git.email", "public-ssh": "host.firewall.public_ssh",
		"lan-ports": "host.firewall.allow", "limits": "users.agent.limits",
	}
	for _, flag := range flagNames(cmd) {
		name := strings.TrimPrefix(flag, "--")
		switch name {
		case "name", "yes", "verbose", "skip-sign-in", "adopt": // invocation only
			continue
		case "outbound": // checked separately on resume
			continue
		}
		var out strings.Builder
		w := wizard{out: &out, o: options{set: map[string]bool{name: true}}}
		w.ignoredFlags("lab", &config.Config{})
		if !strings.Contains(out.String(), flag) || !strings.Contains(out.String(), keys[name]) || !strings.Contains(out.String(), "keelbox apply lab") {
			t.Errorf("configured box silently ignores %s or omits the key: %s", flag, out.String())
		}
	}
}
