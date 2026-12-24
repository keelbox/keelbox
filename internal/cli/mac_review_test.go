package cli

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// A box may have its only config under another name. Running the command
// printed by forget must recover the same VM and its original config.
func TestForgetAfterConfigMove(t *testing.T) {
	home := isolate(t)
	laptopKey(t, home)
	onMac(t)
	vmBox(t, "blue")
	wantRun(t, 0, "", "create", "blue")
	before, err := os.ReadFile(boxConfigPath("blue"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(boxConfigPath("blue"), boxConfigPath("green")); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 0, "", "start", "green")
	msg := wantRun(t, 0, "keelbox up ", "forget", "green", "--yes")
	name := "green"
	if strings.Contains(msg, "keelbox up blue") {
		name = "blue"
	}
	r := &fakeRunner{signed: true}
	code, out := upWith(t, r, nil, "up", name, "--yes")
	if code != 0 || len(r.calls) == 0 || r.calls[0] != "start blue" {
		t.Fatalf("%s\nup %s: exit %d, calls %v\n%s", msg, name, code, r.calls, out)
	}
	if after, err := os.ReadFile(boxConfigPath(name)); err != nil || !bytes.Equal(before, after) {
		t.Errorf("did not recover the original config: %v", err)
	}
}
