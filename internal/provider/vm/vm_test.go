package vm_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/provider/vm"
	"github.com/keelbox/keelbox/internal/provider/vm/vmtest"
	"github.com/keelbox/keelbox/internal/runlock"
)

var guest = vm.Guest{Admin: "admin", Keys: []string{"ssh-ed25519 AAAA one's $(key)"}, Size: vm.Size{CPUs: 2, MemoryGiB: 4, DiskGiB: 64}}

func create(t *testing.T, v *vm.VMs, box string) *vm.Record {
	t.Helper()
	r, err := v.Create(context.Background(), box, guest)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// unasked is a guest that does not take a shutdown over SSH.
func unasked(context.Context) error { return errors.New("no answer") }

// used is a VM that has run, and is off.
func used(t *testing.T, v *vm.VMs, box string) *vm.Record {
	t.Helper()
	r := create(t, v, box)
	if err := v.Start(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if err := v.Pinned(r); err != nil {
		t.Fatal(err)
	}
	if err := v.Stop(t.Context(), r, unasked); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLifecycle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	v, l := vmtest.New(t)
	if got := strings.Join(v.Missing(), ", "); !strings.Contains(got, "Lima ") || !strings.Contains(got, "Ubuntu ") {
		t.Errorf("missing before create: %s", got)
	}
	r := create(t, v, "devbox")
	if len(v.Missing()) != 0 || l.Downloads != 2 {
		t.Errorf("after create: missing %v, %d downloads", v.Missing(), l.Downloads)
	}
	if r.Listening(ctx) {
		t.Error("a created VM should not run yet")
	}
	for range 2 { // a second start and stop change nothing
		if err := v.Start(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if st, err := v.Inspect(ctx, r); err != nil || !st.Running || st.Size != guest.Size || !r.Listening(ctx) {
		t.Fatalf("started: %+v, %v", st, err)
	}
	keys, err := v.HostKeys(r)
	if err != nil || len(keys) != 1 || keys[0].Type+" "+keys[0].Blob != vmtest.HostKey {
		t.Fatalf("host keys: %v, %v", keys, err)
	}
	if err := v.Resize(ctx, r, guest.Size); err == nil || !strings.Contains(err.Error(), "keelbox stop devbox") {
		t.Errorf("resize of a running VM: %v", err)
	}
	for range 2 {
		if err := v.Stop(ctx, r, unasked); err != nil {
			t.Fatal(err)
		}
	}
	to := vm.Size{CPUs: 4, MemoryGiB: 8, DiskGiB: 80}
	if err := v.Resize(ctx, r, to); err != nil {
		t.Fatal(err)
	}
	if st, _ := v.Inspect(ctx, r); st.Running || st.Size != to {
		t.Errorf("resized: %+v", st)
	}
	if err := v.Resize(ctx, r, guest.Size); err == nil {
		t.Error("a disk was made smaller")
	}
	if err := v.SetAutostart(ctx, r, config.AutostartLogin); err != nil || r.Autostart() != config.AutostartLogin {
		t.Errorf("autostart: %v, %s", err, r.Autostart())
	}
	if err := v.Delete(ctx, r); err != nil {
		t.Fatal(err)
	}
	if again, err := v.Load("devbox"); again != nil || err != nil || len(l.Instances) != 0 || r.Autostart() != config.AutostartOff {
		t.Errorf("after delete: %+v, %v, %v", again, err, l.Instances)
	}
	if left, err := os.ReadDir(v.Dir); err != nil || len(left) != 1 || left[0].Name() != "lima.lock" {
		t.Errorf("after last VM: %v, %v", left, err)
	}
	if left, _ := os.ReadDir(v.Cache); len(left) != 0 {
		t.Errorf("left in %s: %v", v.Cache, left)
	}
	want := []string{"create", "start", "stop", "edit", "autostart enable --condition=login --keep-alive=false", "autostart disable", "delete"}
	for i, c := range l.Calls {
		if i >= len(want) || !strings.HasPrefix(c, want[i]) {
			t.Fatalf("calls %q, want %q", l.Calls, want)
		}
	}
}

// The guest shares nothing of the Mac, and its keys reach the script as
// data.
func TestTemplate(t *testing.T) {
	v, l := vmtest.New(t)
	r := create(t, v, "devbox")
	var c struct {
		Plain  bool
		Mounts []any
		SSH    struct {
			LocalPort                       int  `yaml:"localPort"`
			LoadDotSSHPubKeys, ForwardAgent bool `yaml:",omitempty"`
		}
		NetworkOpts       struct{ HostLoopback bool } `yaml:"networkOpts"`
		PropagateProxyEnv bool                        `yaml:"propagateProxyEnv"`
		PortForwards      []any                       `yaml:"portForwards"`
		Provision         []struct{ Mode, Script string }
	}
	doc := l.Instances[r.Instance()].Template
	if err := yaml.Unmarshal([]byte(doc), &c); err != nil {
		t.Fatal(err)
	}
	if !c.Plain || len(c.Mounts) != 0 || len(c.PortForwards) != 0 || c.SSH.LocalPort != r.Port {
		t.Errorf("template: %+v", c)
	}
	for _, off := range []string{"loadDotSSHPubKeys: false", "forwardAgent: false", "hostLoopback: false", "propagateProxyEnv: false"} {
		if !strings.Contains(doc, off) {
			t.Errorf("template lacks %s:\n%s", off, doc)
		}
	}
	if len(c.Provision) != 2 || c.Provision[0].Mode != "boot" || strings.Contains(doc, "@") && strings.Contains(doc, "@ADMIN@") {
		t.Fatalf("provision: %+v", c.Provision)
	}
	for _, p := range c.Provision {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(p.Script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s script: %v\n%s", p.Mode, err, out)
		}
	}
	_, body, ok := strings.Cut(c.Provision[1].Script, "runuser -u admin -- /bin/sh -eu <<'ADMIN_KEYS'\n")
	script, root, end := strings.Cut(body, "\nADMIN_KEYS\n")
	if !ok || !end || !strings.Contains(root, "/dev/hvc0") {
		t.Fatalf("admin and console scripts: %s", c.Provision[1].Script)
	}
	// Run the admin's part twice with Lima's key already in place.
	home := t.TempDir()
	keys := filepath.Join(home, ".ssh", "authorized_keys")
	if err := os.Mkdir(filepath.Dir(keys), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keys, []byte("lima-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		cmd := exec.Command("sh", "-eu")
		cmd.Env = append(os.Environ(), "HOME="+home)
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("admin keys: %v\n%s", err, out)
		}
	}
	want := "lima-key\n# >>> keelbox keys >>>\n" + guest.Keys[0] + "\n# <<< keelbox keys <<<\n"
	if text, err := os.ReadFile(keys); err != nil || string(text) != want {
		t.Errorf("admin keys: %q, %v", text, err)
	}
}

// A VM that never started is made again; one that did is not, whatever its
// record says.
func TestCreateAfterAnInterruptedCreate(t *testing.T) {
	ctx := context.Background()
	v, l := vmtest.New(t)
	l.Fail["create"] = context.Canceled
	if _, err := v.Create(ctx, "devbox", guest); !errors.Is(err, context.Canceled) {
		t.Fatalf("create: %v", err)
	}
	r, err := v.Load("devbox")
	if err != nil || r == nil || r.Created {
		t.Fatalf("no record of the intent: %+v, %v", r, err)
	}
	delete(l.Fail, "create")
	// Whatever is in the VM's directory without its marks stays, and is said.
	dir := filepath.Join(v.Dir, "lima", r.Instance())
	part := filepath.Join(dir, "part")
	if err := os.MkdirAll(part, 0o700); err != nil {
		t.Fatal(err)
	}
	l.Calls = nil
	_, err = v.Create(ctx, "devbox", guest)
	for what, err := range map[string]error{"create": err, "delete": v.Delete(ctx, r)} {
		if err == nil || !strings.Contains(err.Error(), "rm -rf '"+dir+"', then run the same command again") {
			t.Errorf("%s over an unknown directory: %v", what, err)
		}
	}
	if saved, err := v.Load("devbox"); err != nil || saved == nil || *saved != *r || len(l.Calls) != 0 {
		t.Errorf("record %+v, was %+v (%v); ran %q", saved, r, err, l.Calls)
	}
	// So does a link in its place, with what it leads to.
	if err := os.Rename(dir, dir+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+".moved", dir); err != nil {
		t.Fatal(err)
	}
	if err := v.Delete(ctx, r); err == nil {
		t.Error("deleted a link keelbox did not make")
	}
	if _, err := os.Stat(filepath.Join(dir, "part")); err != nil {
		t.Errorf("not kept: %v", err)
	}
	if err := errors.Join(os.Remove(dir), os.RemoveAll(dir+".moved")); err != nil {
		t.Fatal(err)
	}
	// An empty directory is what limactl create starts with. The VM is made
	// under the same ID.
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	again := create(t, v, "devbox")
	if again.ID != r.ID || l.Downloads != 2 {
		t.Errorf("created again as %+v after %d downloads", again, l.Downloads)
	}
	l.Hook = func(command string) {
		if command == "start" { // keelbox is stopped while the VM starts
			_ = os.WriteFile(filepath.Join(v.Dir, "lima", r.Instance(), "serialv.log"), nil, 0o600)
		}
	}
	l.Fail["start"] = context.Canceled
	if err := v.Start(ctx, again); !errors.Is(err, context.Canceled) {
		t.Fatalf("start: %v", err)
	}
	// Lima reports Running before the guest has written its keys.
	l.Instances[r.Instance()].Status = "Running"
	again, err = v.Load("devbox")
	if err != nil || !again.Created || !again.Starting {
		t.Fatalf("interrupted record: %+v, %v", again, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := v.Start(cancelled, again); err == nil || !again.Starting {
		t.Fatal("lost pending start")
	}
	l.BrokenOnce = true
	if st, err := v.Inspect(ctx, again); err != nil || !st.Running {
		t.Fatalf("host agent starting: %+v, %v", st, err)
	}
	console := filepath.Join(v.Dir, "lima", r.Instance(), "serialv.log")
	wrote := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() {
		wrote <- os.WriteFile(console, []byte("keelbox-host-key true devbox "+r.ID+" "+vmtest.HostKey+"\n"), 0o600)
	})
	if err := v.Start(ctx, again); err != nil {
		t.Fatal(err)
	}
	if err := <-wrote; err != nil || !again.Starting {
		t.Fatalf("lost pending host keys: %+v, %v", again, err)
	}
	if err := v.Pinned(again); err != nil || again.Starting {
		t.Fatalf("finished start: %+v, %v", again, err)
	}
	if err := os.Remove(console); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Create(ctx, "devbox", guest); err == nil || !strings.Contains(err.Error(), "keelbox start devbox") {
		t.Errorf("a second create: %v", err)
	}
}

type nonsense struct{}

func (nonsense) Run(context.Context, string, string, ...string) ([]byte, error) {
	return []byte("level=fatal"), nil
}

// Nothing is changed or deleted unless the VM carries the record's marks.
func TestOwnership(t *testing.T) {
	ctx := context.Background()
	for name, spoil := range map[string]func(v *vm.VMs, l *vmtest.Lima, r *vm.Record, dir string) error{
		"another id": func(_ *vm.VMs, l *vmtest.Lima, r *vm.Record, _ string) error {
			l.Instances[r.Instance()].Param["id"] = "0"
			return nil
		},
		"no marks": func(_ *vm.VMs, l *vmtest.Lima, r *vm.Record, _ string) error {
			l.Instances[r.Instance()].Param = nil
			return nil
		},
		"another place": func(_ *vm.VMs, l *vmtest.Lima, r *vm.Record, _ string) error {
			l.Instances[r.Instance()].Dir = "/tmp"
			return nil
		},
		"a symlink": func(_ *vm.VMs, _ *vmtest.Lima, _ *vm.Record, dir string) error {
			return errors.Join(os.Rename(dir, dir+".real"), os.Symlink(dir+".real", dir))
		},
		"an answer that makes no sense": func(v *vm.VMs, _ *vmtest.Lima, _ *vm.Record, _ string) error {
			v.Run = nonsense{}
			return nil
		},
		"no answer": func(_ *vm.VMs, l *vmtest.Lima, _ *vm.Record, _ string) error {
			l.Fail["list"] = context.DeadlineExceeded
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			v, l := vmtest.New(t)
			r := used(t, v, "devbox")
			if err := spoil(v, l, r, filepath.Join(v.Dir, "lima", r.Instance())); err != nil {
				t.Fatal(err)
			}
			l.Calls = nil
			for what, err := range map[string]error{
				"start": v.Start(ctx, r), "stop": v.Stop(ctx, r, unasked), "resize": v.Resize(ctx, r, guest.Size),
				"delete": v.Delete(ctx, r), "autostart": v.SetAutostart(ctx, r, config.AutostartLogin),
			} {
				if err == nil {
					t.Errorf("%s went ahead", what)
				}
			}
			if len(l.Calls) != 0 {
				t.Errorf("ran %q", l.Calls)
			}
			if again, err := v.Load("devbox"); err != nil || again == nil {
				t.Errorf("the record is gone: %v", err)
			}
		})
	}
}

// One that Lima cannot run is keelbox's all the same, and can go.
func TestBrokenVM(t *testing.T) {
	ctx := context.Background()
	v, l := vmtest.New(t)
	r := used(t, v, "devbox")
	l.Instances[r.Instance()].Status = "Broken"
	if err := v.Start(ctx, r); err == nil {
		t.Error("started")
	} else {
		before, after, ok := strings.Cut(err.Error(), "power cut and can lose what was being written")
		if !ok || !strings.Contains(before, "keelbox ssh devbox --admin -- sudo systemctl poweroff. Wait until LIMA_HOME=") || !strings.Contains(before, " list "+r.Instance()+" shows it stopped, then run keelbox start devbox") ||
			!strings.Contains(after, "stop --force "+r.Instance()+" && keelbox start devbox") {
			t.Errorf("shutdown advice: %v", err)
		}
	}
	if err := v.Delete(ctx, r); err != nil || len(l.Instances) != 0 {
		t.Errorf("delete: %v, %d VMs left", err, len(l.Instances))
	}
}

// Lima would start a VM whose disk is missing with an empty one. keelbox does
// not start it, and leaves Lima nothing to make one from when launchd does.
func TestMissingDisk(t *testing.T) {
	ctx := context.Background()
	v, l := vmtest.New(t)
	r := used(t, v, "devbox")
	disk := filepath.Join(v.Dir, "lima", r.Instance(), "disk")
	if err := os.Rename(disk, disk+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := v.WithRef("other", "'my box.yaml'").CheckDisk(r); err == nil || !strings.Contains(err.Error(), "keelbox destroy devbox --discard-work") {
		t.Errorf("used another box's config: %v", err)
	}
	l.Calls = nil
	if err := v.Start(ctx, r); err == nil || !strings.Contains(err.Error(), disk) || len(l.Calls) != 0 {
		t.Errorf("start: %v, ran %q", err, l.Calls)
	}
	if _, err := l.Run(ctx, "", filepath.Join(v.Dir, "lima"), "start", r.Instance()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("started by launchd: %v", err)
	}
	if _, err := os.Stat(disk); err == nil || strings.Contains(strings.Join(v.Missing(), " "), "Ubuntu") {
		t.Errorf("an empty disk was made (%v), or the image is gone for the next VM: %v", err, v.Missing())
	}
	if err := errors.Join(os.Rename(disk+".moved", disk), v.Start(ctx, r)); err != nil {
		t.Errorf("with its disk back: %v", err)
	}
}

// A VM that went missing is reported, never replaced; destroy clears the
// record and the job that starts it.
func TestMissingVM(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	v, _ := vmtest.New(t)
	r := used(t, v, "devbox")
	if err := v.SetAutostart(ctx, r, config.AutostartLogin); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(v.Dir, "lima", r.Instance())); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, r); !errors.Is(err, vm.ErrGone) || !strings.Contains(err.Error(), "keelbox destroy devbox") {
		t.Errorf("start: %v", err)
	}
	if err := v.Delete(ctx, r); err != nil {
		t.Fatal(err)
	}
	if again, err := v.Load("devbox"); again != nil || err != nil || r.Autostart() != config.AutostartOff {
		t.Errorf("left: %+v, %v, autostart %s", again, err, r.Autostart())
	}
}

func TestDeleteThatFailsCanBeRepeated(t *testing.T) {
	ctx := context.Background()
	v, l := vmtest.New(t)
	r, other := used(t, v, "devbox"), used(t, v, "other")
	l.Fail["delete"] = errors.New("exit status 1")
	if err := v.Delete(ctx, r); err == nil {
		t.Fatal("no error")
	}
	if again, _ := v.Load("devbox"); again == nil {
		t.Fatal("the record went before the VM")
	}
	delete(l.Fail, "delete")
	if err := v.Delete(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Inspect(ctx, other); err != nil || len(v.Missing()) != 0 {
		t.Errorf("the other VM: %v; missing %v", err, v.Missing())
	}
	// One that never started leaves no image of its own.
	if err := v.Delete(ctx, create(t, v, "devbox")); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(v.Cache, "kb-*")); len(left) != 0 || len(v.Missing()) != 0 {
		t.Errorf("left %q, missing %v", left, v.Missing())
	}
}

// With the last VM go keelbox's own files, and nobody else's.
func TestDeleteLeavesWhatItDoesNotKnow(t *testing.T) {
	v, _ := vmtest.New(t)
	r := used(t, v, "devbox")
	theirs := filepath.Join(v.Dir, "lima", "notes")
	if err := os.WriteFile(theirs, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := v.Delete(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(theirs); err != nil || len(v.Missing()) != 2 {
		t.Errorf("%v; still here: all but %v", err, v.Missing())
	}
}

// A job macOS did not take is not left to look like autostart is on.
func TestAutostartThatFailsIsUndone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	v, l := vmtest.New(t)
	r := used(t, v, "devbox")
	l.EnableFails = errors.New("bootstrap failed")
	if err := v.SetAutostart(context.Background(), r, config.AutostartLogin); err == nil || r.Autostart() != config.AutostartOff {
		t.Errorf("%v, autostart %s", err, r.Autostart())
	}
}

func TestPorts(t *testing.T) {
	ctx := context.Background()
	v, l := vmtest.New(t)
	a, b := create(t, v, "a"), create(t, v, "b")
	if a.Port == b.Port || a.Alias() == b.Alias() {
		t.Fatalf("two VMs share port %d or alias %s", a.Port, a.Alias())
	}
	// Another program takes the port while the VM is off.
	squatter, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(a.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer squatter.Close()
	was := a.Port
	if err := v.Start(ctx, a); err != nil {
		t.Fatal(err)
	}
	saved, err := v.Load("a")
	if err != nil || saved.Port == was || saved.Port == b.Port || l.Instances[a.Instance()].Port != saved.Port {
		t.Errorf("port %d after %d was taken, Lima has %d, %v", saved.Port, was, l.Instances[a.Instance()].Port, err)
	}
}

// Ubuntu gets the time it needs: limactl stop would cut it off.
func TestStopWaitsForUbuntu(t *testing.T) {
	ctx := context.Background()
	v, l := vmtest.New(t)
	r := create(t, v, "devbox")
	if err := v.Start(ctx, r); err != nil {
		t.Fatal(err)
	}
	l.Calls = nil
	start := time.Now()
	err := v.Stop(ctx, r, func(context.Context) error {
		time.AfterFunc(time.Second, func() { l.PowerOff(r.Instance()) })
		return nil
	})
	if st, _ := v.Inspect(ctx, r); err != nil || st.Running || time.Since(start) < time.Second || len(l.Calls) != 0 {
		t.Errorf("stop: %v, %+v, ran %q", err, st, l.Calls)
	}
}

// An Ubuntu that is shutting down no longer takes SSH. An interrupt, a second
// stop or a start must not cut it off.
func TestStopInterrupted(t *testing.T) {
	v, l := vmtest.New(t)
	r := create(t, v, "devbox")
	if err := v.Start(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	l.Calls = nil
	interrupt := func() {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		err := v.Stop(ctx, r, func(asking context.Context) error {
			cancel()
			return asking.Err()
		})
		if err == nil || strings.Contains(err.Error(), "--force") || !strings.Contains(err.Error(), "keelbox ls") {
			t.Errorf("interrupted: %v", err)
		}
		if r, err = v.Load("devbox"); err != nil {
			t.Fatal(err)
		}
	}
	interrupt()
	time.AfterFunc(time.Second, func() { l.PowerOff(r.Instance()) })
	if err := v.Stop(context.Background(), r, unasked); err != nil || len(l.Calls) != 0 {
		t.Errorf("second stop: %v, ran %q", err, l.Calls)
	}
	if err := v.Start(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	interrupt()
	l.Calls = nil
	time.AfterFunc(time.Second, func() { l.PowerOff(r.Instance()) })
	if err := v.Start(context.Background(), r); err != nil || r.Stopping || len(l.Calls) != 1 || !strings.HasPrefix(l.Calls[0], "start ") {
		t.Errorf("start: %v, %+v, ran %q", err, r, l.Calls)
	}
}

// The VM went off after an interrupted stop, and launchd started it at a
// login: that is no shutdown to wait for.
func TestStartedSinceTheStop(t *testing.T) {
	v, l := vmtest.New(t)
	r := create(t, v, "devbox")
	if err := v.Start(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := v.Stop(ctx, r, func(context.Context) error { cancel(); return nil }); err == nil {
		t.Fatal("not interrupted")
	}
	agent := filepath.Join(v.Dir, "lima", r.Instance(), "ha.pid")
	for _, c := range []struct {
		started  time.Duration // against the stop
		stopping bool
	}{{-time.Minute, true}, {time.Minute, false}} {
		if err := os.WriteFile(agent, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(c.started)
		if err := os.Chtimes(agent, at, at); err != nil {
			t.Fatal(err)
		}
		if saved, err := v.Load("devbox"); err != nil || saved.Stopping != c.stopping {
			t.Errorf("started %v after the stop: %+v, %v", c.started, saved, err)
		}
	}
	l.Calls = nil
	saved, _ := v.Load("devbox")
	if err := v.Start(t.Context(), saved); err != nil || len(l.Calls) != 0 {
		t.Errorf("start: %v, ran %q", err, l.Calls)
	}
}

func TestStopThatFailsGivesTheWayOut(t *testing.T) {
	ctx := context.Background()
	v, l := vmtest.New(t)
	r := create(t, v, "devbox")
	if err := v.Start(ctx, r); err != nil {
		t.Fatal(err)
	}
	l.Fail["stop"] = context.DeadlineExceeded
	if err := v.Stop(ctx, r, unasked); err == nil || !strings.Contains(err.Error(), "stop --force "+r.Instance()) {
		t.Errorf("stop: %v", err)
	}
}

func TestNoHostKeyOnTheConsole(t *testing.T) {
	ctx := context.Background()
	v, l := vmtest.New(t)
	l.Mute = true
	r := create(t, v, "devbox")
	if err := v.Start(ctx, r); err != nil {
		t.Fatal(err)
	}
	if keys, err := v.HostKeys(r); err == nil {
		t.Errorf("keys %v from a console without any", keys)
	}
	// Another VM's line is not this one's.
	line := "keelbox-host-key true devbox 000000000000 " + vmtest.HostKey + "\n"
	if err := os.WriteFile(filepath.Join(v.Dir, "lima", r.Instance(), "serialv.log"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if keys, err := v.HostKeys(r); err == nil {
		t.Errorf("took another VM's keys: %v", keys)
	}
}

// A limactl that hangs is ended at its limit, and the error says which.
func TestLimactlThatHangs(t *testing.T) {
	limactl := filepath.Join(t.TempDir(), "limactl")
	if err := os.WriteFile(limactl, []byte("#!/bin/sh\nexec sleep 60\n"), 0o700); err != nil { //nolint:gosec // G306: it is run
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeoutCause(context.Background(), 200*time.Millisecond, errors.New("no answer within its limit"))
	defer cancel()
	start := time.Now()
	if _, err := (vm.Exec{}).Run(ctx, limactl, t.TempDir(), "list"); err == nil || !strings.Contains(err.Error(), "limactl list: no answer within its limit") {
		t.Errorf("error: %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("it went on for %s", took)
	}
}

type proxyRequired struct{}

func (proxyRequired) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 407, Status: "407 Proxy Authentication Required", Body: http.NoBody}, nil
}

func TestDownloads(t *testing.T) {
	t.Run("company proxy", func(t *testing.T) {
		v, _ := vmtest.New(t)
		v.HTTP.Transport = proxyRequired{}
		if _, err := v.Create(t.Context(), "devbox", guest); err == nil || !strings.Contains(err.Error(), "company proxy") || !strings.Contains(err.Error(), "HTTPS_PROXY") {
			t.Fatalf("create: %v", err)
		}
	})
	ctx := context.Background()
	t.Run("one image at a time", func(t *testing.T) {
		v, l := vmtest.New(t)
		var second error
		v.Progress = func(what string, _, _ int64) {
			if second == nil && strings.HasPrefix(what, "Ubuntu") {
				other := *v
				other.Progress = nil
				_, second = other.Create(ctx, "other", guest)
			}
		}
		create(t, v, "devbox")
		if second == nil || !strings.Contains(second.Error(), "another keelbox is downloading Ubuntu") || l.Downloads != 2 {
			t.Errorf("the second one: %v; %d downloads", second, l.Downloads)
		}
	})
	t.Run("refuses another checksum", func(t *testing.T) {
		v, l := vmtest.New(t)
		l.Tarball = append(bytes.Clone(l.Tarball), 'x')
		if _, err := v.Create(ctx, "devbox", guest); err == nil || !strings.Contains(err.Error(), "SHA-256") {
			t.Fatalf("create: %v", err)
		}
		if len(l.Calls) != 0 {
			t.Errorf("went on with %q", l.Calls)
		}
	})
	t.Run("carries on where it stopped", func(t *testing.T) {
		v, l := vmtest.New(t)
		if err := os.MkdirAll(v.Cache, 0o700); err != nil {
			t.Fatal(err)
		}
		i := v.Pins.UbuntuImage
		part := filepath.Join(v.Cache, "ubuntu-"+i.Ubuntu+"-server-cloudimg-arm64.img-"+i.Version+".part")
		if err := os.WriteFile(part, l.Image[:5], 0o600); err != nil {
			t.Fatal(err)
		}
		var last int64
		v.Progress = func(what string, done, total int64) {
			if strings.HasPrefix(what, "Ubuntu") {
				if done <= 5 || total != int64(len(l.Image)) {
					t.Errorf("%s: %d of %d", what, done, total)
				}
				last = done
			}
		}
		create(t, v, "devbox")
		if last != int64(len(l.Image)) {
			t.Errorf("ended at %d of %d", last, len(l.Image))
		}
	})
}

func TestHost(t *testing.T) {
	mac := vm.Host{OS: "darwin", Arch: "arm64", MacOS: 26, Virtualisation: true, CPUs: 10, MemoryGiB: 32, FreeGiB: 100}
	if why := mac.Unsupported(); why != "" {
		t.Errorf("a Mac that should do: %s", why)
	}
	for name, spoil := range map[string]func(*vm.Host){
		"other":             func(h *vm.Host) { h.OS = "other" },
		"Intel":             func(h *vm.Host) { h.Arch = "amd64" },
		"macOS 12":          func(h *vm.Host) { h.MacOS = 12 },
		"no virtualisation": func(h *vm.Host) { h.Virtualisation = false },
		"too little memory": func(h *vm.Host) { h.MemoryGiB = 7 },
	} {
		h := mac
		spoil(&h)
		if h.Unsupported() == "" {
			t.Errorf("%s passes", name)
		}
	}
	for _, c := range []struct {
		cpus, mem int
		want      vm.Size
	}{
		{10, 32, vm.Size{CPUs: 4, MemoryGiB: 8, DiskGiB: 64}},
		{8, 8, vm.Size{CPUs: 4, MemoryGiB: 4, DiskGiB: 64}},
		{2, 16, vm.Size{CPUs: 2, MemoryGiB: 4, DiskGiB: 64}},
	} {
		h := vm.Host{CPUs: c.cpus, MemoryGiB: c.mem}
		if got := h.Suggested(); got != c.want || h.Fits(got) != nil {
			t.Errorf("%d cores, %d GB: %+v, %v", c.cpus, c.mem, got, h.Fits(got))
		}
	}
	if mac.Fits(vm.Size{CPUs: 11, MemoryGiB: 4}) == nil || mac.Fits(vm.Size{CPUs: 2, MemoryGiB: 29}) == nil {
		t.Error("a VM larger than the Mac fits")
	}
	if mac.Room() != nil || (vm.Host{FreeGiB: 19}).Room() == nil {
		t.Error("free disk")
	}
	if h := vm.ThisHost(context.Background(), "/no/such/dir"); h.CPUs == 0 {
		t.Errorf("this host: %+v", h)
	}
}

func TestLinuxLimaReplacement(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := t.Context()
	v, l := vmtest.New(t)
	v.OS, v.Arch = "linux", "amd64"
	r := used(t, v, "blue")
	mac := filepath.Join(v.Dir, "limactl")
	linux := mac + "-linux"
	// A 64-bit Mach-O header, as left by the Mac download in 0.6.0.
	macho := []byte("\xcf\xfa\xed\xfe\x0c\x00\x00\x01" + strings.Repeat("\x00", 24))
	replace := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, macho, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	replace(mac)
	// A VM created on this branch before the rename has only the old path.
	if err := os.Remove(linux); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(ctx, r); err != nil || l.Downloads != 3 {
		t.Fatalf("start with only the Mac binary: %v, downloads %d", err, l.Downloads)
	}
	l.PowerOff(r.Instance())
	replace(linux) // the stamp still names the pinned archive
	if len(v.Missing()) != 1 || !v.Stopped(ctx, r) || l.Downloads != 3 {
		t.Fatal("read-only checks missed the replacement or fetched Lima")
	}
	if err := v.Start(ctx, r); err != nil || l.Downloads != 4 || len(v.Missing()) != 0 {
		t.Fatalf("start with replaced binary: %v, downloads %d", err, l.Downloads)
	}
	if err := os.Chmod(linux, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := v.Stop(ctx, r, unasked); err != nil || l.Downloads != 5 {
		t.Fatalf("stop without execute permission: %v, downloads %d", err, l.Downloads)
	}
	replace(linux)
	if err := v.Delete(ctx, r); err != nil || l.Downloads != 6 {
		t.Fatalf("delete with replaced binary: %v, downloads %d", err, l.Downloads)
	}
	if got, err := os.ReadFile(mac); err != nil || !bytes.Equal(got, macho) {
		t.Errorf("changed the old path: %v", err)
	}
	for _, file := range []string{linux, linux + ".sha256"} {
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("left %s: %v", file, err)
		}
	}
}

func TestConcurrentLimaInstall(t *testing.T) {
	for _, command := range []string{"create", "inspect"} {
		t.Run(command, func(t *testing.T) {
			v, l := vmtest.New(t)
			v.OS, v.Arch = "linux", "amd64"
			r := create(t, v, "blue")
			if err := os.Remove(filepath.Join(v.Dir, "limactl-linux")); err != nil {
				t.Fatal(err)
			}
			other := *v
			if command == "inspect" {
				// Inspection accepts an intact installation even if it
				// came from a different release.
				pins := *v.Pins
				pins.Lima.SHA256 = map[string]string{"linux-amd64": strings.Repeat("0", 64)}
				other.Pins = &pins
			}
			synctest.Test(t, func(t *testing.T) {
				done := make(chan error, 1)
				v.Progress = func(string, int64, int64) {
					v.Progress = nil
					go func() {
						var err error
						if command == "create" {
							_, err = other.Create(t.Context(), "green", guest)
						} else {
							_, err = other.Inspect(t.Context(), r)
						}
						done <- err
					}()
					synctest.Wait() // the second command is waiting for Lima
				}
				if _, err := v.Inspect(t.Context(), r); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil || l.Downloads != 3 || len(v.Missing()) != 0 {
					t.Errorf("second command: %v, downloads %d, missing %v", err, l.Downloads, v.Missing())
				}
			})
		})
	}
}

func TestOlderLimaOffline(t *testing.T) {
	v, l := vmtest.New(t)
	r := used(t, v, "blue")
	// keelbox 0.6.0 on a Mac fetches Lima again unless this is all there is.
	stamp, err := os.ReadFile(filepath.Join(v.Dir, "limactl.sha256"))
	if err != nil || string(stamp) != v.Pins.Lima.SHA256["darwin-arm64"]+"\n" {
		t.Fatalf("stamp %q: %v", stamp, err)
	}
	v.Pins.Lima.SHA256["darwin-arm64"] = strings.Repeat("0", 64)
	if _, err := v.Inspect(t.Context(), r); err != nil || l.Downloads != 2 {
		t.Fatalf("inspect fetched Lima: %v, downloads %d", err, l.Downloads)
	}
	// The new archive fails verification. The installed one still works.
	v.Progress = func(string, int64, int64) {
		v.Progress = nil
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := v.Inspect(ctx, r); err != nil {
			t.Errorf("inspect during upgrade: %v", err)
		}
	}
	v.UpgradeLima(t.Context())
	if err := v.Start(t.Context(), r); err != nil || l.Downloads != 3 {
		t.Fatalf("start: %v, downloads %d", err, l.Downloads)
	}
	if err := v.Stop(t.Context(), r, unasked); err != nil || l.Downloads != 3 {
		t.Fatalf("stop fetched Lima: %v, downloads %d", err, l.Downloads)
	}
	l.Fail["list"] = syscall.ENOEXEC
	if _, err := v.Inspect(t.Context(), r); err == nil || !strings.Contains(err.Error(), "SHA-256") || l.Downloads != 4 {
		t.Fatalf("did not try to replace unusable legacy Lima: %v, downloads %d", err, l.Downloads)
	}
}

// Another keelbox that fetches Lima, however slowly, does not keep a VM off
// that can start on the Lima here. One without any Lima waits, and says so.
func TestLimaLockHeld(t *testing.T) {
	v, l := vmtest.New(t)
	r := used(t, v, "blue")
	old := v.Pins.Lima.SHA256["darwin-arm64"]
	v.Pins.Lima.SHA256["darwin-arm64"] = strings.Repeat("0", 64)
	lock, err := runlock.Own(filepath.Join(v.Dir, "lima.lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	downloads := l.Downloads
	v.UpgradeLima(t.Context())
	if err := v.Start(t.Context(), r); err != nil || l.Downloads != downloads {
		t.Fatalf("start: %v, %d downloads", err, l.Downloads-downloads)
	}
	v.Pins.Lima.SHA256["darwin-arm64"] = old
	if err := os.Remove(filepath.Join(v.Dir, "limactl")); err != nil {
		t.Fatal(err)
	}
	var waited string
	v.Progress = func(what string, _, total int64) {
		if total == 0 {
			waited = what
			lock.Unlock()
		}
	}
	if _, err := v.Inspect(t.Context(), r); err != nil || waited != "another keelbox to install Lima" || l.Downloads != downloads+1 {
		t.Fatalf("inspect: %v, waited for %q, %d downloads", err, waited, l.Downloads-downloads)
	}
}

func TestLimaRetryAfterENOEXEC(t *testing.T) {
	v, l := vmtest.New(t)
	r := used(t, v, "blue")
	starts := 0
	l.Hook = func(cmd string) {
		if cmd == "start" {
			starts++
			if starts == 1 {
				l.Fail[cmd] = syscall.ENOEXEC
			} else {
				delete(l.Fail, cmd)
			}
		}
	}
	if err := v.Start(t.Context(), r); err != nil || starts != 2 || l.Downloads != 3 || !r.Listening(t.Context()) {
		t.Fatalf("start: %v, %d attempts, %d downloads", err, starts, l.Downloads)
	}
}

// A busy guest's sshd can take seconds to greet.
func TestSSHReadyWaitsForASlowGreeting(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		time.Sleep(3 * time.Second)
		_, _ = io.WriteString(c, "SSH-2.0-slow\r\n")
	}()
	r := &vm.Record{Port: l.Addr().(*net.TCPAddr).Port}
	if !r.SSHReady(t.Context()) {
		t.Error("gave up on a slow greeting")
	}
}

func TestLimaHasItsOwnSession(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	path := filepath.Join(t.TempDir(), "limactl")
	if err := os.WriteFile(path, []byte("#!/bin/sh\ncut -d' ' -f1,6 /proc/$$/stat\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := vm.Exec{}.Run(t.Context(), path, t.TempDir(), "list")
	if f := strings.Fields(string(out)); err != nil || len(f) != 2 || f[0] != f[1] {
		t.Errorf("process and session %q: %v", out, err)
	}
}

func TestLinuxLimaMissingInterpreter(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux executable loader")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "limactl")
	if err := os.WriteFile(path, []byte("#!/missing-interpreter\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := (vm.Exec{}).Run(t.Context(), path, dir, "list"); err == nil || !strings.Contains(err.Error(), "glibc 2.34") {
		t.Fatalf("missing loader: %v", err)
	}
}

func TestLinuxVM(t *testing.T) {
	for arch, cpu := range map[string]string{"amd64": "x86_64", "arm64": "aarch64"} {
		t.Run(arch, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			host := vm.Host{OS: "linux", Arch: arch, CPUs: 4, MemoryGiB: 12, FreeGiB: 30, Virtualisation: true}
			if why := host.Unsupported(); why != "" || host.Fits(host.Suggested()) != nil || host.Room() != nil {
				t.Fatal(why)
			}
			v, l := vmtest.New(t)
			v.OS, v.Arch = host.OS, host.Arch
			// Neither the Mac archive nor a foreign guest would verify.
			for platform := range v.Pins.Lima.SHA256 {
				if platform != "linux-"+arch {
					delete(v.Pins.Lima.SHA256, platform)
				}
			}
			for key := range v.Pins.UbuntuImage.SHA256 {
				if key != arch {
					delete(v.Pins.UbuntuImage.SHA256, key)
				}
			}
			r := used(t, v, "devbox")
			doc := l.Instances[r.Instance()].Template
			for _, want := range []string{"vmType: qemu", "arch: " + cpu, cpu + ": host", "plain: true", "mounts: []", "forwardAgent: false", "loadDotSSHPubKeys: false", "propagateProxyEnv: false", "Address 192.168.105.2", "/dev/hvc0", "sha256:" + v.Pins.UbuntuImage.SHA256[arch]} {
				if !strings.Contains(doc, want) {
					t.Errorf("missing %s in %s", want, doc)
				}
			}
			if strings.Contains(doc, "192.168.5.2") || strings.Contains(doc, "hostLoopback") || strings.Contains(doc, "portForwards") {
				t.Errorf("unexpected network: %s", doc)
			}
			if _, err := v.HostKeys(r); err != nil {
				t.Fatal(err)
			}
			if err := v.Delete(t.Context(), r); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLinuxUserService(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "custom"))
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir)
	script := `#!/bin/sh
test "$1" = --user || exit 1
case "$2" in
show)
  case "$3" in
    --property=Version) echo "$VERSION" ;;
    --property=FragmentPath) echo "${UNIT_DIR:-$XDG_CONFIG_HOME/systemd/user}/$5" ;;
    *) exit 1 ;;
  esac ;;
is-enabled) test -z "$DISABLED" ;;
daemon-reload) test -z "$FAIL_RELOAD" ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	v, l := vmtest.New(t)
	v.OS, v.Arch = "linux", "amd64"
	v.ConfigPath = filepath.Join(dir, "box $HOME %n.yaml")
	ctx := t.Context()
	r := used(t, v, "devbox")
	file := filepath.Join(dir, "custom/systemd/user", "keelbox-"+r.Instance()+".service")
	link := filepath.Join(filepath.Dir(file), "default.target.wants", filepath.Base(file))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("# Managed by keelbox for another VM\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := v.SetAutostart(ctx, r, config.AutostartLogin); err == nil || !strings.Contains(err.Error(), "unexpected service") {
		t.Fatalf("foreign unit: %v", err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VERSION", "249")
	if err := v.SetAutostart(ctx, r, config.AutostartLogin); err == nil || !strings.Contains(err.Error(), "systemd 250") {
		t.Fatalf("old systemd: %v", err)
	}
	t.Setenv("VERSION", "255.4")
	t.Setenv("FAIL_RELOAD", "1")
	if err := v.SetAutostart(ctx, r, config.AutostartLogin); err == nil || r.Autostart() != config.AutostartOff {
		t.Fatal("failed login installation left enabled")
	}
	t.Setenv("FAIL_RELOAD", "")
	t.Setenv("UNIT_DIR", dir)
	if err := v.SetAutostart(ctx, r, config.AutostartLogin); err == nil || r.Autostart() != config.AutostartOff {
		t.Fatal("accepted a unit from another directory")
	}
	t.Setenv("UNIT_DIR", "")
	t.Setenv("DISABLED", "1")
	if err := v.SetAutostart(ctx, r, config.AutostartLogin); err == nil || r.Autostart() != config.AutostartOff {
		t.Fatal("accepted a disabled unit")
	}
	t.Setenv("DISABLED", "")
	if err := v.SetAutostart(ctx, r, config.AutostartLogin); err != nil || r.Autostart() != config.AutostartLogin {
		t.Fatal(err)
	}
	data, err := os.ReadFile(link)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"# Managed by keelbox", "/lima/" + r.Instance() + "/disk", `" start "`, `box $$HOME %%n.yaml"`, "Restart=no", "ExitType=cgroup", " __vm-poweroff devbox", "TimeoutStopSec=6min", "Environment=KEELBOX_VM_LOGIN_INSTANCE=" + r.Instance()} {
		if !strings.Contains(string(data), s) {
			t.Errorf("missing %s: %s", s, data)
		}
	}
	v.ConfigPath = filepath.Join(dir, "new.yaml")
	t.Setenv("FAIL_RELOAD", "1")
	if err := v.SetAutostart(ctx, r, config.AutostartLogin); err == nil {
		t.Fatal("accepted a failed service update")
	}
	if got, err := os.ReadFile(link); err != nil || !bytes.Equal(got, data) || r.Autostart() != config.AutostartLogin {
		t.Fatalf("lost previous login service after failed update: %v", err)
	}
	t.Setenv("FAIL_RELOAD", "")
	in := l.Instances[r.Instance()]
	marks := in.Param
	in.Param = nil
	if err := v.Delete(ctx, r); err == nil || r.Autostart() != config.AutostartLogin {
		t.Fatal("removed an unmarked instance's job")
	}
	in.Param = marks
	in.Status = "Running"
	if err := v.SetAutostart(ctx, r, config.AutostartOff); err != nil || r.Autostart() != config.AutostartOff {
		t.Fatalf("disable: %v", err)
	}
	if data, err := os.ReadFile(file); err != nil || !bytes.Contains(data, []byte("ExecStop=")) {
		t.Fatalf("lost shutdown command: %v", err)
	}
	in.Status = "Stopped"
	if err := v.Delete(ctx, r); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, file} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("left %s", path)
		}
	}
}

func TestLoginShutdownChecksOwner(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs procfs cgroups")
	}
	v, l := vmtest.New(t)
	v.OS, v.Arch = "linux", "amd64"
	r := used(t, v, "blue")
	in := l.Instances[r.Instance()]
	in.Param = nil
	stop := func(id string) error { return v.StopLogin(t.Context(), "blue", id) }
	if err := stop(r.Instance()); err != nil {
		t.Fatal("no QEMU process", err)
	}
	pid := filepath.Join(in.Dir, "qemu.pid")
	if err := os.WriteFile(pid, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stop("kb-other"); err != nil {
		t.Fatal("another service", err)
	}
	if err := stop(r.Instance()); err == nil || !strings.Contains(err.Error(), "marks") {
		t.Fatalf("unmarked instance: %v", err)
	}
}

func TestPasstErrorReachesStart(t *testing.T) {
	v, l := vmtest.New(t)
	v.OS, v.Arch = "linux", "amd64"
	r := create(t, v, "blue")
	file := filepath.Join(l.Instances[r.Instance()].Dir, "keelbox-qemu.err")
	l.Fail["start"] = errors.New("host agent exited")
	for _, msg := range []string{"starting passt: address already in use", vm.ProbeTimeout} {
		l.Hook = func(cmd string) {
			if cmd == "start" {
				if err := os.WriteFile(file, []byte(msg+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := v.Start(t.Context(), r); err == nil || !strings.Contains(err.Error(), msg) || !strings.HasSuffix(err.Error(), "to try again: keelbox up blue") {
			t.Fatalf("start: %v", err)
		}
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("left startup error behind")
		}
	}
}
