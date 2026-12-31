package system

import (
	"context"
	"errors"
	"os/user"
	"testing"
)

func TestUserFSHonoursCancellation(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f := WithFSContext(ctx, (&Real{}).UserFS(me.Username))
	if _, err := f.Stat(t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("stat after cancellation: %v", err)
	}
}

// The project stream must never reach a process running as root. Without
// the refusal root would run the child, and any other user would see the
// kernel refuse the switch instead. The arguments select no test, so the
// child does nothing if it does run.
func TestRunAsOwnerRefusesRoot(t *testing.T) {
	err := RunAsOwner(t.Context(), (&Real{}).UserFS("root"), nil, "-test.run=^$")
	if !errors.Is(err, errNoAccount) {
		t.Errorf("want %v, got %v", errNoAccount, err)
	}
	if err := RunAsOwner(t.Context(), NewFake().UserFS("agent"), nil, "-test.run=^$"); !errors.Is(err, errNoAccount) {
		t.Error("accepted a fake account", err)
	}
}
