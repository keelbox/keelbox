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

// Check the whole registry, including boxes outside this invitation. A
// rebuilt box can have a new DNS label, and a device can change its name.
func warnRegisteredBox(out io.Writer, remote net.Addr, name string) {
	host, _, _ := net.SplitHostPort(remote.String())
	for _, box := range registeredBoxes() {
		cfg, err := loadConfig(boxConfigPath(box))
		if err != nil || cfg.Box != box {
			cfg = &config.Config{Box: box} // still check the default record
		}
		record, ok := loadRecord(cfg)
		label, _, _ := strings.Cut(record.TailnetName, ".")
		if strings.EqualFold(name, box) || ok && (record.TailnetHost == host || strings.EqualFold(label, name)) {
			fmt.Fprintf(out, "Stop. This is a registered box (%s). Decline if you are adding a laptop.\n", box)
		}
	}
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
	warnRegisteredBox(out, conn.RemoteAddr(), tailName)
	if !strings.EqualFold(req.name, tailName) {
		fmt.Fprintf(out, "Warning! It calls itself %s (%s). If %s is not the computer you are adding, press Enter to decline.\n", req.name, req.system, tailName)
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
	// Bound the grants separately from the connection. Even when a grant
	// times out, the joiner needs the finish frame to import earlier files.
	batch, stop := context.WithTimeout(ctx, grantBatchWait)
	defer stop()
	remaining := boxes
	for len(remaining) > 0 && batch.Err() == nil {
		box := remaining[0]
		// Check that the joiner is still here after the prompt and between
		// boxes. A lost connection during a write still needs the warning.
		if c.send(msgProbe, nil) != nil {
			fail(stderr, errTransfer)
			return 1
		}
		if k, _, err := c.read(transferIO); err != nil || k != msgPresent {
			fail(stderr, errTransfer)
			return 1
		}
		if batch.Err() != nil {
			break
		}
		grant, cancel := context.WithTimeout(batch, transferWait)
		data, err := grantBox(grant, box, req.key, p, out, stderr, pending)
		expired := grant.Err() != nil
		cancel()
		if stoppedAtQuestion.Load() {
			if ctx.Err() != nil {
				stopSaid.Store(len(pending) != 0)
				return exitInterrupted
			}
			// The grant expired at a prompt. Finish the earlier transfers.
			stoppedAtQuestion.Store(false)
			break
		}
		if expired {
			break
		}
		remaining = remaining[1:]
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
	if ctx.Err() != nil {
		return exitInterrupted
	}
	if len(remaining) > 0 {
		failf(stderr, "time ran out. To continue, run keelbox invite %s, then keelbox join on the other computer", strings.Join(remaining, " "))
		code = 1
	}
	if c.send(msgFinished, nil) != nil {
		fail(stderr, errTransfer)
		return 1
	}
	// Allow one review and one batch of imports, including the receipts.
	c.until = time.Now().Add(reviewWait + transferWait + transferIO)
	if len(sent) > 0 {
		fmt.Fprintln(out, "Waiting for the other computer to review the boxes (up to 15 minutes) and import them (up to 5 minutes).")
	}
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
	if len(pending) > 0 || code != 0 {
		return 1
	}
	fmt.Fprintln(out, "Done.")
	return 0
}

func grantBox(ctx context.Context, box, key string, p *prompt.Prompter, out, stderr io.Writer, pending map[string]bool) ([]byte, error) {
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
	path := boxConfigPath(box)
	if err := checkGrantConfig(path, q); err != nil {
		return nil, fmt.Errorf("cannot update %s (%w). Check the directory permissions and put each SSH key on its own line, then run keelbox invite %s", tildePath(path), err, box)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result, code := applyKeyRequest(ctx, cfg, options{configFile: path}, q, p, stderr, func() {
		pending[box] = true
	})
	if code != 0 || len(result.AgentErrors) > 0 {
		if _, possible := pending[box]; !possible {
			return nil, fmt.Errorf("not reached. Nothing changed there. Check with keelbox status %s", box)
		}
		return nil, fmt.Errorf("add failed. Check with keelbox keys %s", box)
	}
	pending[box] = result.Changed
	data, err := reviewGrant(ctx, q, result, p, out)
	if err != nil {
		result = joiningKey(key)
	}
	// Keep intervening local edits. Even an expired or interrupted question
	// leaves the joining key on the box, so this write has no deadline.
	if _, writeErr := editKeyConfig(path, q, result); writeErr != nil {
		keyEditFailure(stderr, cfg, path, result, writeErr, "")
		return nil, fmt.Errorf("file withheld. Check with keelbox keys %s", box)
	}
	return data, err
}

// Export the proposed edit in memory. A local change during the question
// must not put another key in the file the user approves.
func reviewGrant(ctx context.Context, q keyRequest, result keyResult, p *prompt.Prompter, out io.Writer) ([]byte, error) {
	box := q.Box
	edit, err := editedKeyConfig(boxConfigPath(box), q, result)
	if err != nil {
		return nil, fmt.Errorf("cannot prepare the box file (%w). Check with keelbox keys %s", err, box)
	}
	for _, k := range edit.recovered {
		if _, err := fmt.Fprintf(out, "%s key %s is on %s but missing from this computer's config. To revoke it, run keelbox keys remove %s %s\n",
			k.account, keyLabel(k.key), box, box, keyInfo(k.key).Fingerprint); err != nil {
			return nil, fmt.Errorf("could not show the other keys. Check with keelbox keys %s", box)
		}
	}
	data, err := grantFile(ctx, edit.cfg, q.Add)
	if err != nil || len(edit.recovered) == 0 {
		return data, err
	}
	fmt.Fprintln(out, "Sending the file also adds these keys to this computer's config.")
	ask := *p
	ask.OnInterrupt(ctx.Done()).OnStop(func() { stoppedAtQuestion.Store(true) })
	yes, err := ask.Confirm("Send the box file with these extra keys?", false)
	if err != nil || !yes || ctx.Err() != nil {
		return nil, fmt.Errorf("file withheld. The joining key still has access. Check with keelbox keys %s", box)
	}
	return data, nil
}

func exportGrant(ctx context.Context, box, key string) (*config.Config, []byte, error) {
	cfg, err := loadConfig(boxConfigPath(box))
	if err != nil || cfg.Box != box {
		return nil, nil, errors.New("check the registered name and config with keelbox ls")
	}
	data, err := grantFile(ctx, cfg, key)
	return cfg, data, err
}

func grantFile(ctx context.Context, cfg *config.Config, key string) ([]byte, error) {
	box := cfg.Box
	st, ready := exportState(box)
	if !ready {
		return nil, fmt.Errorf("finish setup with keelbox up %s, then keelbox invite %s", box, box)
	}
	b, err := exportBox(ctx, cfg, st)
	if err != nil {
		return nil, fmt.Errorf("%w. Check with keelbox doctor %s", err, box)
	}
	if b == nil {
		if isCloud(cfg.Target.Provider) {
			return nil, fmt.Errorf("no address. Set target.ssh.host in %s, then run keelbox invite %s", tildePath(boxConfigPath(box)), box)
		}
		return nil, fmt.Errorf("needs a tailnet address. Run keelbox login %s tailscale", box)
	}
	if key != "" && (!hasSSHKey(b.Config.Users.Admin.SSHAuthorizedKeys, key) || !hasSSHKey(b.Config.Users.Agent.SSHAuthorizedKeys, key)) {
		return nil, fmt.Errorf("check the address and keys with keelbox doctor %s", box)
	}
	data, err := b.marshal()
	if err != nil {
		return nil, fmt.Errorf("%w. Check with keelbox doctor %s", err, box)
	}
	return data, nil
}
