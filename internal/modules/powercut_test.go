package modules

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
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
	if len(paths) < 12 {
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
