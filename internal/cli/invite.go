package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/pairing"
	"github.com/keelbox/keelbox/internal/prompt"
)

func cmdInvite(ctx context.Context, pos []string, p *prompt.Prompter, out, stderr io.Writer) int {
	var boxes []string
	for _, box := range pos {
		if !boxNameRe.MatchString(box) {
			failf(stderr, "give registered box names. List them with keelbox ls")
			return 2
		}
		if !slices.Contains(boxes, box) {
			boxes = append(boxes, box)
		}
	}
	if len(boxes) == 0 {
		boxes = registeredBoxes()
	}
	n := pairing.Discover(ctx)
	if n == nil {
		return manualTransfer(stderr, boxes)
	}
	if len(boxes) == 0 {
		failf(stderr, "no registered boxes here. On the first computer run keelbox invite")
		return 2
	}
	if len(boxes) > maxInviteBoxes {
		failf(stderr, "name up to %d boxes at a time with keelbox invite %s", maxInviteBoxes, boxes[0])
		return 2
	}
	again := strings.TrimSpace("keelbox invite " + strings.Join(pos, " "))
	if f, ok := out.(*os.File); !p.Interactive() || ok && !prompt.IsTerminal(f) {
		failf(stderr, "show the code and approve access in a terminal. Run %s", again)
		return 2
	}
	c, name, err := n.Invite(ctx, func(code string) {
		fmt.Fprintf(out, "On the other computer run\n  keelbox join %s\nWorks once, for 15 minutes. Waiting...\n", code)
	})
	if err != nil {
		if ctx.Err() != nil {
			return exitInterrupted
		}
		failf(stderr, "%v. Try again with %s", err, again)
		return 1
	}
	defer closeOnStop(ctx, c)()
	return offerBoxes(ctx, c, name, boxes, p, out, stderr)
}

func offerBoxes(ctx context.Context, c net.Conn, tailName string, boxes []string, p *prompt.Prompter, out, stderr io.Writer) int {
	kind, data, err := readFrame(c, transferWait)
	if err != nil || kind != msgRequestAccess {
		fail(stderr, errTransfer)
		return 1
	}
	req, err := parseAccess(data)
	if err != nil {
		fail(stderr, err)
		return 1
	}
	fp := keyInfo(req.key).Fingerprint
	fmt.Fprintf(out, "%s (%s, Tailscale: %s) wants admin and agent access to %s. SSH key %s\n", req.name, req.system, tailName, plural(len(boxes), "box", "boxes"), fp)
	yes, err := p.Confirm("Add it?", false)
	if err != nil {
		fail(stderr, err)
		return 1
	}
	if !yes {
		_ = sendFrame(c, msgDeclined, nil)
		fmt.Fprintln(out, nothingChanged)
		return exitDeclined
	}
	// Record a grant before the first write that might make it effective.
	// Even losing the remote command's reply must leave a revocation command.
	pending := map[string]bool{} // value says whether this add may have changed the box
	defer func() {
		for _, box := range boxes {
			if _, unconfirmed := pending[box]; unconfirmed {
				fmt.Fprintf(stderr, "No import confirmed for %s. The key may have admin access. To revoke it, run keelbox keys remove %s %s\n", box, box, fp)
			}
		}
	}()
	code := 0
	sent := map[string]bool{}
	for _, box := range boxes {
		// Check that the joiner is still here after the prompt and between
		// boxes. A lost connection during a write still needs the warning.
		if sendFrame(c, msgProbe, nil) != nil {
			fail(stderr, errTransfer)
			return 1
		}
		if k, _, err := readFrame(c, transferIO); err != nil || k != msgPresent || ctx.Err() != nil {
			fail(stderr, errTransfer)
			return 1
		}
		data, err := grantBox(ctx, box, req.key, p, stderr, pending)
		if err != nil {
			fmt.Fprintf(out, "  %-10s %v\n", box, err)
			code = 1
			continue
		}
		status := "key already present"
		if pending[box] {
			status = "added"
		}
		fmt.Fprintf(out, "  %-10s %s\n", box, status)
		if sendFrame(c, msgBoxData, data) != nil {
			fail(stderr, errTransfer)
			return 1
		}
		sent[box] = true
	}
	if sendFrame(c, msgFinished, nil) != nil {
		fail(stderr, errTransfer)
		return 1
	}
	for {
		kind, b, err := readFrame(c, transferWait)
		if err != nil {
			fail(stderr, err)
			return 1
		}
		if kind == msgFinished {
			break
		}
		box := string(b)
		if kind != msgImported && kind != msgExisting || !sent[box] {
			fail(stderr, errTransfer)
			return 1
		}
		delete(sent, box)
		// A retry after a lost receipt may have nothing to do on either
		// end. An existing registration alone never confirms a new grant.
		if kind == msgImported || !pending[box] {
			delete(pending, box)
		}
	}
	if len(pending) > 0 {
		return 1
	}
	fmt.Fprintln(out, "Done.")
	return code
}

func grantBox(ctx context.Context, box, key string, p *prompt.Prompter, stderr io.Writer, pending map[string]bool) ([]byte, error) {
	if _, parked := loadParkMark(box); parked {
		return nil, fmt.Errorf("parked. Run keelbox resume %s, then keelbox invite %s", box, box)
	}
	if _, ready := exportState(box); !ready {
		return nil, fmt.Errorf("finish setup with keelbox up %s, then keelbox invite %s", box, box)
	}
	path := boxConfigPath(box)
	cfg, err := loadConfig(path)
	if err != nil || cfg.Box != box {
		return nil, errors.New("check the registered name and config with keelbox ls")
	}
	q := keyRequest{Box: box, Add: key}
	pending[box] = true
	result, code := applyKeyRequest(ctx, cfg, options{configFile: path}, q, p, stderr)
	if code != 0 {
		return nil, fmt.Errorf("add failed. Check with keelbox keys %s", box)
	}
	pending[box] = result.Changed
	// keys has edited the source config. Export that copy, including any
	// other grants recovered from the box, using the same filter as export.
	cfg, err = loadConfig(path)
	st, ready := exportState(box)
	if err != nil || cfg.Box != box || !ready {
		return nil, fmt.Errorf("config changed. Check with keelbox keys %s", box)
	}
	b, err := exportBox(ctx, cfg, st)
	if err != nil {
		return nil, fmt.Errorf("%w. Check with keelbox doctor %s", err, box)
	}
	if b == nil || !hasSSHKey(b.Config.Users.Admin.SSHAuthorizedKeys, key) || !hasSSHKey(b.Config.Users.Agent.SSHAuthorizedKeys, key) {
		return nil, fmt.Errorf("check the address and keys with keelbox doctor %s", box)
	}
	data, err := b.marshal()
	if err != nil {
		return nil, fmt.Errorf("%w. Check with keelbox doctor %s", err, box)
	}
	return data, nil
}
