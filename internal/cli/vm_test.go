package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/provider/vm"
	"github.com/keelbox/keelbox/internal/provider/vm/vmtest"
	"github.com/keelbox/keelbox/internal/snapshot"
)

// onMac makes this computer a Mac that can run VMs, with a fake Lima. The
// applies are counted, not run.
func onMac(t *testing.T) (*vmtest.Lima, *int) {
	t.Helper()
	vms, lima := vmtest.New(t)
	applies := 0
	oldVMs, oldHost, oldApply, oldOff := openVMs, vmHost, applyVM, powerOff
	t.Cleanup(func() { openVMs, vmHost, applyVM, powerOff = oldVMs, oldHost, oldApply, oldOff })
	powerOff = func(_ context.Context, cfg *config.Config, _ addr) error {
		r, err := vmOf(cfg)
		if err == nil {
			lima.PowerOff(r.Instance())
		}
		return err
	}
	openVMs = func() *vm.VMs { return vms }
	vmHost = func(context.Context) vm.Host {
		return vm.Host{OS: "darwin", Arch: "arm64", MacOS: 26, Virtualisation: true, CPUs: 10, MemoryGiB: 32, FreeGiB: 200}
	}
	applyVM = func(_ context.Context, cfg *config.Config, a addr, o options, _, _ io.Writer) (int, addr) {
		applies++
		s := sshTarget(cfg, a, o, io.Discard, io.Discard)
		if s.HostKeyAlias == "" || !s.IsKnown() {
			t.Errorf("applying at %s with alias %q before its host key is pinned", a, s.HostKeyAlias)
		}
		return 0, a
	}
	return lima, &applies
}

func vmBox(t *testing.T, box string) *config.Config {
	t.Helper()
	s := config.StarterFor(box, config.ProviderVM)
	s.Keys = []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKey you@laptop"}
	cfg, err := config.Load(register(t, s))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// keelboxRun runs a command line without a terminal.
func keelboxRun(args ...string) (int, string) {
	var out bytes.Buffer
	code := runCommand(args, &out, &out)
	return code, out.String()
}

func wantRun(t *testing.T, code int, want string, args ...string) string {
	t.Helper()
	got, out := keelboxRun(args...)
	if got != code || !strings.Contains(out, want) {
		t.Fatalf("keelbox %s: exit %d, want %d and %q:\n%s", strings.Join(args, " "), got, code, want, out)
	}
	return out
}

func TestLinuxVMNeedsKVMBeforeShutdown(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	vms := openVMs()
	vms.OS, vms.Arch = "linux", "amd64"
	host := vm.Host{OS: vms.OS, Arch: vms.Arch, CPUs: 8, MemoryGiB: 32, FreeGiB: 100}
	vmHost = func(context.Context) vm.Host { return host }
	vmBox(t, "devbox")
	wantRun(t, 1, "/dev/kvm, then run: keelbox create devbox\n", "create", "devbox")
	wantRun(t, 1, "/dev/kvm, then run: keelbox up devbox\n", "up", "devbox")
	if lima.Downloads != 0 || len(lima.Instances) != 0 {
		t.Fatal("started creating a VM without KVM")
	}
	host.Virtualisation = true
	wantRun(t, 0, "downloading Ubuntu", "create", "devbox")
	host.Virtualisation = false
	wantRun(t, 1, "/dev/kvm, then run: keelbox resize devbox --memory=12 --yes=true\n", "resize", "devbox", "--memory", "12", "--yes")
	wantRun(t, 0, "shutting devbox down", "stop", "devbox", "--yes")
	wantRun(t, 1, "/dev/kvm, then run: keelbox start devbox\n", "start", "devbox")
	wantRun(t, 1, "/dev/kvm, then run: keelbox up devbox\n", "up", "devbox")
	host.Problem = vm.ProbeTimeout
	wantRun(t, 1, "checking QEMU and passt took too long; try again: keelbox start devbox\n", "start", "devbox")
	wantRun(t, 0, "stopped already", "stop", "devbox", "--yes")
}

func TestVMShutdownFallback(t *testing.T) {
	for platform, limit := range map[string]string{"linux": "3 minutes", "darwin": "30 seconds"} {
		t.Run(platform, func(t *testing.T) {
			isolate(t)
			onMac(t)
			openVMs().OS = platform
			vmBox(t, "blue")
			wantRun(t, 0, "", "create", "blue")
			powerOff = func(context.Context, *config.Config, addr) error { return errors.New("no SSH") }
			wantRun(t, 0, "cut off if it takes over "+limit, "stop", "blue", "--yes")
		})
	}
}

func TestLinuxLoginRequiresStablePinFile(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	vms := openVMs()
	vms.OS, vms.Arch = "linux", "amd64"
	cfg := vmBox(t, "blue")
	v := newVMRun(t.Context(), cfg, options{}, nil, io.Discard, io.Discard)
	defer v.view.close()
	cfg.Target.SSH.KnownHosts = "project/known_hosts"
	if err := v.checkLoginPins(); err != nil {
		t.Fatalf("manual start: %v", err)
	}
	cfg.Target.VM.Autostart = config.AutostartLogin
	if err := v.ready("create", true); err == nil || !strings.Contains(err.Error(), "target.ssh.known_hosts") || lima.Downloads != 0 {
		t.Fatalf("relative path: %v, downloads: %d", err, lima.Downloads)
	}
	for _, path := range []string{"", "~/project/known_hosts", filepath.Join(t.TempDir(), "known_hosts")} {
		cfg.Target.SSH.KnownHosts = path
		if err := v.checkLoginPins(); err != nil {
			t.Errorf("%q: %v", path, err)
		}
	}
}

func TestLinuxLoginStartsOnlyItsOwnVM(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	vms := openVMs()
	vms.OS, vms.Arch = "linux", "amd64"
	cfg := vmBox(t, "blue")
	wantRun(t, 0, "", "create", "blue")
	wantRun(t, 0, "", "stop", "blue", "--yes")
	r, err := vmOf(cfg)
	if err != nil || r == nil {
		t.Fatalf("VM: %v, %v", r, err)
	}
	// Neither a stale service nor a successful login start is a choice
	// at the interactive box prompt.
	vmBox(t, "green")
	noteBoxUsed("green")
	// The service can outlive the config that enabled it.
	calls := len(lima.Calls)
	t.Setenv("KEELBOX_VM_LOGIN_INSTANCE", r.Instance())
	wantRun(t, 1, "automatic startup is off", "start", boxConfigPath("blue"))

	s := config.StarterFor("blue", config.ProviderVM)
	s.Keys = []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKey you@laptop"}
	s.VM.Autostart = config.AutostartLogin
	path := register(t, s)
	t.Setenv("KEELBOX_VM_LOGIN_INSTANCE", "kb-000000000000")
	wantRun(t, 1, "different VM", "start", path)
	if got := lastBox(); got != "green" {
		t.Errorf("stale login service selected %q", got)
	}
	if len(lima.Calls) != calls || r.Listening(t.Context()) {
		t.Fatal("a stale login service started the VM")
	}
	t.Setenv("KEELBOX_VM_LOGIN_INSTANCE", r.Instance())
	host := vmHost
	vmHost = func(context.Context) vm.Host {
		return vm.Host{OS: "linux", Arch: "amd64", Problem: "passt needs an IPv4 default route and DNS. Connect to the network"}
	}
	wantRun(t, 1, "Connect to the network, then run: keelbox start blue\n", "start", path)
	vmHost = host
	// Forget after the first read but before the login job has the lock.
	stale, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, vmConfig("blue")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code, done := vmCommand(t.Context(), "start", stale, options{configFile: path}, nil, &out, &out); !done || code == 0 || r.Listening(t.Context()) {
		t.Fatalf("started from a forgotten config: %s", out.String())
	}
	if err := os.Rename(vmConfig("blue"), path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir()) // no access to a real user manager
	wantRun(t, 0, "blue runs", "start", path)
	if got := lastBox(); got != "green" {
		t.Errorf("login start selected %q", got)
	}
}

func TestVMLifecycle(t *testing.T) {
	isolate(t)
	lima, applies := onMac(t)
	cfg := vmBox(t, "devbox")
	wantRun(t, 1, "To create one here: keelbox up devbox", "status", "devbox")
	wantRun(t, 0, "downloading Ubuntu 24.04", "create", "devbox")
	if len(lima.Instances) != 1 || *applies != 1 {
		t.Fatalf("%d VMs, %d applies", len(lima.Instances), *applies)
	}
	wantRun(t, 1, "has a VM on this computer already; start it: keelbox start devbox", "create", "devbox")

	// Stopping asks; it and starting may be repeated.
	wantRun(t, 2, "keelbox stop devbox --yes", "stop", "devbox")
	wantRun(t, 0, "shutting devbox down", "stop", "devbox", "--yes")
	wantRun(t, 0, "stopped already", "stop", "devbox", "--yes")
	calls := len(lima.Calls)
	for _, cmd := range []string{"status", "doctor", "plan", "apply", "attach", "ssh", "reboot", "keys"} {
		wantRun(t, 1, "devbox is stopped; start it: keelbox start devbox", cmd, "devbox")
	}
	wantRun(t, exitNoConnection, "keelbox start devbox", "ssh", "devbox", "--", "true")
	wantRun(t, 2, "ssh -- takes the command", "ssh", "devbox", "--")
	if len(lima.Calls) != calls {
		t.Errorf("commands that only use the box ran %v", lima.Calls[calls:])
	}
	if err := saveRecord(cfg, boxRecord{TailnetHost: "100.64.0.9", TailnetPort: 22}); err != nil {
		t.Fatal(err)
	}
	if row := listRow("devbox"); row.state != stateStopped || row.address != "this computer" {
		t.Errorf("ls: %+v", row)
	}
	if row := fetchStatusAllRow(context.Background(), "devbox"); row.Reach != reachStopped || statusAllExit([]statusAllRow{row}) != 0 {
		t.Errorf("status --all: %+v", row)
	}
	wantRun(t, 0, "", "start", "devbox")
	wantRun(t, 0, "", "start", "devbox")
	if r, _ := vmOf(cfg); !r.Listening(context.Background()) {
		t.Error("not running after start")
	}
	wantRun(t, 2, "keelbox stop devbox", "park", "devbox")

	// A lost pin is read from the console again, and one command at a time
	// changes the VM.
	provider.ForgetHost(knownHosts(cfg), pinnedAs(cfg, addr{}))
	wantRun(t, 1, "keelbox start devbox", "status", "devbox")
	wantRun(t, exitNoConnection, "not pinned", "ssh", "devbox", "--", "true")
	wantRun(t, 0, "pinned its host key", "start", "devbox")
	unlock, err := lockBox("devbox", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"start", "stop", "resize", "destroy"} {
		wantRun(t, 1, "another keelbox command is working on devbox", cmd, "devbox", "--yes")
	}
	unlock()

	// Resizing keeps the power as it was and rewrites the config.
	wantRun(t, 2, "--cpus, --memory and --disk", "resize", "devbox", "--size", "cpx32", "--yes")
	wantRun(t, 1, "a disk only grows", "resize", "devbox", "--disk", "40", "--yes")
	wantRun(t, 1, "4 to 28 GB of memory", "resize", "devbox", "--memory", "30", "--yes")
	wantRun(t, 2, "keelbox resize devbox --cpus 4 --memory 12 --disk 64 --yes", "resize", "devbox", "--memory", "12")
	wantRun(t, 0, "", "resize", "devbox", "--memory", "12", "--disk", "100", "--yes")
	cfg, _ = config.Load(boxConfigPath("devbox"))
	r, _ := vmOf(cfg)
	if got := cfg.Target.VM; got.CPUs != 4 || got.MemoryGiB != 12 || got.DiskGiB != 100 || !r.Listening(context.Background()) {
		t.Errorf("after resize: %+v", got)
	}
	in := lima.Instances[r.Instance()]
	if in.Memory != 12 || in.Disk != 100 {
		t.Errorf("the VM has %d GB of memory and %d GB of disk", in.Memory, in.Disk)
	}

	wantRun(t, 0, "deleted the VM of devbox", "destroy", "devbox", "--yes", "--discard-work")
	known, _ := os.ReadFile(knownHosts(cfg))
	if len(lima.Instances) != 0 || strings.Contains(string(known), r.Alias()) {
		t.Errorf("left after destroy: %v %s", lima.Instances, known)
	}
	if row := listRow("devbox"); row.state != stateDestroyed {
		t.Errorf("ls after destroy: %+v", row)
	}
	wantRun(t, 1, "keelbox up devbox", "start", "devbox")
}

// Ubuntu is asked over an ssh that the terminal's Ctrl-C does not reach.
func TestAskPowerOff(t *testing.T) {
	isolate(t)
	bin := t.TempDir()
	script := "#!/bin/sh\nps -o pgid= -p $$ > " + bin + "/group\necho \"$*\" > " + bin + "/args\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := askPowerOff(context.Background(), &config.Config{}, addr{"127.0.0.1", 48200}); err != nil {
		t.Fatal(err)
	}
	group, _ := os.ReadFile(filepath.Join(bin, "group"))
	args, _ := os.ReadFile(filepath.Join(bin, "args"))
	if g, err := strconv.Atoi(strings.TrimSpace(string(group))); err != nil || g == syscall.Getpgrp() || !strings.HasSuffix(string(args), "sudo -n systemctl --no-block poweroff\n") {
		t.Errorf("process group %q, ssh %s", group, args)
	}
}

// Ctrl-C while the VM is off for a resize does not leave it off.
func TestVMResizeInterrupted(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	cfg := vmBox(t, "devbox")
	wantRun(t, 0, "", "create", "devbox")
	ctx, cancel := context.WithCancel(context.Background())
	lima.Hook = func(command string) {
		if command == "edit" {
			cancel()
		}
	}
	var out bytes.Buffer
	o := options{yes: true, memory: 12, set: map[string]bool{"memory": true}}
	code, _ := vmCommand(ctx, "resize", cfg, o, prompt.New(strings.NewReader(""), &out, false), &out, &out)
	if r, _ := vmOf(cfg); code != 0 || ctx.Err() == nil || !r.Listening(context.Background()) || lima.Instances[r.Instance()].Memory != 12 {
		t.Errorf("exit %d\n%s", code, out.String())
	}
}

// A VM's work is protected as a server's is: --yes does not discard what
// could not be checked, also when the VM is off.
func TestVMDestroyChecksTheWork(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	cfg := vmBox(t, "devbox")
	wantRun(t, 0, "", "create", "devbox")
	wantRun(t, 0, "", "stop", "devbox", "--yes")
	wantRun(t, 1, "devbox is stopped", "destroy", "devbox", "--yes")
	wantRun(t, 0, "", "start", "devbox")

	old := boxProjects
	t.Cleanup(func() { boxProjects = old })
	boxProjects = func(context.Context, *config.Config, string, options) (*snapshot.Projects, error) {
		return nil, nil
	}
	wantRun(t, 1, "could not check devbox", "destroy", "devbox", "--yes")
	if len(lima.Instances) != 1 {
		t.Fatal("deleted VM after a failed scan")
	}
	boxProjects = func(context.Context, *config.Config, string, options) (*snapshot.Projects, error) {
		return &snapshot.Projects{}, nil
	}
	var out bytes.Buffer
	ask := prompt.New(strings.NewReader("devbx\n"), &out, true)
	if code, _ := vmCommand(context.Background(), "destroy", cfg, options{}, ask, &out, &out); code != exitDeclined || len(lima.Instances) != 1 {
		t.Fatalf("a mistyped name: exit %d\n%s", code, out.String())
	}
	lima.Fail["delete"] = errors.New("busy")
	wantRun(t, 1, "busy", "destroy", "devbox", "--yes")
	if r, _ := vmOf(cfg); r == nil || !sshTarget(cfg, publicAddr(cfg, ""), options{}, io.Discard, io.Discard).IsKnown() {
		t.Error("a deletion that failed dropped the record or the pins")
	}
	delete(lima.Fail, "delete")
	wantRun(t, 0, "", "destroy", "devbox", "--yes")
}

// What an interrupted run left is carried on with, on the same disk.
func TestVMSetUpResumes(t *testing.T) {
	isolate(t)
	lima, applies := onMac(t)
	cfg := vmBox(t, "devbox")
	lima.Fail["create"] = errors.New("interrupted")
	wantRun(t, 1, "interrupted", "create", "devbox")
	delete(lima.Fail, "create")
	lima.Mute = true
	wantRun(t, 1, "wrote no SSH host key", "create", "devbox")
	if *applies != 0 {
		t.Fatal("applied to a VM whose host key is not known")
	}
	r, _ := vmOf(cfg)
	lima.Mute = false
	wantRun(t, 0, "", "stop", "devbox", "--yes")
	var out bytes.Buffer
	if code := (realRunner{}).vmReady(context.Background(), cfg, options{}, true, &out, &out); code != 0 {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if now, _ := vmOf(cfg); now.ID != r.ID || len(lima.Instances) != 1 {
		t.Errorf("VM %s became %s", r.ID, now.ID)
	}
}

func TestVMDestroyAccess(t *testing.T) {
	isolate(t)
	onMac(t)
	s := config.StarterFor("devbox", config.ProviderVM)
	s.Keys = []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKey you@laptop"}
	s.Agents, s.NoGH, s.NoTailscale = []string{config.AgentCodex}, true, true
	register(t, s)
	wantRun(t, 0, "", "create", "devbox")
	if err := saveUpState("devbox", upState{Via: viaVM, Stage: stageReady}); err != nil {
		t.Fatal(err)
	}
	onTerminal(t, true)
	out := wantRun(t, 0, "After deleting the VM, check and revoke any remaining access for devbox.\n"+
		"  Tailscale  if the box joined your tailnet, remove the machine at https://login.tailscale.com/admin/machines\n"+
		"  GitHub     if you signed in to GitHub on it, revoke the agent's token at https://github.com/settings/personal-access-tokens or GitHub CLI at https://github.com/settings/applications\n"+
		"  Claude     if you signed in to Claude on it, revoke the box's sign-in in your Claude account settings\n"+
		"  OpenAI     revoke the box's sign-in in your ChatGPT or OpenAI account settings\n"+
		"  Google     if you signed in to Antigravity on it, review access in your Google account and revoke the box's sign-in\n"+
		"  OpenCode   if you signed in to OpenCode on it, revoke access with each provider you connected\n"+
		"  Other      revoke any other sign-ins, tokens, API keys and deploy keys you gave the agent\n",
		"destroy", "devbox", "--yes", "--discard-work")
	if strings.Contains(out, "server") ||
		!strings.HasSuffix(out, "keelbox: devbox's config is kept: keelbox up devbox creates the VM again, keelbox forget devbox removes the box from keelbox.\n") {
		t.Errorf("Codex-only VM:\n%s", out)
	}
	if _, ok := loadUpState(&config.Config{Box: "devbox"}); ok {
		t.Error("destroy left the sign-in record")
	}
	m, _ := loadDestroyedMark("devbox")
	wantRun(t, 0, "VM destroyed "+day(m.At)+": keelbox up devbox or keelbox forget devbox", "ls")
	wantRun(t, 1, "devbox has no VM (keelbox destroy deleted it on "+day(m.At)+"); create it: keelbox up devbox, or remove the box from keelbox: keelbox forget devbox", "destroy", "devbox")
}

func TestVMDestroyCannotSaveMark(t *testing.T) {
	isolate(t)
	cfg := vmBox(t, "devbox")
	if err := os.Mkdir(destroyedMarkPath("devbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	noteDestroyed(cfg, options{}, io.Discard, &out)
	if !strings.Contains(out.String(), "warning: could not note here that the VM is destroyed: ") {
		t.Errorf("warning: %s", out.String())
	}
}

// Each VM is known by its own keys, whichever port it has.
func TestVMPinsFollowTheVM(t *testing.T) {
	isolate(t)
	onMac(t)
	a, b := vmBox(t, "one"), vmBox(t, "two")
	wantRun(t, 0, "", "create", "one")
	wantRun(t, 0, "", "create", "two")
	ra, _ := vmOf(a)
	rb, _ := vmOf(b)
	if ra.Port == rb.Port || ra.Alias() == rb.Alias() {
		t.Fatalf("%+v %+v", ra, rb)
	}
	// The other VM's port is not this box's address, and has no pin.
	if s := sshTarget(a, addr{"127.0.0.1", rb.Port}, options{}, io.Discard, io.Discard); s.HostKeyAlias != "" || s.IsKnown() {
		t.Errorf("one trusts the port of two: %q", s.HostKeyAlias)
	}
	text := sshConfigText()
	for _, r := range []*vm.Record{ra, rb} {
		if !strings.Contains(text, "HostKeyAlias "+r.Alias()) {
			t.Errorf("ssh-config lacks %s:\n%s", r.Alias(), text)
		}
	}
	// Over the tailnet, the box must show the keys its VM is pinned by.
	a.Access.Tailscale.Enabled = nil
	s := sshTarget(a, addr{"100.64.0.9", 22}, options{}, io.Discard, io.Discard)
	if err := s.CopyPinsFrom(pinnedAs(a, publicAddr(a, ""))); err != nil || !s.IsKnown() {
		t.Errorf("pins did not follow to the tailnet: %v", err)
	}
	// This computer uses the VM's own port all the same, also when the tailnet
	// address answers.
	a.Target.SSH.TailnetHost = loopback(rb).String()
	if got := reach(context.Background(), a, publicAddr(a, ""), io.Discard); got != loopback(ra) {
		t.Errorf("reached at %s", got)
	}

	// A pin that no longer fits is replaced from the console at a start,
	// and the error says so.
	local := sshTarget(a, publicAddr(a, ""), options{}, io.Discard, io.Discard)
	if err := local.Pin([]provider.HostKey{{Type: "ssh-ed25519", Blob: "AAAAC3NzaC1lZDI1NTE5AAAAIStale"}}); err != nil {
		t.Fatal(err)
	}
	err := sshFailure(context.Background(), errors.New("ssh "+local.User+"@127.0.0.1: Host key verification failed.: exit status 255"), a, local, options{configFile: boxConfigPath("one")}, "status")
	if err == nil || !strings.Contains(err.Error(), "keelbox stop one, then keelbox start one") {
		t.Errorf("error: %v", err)
	}
	// Plain ssh knows nothing of the VM's keys, so it is not the advice.
	err = sshFailure(context.Background(), errors.New("ssh "+local.User+"@127.0.0.1: exit status 255: Permission denied (publickey)."), a, local, options{configFile: boxConfigPath("one")}, "status")
	if err == nil || !strings.HasSuffix(err.Error(), "keelbox ssh one --admin") {
		t.Errorf("error: %v", err)
	}
	wantRun(t, 0, "", "stop", "one", "--yes")
	taken, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(ra.Port)) // another program answers there meanwhile
	if err != nil {
		t.Fatal(err)
	}
	wantRun(t, 0, "", "start", "one")
	_ = taken.Close()
	if known, _ := os.ReadFile(knownHosts(a)); strings.Contains(string(known), "Stale") || strings.Count(string(known), ra.Alias()) != 1 {
		t.Errorf("pins after a start:\n%s", known)
	}
}

type slowLima struct{ t *testing.T }

func (l slowLima) Run(ctx context.Context, _, _ string, args ...string) ([]byte, error) {
	l.t.Errorf("read-only command ran limactl %v", args)
	select {
	case <-time.After(3 * time.Second):
	case <-ctx.Done():
	}
	return nil, context.DeadlineExceeded
}

func TestVMStoppedWithPortInUse(t *testing.T) {
	for platform, binary := range map[string]string{"darwin": "limactl", "linux": "limactl-linux"} {
		t.Run(platform, func(t *testing.T) {
			testVMStoppedWithPortInUse(t, platform, binary)
		})
	}
}

func testVMStoppedWithPortInUse(t *testing.T, platform, binary string) {
	isolate(t)
	lima, _ := onMac(t)
	openVMs().OS = platform
	one, two := vmBox(t, "one"), vmBox(t, "two")
	for _, name := range []string{"one", "two"} {
		wantRun(t, 0, "", "create", name)
		if err := saveUpState(name, upState{Via: viaVM, Stage: stageReady}); err != nil {
			t.Fatal(err)
		}
	}
	wantRun(t, 0, "", "stop", "one", "--yes")
	r, _ := vmOf(one)
	unlock, err := lockBox("one", "keelbox start one")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	v := openVMs()
	v.Run = slowLima{t}
	wantRun(t, 0, "VM stopped: keelbox start one", "ls")
	taken, err := net.Listen("tcp4", loopback(r).String())
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	out := wantRun(t, 0, "VM stopped: keelbox start one", "ls")
	if !strings.Contains(out, "ready") || strings.Contains(out, "keelbox start two") {
		t.Errorf("ls:\n%s", out)
	}
	wantRun(t, 0, `"status": "VM stopped: keelbox start one"`, "ls", "--json")
	wantRun(t, 1, "one is stopped; start it: keelbox start one", "doctor", "one")
	if err := vmDown(t.Context(), two, "two"); err != nil {
		t.Errorf("running VM: %v", err)
	}
	if row := fetchStatusAllRow(t.Context(), "one"); row.Reach != reachStopped {
		t.Errorf("status --all: %+v", row)
	}

	// No Lima: neither download it nor assume a listening VM is off.
	downloads := lima.Downloads
	if err := os.Remove(filepath.Join(v.Dir, binary)); err != nil {
		t.Fatal(err)
	}
	if out := wantRun(t, 0, "ready", "ls"); strings.Count(out, "ready") != 2 || lima.Downloads != downloads {
		t.Errorf("ls without Lima: %d downloads\n%s", lima.Downloads-downloads, out)
	}
	if err := vmDown(t.Context(), two, "two"); err != nil {
		t.Errorf("without Lima: %v", err)
	}
}

// On another computer the box is reached over the tailnet, and its VM is
// left to the host that holds it.
func TestVMFromAnotherComputer(t *testing.T) {
	isolate(t)
	onMac(t)
	cfg := vmBox(t, "devbox")
	cfg.Target.SSH.TailnetHost = "devbox.example.ts.net"
	if err := vmDown(context.Background(), cfg, "devbox"); err != nil {
		t.Error(err)
	}
	if a := publicAddr(cfg, ""); a.host != "" {
		t.Errorf("address %s", a)
	}
	wantRun(t, 1, "If it is on another computer", "stop", "devbox", "--yes")
}

func TestVMStandaloneConfig(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	cfg := vmBox(t, "devbox")
	const path = "my box.yaml"
	if err := os.Rename(boxConfigPath("devbox"), path); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 1, "keelbox create 'my box.yaml'", "start", path)
	host := vmHost
	unsupported := func(context.Context) vm.Host { return vm.Host{OS: "darwin", Arch: "arm64", MacOS: 12} }
	vmHost = unsupported
	wantRun(t, 1, "Software Update, then run: keelbox create 'my box.yaml'\n", "create", path)
	vmHost = host
	// A first boot that fails leaves no VM that start knows of.
	lima.Fail["start"] = errors.New("failed boot")
	wantRun(t, 1, "to try again: keelbox create 'my box.yaml'\n", "create", path)
	delete(lima.Fail, "start")
	wantRun(t, 0, "creating the VM", "create", path)
	wantRun(t, 0, "", "stop", path, "--yes")
	wantRun(t, 1, "Make sure the VM is running and try again. To delete it without the check, run keelbox destroy 'my box.yaml' --yes --discard-work\n", "destroy", path, "--yes")
	wantRun(t, exitNoConnection, "keelbox start 'my box.yaml'", "ssh", path, "--", "true")
	vmHost = unsupported
	wantRun(t, 1, "Software Update, then run: keelbox start 'my box.yaml'\n", "start", path)
	vmHost = host
	broken, _ := vmOf(cfg)
	lima.Instances[broken.Instance()].Status = "Broken"
	out := wantRun(t, 1, "the VM of devbox is Broken", "start", path)
	if !strings.Contains(out, "keelbox ssh 'my box.yaml' --admin -- sudo systemctl poweroff") ||
		!strings.Contains(out, " list kb-") || strings.Count(out, "keelbox start 'my box.yaml'") != 2 {
		t.Errorf("shutdown advice: %s", out)
	}
	lima.PowerOff(broken.Instance())
	lima.Fail["start"] = errors.New("failed boot")
	wantRun(t, 1, "to try again: keelbox start 'my box.yaml'\n", "start", path)
	delete(lima.Fail, "start")
	wantRun(t, 0, "keelbox attach 'my box.yaml'", "start", path)
	provider.ForgetHost(knownHosts(cfg), pinnedAs(cfg, addr{}))
	wantRun(t, exitNoConnection, "keelbox start 'my box.yaml'", "ssh", path, "--", "true")
	r, _ := vmOf(cfg)
	lima.PowerOff(r.Instance())
	if err := os.Remove(filepath.Join(lima.Instances[r.Instance()].Dir, "disk")); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 1, "keelbox destroy 'my box.yaml' --discard-work", "doctor", path)
}

func TestVMCommandsOnOtherBoxes(t *testing.T) {
	isolate(t)
	register(t, config.StarterFor("cloudy", config.ProviderHetzner))
	register(t, config.StarterFor("nas", config.ProviderSSH))
	wantRun(t, 2, "keelbox park cloudy", "stop", "cloudy")
	wantRun(t, 2, "keelbox reboot nas", "start", "nas")
	wantRun(t, 2, "--size is for a cloud server", "resize", "cloudy", "--memory", "8")
}

func TestUpVM(t *testing.T) {
	home := isolate(t)
	laptopKey(t, home)
	onMac(t)
	r := &fakeRunner{signed: true}
	code, out := upWithChoices(t, r, script(
		"3",      // where: a VM on this computer
		"devbox", // name
		"n",      // not the suggested size
		"6",      // CPUs
		"40",     // memory: more than fits
		"12",     // memory
		"",       // disk: 64
		"2",      // start at login
		"",       // Everything
		"",       // agents: both
		"",       // GitHub CLI
		"",       // Tailscale
		"",       // The internet only
		"",       // go ahead
		"n",      // Remote Control
	), "up")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	cfg, st := loadBox(t, "devbox")
	if want := (config.VM{CPUs: 6, MemoryGiB: 12, DiskGiB: 64, Autostart: "login"}); cfg.Target.VM != want || cfg.Target.Provider != "vm" {
		t.Errorf("target: %+v", cfg.Target)
	}
	if cfg.PublicSSHMode() != config.PublicSSHLAN || st.Via != viaVM {
		t.Errorf("public_ssh %s, via %s", cfg.PublicSSHMode(), st.Via)
	}
	for _, want := range []string{"Root services in the VM", "keelbox network devbox --open", "4 to 28 GB of memory", "about 650 MB", "It pauses while the host sleeps", "This computer and your tailnet reach it", "keelbox stop devbox"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "public SSH") || !strings.Contains(out, "Step 5 of 7: Create the VM") || r.calls[0] != "create devbox" {
		t.Errorf("calls %v\n%s", r.calls, out)
	}

	// Ready already: up starts the VM again and changes nothing.
	r = &fakeRunner{signed: true}
	code, out = upWith(t, r, nil, "up", "devbox", "--cpus", "2", "--memory", "8", "--disk", "80", "--autostart", "off")
	warnings, _, _ := strings.Cut(out, "\n\n")
	if code != 0 || strings.Join(r.calls, " ") != "start devbox" || strings.Contains(warnings, "keelbox apply devbox") {
		t.Errorf("exit %d, calls %v\n%s", code, r.calls, out)
	}
	for _, want := range []string{
		"keelbox up leaves the VM's size unchanged. To resize it, run keelbox resize devbox --cpus 2 --memory 8 --disk 80",
		"keelbox up ignores --autostart on an existing VM. Set target.vm.autostart to login or off in ~/.config/keelbox/boxes/devbox.yaml and run keelbox start devbox",
	} {
		if !strings.Contains(warnings, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	for _, memory := range []string{"12", "16"} {
		code, out := upWith(t, &fakeRunner{signed: true}, nil, "up", "devbox", "--cpus", "6", "--memory", memory, "--disk", "64", "--autostart", "login")
		want := "keelbox up leaves the VM's size unchanged. To resize it, run keelbox resize devbox --memory 16\n"
		if code != 0 || strings.Contains(out, "ignores --autostart") ||
			strings.Contains(out, "leaves the VM's size unchanged") != (memory == "16") ||
			memory == "16" && !strings.Contains(out, want) {
			t.Errorf("memory %s: exit %d\n%s", memory, code, out)
		}
	}
}

func TestUpVMRefusals(t *testing.T) {
	home := isolate(t)
	laptopKey(t, home)
	onMac(t)
	r := &fakeRunner{signed: true}
	for _, tt := range []struct {
		want string
		args []string
	}{
		{"2 to 10 CPUs", []string{"--cpus", "1"}},
		{"4 to 28 GB of memory", []string{"--memory", "64"}},
		{"20 GB or more", []string{"--disk", "10"}},
		{"use off or login", []string{"--autostart", "boot"}},
		{"public_ssh: lan", []string{"--public-ssh", "closed"}},
	} {
		code, out := upWith(t, r, nil, append([]string{"up", "devbox", "--provider", "vm", "--yes"}, tt.args...)...)
		if code != 2 || !strings.Contains(out, tt.want) {
			t.Errorf("%v: exit %d, want %q:\n%s", tt.args, code, tt.want, out)
		}
	}
	// Declined at the review: nothing is made.
	openVMs().OS = "linux"
	if code, out := upWith(t, r, script("", "", "", "", "", "n"), "up", "devbox", "--provider", "vm"); code != 0 ||
		!strings.Contains(out, "Docker, LXD and other VM networks") || !strings.Contains(out, "container's own address") {
		t.Errorf("declined: exit %d\n%s", code, out)
	}
	if len(r.calls) != 0 || isRegistered("devbox") {
		t.Errorf("calls %v", r.calls)
	}

	// A computer that cannot run one refuses, and drops a kept answer.
	vmHost = func(context.Context) vm.Host { return vm.Host{OS: "linux", Arch: "amd64"} }
	if d, ok := loadDraft(); !ok || d.Answers["provider"] != "" {
		t.Errorf("draft %+v", d)
	}
	code, out := upWith(t, r, nil, "up", "devbox", "--provider", "vm", "--yes")
	if code != 2 || !strings.Contains(out, "/dev/kvm") || !strings.Contains(out, "keelbox up devbox --provider ssh") {
		t.Errorf("exit %d\n%s", code, out)
	}
	for _, c := range whereChoices() {
		if c.Key == viaVM {
			t.Error("a VM is offered where none can run")
		}
	}
}

// keelbox forget leaves the VM, and keelbox up takes it up again as it was:
// destroy looks for work where the config says the projects are.
func TestForgottenVMIsTakenUpAgain(t *testing.T) {
	home := isolate(t)
	laptopKey(t, home)
	lima, _ := onMac(t)
	cfg := vmBox(t, "devbox")
	wantRun(t, 0, "", "create", "devbox")
	before, _ := os.ReadFile(boxConfigPath("devbox"))
	wantRun(t, 0, "to take it up again: keelbox up devbox.", "forget", "devbox", "--yes")
	if known, _ := os.ReadFile(knownHosts(cfg)); len(lima.Instances) != 1 || isRegistered("devbox") || strings.Contains(string(known), "keelbox-vm-") {
		t.Fatalf("after forget: %d VMs, pins %q", len(lima.Instances), known)
	}
	r := &fakeRunner{signed: true}
	code, out := upWith(t, r, nil, "up", "devbox", "--yes")
	if after, _ := os.ReadFile(boxConfigPath("devbox")); code != 0 || r.calls[0] != "start devbox" || string(after) != string(before) {
		t.Fatalf("exit %d, calls %v, config\n%s\n%s", code, r.calls, after, out)
	}
	record := filepath.Join(openVMs().Dir, "devbox.json")
	good, _ := os.ReadFile(record)
	if err := os.WriteFile(record, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 1, "does not describe the VM of devbox", "forget", "devbox", "--yes")
	if err := os.WriteFile(record, good, 0o600); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 0, "", "destroy", "devbox", "--yes", "--discard-work")

	// Without its config, keelbox does not guess what the VM has on it.
	vmBox(t, "other")
	wantRun(t, 0, "", "create", "other")
	if err := os.Remove(boxConfigPath("other")); err != nil {
		t.Fatal(err)
	}
	if code, out := upWith(t, r, nil, "up", "other", "--provider", "vm", "--yes"); code == 0 || !strings.Contains(out, "keelbox init") || len(lima.Instances) != 1 {
		t.Errorf("exit %d\n%s", code, out)
	}
}

// For a VM the tailnet is news and public SSH is not: nothing outside the
// Mac reaches its sshd.
func TestVMTailnetHint(t *testing.T) {
	isolate(t)
	onMac(t)
	cfg := vmBox(t, "devbox")
	wantRun(t, 0, "", "create", "devbox")
	bin := t.TempDir()
	script := `#!/bin/sh
case "$*" in
  *'tailscale status'*) printf '{"BackendState":"%s","Self":{"DNSName":"devbox.tail.ts.net.","TailscaleIPs":["100.75.8.2"]}}' "$STATE" ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil { //nolint:gosec // G306: a program for this test to run
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for _, c := range []struct {
		state string
		o     options
		want  string
	}{{"NeedsLogin", options{}, "keelbox login devbox tailscale"}, {"NeedsLogin", options{inUp: true}, ""}, {"Running", options{}, ""}} {
		t.Setenv("STATE", c.state)
		var out bytes.Buffer
		if code, a := closeOverTailnet(context.Background(), cfg, publicAddr(cfg, ""), c.o, &out, &out); code != 0 || a.host != "127.0.0.1" {
			t.Errorf("exit %d at %s", code, a)
		}
		if got := out.String(); strings.Contains(got, "public SSH") || !strings.Contains(got, c.want) || c.want == "" && got != "" {
			t.Errorf("%+v: %q, want %q", c.o, got, c.want)
		}
	}
	if r, ok := loadRecord(cfg); !ok || r.TailnetHost != "100.75.8.2" || r.TailnetName != "devbox.tail.ts.net" || r.TailnetPort != 22 {
		t.Fatalf("VM address for export: %+v", r)
	}
	if _, ok := tailnetAddr(cfg); ok {
		t.Fatal("the host should still use the VM's local port")
	}
	forgetRecord(cfg)
	stub := stubSSH(t)
	stub.write("ssh", `#!/bin/sh
case "$*" in
  *'sudo tailscale up'*) touch "$KB_SSH_STUB/joined" ;;
  *'tailscale status --json'*) test -f "$KB_SSH_STUB/joined" || exit 1
    echo '{"BackendState":"Running","Self":{"TailscaleIPs":["100.75.8.3"]}}' ;;
  *) exit 1 ;;
esac
`, 0700)
	var log bytes.Buffer
	res := signInAll(t.Context(), cfg, options{configFile: boxConfigPath(cfg.Box)}, "tailscale", noPrompt(), &log, &log)
	if r, ok := loadRecord(cfg); !contains(res.signed, "tailscale") || !ok || r.TailnetHost != "100.75.8.3" || r.TailnetPort != 22 {
		t.Fatalf("login did not record the new VM address: %+v %+v %s", res, r, log.String())
	}
}

// A reachable guest can still have lost its marks. No command should run
// on it, even when the owner has waived the work check.
func TestVMDestroyVerifiesBeforeSignOut(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	cfg := vmBox(t, "devbox")
	wantRun(t, 0, "", "create", "devbox")
	r, _ := vmOf(cfg)
	lima.Instances[r.Instance()].Param = nil
	oldProbe, oldSignOut := boxProjects, signOutTailscale
	t.Cleanup(func() { boxProjects, signOutTailscale = oldProbe, oldSignOut })
	boxProjects = func(context.Context, *config.Config, string, options) (*snapshot.Projects, error) {
		t.Error("checked projects before verifying ownership")
		return &snapshot.Projects{}, nil
	}
	signOutTailscale = func(context.Context, *config.Config, string, options) error {
		t.Error("signed an unmarked VM out of Tailscale")
		return nil
	}
	wantRun(t, 1, "does not carry the marks", "destroy", "devbox", "--yes")
	wantRun(t, 1, "does not carry the marks", "destroy", "devbox", "--yes", "--discard-work")
}

func TestVMLockCoversForgetAndRecovery(t *testing.T) {
	for _, op := range []string{"forget", "up"} {
		t.Run(op, func(t *testing.T) {
			isolate(t)
			onMac(t)
			vmBox(t, "blue")
			wantRun(t, 0, "", "create", "blue")
			if err := os.Rename(boxConfigPath("blue"), boxConfigPath("green")); err != nil {
				t.Fatal(err)
			}
			name := "green"
			if op == "up" {
				wantRun(t, 0, "", "forget", name, "--yes")
				name = "blue"
			}
			unlock, err := lockBox("blue", "")
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			code, out := keelboxRun(op, name, "--yes")
			if code == 0 || !strings.Contains(out, "another keelbox command is working on blue") {
				t.Errorf("%s accepted a locked box: %s", op, out)
			}
			_, saved := os.Stat(vmConfig("blue"))
			if isRegistered("blue") || isRegistered("green") != (op == "forget") || (saved == nil) != (op == "up") {
				t.Error("the config moved under a lock")
			}
			if u, err := lockBox("blue", ""); err == nil {
				u()
				t.Error("the lock was removed")
			}
		})
	}
}

func TestVMPendingStartRefreshesHostKeys(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	cfg := vmBox(t, "devbox")
	wantRun(t, 0, "", "create", "devbox")
	r, _ := vmOf(cfg)
	s := sshTarget(cfg, loopback(r), options{}, io.Discard, io.Discard)
	if err := s.Pin([]provider.HostKey{{Type: "ssh-ed25519", Blob: "AAAAC3NzaC1lZDI1NTE5AAAAIStale"}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := openVMs().Stop(ctx, r, func(context.Context) error { cancel(); return nil }); err == nil || !r.Stopping {
		t.Fatalf("interrupted stop: %v", err)
	}
	timer := time.AfterFunc(100*time.Millisecond, func() { lima.PowerOff(r.Instance()) })
	defer timer.Stop()
	wantRun(t, 0, "", "start", "devbox")
	if known, err := os.ReadFile(knownHosts(cfg)); err != nil || strings.Contains(string(known), "Stale") || !s.IsKnown() {
		t.Errorf("pins after a pending shutdown: %s, %v", known, err)
	}
}

func TestVMMissingDiskIsNotAStoppedBox(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	cfg := vmBox(t, "devbox")
	wantRun(t, 0, "", "create", "devbox")
	wantRun(t, 0, "", "stop", "devbox", "--yes")
	r, _ := vmOf(cfg)
	dir := lima.Instances[r.Instance()].Dir
	lima.Calls = nil
	for _, path := range []string{filepath.Join(dir, "disk"), dir} {
		if err := os.Rename(path, path+".moved"); err != nil {
			t.Fatal(err)
		}
		row := fetchStatusAllRow(t.Context(), "devbox")
		if row.Reach != reachUnreachable || statusAllExit([]statusAllRow{row}) != 1 || listRow("devbox").state == stateStopped {
			t.Errorf("missing %s: %+v", filepath.Base(path), row)
		}
	}
	if len(lima.Calls) != 0 {
		t.Errorf("read-only commands ran %q", lima.Calls)
	}
}

type cancelAfterBoot struct {
	vm.Runner
	cancel context.CancelFunc
}

func (l cancelAfterBoot) Run(ctx context.Context, exe, home string, args ...string) ([]byte, error) {
	out, err := l.Runner.Run(ctx, exe, home, args...)
	if err == nil && args[0] == "start" {
		l.cancel()
	}
	return out, err
}

func TestVMInterruptedBeforePin(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	v := openVMs()
	v.OS, v.Arch = "linux", "amd64"
	cfg := vmBox(t, "blue")
	wantRun(t, 0, "", "create", "blue")
	wantRun(t, 0, "", "stop", "blue", "--yes")
	r, _ := vmOf(cfg)
	s := sshTarget(cfg, loopback(r), options{}, io.Discard, io.Discard)
	if err := s.Pin([]provider.HostKey{{Type: "ssh-ed25519", Blob: "AAAAC3NzaC1lZDI1NTE5AAAAIStale"}}); err != nil || !s.IsKnown() {
		t.Fatalf("old pin: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	v.Run = cancelAfterBoot{lima, cancel}
	var out bytes.Buffer
	if code := (realRunner{}).vmReady(ctx, cfg, options{}, false, &out, &out); code == 0 {
		t.Fatalf("expected interruption: %s", out.String())
	}
	v.Run = lima
	calls := len(lima.Calls)
	wantRun(t, 0, "blue runs", "start", "blue")
	if len(lima.Calls) != calls {
		t.Fatalf("restarted a running VM: %v", lima.Calls[calls:])
	}
	if data, err := os.ReadFile(knownHosts(cfg)); err != nil || !bytes.Contains(data, []byte(vmtest.HostKey)) || bytes.Contains(data, []byte("Stale")) {
		t.Fatalf("pins after retry: %s, %v", data, err)
	}
	if saved, err := vmOf(cfg); err != nil || saved == nil || saved.Starting {
		t.Fatalf("start still pending: %+v, %v", saved, err)
	}
}

// While keelbox up works on a VM, or after it stopped part way, the way on
// is keelbox up: nothing may point to start, or call the disk missing.
func TestVMListedDuringSetup(t *testing.T) {
	isolate(t)
	onMac(t)
	cfg := vmBox(t, "devbox")
	wantRun(t, 0, "", "create", "devbox")
	wantRun(t, 0, "", "stop", "devbox", "--yes")
	if err := saveUpState("devbox", upState{Via: viaVM, Stage: stageApplied}); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 0, stateNeedsSignIn+": keelbox up devbox", "ls")

	r, err := vmOf(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(openVMs().Dir, "lima", r.Instance())); err != nil {
		t.Fatal(err)
	}
	if err := saveUpState("devbox", upState{Via: viaVM, Stage: stageConfigured}); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 0, stateNotCreated+": keelbox up devbox", "ls")
}

func TestVMRunningWithoutSSH(t *testing.T) {
	isolate(t)
	onMac(t)
	cfg := vmBox(t, "devbox")
	wantRun(t, 0, "", "create", "devbox")
	r, err := vmOf(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(openVMs().Dir, "lima", r.Instance())
	wantRun(t, 0, "", "stop", "devbox", "--yes")
	// Its process lives and nothing listens on its port, as while it boots.
	if err := os.WriteFile(filepath.Join(dir, "vz.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 1, "the VM of devbox runs, and its SSH does not answer. If it has just started, try again in a minute. Otherwise turn it off and on: keelbox stop devbox, then keelbox start devbox", "doctor", "devbox")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := vmDown(cancelled, cfg, "devbox"); !errors.Is(err, context.Canceled) {
		t.Errorf("after Ctrl-C: %v", err)
	}
}
