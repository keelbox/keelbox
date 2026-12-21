package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// How long park and resize wait for a cloud to report a snapshot complete
// (docs/adr/0101-snapshot-wait-scales-with-the-disk.md). Only Hetzner says
// how far a snapshot of a whole server has got, so the wait is one bound
// for all four clouds, worked out from the size of the disk before the
// snapshot starts.
const (
	// snapshotWaitBase and snapshotWaitPerGB make the bound: half an hour,
	// and a minute for each GB of the disk. A minute a GB is the most
	// DigitalOcean says a snapshot takes; a Lightsail snapshot of a 320 GB
	// disk was still pending after 45 minutes and completed later.
	snapshotWaitBase  = 30 * time.Minute
	snapshotWaitPerGB = time.Minute
	// SnapshotWaitCeiling is the longest keelbox waits for any snapshot.
	SnapshotWaitCeiling = 12 * time.Hour
)

// ReadTries is how many reads in a row of a snapshot's state may fail
// before the wait for it ends. A wait can last hours, longer than a
// network stays up or a sign-in lasts, and one failed read is no reason to
// give a snapshot up.
const ReadTries = 10

// Reads counts the reads of a wait that failed in a row.
type Reads struct{ failed int }

// Ends counts one read of a wait, which returned err, and reports whether
// it ends the wait. A read that worked (err nil) never does, and starts
// the count again. A failed one does when ctx is done, when the API
// refused the read itself (a Permanent error), or when it is the
// ReadTries-th failed read in a row.
func (r *Reads) Ends(ctx context.Context, err error) bool {
	if err == nil {
		r.failed = 0
		return false
	}
	var p interface{ Permanent() bool }
	if ctx.Err() != nil || errors.As(err, &p) && p.Permanent() {
		return true
	}
	r.failed++
	return r.failed >= ReadTries
}

// PermanentStatus reports whether an API's HTTP status refuses the
// request itself, so that asking again gets the same answer: a 4xx such
// as 401, 403 or 404, but not 408 (timeout), 409 or 423 (busy) or 429
// (rate limit). An API's error type uses it for its Permanent method.
func PermanentStatus(status int) bool {
	switch status {
	case 408, 409, 423, 429:
		return false
	}
	return status >= 400 && status < 500
}

// SnapshotWait is how long to wait for a snapshot of a disk of diskGB to
// be reported complete before it is given up: half an hour and a minute
// for each GB, no less than floor, the bound a cloud had before the disk
// counted, and no more than SnapshotWaitCeiling. A diskGB of 0, a disk
// the cloud did not report, gives floor or half an hour.
func SnapshotWait(floor time.Duration, diskGB int) time.Duration {
	w := snapshotWaitBase + time.Duration(max(diskGB, 0))*snapshotWaitPerGB
	return max(min(w, SnapshotWaitCeiling), floor)
}

// LongestFor ends the error of a snapshot given up on: "the longest
// keelbox waits for a disk of 320 GB", or "for this disk" when the cloud
// did not report its size.
func LongestFor(diskGB int) string {
	if diskGB <= 0 {
		return "the longest keelbox waits for this disk"
	}
	return fmt.Sprintf("the longest keelbox waits for a disk of %d GB", diskGB)
}

// Span is a wait in words, to the minute: "50 minutes", "1 hour",
// "5 hours 50 minutes". Under a minute it is in seconds, for the waits
// tests shorten.
func Span(d time.Duration) string {
	if d < time.Minute {
		return plural(int(d.Round(time.Second)/time.Second), "second")
	}
	d = d.Round(time.Minute)
	h, m := int(d/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case h == 0:
		return plural(m, "minute")
	case m == 0:
		return plural(h, "hour")
	}
	return plural(h, "hour") + " " + plural(m, "minute")
}

// And lists items in words: "a", "a and b", "a, b and c".
func And(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}
