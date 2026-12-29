package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"runtime"
	"slices"
	"time"

	"github.com/keelbox/keelbox/internal/pairing"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
)

func cmdJoin(ctx context.Context, o options, pos []string, p *prompt.Prompter, out, stderr io.Writer) int {
	if len(pos) > 1 {
		failf(stderr, "give one invitation code. See keelbox help join")
		return 2
	}
	n := pairing.Discover(ctx)
	if n == nil {
		return manualTransfer(stderr, nil)
	}
	if !p.Interactive() && (!o.yes || len(pos) == 0) {
		failf(stderr, "enter the code and review the boxes in a terminal. Run keelbox join")
		return 2
	}
	var input string
	if len(pos) == 0 {
		var err error
		input, err = p.Secret("Invitation code")
		if err != nil {
			failf(stderr, "no code entered. Run keelbox join")
			return 1
		}
	} else {
		input = pos[0]
	}
	code, ok := pairing.Parse(input)
	if !ok {
		failf(stderr, "enter the six characters from the other computer. Run keelbox join")
		return 2
	}
	key := myKey("")
	if key == "" {
		if !p.Interactive() {
			failf(stderr, "no SSH key here. In a terminal run ssh-keygen -t ed25519, then keelbox join")
			return 2
		}
		w := wizard{p: p, out: out, errOut: stderr, st: o.style}
		k, err := w.makeKey(ctx)
		if err != nil {
			failf(stderr, "no SSH key created. Run ssh-keygen -t ed25519, then keelbox join")
			return 1
		}
		key = k.public
	}
	req := []byte(suggestName(laptopName()) + "\n" + runtime.GOOS + "\n" + key)
	if _, err := parseAccess(req); err != nil {
		failf(stderr, "check this computer's public key with keelbox keys --mine")
		return 1
	}
	fmt.Fprintf(out, "This computer's SSH key %s\n", keyInfo(key).Fingerprint)
	c, err := n.Join(ctx, code)
	if err != nil {
		if ctx.Err() != nil {
			return exitInterrupted
		}
		failf(stderr, "%v. If the first computer now asks to add a key, decline it. Run keelbox invite on the first computer, then keelbox join", err)
		return 1
	}
	defer closeOnStop(ctx, c)()
	if err := (transfer{Conn: c}).send(msgRequestAccess, req); err != nil {
		fail(stderr, err)
		return 1
	}
	fmt.Fprintln(out, "Waiting for approval on the first computer...")
	return receiveBoxes(ctx, c, key, o.yes, p, out, stderr)
}

type offeredBox struct {
	file *boxFile
	data []byte
}

// Read the pins of the registered box under its own addresses. An empty
// known_hosts entry for an incoming address is not evidence of a match.
func (b *boxFile) matchesRegistration(ctx context.Context) bool {
	cfg, err := loadConfig(boxConfigPath(b.Box))
	st, ready := exportState(b.Box)
	if err != nil || cfg.Box != b.Box || !ready {
		return false
	}
	local, err := exportBox(ctx, cfg, st)
	if err != nil || local == nil {
		return false
	}
	// First contact may pin only Ed25519. A local export can include
	// other types too. This receipt never adds or replaces a pin.
	byType := func(file *boxFile) map[string][]provider.HostKey {
		keys := make(map[string][]provider.HostKey)
		for _, k := range file.pins() {
			keys[k.Type] = append(keys[k.Type], k)
		}
		return keys
	}
	have := byType(local)
	matched := false
	for typ, keys := range byType(b) {
		if pins, ok := have[typ]; ok {
			if !provider.SamePins(pins, keys) {
				return false
			}
			matched = true
		}
	}
	return matched
}

func receiveBoxes(ctx context.Context, conn net.Conn, key string, yes bool, p *prompt.Prompter, out, stderr io.Writer) int {
	var offers []offeredBox
	var seen []string
	type receipt struct {
		box  string
		kind byte
	}
	var existing []receipt
	c := transfer{Conn: conn}
	wait := reviewWait + transferIO
	code := 0
	checks := 0
	files := 0
	for {
		k, b, err := c.read(wait)
		if err != nil {
			fail(stderr, err)
			return 1
		}
		if k == msgFinished {
			break
		}
		switch k {
		case msgDeclined:
			fmt.Fprintln(out, "The invitation was declined. Run keelbox invite again on the first computer.")
			return exitDeclined
		case msgProbe:
			if checks == 0 {
				c.until = time.Now().Add(grantBatchWait + transferIO)
				wait = transferWait + transferIO
			}
			checks++
			if checks > maxInviteBoxes || c.send(msgPresent, nil) != nil {
				fail(stderr, errTransfer)
				return 1
			}
			continue
		case msgBoxData, msgBoxUnchanged:
			files++
			if files > checks {
				fail(stderr, errTransfer)
				return 1
			}
		default:
			fail(stderr, errTransfer)
			return 1
		}
		file, data, err := readImport(bytes.NewReader(b))
		if err != nil || slices.Contains(seen, file.Box) || file.Parked != nil ||
			!hasSSHKey(file.Config.Users.Admin.SSHAuthorizedKeys, key) || !hasSSHKey(file.Config.Users.Agent.SSHAuthorizedKeys, key) {
			failf(stderr, "invalid or repeated box file. Check the first computer and run keelbox invite again")
			code = 1
			continue
		}
		seen = append(seen, file.Box)
		if isRegistered(file.Box) {
			kind := msgExisting
			if file.matchesRegistration(ctx) {
				kind = msgMatched
				status := "key added"
				if k == msgBoxUnchanged {
					status = "key already present"
				}
				fmt.Fprintf(out, "%s already here, %s. Kept local settings.\n", file.Box, status)
			} else {
				code = 1
				fmt.Fprintf(stderr, "%[1]s already registered here. Could not match the SSH host keys. This may be a different box with the same name.\n"+
					"To replace the registration, run keelbox forget %[1]s here. This removes this computer's registration of the existing box.\n"+
					"Then run keelbox invite %[1]s on the first computer and keelbox join here with the new code.\n", file.Box)
			}
			existing = append(existing, receipt{file.Box, kind})
			continue
		}
		file.showImport(out)
		showLoginAccess(out, &file.Config, key)
		if err := file.checkImport("keelbox join"); err != nil {
			fail(stderr, err)
			code = 1
			continue
		}
		fmt.Fprintf(out, "  After import, see the full config with cat %s\n", tildePath(boxConfigPath(file.Box)))
		offers = append(offers, offeredBox{file, data})
	}
	// Send existing registrations together before starting the review.
	c.until = time.Now().Add(transferIO)
	for _, r := range existing {
		if c.send(r.kind, []byte(r.box)) != nil {
			fail(stderr, errTransfer)
			return 1
		}
	}
	if files == 0 {
		failf(stderr, "no boxes available. Check the first computer and run keelbox invite again")
		code = 1
	}
	c.until = time.Now().Add(reviewWait + transferWait)
	if len(offers) > 0 && !yes {
		fmt.Fprintln(out, "You have 15 minutes to review these boxes.")
		ok, err := confirmTransfer(ctx, p, "Trust these host keys and add the boxes?")
		if !ok {
			_ = c.send(msgFinished, nil)
			fmt.Fprintln(out, "Nothing imported. The SSH key may already have access.")
			if stoppedAtQuestion.Load() {
				stopSaid.Store(true)
				return exitInterrupted
			}
			if err != nil {
				fail(stderr, err)
				return 1
			}
			return exitDeclined
		}
	}
	c.until = c.deadline(transferWait)
	var first string
	for _, offer := range offers {
		if ctx.Err() != nil {
			return exitInterrupted
		}
		if !time.Now().Before(c.until) {
			fail(stderr, errTransfer)
			return 1
		}
		b := offer.file
		if err := b.install("keelbox join", offer.data); err != nil {
			fail(stderr, pinFix(&b.Config, err, "keelbox join"))
			code = 1
			continue
		}
		if first == "" {
			first = b.Box
			defer refreshExistingSSHConfig()
		}
		fmt.Fprintf(out, "Imported %s.\n", b.Box)
		if c.send(msgImported, []byte(b.Box)) != nil {
			fail(stderr, errTransfer)
			return 1
		}
	}
	if c.send(msgFinished, nil) != nil {
		fail(stderr, errTransfer)
		return 1
	}
	if first != "" {
		fmt.Fprintf(out, "Run %s attach %s\n", keelboxCommand(), first)
	}
	return code
}
