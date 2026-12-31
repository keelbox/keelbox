package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/ui"
)

// keelbox up for a box in a VM on this computer.

func vmLoginWhen() string {
	if openVMs().OS == "linux" {
		return "when your systemd user manager starts"
	}
	return "when you log in to this computer"
}

// askVM takes the size of the box's VM and when it starts by itself.
func (w *wizard) askVM(ctx context.Context, a *answers) error {
	s := &a.starter
	s.Provider = config.ProviderVM
	w.step("Virtual machine")
	host := vmHost(ctx)
	if r, err := openVMs().Load(s.Box); err != nil {
		return err
	} else if r != nil && r.Created {
		return fmt.Errorf("this computer holds a VM of %s already; to take it up again: keelbox up %s", s.Box, s.Box)
	}
	if err := host.Room(); err != nil {
		return err
	}
	size := w.o.sizeFlags(host.Suggested())
	if err := host.Fits(size); err != nil {
		return err
	}
	if w.p.Interactive() && !w.o.set["cpus"] && !w.o.set["memory"] && !w.o.set["disk"] {
		w.hint("The VM takes memory from this computer while it runs, and disk as the box fills it.")
		ok, err := w.p.Confirm(fmt.Sprintf("Give it %s?", size), true)
		if err != nil {
			return err
		}
		if !ok {
			if size, err = askSize(w.p, host, size, 0); err != nil {
				return err
			}
		}
	}
	w.remember("cpus", strconv.Itoa(size.CPUs))
	w.remember("memory", strconv.Itoa(size.MemoryGiB))
	w.remember("disk", strconv.Itoa(size.DiskGiB))
	mode := firstNonEmpty(w.o.autostart, config.AutostartOff)
	modes := []prompt.Choice{
		{Key: config.AutostartOff, Label: "Never", Detail: "you start it: keelbox start " + s.Box},
		{Key: config.AutostartLogin, Label: capitalFirst(vmLoginWhen())},
	}
	if w.p.Interactive() && w.o.autostart == "" {
		i, err := w.p.Choose("When should the VM start?", modes, 0)
		if err != nil {
			return err
		}
		mode = modes[i].Key
	}
	if mode != config.AutostartOff && mode != config.AutostartLogin {
		return fmt.Errorf("--autostart %q: use off or login", mode)
	}
	w.remember("autostart", mode)
	s.VM = config.VM{CPUs: size.CPUs, MemoryGiB: size.MemoryGiB, DiskGiB: size.DiskGiB, Autostart: mode}
	return nil
}

// ignoredVMFlags points to the commands that change an existing VM.
func (w *wizard) ignoredVMFlags(box string, current config.VM) {
	var size []string
	for _, f := range []struct {
		name    string
		n, have int
	}{{"cpus", w.o.cpus, current.CPUs}, {"memory", w.o.memory, current.MemoryGiB}, {"disk", w.o.disk, current.DiskGiB}} {
		if w.o.set[f.name] && f.n != f.have {
			size = append(size, "--"+f.name, strconv.Itoa(f.n))
		}
	}
	if len(size) > 0 {
		fmt.Fprintf(w.out, "keelbox up leaves the VM's size unchanged. To resize it, run keelbox resize %s %s\n", box, strings.Join(size, " "))
	}
	if w.o.set["autostart"] && w.o.autostart != current.Autostart {
		fmt.Fprintf(w.out, "keelbox up ignores --autostart on an existing VM. Set target.vm.autostart to login or off in %s and run keelbox start %s\n", tildePath(boxConfigPath(box)), box)
	}
}

// vmRows are the review's rows about the VM.
func vmRows(st ui.Style, a *answers) []ui.Line {
	rows := []ui.Line{ui.Row("where", "a new Ubuntu 24.04 VM on this computer, with "+vmSize(a.starter.VM).String())}
	if missing := openVMs().Missing(); len(missing) > 0 {
		rows = append(rows, ui.Row("downloads", strings.Join(missing, " and ")+", about 650 MB, which keelbox checks and keeps to itself"))
	}
	runs := "until " + st.Cmd("keelbox stop "+a.starter.Box) + "; " + st.Cmd("keelbox start "+a.starter.Box) + " turns it on again"
	if a.starter.VM.Autostart == config.AutostartLogin {
		runs = "now, and " + vmLoginWhen()
	}
	who := "The VM"
	if a.starter.Outbound == config.InternetOnly {
		who = "Root services in the VM"
	}
	network := who + " can reach the same addresses as this computer except host loopback. That includes the internet, LAN, tailnet and the host's LAN address"
	if openVMs().OS == "linux" {
		network += ", plus Docker, LXD and other VM networks. Publishing on 127.0.0.1 leaves the container's own address reachable. The host firewall sees IPv4 connections through passt as yours"
	}
	return append(rows,
		ui.Row("runs", runs+". It pauses while the host sleeps"),
		ui.Row("network", network+". Give private services a password, stop them or use a separate machine."))
}

// vmReach is reachSentence for a box in a VM.
func vmReach(ss ui.Style, cfg *config.Config, st upState) string {
	s := "It is a VM on this computer, and pauses while the host sleeps. "
	switch {
	case !cfg.Tailscale():
		return s + "Without Tailscale only this computer reaches it."
	case contains(st.Left, "tailscale"):
		return s + "Only this computer reaches it until it is on your tailnet: " + ss.Cmd("keelbox login "+cfg.Box+" tailscale") + "."
	}
	return s + "This computer and your tailnet reach it."
}

func (realRunner) vmReady(ctx context.Context, cfg *config.Config, o options, create bool, stdout, stderr io.Writer) int {
	v := newVMRun(ctx, cfg, o, nil, stdout, stderr)
	defer v.view.close()
	if err := v.ready("up", create); err != nil {
		return v.fail(err)
	}
	return 0
}
