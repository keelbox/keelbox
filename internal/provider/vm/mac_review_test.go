package vm_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/keelbox/keelbox/internal/provider/vm/vmtest"
)

// A create can finish before the first start. An instance that has lost
// its marks must survive both the retry and an explicit deletion.
func TestUnstartedRecordOwnership(t *testing.T) {
	for _, op := range []string{"retry", "delete"} {
		t.Run(op, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			v, l := vmtest.New(t)
			r := create(t, v, "devbox")
			original := l.Instances[r.Instance()]
			original.Param = nil
			l.Calls = nil
			var err error
			if op == "retry" {
				_, err = v.Create(t.Context(), r.Box, guest)
			} else {
				err = v.Delete(t.Context(), r)
			}
			if got := l.Instances[r.Instance()]; got != original || err == nil || len(l.Calls) != 0 {
				t.Errorf("unmarked instance preserved=%v, operation refused=%v, ran %q", got == original, err != nil, l.Calls)
			}
			if saved, err := v.Load(r.Box); err != nil || saved == nil || saved.ID != r.ID {
				t.Errorf("lost original VM record: %+v, %v", saved, err)
			}
		})
	}
}

// Ubuntu accepted the shutdown. A start that times out waiting for it
// must leave the next stop waiting too, even when SSH no longer answers.
func TestTimeoutOnStartPreservesPendingShutdown(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	v, l := vmtest.New(t)
	r := create(t, v, "devbox")
	if err := v.Start(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := v.Stop(ctx, r, func(asking context.Context) error {
		cancel()
		return asking.Err()
	})
	if err == nil || !r.Stopping {
		t.Fatalf("interrupted stop: %v, stopping=%v", err, r.Stopping)
	}
	l.Calls = nil
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := v.Start(t.Context(), r)
		saved, loadErr := v.Load(r.Box)
		if loadErr != nil || saved == nil {
			t.Fatalf("load after start: %+v, %v", saved, loadErr)
		}
		if err == nil || !saved.Stopping {
			t.Errorf("start after %v: returned %v, persisted stopping=%v", time.Since(start), err, saved.Stopping)
		}
		if err := v.Stop(t.Context(), saved, unasked); err == nil || len(l.Calls) > 0 {
			t.Errorf("second stop while guest was shutting down: %v, ran %q", err, l.Calls)
		}
	})
}
