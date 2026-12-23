package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider/vm"
	"github.com/keelbox/keelbox/internal/ui"
)

// keelbox up for a box in a VM on this Mac.

// askVM takes the size of the box's VM and when it starts by itself.
func (w *wizard) askVM(ctx context.Context, a *answers) error {
	s := &a.starter
	s.Provider = config.ProviderVM
	w.step("Virtual machine")
	vms, host := openVMs(), vmHost(ctx)
	r, err := vms.Load(s.Box)
	if err != nil {
		return err
	}
	if r != nil && r.Created {
		// One that keelbox forget left here: it is taken up as it is.
		st, err := vms.Inspect(ctx, r)
		if err != nil {
			return err
		}
		a.vmKept = true
		s.VM = config.VM{CPUs: st.Size.CPUs, MemoryGiB: st.Size.MemoryGiB, DiskGiB: st.Size.DiskGiB, Autostart: r.Autostart()}
		w.ok(fmt.Sprintf("this Mac holds a VM of %s, with %s; it is taken up with what is on its disk", s.Box, st.Size))
		return nil
	}
	if err := host.Room(); err != nil {
		return err
	}
	size := w.o.sizeFlags(host.Suggested())
	if err := host.Fits(size); err != nil {
		return err
	}
	if w.p.Interactive() && !w.o.set["cpus"] && !w.o.set["memory"] && !w.o.set["disk"] {
		w.hint("The VM takes memory from this Mac while it runs, and disk as the box fills it.")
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
		{Key: config.AutostartLogin, Label: "When you log in to this Mac"},
		{Key: config.AutostartBoot, Label: "When this Mac starts", Detail: "before anyone logs in; macOS asks for your password"},
	}
	if w.p.Interactive() && w.o.autostart == "" {
		i, err := w.p.Choose("When should macOS start the VM?", modes, 0)
		if err != nil {
			return err
		}
		mode = modes[i].Key
	}
	if mode != config.AutostartOff && mode != config.AutostartLogin && mode != config.AutostartBoot {
		return fmt.Errorf("--autostart %q: use off, login or boot", mode)
	}
	w.remember("autostart", mode)
	s.VM = config.VM{CPUs: size.CPUs, MemoryGiB: size.MemoryGiB, DiskGiB: size.DiskGiB, Autostart: mode}
	return nil
}

// vmRows are the review's rows about the VM.
func vmRows(st ui.Style, a *answers) []ui.Line {
	t := a.starter.VM
	size := vm.Size{CPUs: t.CPUs, MemoryGiB: t.MemoryGiB, DiskGiB: t.DiskGiB}
	where := "a new Ubuntu 24.04 VM on this Mac, with "
	if a.vmKept {
		where = "the VM this Mac holds for " + a.starter.Box + ", with what is on its disk and "
	}
	rows := []ui.Line{ui.Row("where", where+size.String())}
	if missing := openVMs().Missing(); len(missing) > 0 {
		rows = append(rows, ui.Row("downloads", strings.Join(missing, " and ")+", up to 650 MB, which keelbox checks and keeps to itself; you install nothing"))
	}
	runs := "until " + st.Cmd("keelbox stop "+a.starter.Box) + "; " + st.Cmd("keelbox start "+a.starter.Box) + " turns it on again"
	switch t.Autostart {
	case config.AutostartLogin:
		runs = "now, and whenever you log in to this Mac"
	case config.AutostartBoot:
		runs = "now, and whenever this Mac starts"
	}
	return append(rows,
		ui.Row("runs", runs+". It pauses while the Mac sleeps"),
		ui.Row("network", "the box reaches the internet and whatever this Mac reaches on its LAN and tailnet, but not what listens on the Mac's own 127.0.0.1"))
}

// vmReach is reachSentence for a box in a VM.
func vmReach(ss ui.Style, cfg *config.Config, st upState) string {
	s := "It is a VM on this Mac, and pauses while the Mac sleeps. "
	switch {
	case !cfg.Tailscale():
		return s + "Without Tailscale only this Mac reaches it."
	case contains(st.Left, "tailscale"):
		return s + "Only this Mac reaches it until it is on your tailnet: " + ss.Cmd("keelbox login "+cfg.Box+" tailscale") + "."
	}
	return s + "This Mac and your tailnet reach it."
}

func (realRunner) vmReady(ctx context.Context, cfg *config.Config, o options, create bool, stdout, stderr io.Writer) int {
	v := newVMRun(ctx, cfg, o, nil, stdout, stderr)
	defer v.view.close()
	if err := v.ready(create); err != nil {
		return v.fail(err)
	}
	return 0
}
