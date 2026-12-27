package cli

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
)

func TestPoolLifecycle(t *testing.T) {
	isolate(t)
	lima, _ := onMac(t)
	blue := vmBox(t, "blue")
	green := vmBox(t, "green")
	wantRun(t, 1, "4 to 28", "pool", "29")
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

func TestPoolIdleArguments(t *testing.T) {
	isolate(t)
	onMac(t)
	for _, args := range [][]string{{"idle", "blue", "0"}, {"idle", "blue", "1"}, {"idle", "blue", "1441"}, {"awake", "../blue"}, {"awake", "blue", "2"}, {"idle", "blue", "2;true"}} {
		wantRun(t, 1, "use keelbox pool idle", append([]string{"pool"}, args...)...)
	}
}
