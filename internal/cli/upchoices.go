package cli

import (
	"fmt"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
)

const (
	everything   = "Everything"
	basics       = "Just the basics"
	internetOnly = "The internet only"
	localNetwork = "The internet and the local network"
)

// Check before asking for credentials, probing the target or making keys.
// An existing box (including a pending cloud-config) already has answers.
func (w *wizard) checkNewBoxFlags() error {
	if w.o.set["outbound"] || !w.p.Interactive() {
		if w.o.outbound != config.InternetOnly && w.o.outbound != config.OutboundOpen {
			return fmt.Errorf("choose --outbound internet-only or --outbound open for a new box. For example, run %s",
				w.upCommand(map[string]string{"outbound": config.InternetOnly}))
		}
	}
	if w.o.set["setup"] {
		return w.checkSetup(w.o.setup)
	}
	return nil
}

func (w *wizard) checkSetup(setup string) error {
	switch setup {
	case "everything":
	case "basics":
		gh := w.o.set["gh"] && w.o.gh && !w.drafted["gh"]
		remote := w.o.remoteControl && !w.drafted["remote-control"]
		if gh || remote {
			return fmt.Errorf("the GitHub CLI and Remote Control need Everything during setup. Run %s",
				w.upCommand(map[string]string{"setup": "everything"}))
		}
	default:
		return fmt.Errorf("choose --setup everything or --setup basics. For example, run %s",
			w.upCommand(map[string]string{"setup": "everything"}))
	}
	return nil
}

func (w *wizard) askSetup(a *answers) error {
	setup := w.o.setup
	if setup == "" {
		setup = "everything"
		if w.p.Interactive() {
			w.hint("Both set up admin and agent accounts, SSH keys, a firewall and updates.")
			choices := []prompt.Choice{
				{Key: "everything", Label: everything, Detail: "This adds Docker, Node, build tools and tmux recovery."},
				{Key: "basics", Label: basics, Detail: "You get your agents, tmux and an hourly check."},
			}
			i, err := w.p.Choose("What should keelbox set up?", choices, 0)
			if err != nil {
				return err
			}
			setup = choices[i].Key
			if err := w.checkSetup(setup); err != nil {
				return err
			}
		}
	}
	a.starter.Basics = setup == "basics"
	if w.draft != nil {
		w.draft.ExplicitSetupAnswers = true
	}
	w.remember("setup", setup)
	return nil
}

func (w *wizard) askOutbound(a *answers) error {
	mode := w.o.outbound
	if mode == "" {
		w.hint("Press Enter for the internet only. This limits direct access to your home or office network and to Tailscale peers.")
		w.hint("The rule covers every account except root and also limits system Docker containers on bridge networks. Replies and queries to configured DNS servers still pass.")
		choices := []prompt.Choice{
			{Key: config.InternetOnly, Label: internetOnly},
			{Key: config.OutboundOpen, Label: localNetwork},
		}
		i, err := w.p.Choose("What may agents reach from this box?", choices, 0)
		if err != nil {
			return err
		}
		mode = choices[i].Key
	}
	a.starter.Outbound = mode
	w.remember("outbound", mode)
	return nil
}

func outboundRow(s config.Starter) string {
	label, change := localNetwork, config.InternetOnly
	if s.Outbound == config.InternetOnly {
		label, change = internetOnly, config.OutboundOpen
	}
	return label + ". To change it, run keelbox network " + s.Box + " --" + change
}
