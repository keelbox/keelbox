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
)

// Only authenticated connections enter this protocol. Limit both the
// individual frames and the number of boxes held for one confirmation.
const (
	maxInviteBoxes = 128
	transferWait   = 5 * time.Minute // user input or SSH work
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
	msgExisting
)

var errTransfer = errors.New("incomplete or invalid transfer. Run keelbox invite again, then keelbox join")

func frameLimit(kind byte) int {
	switch kind {
	case msgRequestAccess:
		return maxKey + 128
	case msgBoxData:
		return maxBoxFile
	case msgImported, msgExisting:
		return 63
	case msgDeclined, msgProbe, msgPresent, msgFinished:
		return 0
	}
	return -1
}

func sendFrame(c net.Conn, kind byte, data []byte) error {
	size := len(data)
	if size > maxBoxFile {
		return errTransfer
	}
	if size > frameLimit(kind) || c.SetWriteDeadline(time.Now().Add(transferIO)) != nil {
		return errTransfer
	}
	b := binary.BigEndian.AppendUint32([]byte{kind}, uint32(size))
	if _, err := c.Write(append(b, data...)); err != nil {
		return errTransfer
	}
	return nil
}

func readFrame(c net.Conn, wait time.Duration) (byte, []byte, error) {
	if c.SetReadDeadline(time.Now().Add(wait)) != nil {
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
