package modules

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// Writes as another account are not flushed to the disk (ADR 0109), so
// after a power cut a file apply wrote in the agent's or admin's home can
// be empty or missing. For every such file, each loss in turn: doctor
// names it, and a plain apply puts back what was there. The sim's shared
// files (authorized_keys, .bashrc, .tmux.conf) hold only keelbox's block or
// line; on a box, the account's own lines in them are not put back.
func TestAccountFilesLostToAPowerCutAreRepaired(t *testing.T) {
	for _, extra := range []string{
		"",
		"agents: [claude-code, codex]\nsessions:\n  remote_control:\n    enabled: true\n",
	} {
		t.Run(fmt.Sprintf("%q", extra), func(t *testing.T) { lostAndRepaired(t, extra) })
	}
}

func lostAndRepaired(t *testing.T, extra string) {
	ctx := context.Background()
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, extra))
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, p := range s.UserWrites {
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	if len(paths) < 5 {
		t.Fatalf("only %d files written as an account: %q", len(paths), paths)
	}
	for _, p := range paths {
		ff := s.Files[p]
		if ff == nil {
			continue // removed again by a later step
		}
		want := *ff
		for _, loss := range []string{"empty", "missing"} {
			if loss == "empty" {
				lost := want
				lost.Data = []byte{}
				s.Files[p] = &lost
			} else {
				delete(s.Files, p)
			}
			noticed := false
			for _, f := range engine.Doctor(ctx, e, All()) {
				if f.Level != engine.LevelOK && strings.Contains(f.Detail, p) {
					noticed = true
				}
			}
			if !noticed {
				t.Errorf("%s %s: doctor reports nothing", p, loss)
			}
			if _, err := engine.Apply(ctx, e, All()); err != nil {
				t.Errorf("%s %s: apply: %v", p, loss, err)
			}
			got := s.Files[p]
			if got == nil || string(got.Data) != string(want.Data) || got.Mode != want.Mode || got.Owner != want.Owner {
				t.Errorf("%s %s: not put back by apply", p, loss)
				s.Files[p] = &want
			}
		}
	}
	t.Logf("%d files written as an account, each emptied and removed in turn: %q", len(paths), paths)
}

func hostStep(t *testing.T, e *engine.Env, name string) engine.Step {
	t.Helper()
	for _, s := range (Host{}).Steps(e) {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no host step %s", name)
	return engine.Step{}
}

// The admin's authorized_keys is flushed as the admin once written: the
// file, then its directory. The agent's is not.
func TestAdminKeysFlushedAfterTheWrite(t *testing.T) {
	ctx := context.Background()
	s := newSim(t)
	s.AddUser("admin", 1000)
	s.AddUser("agent", 1002)
	e := simEnv(t, s, testConfig(t, ""))
	if err := hostStep(t, e, "admin-ssh-dir").Apply(ctx, e); err != nil {
		t.Fatal(err)
	}
	const keys = "/home/admin/.ssh/authorized_keys"
	var calls []string
	s.syncCmd = func(c system.Cmd) (system.Result, error) {
		written := s.Files[keys] != nil && strings.Contains(string(s.Files[keys].Data), adminKey)
		calls = append(calls, fmt.Sprintf("(as %s) %s written=%t", c.User, strings.Join(c.Args, " "), written))
		return system.Result{}, nil
	}
	if err := hostStep(t, e, "admin-ssh-keys").Apply(ctx, e); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"(as admin) -d -- /home/admin/.ssh/authorized_keys written=true",
		"(as admin) -d -- /home/admin/.ssh written=true",
	}
	if !slices.Equal(calls, want) {
		t.Errorf("syncs:\n%q\nwant\n%q", calls, want)
	}
	calls = nil
	for _, n := range []string{"agent-ssh-dir", "agent-ssh-keys"} {
		if err := hostStep(t, e, n).Apply(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if len(calls) != 0 {
		t.Errorf("the agent's keys were flushed: %q", calls)
	}
}

// A sync that hangs or fails never fails the step or holds it up past the
// limit, and the directory is not flushed after it.
func TestAdminKeysFlushIsBestEffort(t *testing.T) {
	old := accountFlushLimit
	accountFlushLimit = 50 * time.Millisecond
	defer func() { accountFlushLimit = old }()
	for _, how := range []string{"hangs", "fails"} {
		ctx := context.Background()
		s := newSim(t)
		s.AddUser("admin", 1000)
		e := simEnv(t, s, testConfig(t, ""))
		if err := hostStep(t, e, "admin-ssh-dir").Apply(ctx, e); err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		var mu sync.Mutex
		n := 0
		s.syncCmd = func(c system.Cmd) (system.Result, error) {
			mu.Lock()
			n++
			mu.Unlock()
			if how == "hangs" {
				<-release
				return system.Result{}, nil
			}
			r := system.Result{Stderr: "sync: invalid option -- 'd'\n", ExitCode: 1}
			return r, &system.ExitError{Cmd: c, Result: r}
		}
		start := time.Now()
		err := hostStep(t, e, "admin-ssh-keys").Apply(ctx, e)
		took := time.Since(start)
		close(release)
		if err != nil {
			t.Errorf("%s: step failed: %v", how, err)
		}
		if took > time.Second {
			t.Errorf("%s: step took %s", how, took)
		}
		mu.Lock()
		if n != 1 {
			t.Errorf("%s: %d syncs, want 1 (no directory flush after it)", how, n)
		}
		mu.Unlock()
		if ff := s.Files["/home/admin/.ssh/authorized_keys"]; ff == nil || !strings.Contains(string(ff.Data), adminKey) {
			t.Errorf("%s: keys not written", how)
		}
	}
}
