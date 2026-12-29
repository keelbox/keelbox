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
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/pairing"
	"github.com/keelbox/keelbox/internal/prompt"
)

func cmdInvite(ctx context.Context, pos []string, p *prompt.Prompter, out, stderr io.Writer) int {
	var boxes []string
	for _, box := range pos {
		if !isRegistered(box) {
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
	if len(boxes) == 0 {
		failf(stderr, "no registered boxes here. Set one up with keelbox up or add existing boxes with keelbox join")
		return 2
	}
	if len(boxes) > maxInviteBoxes {
		failf(stderr, "name up to %d boxes at a time with keelbox invite %s", maxInviteBoxes, boxes[0])
		return 2
	}
	n := pairing.Discover(ctx)
	if n == nil {
		return manualTransfer(stderr, boxes)
	}
	again := strings.TrimSpace("keelbox invite " + strings.Join(pos, " "))
	if f, ok := out.(*os.File); !p.Interactive() || ok && !prompt.IsTerminal(f) {
		failf(stderr, "show the code and approve access in a terminal. Run %s", again)
		return 2
	}
	c, name, err := n.Invite(ctx, func(code string) {
		fmt.Fprintf(out, "On the other computer run\n  keelbox join %s\nWorks once, for 15 minutes. Waiting...\n", code)
	}, func(name string, left int) {
		fmt.Fprintf(out, "Wrong code from %s. %s left.\n", name, plural(left, "try", "tries"))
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

func offerBoxes(ctx context.Context, conn net.Conn, tailName string, boxes []string, p *prompt.Prompter, out, stderr io.Writer) int {
	c := transfer{Conn: conn}
	kind, data, err := c.read(transferIO)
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
	fmt.Fprintf(out, "Tailscale device %s\n", tailName)
	if isRegistered(strings.ToLower(tailName)) {
		fmt.Fprintln(out, "Stop. This is a registered box. Decline if you are adding a laptop.")
	}
	if !strings.EqualFold(req.name, tailName) {
		fmt.Fprintf(out, "Warning! It calls itself %s (%s). Trust the Tailscale name above.\n", req.name, req.system)
	}
	fmt.Fprintf(out, "Admin and agent access to %s\nSSH key %s\n", strings.Join(boxes, ", "), fp)
	fmt.Fprintln(out, "Decline unless this fingerprint matches the one on the other computer.")
	yes, err := confirmTransfer(ctx, p, "Add this key?")
	if err != nil {
		fail(stderr, err)
		return 1
	}
	if !yes {
		_ = c.send(msgDeclined, nil)
		fmt.Fprintln(out, nothingChanged)
		return exitDeclined
	}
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
	c.until = time.Now().Add(transferWait)
	batch, cancel := context.WithDeadline(ctx, c.until)
	defer cancel()
	for _, box := range boxes {
		// Check that the joiner is still here after the prompt and between
		// boxes. A lost connection during a write still needs the warning.
		if c.send(msgProbe, nil) != nil {
			fail(stderr, errTransfer)
			return 1
		}
		if k, _, err := c.read(transferIO); err != nil || k != msgPresent || batch.Err() != nil {
			fail(stderr, errTransfer)
			return 1
		}
		data, err := grantBox(batch, box, req.key, p, stderr, pending)
		if stoppedAtQuestion.Load() {
			stopSaid.Store(len(pending) != 0)
			return exitInterrupted
		}
		if err != nil {
			fmt.Fprintf(out, "  %-10s %v\n", box, err)
			code = 1
			continue
		}
		kind, status := msgBoxUnchanged, "key already present"
		if pending[box] {
			kind, status = msgBoxData, "added"
		}
		fmt.Fprintf(out, "  %-10s %s\n", box, status)
		if c.send(kind, data) != nil {
			fail(stderr, errTransfer)
			return 1
		}
		sent[box] = true
	}
	if c.send(msgFinished, nil) != nil {
		fail(stderr, errTransfer)
		return 1
	}
	// Allow one review and one batch of imports, including the receipts.
	c.until = time.Now().Add(reviewWait + transferWait + transferIO)
	for {
		kind, b, err := c.read(time.Until(c.until))
		if err != nil {
			fail(stderr, err)
			return 1
		}
		if kind == msgFinished {
			break
		}
		box := string(b)
		if kind != msgImported && kind != msgExisting && kind != msgMatched || !sent[box] {
			fail(stderr, errTransfer)
			return 1
		}
		delete(sent, box)
		if kind == msgExisting {
			fmt.Fprintf(stderr, "%s already registered there. Could not match the SSH host keys.\n", box)
			continue
		}
		delete(pending, box)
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
	// Exercise the full export, including validation of the filtered file,
	// before an add can give the other computer admin access.
	cfg, _, err := exportGrant(ctx, box, "")
	if err != nil {
		return nil, err
	}
	q := keyRequest{Box: box, Add: key}
	result, code := applyKeyRequest(ctx, cfg, options{configFile: boxConfigPath(box)}, q, p, stderr, func() {
		pending[box] = true
	})
	if code != 0 {
		if _, possible := pending[box]; !possible {
			return nil, fmt.Errorf("not reached. Nothing changed there. Check with keelbox status %s", box)
		}
		return nil, fmt.Errorf("add failed. Check with keelbox keys %s", box)
	}
	pending[box] = result.Changed
	// Read back the edited config, including any grants recovered from the box.
	_, data, err := exportGrant(ctx, box, key)
	return data, err
}

func exportGrant(ctx context.Context, box, key string) (*config.Config, []byte, error) {
	st, ready := exportState(box)
	if !ready {
		return nil, nil, fmt.Errorf("finish setup with keelbox up %s, then keelbox invite %s", box, box)
	}
	path := boxConfigPath(box)
	cfg, err := loadConfig(path)
	if err != nil || cfg.Box != box {
		return nil, nil, errors.New("check the registered name and config with keelbox ls")
	}
	b, err := exportBox(ctx, cfg, st)
	if err != nil {
		return nil, nil, fmt.Errorf("%w. Check with keelbox doctor %s", err, box)
	}
	if b == nil {
		if isCloud(cfg.Target.Provider) {
			return nil, nil, fmt.Errorf("no address. Set target.ssh.host in %s, then run keelbox invite %s", tildePath(path), box)
		}
		return nil, nil, fmt.Errorf("needs a tailnet address. Run keelbox login %s tailscale", box)
	}
	if key != "" && (!hasSSHKey(b.Config.Users.Admin.SSHAuthorizedKeys, key) || !hasSSHKey(b.Config.Users.Agent.SSHAuthorizedKeys, key)) {
		return nil, nil, fmt.Errorf("check the address and keys with keelbox doctor %s", box)
	}
	data, err := b.marshal()
	if err != nil {
		return nil, nil, fmt.Errorf("%w. Check with keelbox doctor %s", err, box)
	}
	return cfg, data, nil
}
