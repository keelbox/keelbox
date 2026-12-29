package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"runtime"
	"slices"

	"github.com/keelbox/keelbox/internal/pairing"
	"github.com/keelbox/keelbox/internal/prompt"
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
	c, err := n.Join(ctx, code)
	if err != nil {
		if ctx.Err() != nil {
			return exitInterrupted
		}
		failf(stderr, "%v. Run keelbox invite on the first computer, then keelbox join", err)
		return 1
	}
	defer closeOnStop(ctx, c)()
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
	if err := sendFrame(c, msgRequestAccess, req); err != nil {
		fail(stderr, err)
		return 1
	}
	fmt.Fprintf(out, "SSH key %s. Waiting for approval on the first computer...\n", keyInfo(key).Fingerprint)
	return receiveBoxes(ctx, c, key, o.yes, p, out, stderr)
}

type offeredBox struct {
	file *boxFile
	data []byte
}

func receiveBoxes(ctx context.Context, c net.Conn, key string, yes bool, p *prompt.Prompter, out, stderr io.Writer) int {
	var offers []offeredBox
	var seen, existing []string
	code := 0
	checks := 0
	files := 0
	for {
		k, b, err := readFrame(c, transferWait)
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
			checks++
			if checks > maxInviteBoxes || sendFrame(c, msgPresent, nil) != nil {
				fail(stderr, errTransfer)
				return 1
			}
			continue
		case msgBoxData:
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
			existing = append(existing, file.Box)
			fmt.Fprintf(out, "%s already registered here. Left unchanged.\n", file.Box)
			continue
		}
		file.showImport(out)
		if err := file.checkImport("keelbox join"); err != nil {
			fail(stderr, err)
			code = 1
			continue
		}
		fmt.Fprintf(out, "  After import, see the full config with cat %s\n", tildePath(boxConfigPath(file.Box)))
		offers = append(offers, offeredBox{file, data})
	}
	for _, box := range existing {
		if sendFrame(c, msgExisting, []byte(box)) != nil {
			fail(stderr, errTransfer)
			return 1
		}
	}
	if files == 0 {
		failf(stderr, "no boxes available. Check the first computer and run keelbox invite again")
		code = 1
	}
	if len(offers) > 0 && !yes {
		ok, err := p.Confirm("Trust these host keys and add the boxes?", false)
		if !ok {
			_ = sendFrame(c, msgFinished, nil)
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
	var first string
	for _, offer := range offers {
		if ctx.Err() != nil {
			return exitInterrupted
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
		if sendFrame(c, msgImported, []byte(b.Box)) != nil {
			fail(stderr, errTransfer)
			return 1
		}
	}
	if sendFrame(c, msgFinished, nil) != nil {
		fail(stderr, errTransfer)
		return 1
	}
	if first != "" {
		fmt.Fprintf(out, "Run keelbox attach %s\n", first)
	}
	return code
}
