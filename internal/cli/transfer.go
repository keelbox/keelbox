package cli

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/prompt"
)

// Only authenticated connections enter this protocol. Limit both the
// individual frames and the number of boxes held for one confirmation.
const (
	maxInviteBoxes = 128
	reviewWait     = 15 * time.Minute
	transferWait   = 5 * time.Minute // one grant or the whole import batch
	grantBatchWait = 30 * time.Minute
	transferIO     = 30 * time.Second
)

const (
	msgRequestAccess byte = iota + 1
	msgDeclined
	msgProbe
	msgPresent
	msgBoxData
	msgFinished
	msgImported
	msgExisting     // registered, but host keys could not be matched
	msgMatched      // registered with the same host keys
	msgBoxUnchanged // box file for a key that was already present
)

var errTransfer = errors.New("incomplete or invalid transfer. Run keelbox invite again, then keelbox join")

func frameLimit(kind byte) int {
	switch kind {
	case msgRequestAccess:
		return maxKey + 128
	case msgBoxData, msgBoxUnchanged:
		return maxBoxFile
	case msgImported, msgExisting, msgMatched:
		return 63
	case msgDeclined, msgProbe, msgPresent, msgFinished:
		return 0
	}
	return -1
}

// A short I/O timeout can shorten a phase, never extend it.
type transfer struct {
	net.Conn
	until time.Time
}

func (c transfer) deadline(wait time.Duration) time.Time {
	end := time.Now().Add(wait)
	if !c.until.IsZero() && c.until.Before(end) {
		return c.until
	}
	return end
}

func (c transfer) send(kind byte, data []byte) error {
	size := len(data)
	if size > maxBoxFile {
		return errTransfer
	}
	if size > frameLimit(kind) || c.SetWriteDeadline(c.deadline(transferIO)) != nil {
		return errTransfer
	}
	b := binary.BigEndian.AppendUint32([]byte{kind}, uint32(size))
	if _, err := c.Write(append(b, data...)); err != nil {
		return errTransfer
	}
	return nil
}

func (c transfer) read(wait time.Duration) (byte, []byte, error) {
	if c.SetReadDeadline(c.deadline(wait)) != nil {
		return 0, nil, errTransfer
	}
	var h [5]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return 0, nil, errTransfer
	}
	size := binary.BigEndian.Uint32(h[1:])
	if int64(size) > int64(frameLimit(h[0])) {
		return 0, nil, errTransfer
	}
	b := make([]byte, size)
	if _, err := io.ReadFull(c, b); err != nil {
		return 0, nil, errTransfer
	}
	return h[0], b, nil
}

// Expiry must also end a question left open at the terminal. A timeout
// is a transfer error, distinct from the user's Ctrl-C.
func confirmTransfer(ctx context.Context, p *prompt.Prompter, question string) (bool, error) {
	review, cancel := context.WithTimeout(ctx, reviewWait)
	defer cancel()
	q := *p
	q.OnInterrupt(review.Done()).OnStop(func() { stoppedAtQuestion.Store(ctx.Err() != nil) })
	yes, err := q.Confirm(question, false)
	if errors.Is(review.Err(), context.DeadlineExceeded) {
		return false, errors.New("the 15-minute review expired. Run keelbox invite again, then keelbox join")
	}
	return yes, err
}

type accessRequest struct{ name, system, key string }

func parseAccess(data []byte) (accessRequest, error) {
	name, rest, _ := strings.Cut(string(data), "\n")
	system, key, ok := strings.Cut(rest, "\n")
	if !ok || !boxNameRe.MatchString(name) || len(system) > 20 || !boxNameRe.MatchString(system) ||
		len(key) > maxKey || !validKeyLine(key) || key != strings.TrimSpace(key) {
		return accessRequest{}, errTransfer
	}
	if _, err := checkPublicLine(key); err != nil {
		return accessRequest{}, errTransfer
	}
	return accessRequest{name, system, key}, nil
}

// Cancellation interrupts blocked reads as well as a pending prompt.
func closeOnStop(ctx context.Context, c net.Conn) func() {
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	return func() { stop(); _ = c.Close() }
}

func manualTransfer(stderr io.Writer, boxes []string) int {
	if len(boxes) == 0 {
		boxes = []string{"BOX"}
	}
	fmt.Fprintln(stderr, "Both computers need Tailscale running under the same user with an IPv4 address. To transfer by hand, on the new computer run\n  keelbox keys --mine")
	for _, box := range boxes {
		fmt.Fprintf(stderr, "On the first computer run\n  keelbox keys add %s 'PUBLIC LINE'\n  keelbox export %s\nSend %s.keelbox directly to the new computer and run\n  keelbox import %s.keelbox\n", box, box, box, box)
	}
	return 1
}
