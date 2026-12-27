package cli

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/provider/vm"
)

func TestLoginQueuesForPoolLock(t *testing.T) {
	isolate(t)
	first, err := poolLock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(vm.LoginInstanceEnv, "kb-000000000001")
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if l, err := poolLock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		l.Unlock()
		first.Unlock()
		t.Fatalf("login ignored cancellation or bypassed a held lock: %v", err)
	}
	// A second login can take its turn as soon as the first finishes.
	time.AfterFunc(150*time.Millisecond, first.Unlock)
	next, err := poolLock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	next.Unlock()
}

func TestPoolLifecycle(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	blue := vmBox(t, "blue")
	green := vmBox(t, "green")
	wantRun(t, 2, "4 to 28", "pool", "29")
	wantRun(t, 0, "0 of 8", "pool", "8")
	wantRun(t, 0, "", "create", "blue")
	wantRun(t, 1, "already reserved", "create", "green")
	if len(lima.Instances) != 1 {
		t.Fatal("created a disk over budget")
	}
	wantRun(t, 1, "already reserved", "resize", "blue", "--memory", "12", "--yes")
	wantRun(t, 0, "8 of 8", "pool")
	wantRun(t, 1, "Stop a box", "pool", "4")
	wantRun(t, 0, "", "stop", "blue", "--yes")
	wantRun(t, 0, "0 of 8", "pool")
	wantRun(t, 0, "", "create", "green")
	wantRun(t, 1, "already reserved", "start", "blue")
	wantRun(t, 1, "already reserved", "attach", "blue")
	wantRun(t, 0, "", "stop", "green", "--yes")
	wantRun(t, 1, "is stopped", "status", "green")
	wantRun(t, 2, "session name", "attach", "green", "--session", "bad:session")
	wantRun(t, 0, "0 of 8", "pool")
	if err := wakeForAttach(t.Context(), blue, options{}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 0, "blue  running", "pool")
	if err := wakeForAttach(t.Context(), green, options{}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "already reserved") {
		t.Fatalf("over budget: %v", err)
	}
	wantRun(t, 0, "", "pool", "off")
	wantRun(t, 1, "is stopped", "attach", "green")
	wantRun(t, 0, "", "start", "green")
	wantRun(t, 0, "16 GiB reserved", "pool")
}

func TestPoolReservesLoginAndRejectsUnknownUsage(t *testing.T) {
	isolate(t)
	onMac(t)
	blue := vmBox(t, "blue")
	vmBox(t, "green")
	wantRun(t, 0, "", "create", "blue")
	r, err := vmOf(blue)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	if err := openVMs().SetAutostart(t.Context(), r, config.AutostartLogin); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 0, "", "stop", "blue", "--yes")
	wantRun(t, 0, "reserved for login", "pool", "8")
	wantRun(t, 1, "already reserved", "create", "green")
	if err := os.WriteFile(openVMs().Dir+"/blue.json", []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 1, "does not describe", "create", "green")
}

func TestPoolArguments(t *testing.T) {
	isolate(t)
	onMac(t)
	wantRun(t, 2, "use keelbox pool", "pool", "4", "5")
	wantRun(t, 2, "set a VM budget", "pool", "many")
	for _, args := range [][]string{{"idle", "blue", "0"}, {"idle", "blue", "1"}, {"idle", "blue", "1441"}, {"awake", "../blue"}, {"awake", "blue", "2"}, {"idle", "blue", "2;true"}} {
		wantRun(t, 2, "use keelbox pool idle", append([]string{"pool"}, args...)...)
	}
}

func TestPoolAttachReassignsOccupiedPort(t *testing.T) {
	isolate(t)
	onMac(t)
	cfg := vmBox(t, "blue")
	wantRun(t, 0, "", "pool", "8")
	wantRun(t, 0, "", "create", "blue")
	wantRun(t, 0, "", "stop", "blue", "--yes")
	if _, err := writeSSHConfig(); err != nil {
		t.Fatal(err)
	}
	r, err := vmOf(cfg)
	if err != nil || r == nil {
		t.Fatalf("VM: %v, %v", r, err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(r.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := wakeForAttach(t.Context(), cfg, options{}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	now, err := vmOf(cfg)
	if err != nil || now == nil || now.Port == r.Port || !now.Listening(t.Context()) {
		t.Fatalf("VM did not wake on a new port: %v %v", now, err)
	}
	data, err := os.ReadFile(sshConfigPath())
	if err != nil || !strings.Contains(string(data), "Port "+strconv.Itoa(now.Port)+"\n") {
		t.Fatalf("SSH alias still points to the old port: %s, %v", data, err)
	}
}

func TestPoolStopReleasesFailedStart(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	vmBox(t, "blue")
	wantRun(t, 0, "", "pool", "8")
	wantRun(t, 0, "", "create", "blue")
	wantRun(t, 0, "", "stop", "blue", "--yes")
	lima.Fail["start"] = errors.New("boot failed")
	wantRun(t, 1, "boot failed", "start", "blue")
	wantRun(t, 0, "8 of 8", "pool")
	wantRun(t, 1, "already reserved", "resize", "blue", "--memory", "12", "--yes")
	wantRun(t, 0, "stopped already", "stop", "blue", "--yes")
	wantRun(t, 0, "0 of 8", "pool")
	delete(lima.Fail, "start")
	wantRun(t, 0, "blue runs", "start", "blue")
}

func TestPoolStopReleasesFailedFirstBoot(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	vmBox(t, "blue")
	wantRun(t, 0, "", "pool", "8")
	lima.Fail["start"] = errors.New("boot failed")
	wantRun(t, 1, "boot failed", "create", "blue")
	wantRun(t, 0, "8 of 8", "pool")
	wantRun(t, 0, "stopped already", "stop", "blue", "--yes")
	wantRun(t, 0, "0 of 8", "pool")
	delete(lima.Fail, "start")
	wantRun(t, 0, "", "create", "blue")
}

// Turn the pool off between the preliminary eligibility check and the
// locked start. A simultaneous pool off must never enable an unbounded wake.
type disablePoolDuringInspect struct {
	vm.Runner
}

func (d disablePoolDuringInspect) Run(ctx context.Context, exe, home string, args ...string) ([]byte, error) {
	if args[0] == "list" {
		if err := os.Remove(poolPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return d.Runner.Run(ctx, exe, home, args...)
}

func TestPoolOffDuringAttach(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	blue := vmBox(t, "blue")
	vmBox(t, "green")
	wantRun(t, 0, "", "pool", "8")
	wantRun(t, 0, "", "create", "blue")
	wantRun(t, 0, "", "stop", "blue", "--yes")
	wantRun(t, 0, "", "create", "green")
	openVMs().Run = disablePoolDuringInspect{lima}
	if err := wakeForAttach(t.Context(), blue, options{}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 0, "blue  stopped", "pool")
}

func TestAttachNeedsAgentKeyBeforeWake(t *testing.T) {
	isolate(t)
	onMac(t)
	blue := vmBox(t, "blue")
	wantRun(t, 0, "", "pool", "8")
	wantRun(t, 0, "", "create", "blue")
	wantRun(t, 0, "", "stop", "blue", "--yes")
	blue.Users.Agent.SSHAuthorizedKeys = nil
	blue.Users.Agent.SSHAuthorizedKeyFiles = nil
	if cmdAttach(t.Context(), blue, options{}, io.Discard, io.Discard) != 1 {
		t.Fatal("attach without an agent key")
	}
	wantRun(t, 0, "0 of 8", "pool")
}

func TestPoolFailedCreateRetry(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	vmBox(t, "blue")
	vmBox(t, "green")
	wantRun(t, 0, "", "pool", "8")
	lima.Fail["start"] = errors.New("boot failed")
	wantRun(t, 1, "boot failed", "create", "blue")
	delete(lima.Fail, "start")
	lima.Fail["create"] = errors.New("create failed")
	wantRun(t, 1, "create failed", "create", "blue")
	delete(lima.Fail, "create")
	wantRun(t, 0, "0 of 8", "pool")
	wantRun(t, 0, "", "create", "green")
}

func TestPoolRefusesUnknownStartSize(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	blue := vmBox(t, "blue")
	vmBox(t, "green")
	wantRun(t, 0, "", "pool", "8")
	wantRun(t, 0, "", "create", "blue")
	wantRun(t, 0, "", "stop", "blue", "--yes")
	wantRun(t, 0, "", "create", "green")
	r, err := vmOf(blue)
	if err != nil || r == nil {
		t.Fatalf("VM: %v, %v", r, err)
	}
	// A missing memory field in Lima's listing decodes to zero.
	in := lima.Instances[r.Instance()]
	in.Memory = 0
	wantRun(t, 1, "unknown size for blue", "start", "blue")
	if err := wakeForAttach(t.Context(), blue, options{}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "unknown size for blue") {
		t.Fatalf("wake with missing memory: %v", err)
	}
	in.Memory = 8
	wantRun(t, 0, "blue  stopped", "pool")
	wantRun(t, 0, "8 of 8", "pool")
}

func TestPoolIdleInvalidConfig(t *testing.T) {
	isolate(t)
	onMac(t)
	vmBox(t, "blue")
	if err := os.WriteFile(boxConfigPath("blue"), []byte("box: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"idle", "blue"}, {"idle", "blue", "5"}, {"awake", "blue"}} {
		if code, out := keelboxRun(append([]string{"pool"}, args...)...); code != 2 || out == "" {
			t.Errorf("pool %v: exit %d, want config error (2): %s", args, code, out)
		}
	}
}
