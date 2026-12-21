package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSnapshotWaitScalesWithTheDisk(t *testing.T) {
	for _, c := range []struct {
		floor time.Duration
		gb    int
		want  time.Duration
	}{
		// A disk the cloud does not report keeps the floor.
		{45 * time.Minute, 0, 45 * time.Minute},
		{0, 0, 30 * time.Minute},
		// A small disk keeps the floor the cloud had.
		{45 * time.Minute, 10, 45 * time.Minute},
		{2 * time.Hour, 80, 2 * time.Hour},
		// A large one waits half an hour and a minute a GB: the 320 GB
		// Lightsail disk whose snapshot was still pending after 45 minutes.
		{45 * time.Minute, 320, 5*time.Hour + 50*time.Minute},
		{2 * time.Hour, 320, 5*time.Hour + 50*time.Minute},
		// No snapshot is waited for longer than the ceiling.
		{45 * time.Minute, 4000, SnapshotWaitCeiling},
		{45 * time.Minute, -1, 45 * time.Minute},
	} {
		if got := SnapshotWait(c.floor, c.gb); got != c.want {
			t.Errorf("SnapshotWait(%s, %d) = %s, want %s", c.floor, c.gb, got, c.want)
		}
	}
}

func TestSpan(t *testing.T) {
	for d, want := range map[time.Duration]string{
		20 * time.Millisecond:           "0 seconds",
		time.Second:                     "1 second",
		45 * time.Minute:                "45 minutes",
		time.Hour:                       "1 hour",
		61 * time.Minute:                "1 hour 1 minute",
		5*time.Hour + 50*time.Minute:    "5 hours 50 minutes",
		12 * time.Hour:                  "12 hours",
		2*time.Hour + 29*time.Second:    "2 hours",
		90*time.Minute + 31*time.Second: "1 hour 31 minutes",
	} {
		if got := Span(d); got != want {
			t.Errorf("Span(%s) = %q, want %q", d, got, want)
		}
	}
}

// refusal is an API error with an HTTP status.
type refusal int

func (r refusal) Error() string   { return fmt.Sprintf("status %d", int(r)) }
func (r refusal) Permanent() bool { return PermanentStatus(int(r)) }

// A read the API refused itself ends the wait at once; a rate limit or a
// server error does not.
func TestReadsTheAPIRefusesEndAWaitAtOnce(t *testing.T) {
	ctx := context.Background()
	for status, ends := range map[int]bool{401: true, 403: true, 404: true, 429: false, 408: false, 500: false, 503: false} {
		var r Reads
		if got := r.Ends(ctx, fmt.Errorf("reading: %w", refusal(status))); got != ends {
			t.Errorf("status %d: ends %v", status, got)
		}
	}
}

func TestReadsEndAWaitOnlyAfterReadTriesInARow(t *testing.T) {
	ctx := context.Background()
	failed := errors.New("throttled")
	var r Reads
	for i := 1; i < ReadTries; i++ {
		if r.Ends(ctx, failed) {
			t.Fatalf("read %d ended the wait", i)
		}
	}
	if r.Ends(ctx, nil) {
		t.Fatal("a read that worked ended the wait")
	}
	for i := 1; i < ReadTries; i++ {
		r.Ends(ctx, failed)
	}
	if !r.Ends(ctx, failed) {
		t.Errorf("%d failed reads in a row did not end the wait", ReadTries)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	var c Reads
	if !c.Ends(cancelled, failed) {
		t.Error("a read failed by a cancelled context did not end the wait")
	}
}

func TestAnd(t *testing.T) {
	for items, want := range map[string]string{"": "", "a": "a", "a b": "a and b", "a b c": "a, b and c"} {
		if got := And(strings.Fields(items)); got != want {
			t.Errorf("And(%q) = %q, want %q", items, got, want)
		}
	}
}
