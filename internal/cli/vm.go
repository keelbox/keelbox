package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/manifest"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/provider/vm"
	"github.com/keelbox/keelbox/internal/watch"
)

// A box in a VM on this computer (docs/adr/0112-ubuntu-vm-on-a-mac.md): how it is
// reached, and the commands about the VM itself. Everything else about the
// box runs over SSH, as on a server. A memory budget also enables wake on attach.

// openVMs are the VMs on this computer; tests replace it.
var openVMs = func() *vm.VMs {
	m, _ := manifest.ForChannel("stable")
	cache, err := os.UserCacheDir()
	if err != nil {
		cache = configDir()
	}
	return vm.New(filepath.Join(configDir(), "vm"), filepath.Join(cache, "keelbox"), m)
}

// vmHost is this computer as the host of a VM; tests replace it.
var vmHost = func(ctx context.Context) vm.Host {
	return vm.ThisHost(ctx, configDir())
}

// Only a new box can start elsewhere. An existing VM needs this host.
func vmUnsupported(host vm.Host, retry, newBox string) error {
	why := host.Unsupported()
	if why == "" {
		return nil
	}
	if why == vm.ProbeTimeout {
		return fmt.Errorf("%s; try again: %s", why, retry)
	}
	if newBox == "" {
		return fmt.Errorf("%s, then run: %s", why, retry)
	}
	up := "keelbox up " + newBox
	return fmt.Errorf("this computer cannot run a box in a VM: %s. A server you reach over SSH: %s --provider ssh; a new cloud server: %s --provider hetzner (or aws, digitalocean or gcp)", why, up, up)
}

// vmOf is the VM this computer holds for the box: nil for a box that is not in a
// VM, one whose VM is not made yet, and one whose VM is on another computer.
func vmOf(cfg *config.Config) (*vm.Record, error) {
	if cfg.Target.Provider != config.ProviderVM {
		return nil, nil
	}
	r, err := openVMs().Load(cfg.Box)
	if err != nil || r == nil || !r.Created {
		return nil, err
	}
	return r, nil
}

// loopback is the host's own port to a VM.
func loopback(r *vm.Record) addr { return addr{"127.0.0.1", r.Port} }

// publicAddr is where the box is reached outside the tailnet: a VM on this
// computer at its loopback port, any other box at target.ssh.host or, without
// one, at ip, which its cloud reports.
func publicAddr(cfg *config.Config, ip string) addr {
	if r, _ := vmOf(cfg); r != nil {
		return loopback(r)
	}
	return addr{firstNonEmpty(cfg.Target.SSH.Host, ip), cfg.Target.SSH.Port}
}

// pinnedAs is the name the box's host keys are pinned under for a, its
// address outside the tailnet.
func pinnedAs(cfg *config.Config, a addr) string {
	if r, _ := vmOf(cfg); r != nil {
		return r.Alias()
	}
	return knownHostsName(a)
}

// vmConfig is where keelbox forget keeps the config of a box whose VM stays
// on this computer: it says which accounts and directories the VM has.
func vmConfig(box string) string { return filepath.Join(openVMs().Dir, box+".yaml") }

// takeUpVM puts the config of a VM's forgotten box back, for keelbox up.
func (w *wizard) takeUpVM(box string) error {
	if isRegistered(box) {
		return nil
	}
	r, err := openVMs().Load(box)
	if err != nil || r == nil || !r.Created {
		return err
	}
	if err := w.lock(box); err != nil {
		return err
	}
	if isRegistered(box) {
		return nil // another up put it back before we took the lock
	}
	err = os.Rename(vmConfig(box), boxConfigPath(box))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("this computer holds a VM of %s, and its config is gone. Write it, with the accounts and directories it had: keelbox init %s --box %s --provider vm; then run keelbox up %s", box, tildePath(boxConfigPath(box)), box, box)
	}
	if err != nil {
		return err
	}
	return saveUpState(box, upState{Via: viaVM, Stage: stageServer})
}

// vmStopped is a box whose VM is off.
type vmStopped struct{ box, ref string }

func (e vmStopped) Error() string { return e.box + " is stopped; start it: keelbox start " + e.ref }

// vmDown is why the VM of a box cannot be reached now, or nil. A box whose
// VM is on another computer is reached over the tailnet.
func vmDown(ctx context.Context, cfg *config.Config, ref string) error {
	if cfg.Target.Provider != config.ProviderVM {
		return nil
	}
	r, err := vmOf(cfg)
	if err != nil {
		return err
	}
	if r != nil {
		vms := openVMs().WithRef(cfg.Box, ref)
		if vms.Stopped(ctx, r) {
			if err := vms.CheckDisk(r); err != nil {
				return err
			}
			return vmStopped{cfg.Box, ref}
		}
		if !r.Listening(ctx) {
			if ctx.Err() != nil {
				return ctx.Err() // Ctrl-C says nothing about the VM
			}
			return fmt.Errorf("the VM of %s runs, and its SSH does not answer. If it has just started, try again in a minute. Otherwise turn it off and on: keelbox stop %s, then keelbox start %s", cfg.Box, ref, ref)
		}
		if !sshTarget(cfg, loopback(r), options{}, io.Discard, io.Discard).IsKnown() {
			return fmt.Errorf("the SSH host key of %s is not pinned on this computer any more; to read it from the VM's console again: keelbox start %s", cfg.Box, ref)
		}
		return nil
	}
	if _, ok := tailnetAddr(cfg); ok {
		return nil
	}
	return noVMHere(cfg, ref)
}

func noVMHere(cfg *config.Config, ref string) error {
	again := "keelbox up " + ref
	if ref != cfg.Box || !isRegistered(ref) {
		// Only create takes a config path. up and forget take box names.
		again = "keelbox create " + ref
	} else if err := noServerNoted(cfg, ref); err != nil {
		return err
	} else if st, ok := loadUpState(cfg); ok && st.done(stageServer) {
		again = "keelbox forget " + ref + ", then keelbox up " + cfg.Box // it had one
	}
	return fmt.Errorf("this computer has no VM of %s. To create one here: %s. If it is on another computer, start, stop, resize and destroy it there; to reach it from here, set target.ssh.tailnet_host to its name on your tailnet", cfg.Box, again)
}

// vmCommand runs the commands about a box's VM. Any other command goes on
// (done is false) once the VM is up. Attach checks for a stopped VM itself.
func vmCommand(ctx context.Context, cmd string, cfg *config.Config, o options, p *prompt.Prompter, stdout, stderr io.Writer) (code int, done bool) {
	ref := boxRef(cfg, o.configFile)
	run := map[string]func(*vmRun) int{
		"create": (*vmRun).create, "start": (*vmRun).start, "stop": (*vmRun).stop, "resize": (*vmRun).resize, "destroy": (*vmRun).destroy,
	}[cmd]
	if run == nil {
		if cmd == "ssh" || cmd == "attach" {
			// boxShell checks vmDown after validating the command. For
			// ssh BOX -- CMD, runOnBox reports a failed login as 255.
			return 0, false
		}
		if cmd == "park" || cmd == "resume" {
			failf(stderr, "%s is for a server that is billed; %s is a VM on your computer. Turn it off and on, with its disk kept: keelbox stop %s, keelbox start %s", cmd, cfg.Box, ref, ref)
			return 2, true
		}
		if err := vmDown(ctx, cfg, ref); err != nil {
			fail(stderr, err)
			return 1, true
		}
		return 0, false
	}
	unlock, err := lockBox(cfg.Box, "keelbox "+cmd+" "+ref)
	if err != nil {
		fail(stderr, err)
		return 1, true
	}
	defer unlock()
	if cmd == "start" && os.Getenv(vm.LoginInstanceEnv) != "" {
		// A concurrent forget can move the file between resolving the
		// command and acquiring the lock. Never boot from the old copy.
		current, err := loadConfig(o.configFile)
		if err != nil {
			fail(stderr, err)
			return 1, true
		}
		if current.Box != cfg.Box || current.Target.Provider != config.ProviderVM {
			failf(stderr, "the config changed before login startup. Check %s and run keelbox start %s", o.configFile, ref)
			return 1, true
		}
		cfg = current
	}
	v := newVMRun(ctx, cfg, o, p, stdout, stderr)
	defer v.view.close()
	return run(v), true
}

// vmRun is one command about a box's VM.
type vmRun struct {
	ctx            context.Context
	cfg            *config.Config
	o              options
	p              *prompt.Prompter
	vms            *vm.VMs
	view           *stepView
	stdout, stderr io.Writer
	ref            string
}

func newVMRun(ctx context.Context, cfg *config.Config, o options, p *prompt.Prompter, stdout, stderr io.Writer) *vmRun {
	view := newStepView(stdout, o, func(f string, a ...any) { say(stdout, o.style, o.style.Pointer(), fmt.Sprintf(f, a...)) })
	ref := boxRef(cfg, o.configFile)
	return &vmRun{ctx: ctx, cfg: cfg, o: o, p: p, vms: openVMs().WithRef(cfg.Box, ref), view: view,
		stdout: view.writer(stdout), stderr: view.writer(stderr), ref: ref}
}

func (v *vmRun) fail(err error) int {
	v.view.failed()
	fail(v.stderr, err)
	return 1
}

// here is the box's VM, or the error for a box without one on this computer.
func (v *vmRun) here() (*vm.Record, error) {
	r, err := vmOf(v.cfg)
	if err == nil && r == nil {
		err = noVMHere(v.cfg, v.ref)
	}
	return r, err
}

// create is keelbox create: a new VM, never one that is there.
func (v *vmRun) create() int {
	r, err := vmOf(v.cfg)
	if err == nil && r != nil {
		err = fmt.Errorf("%s has a VM on this computer already; start it: keelbox start %s; bring it to its config: keelbox apply %s", v.cfg.Box, v.ref, v.ref)
	}
	if err == nil {
		err = v.ready("create", true)
	}
	if err != nil {
		return v.fail(err)
	}
	code, _ := applyVM(v.ctx, v.cfg, publicAddr(v.cfg, ""), v.o, v.stdout, v.stderr)
	if code == 0 {
		printNextSteps(v.stdout, v.cfg, v.ref)
	}
	return code
}

// applyVM applies to a VM that was just made; tests replace it.
var applyVM = applyBox

// The systemd user manager starts in the user's home directory. A relative
// known_hosts path could pin the same VM in two different files.
func (v *vmRun) checkLoginPins() error {
	if v.vms.OS == "linux" && v.cfg.Target.VM.Autostart == config.AutostartLogin && !filepath.IsAbs(knownHosts(v.cfg)) {
		return fmt.Errorf("login startup needs a fixed SSH pin file for %s. Set target.ssh.known_hosts to an absolute path or ~/.config/keelbox/known_hosts", v.cfg.Box)
	}
	return nil
}

// again is the command that carries on after cmd failed to have the VM up.
func (v *vmRun) again(cmd string) string {
	switch cmd {
	case "attach":
		return attachAgain(v.ref, v.o.session)
	case "resize": // the VM has its new size by the time it starts
		cmd = "start"
	}
	return "keelbox " + cmd + " " + v.ref
}

// ready has the box's VM up. With create it makes one, unless this computer
// holds one for the box already.
func (v *vmRun) ready(cmd string, create bool) error {
	r, err := vmOf(v.cfg)
	switch {
	case err != nil:
		return err
	case r == nil && !create:
		return noVMHere(v.cfg, v.ref)
	}
	if err := v.checkLoginPins(); err != nil {
		return err
	}
	if r == nil {
		if r, err = v.make(v.again(cmd)); err != nil {
			if errors.Is(err, vm.ErrDownloading) {
				return fmt.Errorf("%w. When it finishes, run %s", err, v.again(cmd))
			}
			return err
		}
	}
	if instance := os.Getenv(vm.LoginInstanceEnv); instance != "" && v.vms.OS == "linux" {
		if instance != r.Instance() {
			return fmt.Errorf("the login service for %s now points to a different VM. Restore its original config at %s", instance, v.o.configFile)
		}
		if v.cfg.Target.VM.Autostart != config.AutostartLogin {
			return fmt.Errorf("automatic startup is off for %s. To start it manually and remove the login service: keelbox start %s", r.Box, v.ref)
		}
	}
	forgetDestroyedMark(v.cfg.Box)
	return v.boot(r, cmd)
}

func (v *vmRun) make(retry string) (*vm.Record, error) {
	size, host := vmSize(v.cfg.Target.VM), vmHost(v.ctx)
	if err := vmUnsupported(host, retry, ""); err != nil {
		return nil, err
	}
	if err := errors.Join(host.Fits(size), host.Room()); err != nil {
		return nil, err
	}
	c, err := v.cfg.Resolve() // reads the key files
	if err != nil {
		return nil, err
	}
	if err := v.fitsPool(size.MemoryGiB); err != nil {
		return nil, err
	}
	const making = "Creating the VM"
	v.view.begin(making, "")
	v.showDownloads(making)
	v.view.say("creating the VM, with %s", size)
	r, err := v.vms.Create(v.ctx, v.cfg.Box, vm.Guest{Admin: c.Users.Admin.Name, Keys: c.Users.Admin.SSHAuthorizedKeys, Size: size})
	if err != nil {
		return nil, err
	}
	// What this computer knew of an earlier box of the name is out of date.
	forgetRecord(v.cfg)
	v.view.finished("Created the VM, with "+size.String(), "")
	return r, nil
}

// showDownloads shows what is downloaded meanwhile, and then the step it is
// for.
func (v *vmRun) showDownloads(step string) {
	what := ""
	v.vms.Progress = func(w string, done, total int64) {
		if total == 0 {
			if w != what {
				what = w
				v.view.begin("Waiting for "+w, "")
				v.view.say("waiting for %s", w)
			}
			return
		}
		if w != what {
			what = w
			v.view.begin("Downloading "+w, "")
			v.view.say("downloading %s, %d MB", w, total>>20)
		}
		v.view.hint(fmt.Sprintf("%d of %d MB", done>>20, total>>20))
		if done == total {
			v.view.begin(step, "")
		}
	}
}

// A login start or reboot can look like an idle shutdown. Only Lima can
// confirm that the guest stopped. Never cut a shutdown short with stop.
func (v *vmRun) waitForVM(r *vm.Record, cmd string) (vm.State, error) {
	st, err := v.vms.Inspect(v.ctx, r)
	if err != nil || !st.Running {
		return st, err
	}
	if r.Stopping {
		v.view.note("waiting up to five minutes for %s to shut down", r.Box)
		if err := v.vms.WaitOff(v.ctx, r); err != nil {
			return st, fmt.Errorf("waiting for %s to shut down: %w. Try again with %s", r.Box, err, v.again(cmd))
		}
		st.Running = false
		return st, nil
	}
	// attach has just checked, and a second check would be ten more silent
	// seconds.
	if cmd != "attach" && r.SSHReady(v.ctx) {
		return st, nil
	}
	v.view.note("waiting for SSH, or for the VM to shut down (up to five minutes)")
	ctx, cancel := context.WithTimeout(v.ctx, 5*time.Minute)
	defer cancel()
	// A login start or nightly reboot usually finishes within two minutes.
	slow := time.After(2 * time.Minute)
	for {
		select {
		case <-ctx.Done():
			if v.ctx.Err() != nil {
				return st, fmt.Errorf("stopped waiting for %s. Carry on with %s", r.Box, v.again(cmd))
			}
			// With an open port ssh's own timeout decides. Give a shutdown
			// the full interval first, since the forward can outlive sshd.
			if r.Listening(v.ctx) {
				v.view.note("the SSH port of %s is open but silent. If connecting fails, run keelbox stop %s, then keelbox start %s", r.Box, v.ref, v.ref)
				return st, nil
			}
			return st, v.noSSH()
		case <-slow:
			v.view.note("SSH still has not answered. Allowing three more minutes for shutdown")
		case <-time.After(2 * time.Second):
			next, err := v.vms.Inspect(ctx, r)
			if ctx.Err() == nil && (err != nil || !next.Running || r.SSHReady(ctx)) {
				return next, err
			}
		}
	}
}

func (v *vmRun) noSSH() error {
	return fmt.Errorf("the VM of %s runs, and its SSH does not answer. Run keelbox stop %s, then keelbox start %s", v.cfg.Box, v.ref, v.ref)
}

// boot starts the VM unless it runs, pins the host keys that start wrote to
// its console, and has the host start it by itself as the config says.
func (v *vmRun) boot(r *vm.Record, cmd string) error {
	st, err := v.waitForVM(r, cmd)
	if err != nil {
		return err
	}
	startingVM := !st.Running || r.Starting
	if startingVM {
		if cmd != "resize" {
			again := v.again(cmd)
			if err := vmUnsupported(vmHost(v.ctx), again, ""); err != nil {
				return err
			}
			v.showDownloads("Starting the VM")
			v.vms.UpgradeLima(v.ctx) // offline, the installed Lima will do
			l, err := poolLock(v.ctx, again, false)
			if err != nil {
				return err
			}
			defer l.Unlock()
			// pool off may have disabled wake while we waited.
			if cmd == "attach" {
				if limit, err := poolLimit(); err != nil || limit == 0 {
					return err
				}
			}
		}
		if err := v.fitsPool(st.Size.MemoryGiB); err != nil {
			return err
		}
		v.view.begin("Starting the VM", "")
		v.view.say("starting the VM")
		if err := v.vms.Start(v.ctx, r); err != nil {
			return err
		}
	}
	if !r.Listening(v.ctx) {
		return v.noSSH()
	}
	s := sshTarget(v.cfg, publicAddr(v.cfg, ""), options{}, io.Discard, io.Discard)
	if known := s.IsKnown(); startingVM || !known {
		keys, err := v.vms.HostKeys(r)
		if err != nil {
			return err
		}
		if err := s.Pin(keys); err != nil {
			return err
		}
		if err := v.vms.Pinned(r); err != nil {
			return err
		}
		if !known {
			v.view.note("pinned its host key %s, read from its console", keys[0].Fingerprint())
		}
	}
	v.view.finished("The VM runs", "")
	v.autostart(r)
	return nil
}

// autostart puts target.vm.autostart in force. The box works without it,
// so what stops it is said and is no error.
func (v *vmRun) autostart(r *vm.Record) {
	mode := v.cfg.Target.VM.Autostart
	previous := r.Autostart()
	if previous == mode && (v.vms.OS != "linux" || mode == config.AutostartOff) {
		return
	}
	v.vms.ConfigPath = v.o.configFile
	if err := v.vms.SetAutostart(v.ctx, r, mode); err != nil {
		notef(v.stderr, "%s does not start as target.vm.autostart: %s says: %v. To try again: keelbox start %s", v.cfg.Box, mode, err, v.ref)
		return
	}
	if previous == mode {
		return
	}
	v.view.did("%s", map[string]string{
		config.AutostartOff:   "it no longer starts by itself",
		config.AutostartLogin: "it starts " + vmLoginWhen(),
	}[mode])
	if mode == config.AutostartLogin && v.vms.OS == "linux" {
		v.view.note("systemd may allow only seconds for shutdown. Before logging out or shutting down this computer, run keelbox stop %s", v.ref)
	}
}

func (v *vmRun) start() int {
	if err := v.ready("start", false); err != nil {
		return v.fail(err)
	}
	fmt.Fprintf(v.stdout, "%s runs: keelbox attach %s\n", v.cfg.Box, v.ref)
	return 0
}

func (v *vmRun) stop() int {
	box := v.cfg.Box
	// Even a failed first boot can have a pending reservation.
	r, err := v.vms.Load(box)
	if err != nil {
		return v.fail(err)
	}
	if r == nil || !r.Created && !r.Starting {
		return v.fail(noVMHere(v.cfg, v.ref))
	}
	st, err := v.vms.Inspect(v.ctx, r)
	if err != nil {
		return v.fail(err)
	}
	if !st.Running {
		if err := v.vms.RecordStopped(r); err != nil {
			return v.fail(err)
		}
		fmt.Fprintf(v.stdout, "%s is stopped already.\n", box)
		return 0
	}
	note := "What runs in the agent's sessions stops. The disk stays as it is."
	if back := watch.AfterReboot(v.cfg); back != "" {
		note += " After keelbox start " + v.ref + ": " + lowerFirst(back) + "."
	}
	if code := v.confirm("keelbox stop "+v.ref, note, "Stop "+box+" now?"); code != 0 {
		return code
	}
	if err := v.shutDown(r); err != nil {
		return v.fail(err)
	}
	return 0
}

func (v *vmRun) shutDown(r *vm.Record) error {
	v.view.begin("Shutting "+v.cfg.Box+" down", "")
	v.view.say("shutting %s down", v.cfg.Box)
	err := v.vms.Stop(v.ctx, r, func(ctx context.Context) error {
		err := powerOff(ctx, v.cfg, loopback(r))
		if err != nil && !r.Stopping {
			limit := "30 seconds"
			if v.vms.OS == "linux" {
				limit = "3 minutes"
			}
			v.view.note("%s does not take the shutdown over SSH, so its VM is cut off if it takes over %s", v.cfg.Box, limit)
		}
		return err
	})
	if err != nil {
		return err
	}
	v.view.finished("Shut "+v.cfg.Box+" down", "")
	return nil
}

// powerOff has Ubuntu shut itself down, which answers before the connection
// goes; tests replace it.
var powerOff = askPowerOff

func askPowerOff(ctx context.Context, cfg *config.Config, a addr) error {
	s := sshTarget(cfg, a, options{}, io.Discard, io.Discard)
	s.Shielded = true
	_, err := s.Output(ctx, "sudo -n systemctl --no-block poweroff")
	return err
}

// confirm asks before what runs on the box stops; --yes answers it. cmd is
// the command with its flags.
func (v *vmRun) confirm(cmd, note, question string) int {
	if v.o.yes {
		return 0
	}
	if !v.p.Interactive() {
		failf(v.stderr, "this stops what runs on %s, so it asks first, and there is no terminal to ask on; %s", v.cfg.Box,
			orOwner("without one: "+cmd+" --yes", cmd))
		return 2
	}
	fmt.Fprintln(v.stdout, note)
	return confirmed(v.p, question, v.stdout)
}

// vmSize is the size a config gives the VM.
func vmSize(t config.VM) vm.Size {
	return vm.Size{CPUs: t.CPUs, MemoryGiB: t.MemoryGiB, DiskGiB: t.DiskGiB}
}

// sizeFlags is size with what --cpus, --memory and --disk change.
func (o options) sizeFlags(size vm.Size) vm.Size {
	for _, f := range []struct {
		name string
		from int
		to   *int
	}{{"cpus", o.cpus, &size.CPUs}, {"memory", o.memory, &size.MemoryGiB}, {"disk", o.disk, &size.DiskGiB}} {
		if o.set[f.name] {
			*f.to = f.from
		}
	}
	return size
}

// askSize asks for each part of a VM's size, starting from size. A disk
// is not made smaller than disk.
func askSize(p *prompt.Prompter, host vm.Host, size vm.Size, disk int) (vm.Size, error) {
	for _, q := range []struct {
		text string
		to   *int
	}{{"CPUs", &size.CPUs}, {"Memory, in GB", &size.MemoryGiB}, {"The most its disk grows to, in GB", &size.DiskGiB}} {
		_, err := p.AskValid(q.text, strconv.Itoa(*q.to), func(s string) error {
			n, err := strconv.Atoi(s)
			if err != nil {
				return errors.New("a whole number")
			}
			*q.to = n
			if size.DiskGiB < disk {
				return fmt.Errorf("a disk only grows, and this one has %d GB", disk)
			}
			return host.Fits(size)
		})
		if err != nil {
			return size, err
		}
	}
	return size, nil
}

// resize changes the VM's CPUs, memory and disk. The VM is off meanwhile,
// and after it as it was before.
func (v *vmRun) resize() int {
	if err := v.checkLoginPins(); err != nil {
		return v.fail(err)
	}
	box := v.cfg.Box
	r, err := v.here()
	if err != nil {
		return v.fail(err)
	}
	st, err := v.vms.Inspect(v.ctx, r)
	if err != nil {
		return v.fail(err)
	}
	host, to := vmHost(v.ctx), v.o.sizeFlags(st.Size)
	retry := "keelbox resize " + v.ref
	if flags := flagArgs(v.o); len(flags) > 0 {
		retry += " " + shellWords(flags)
	}
	if err := vmUnsupported(host, retry, ""); err != nil {
		return v.fail(err)
	}
	if to == st.Size && v.p.Interactive() {
		fmt.Fprintf(v.stdout, "%s has %s.\n", box, st.Size)
		if to, err = askSize(v.p, host, to, st.Size.DiskGiB); err != nil {
			return declined(v.stdout, "", "")
		}
	}
	switch {
	case to.DiskGiB < st.Size.DiskGiB:
		err = fmt.Errorf("a disk only grows, and %s has %d GB; use --disk %d or more", box, st.Size.DiskGiB, st.Size.DiskGiB)
	case to == st.Size:
		fmt.Fprintf(v.stdout, "%s has %s already. To change it: keelbox resize %s --cpus 4 --memory 8 --disk 100\n", box, st.Size, v.ref)
		return 0
	default:
		err = host.Fits(to)
	}
	if err != nil {
		return v.fail(err)
	}
	cmd := fmt.Sprintf("keelbox resize %s --cpus %d --memory %d --disk %d", v.ref, to.CPUs, to.MemoryGiB, to.DiskGiB)
	if st.Running {
		note := fmt.Sprintf("From %s to %s. %s restarts: running sessions, agents, dev servers and containers stop. A disk that has grown does not shrink again.", st.Size, to, box)
		if code := v.confirm(cmd, note, "Resize "+box+" now?"); code != 0 {
			return code
		}
		v.showDownloads("Resizing the VM")
		v.vms.UpgradeLima(v.ctx)
	}
	l, err := poolLock(v.ctx, cmd, false)
	if err != nil {
		return v.fail(err)
	}
	defer l.Unlock()
	if st.Running || r.Starting || r.Autostart() == config.AutostartLogin {
		if err := v.fitsPool(to.MemoryGiB); err != nil {
			return v.fail(err)
		}
	}
	if st.Running {
		// From the shutdown to the start, Ctrl-C waits: stopped in between,
		// the box would stay off.
		v.ctx = context.WithoutCancel(v.ctx)
		setInterruptNote("resizing " + box + " to the end, so that it is not left off; a second Ctrl-C stops at once")
		if err := v.shutDown(r); err != nil {
			return v.fail(err)
		}
	}
	v.view.begin("Changing the VM to "+to.String(), "")
	rerr := v.vms.Resize(v.ctx, r, to)
	if rerr == nil {
		v.view.finished("", "")
		v.view.say("%s has %s now", box, to)
		for _, k := range []struct {
			name string
			n    int
		}{{"cpus", to.CPUs}, {"memory_gib", to.MemoryGiB}, {"disk_gib", to.DiskGiB}} {
			setSize(v.cfg, v.o.configFile, "target.vm."+k.name, strconv.Itoa(k.n), v.view.did, v.stderr)
		}
	} else {
		v.fail(rerr)
	}
	if st.Running {
		if err := v.boot(r, "resize"); err != nil {
			return v.fail(err)
		}
	}
	if rerr != nil {
		return 1
	}
	return 0
}

// destroy deletes the VM and its disk, after the checks keelbox destroy
// makes on every box.
func (v *vmRun) destroy() int {
	r, err := v.vms.Load(v.cfg.Box)
	if err != nil {
		return v.fail(err)
	}
	if r == nil {
		return v.fail(noVMHere(v.cfg, v.ref))
	}
	signedOut := false
	if r.Created { // else nothing was ever on it
		err := v.vms.CheckOwnership(v.ctx, r)
		gone := errors.Is(err, vm.ErrGone)
		if err != nil && !gone {
			return v.fail(err)
		}
		if !gone && !v.o.discardWork {
			if code := destroyWorkCheck(v.ctx, v.cfg, "", v.o, v.p, v.stdout, v.stderr); code != 0 {
				return code
			}
		}
		if !v.o.yes {
			typed, err := v.p.AskTyped(fmt.Sprintf("Delete the VM of %s and everything on its disk? Type the box name to confirm", v.cfg.Box))
			if errors.Is(err, prompt.ErrInterrupted) {
				return exitInterrupted // Main says that nothing changed
			}
			if typed != v.cfg.Box {
				return declined(v.stdout, typed, v.cfg.Box)
			}
		}
		signedOut = !gone && vmDown(v.ctx, v.cfg, v.ref) == nil && destroySignOut(v.ctx, v.cfg, "", v.o, v.stdout)
	}
	v.view.begin("Deleting the VM and its disk", "")
	if err := v.vms.Delete(v.ctx, r); err != nil {
		return v.fail(err)
	}
	_ = os.Remove(vmConfig(v.cfg.Box)) // of an earlier keelbox forget
	_ = os.Remove(v.vms.Dir)           // where that was the last thing in it
	v.view.say("deleted the VM of %s and its disk", v.cfg.Box)
	v.view.finished("Deleted the VM and its disk", "")
	provider.ForgetHost(knownHosts(v.cfg), r.Alias())
	if r.Created {
		stillValid(v.cfg, signedOut, v.stdout)
	}
	forgetBox(v.cfg, "")
	forgetUpState(v.cfg.Box)
	noteDestroyed(v.cfg, v.o, v.stdout, v.stderr)
	return 0
}

func stopLoginVM(box string, stderr io.Writer) int {
	instance := os.Getenv(vm.LoginInstanceEnv)
	if instance == "" {
		return 2
	}
	if err := openVMs().StopLogin(context.Background(), box, instance); err != nil {
		fail(stderr, err)
		return 1
	}
	return 0
}
