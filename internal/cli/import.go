package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
)

func cmdImport(ctx context.Context, o options, pos []string, in io.Reader, p *prompt.Prompter, stdout, stderr io.Writer) int {
	if len(pos) != 1 {
		failf(stderr, "give one box file. See keelbox help import")
		return 2
	}
	again := "keelbox import " + shellWords(pos)
	if pos[0] != "-" {
		f, err := os.Open(pos[0])
		if err != nil {
			failf(stderr, "%v. Check the file and run %s", err, again)
			return 1
		}
		defer f.Close()
		in = f
	}
	b, data, err := readImport(in)
	if err != nil {
		failf(stderr, "%v. Get a fresh box file from the first computer, then run %s", err, again)
		return 2
	}
	c := &b.Config
	b.showImport(stdout)
	key := myKey("")
	showLoginAccess(stdout, c, key)
	fmt.Fprintf(stdout, "\nConfig to save in %s\n%s\n", tildePath(boxConfigPath(b.Box)), data)
	if err := b.checkImport(again); err != nil {
		fail(stderr, err)
		return 1
	}
	if !o.yes {
		if !p.Interactive() {
			failf(stderr, "import needs confirmation. %s", orOwner("If you trust this file, run "+again+" --yes", again))
			return 2
		}
		yes, err := p.Confirm("Trust these keys and add this box?", false)
		if err != nil {
			failf(stderr, "%v. Try again with %s", err, again)
			return 1
		}
		if !yes {
			fmt.Fprintln(stdout, nothingChanged)
			return exitDeclined
		}
	}
	if err := b.install(again, data); err != nil {
		fail(stderr, pinFix(c, err, again))
		return 1
	}
	fmt.Fprintf(stdout, "Imported %s.\n", b.Box)
	kb := keelboxCommand()
	if b.tailnetOnly() && !liveTailnet(ctx) {
		fmt.Fprintln(stdout, "This computer is not on a tailnet. Join the box's tailnet with tailscale up")
	}
	if b.Parked != nil {
		fmt.Fprintf(stdout, "Bring it back with %s resume %s\n", kb, b.Box)
	}
	switch {
	case key == "":
		fmt.Fprintf(stdout, "No public key here. Run ssh-keygen -t ed25519 then %s keys --mine\n", kb)
	case hasSSHKey(c.Users.Agent.SSHAuthorizedKeys, key):
		fmt.Fprintf(stdout, "Run %s attach %s\n", kb, b.Box)
	default:
		fmt.Fprintf(stdout, "On the first computer run %s\n", keyRequest{Add: key}.retry(b.Box))
	}
	fmt.Fprintf(stdout, "Review %s, then %s plan %s\n", tildePath(boxConfigPath(b.Box)), kb, b.Box)
	return 0
}

func readImport(in io.Reader) (*boxFile, []byte, error) {
	b, err := readBoxFile(in)
	if err != nil {
		return nil, nil, err
	}
	data, err := b.Config.Marshal()
	return b, data, err
}

func (b *boxFile) showImport(out io.Writer) {
	c := &b.Config
	fmt.Fprintf(out, "Box %s (%s) at %s\n", b.Box, c.Target.Provider, strings.Join(b.names(), ", "))
	if b.Parked != nil {
		fmt.Fprintf(out, "Parked since %s\n", day(b.Parked.Since))
	}
	for _, key := range b.pins() {
		fmt.Fprintf(out, "  %s %s\n", key.Type, key.Fingerprint())
	}
	showAccessWarnings(out, c)
}

func (b *boxFile) checkImport(again string) error {
	if err := canImport(b.Box); err != nil {
		return err
	}
	if err := provider.FromConfig(&b.Config).CheckPins(b.names(), b.pins()); err != nil {
		return pinFix(&b.Config, err, again)
	}
	return nil
}

func pinFix(c *config.Config, err error, again string) error {
	conflict, ok := errors.AsType[*provider.PinConflict](err)
	if !ok {
		return fmt.Errorf("%w. Check the file and host keys before retrying %s", err, again)
	}
	path := knownHosts(c)
	if path == provider.DefaultKnownHosts() {
		path = tildePath(path)
	} else {
		path = shellWords([]string{path})
	}
	return fmt.Errorf("%w. Check the address and fingerprints in %s's console. Only if the local pin is stale, run ssh-keygen -R %s -f %s", err, c.Box, quoteSh(conflict.Name), path)
}

func showAccessWarnings(out io.Writer, c *config.Config) {
	if !c.Tailscale() {
		fmt.Fprintln(out, "  Tailscale is off. Applying this config allows SSH from the internet.")
	} else if c.PublicSSHMode() == config.PublicSSHOpen {
		fmt.Fprintln(out, "  Applying this config allows SSH from the internet.")
	}
	if c.AgentSudo() {
		fmt.Fprintln(out, "  The agent gets passwordless sudo.")
	}
	if !c.FirewallEnabled() {
		fmt.Fprintln(out, "  keelbox will leave the host firewall unmanaged.")
	}
}

func showLoginAccess(out io.Writer, c *config.Config, mine string) {
	fmt.Fprintf(out, "  SSH user %s, agent permissions %s\n", c.Target.SSH.User, c.AgentPermissions())
	show := func(role string, acct config.Account) {
		for _, key := range acct.SSHAuthorizedKeys {
			mark := ""
			if mine != "" && keyBlob(key) == keyBlob(mine) {
				mark = " (this computer)"
			}
			fmt.Fprintf(out, "  %s login %s%s %s\n", role, acct.Name, mark, keyLabel(key))
		}
	}
	show("Admin", c.Users.Admin)
	show("Agent", c.Users.Agent.Account)
}

func (b *boxFile) tailnetOnly() bool {
	c := &b.Config
	h := firstNonEmpty(c.Target.SSH.Host, b.Address)
	return config.TailnetAddress(h) || c.PublicSSHMode() == config.PublicSSHClosed ||
		b.Tailnet != nil && (h == "" || h == b.Tailnet.TailnetHost || h == b.Tailnet.TailnetName || c.PublicSSHMode() == config.PublicSSHAuto)
}

func canImport(box string) error {
	if _, err := os.Lstat(boxConfigPath(box)); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s already has a config here. Check it with keelbox ls", box)
	}
	if st, ok := loadUpState(&config.Config{Box: box}); ok && st.Pending != nil {
		return notSetUpYet(box)
	}
	return nil
}

// importedAddress is for SSH alone. Server changes and firewall checks
// still require the provider and its label checks.
func importedAddress(c *config.Config) (addr, bool) {
	st, ok := loadUpState(c)
	if !ok || !st.Imported || st.Via != c.Target.Provider || noServerNoted(c, c.Box) != nil {
		return addr{}, false
	}
	a := publicAddr(c, st.Address)
	if a.host == "" {
		return tailnetAddr(c)
	}
	return a, true
}

// A resume elsewhere can move the box. Keep the fallback address and
// SSH config current, carrying the pins without replacing a conflicting pin.
func updateImportedAddress(c *config.Config, ip addr) error {
	st, ok := loadUpState(c)
	if !ok || !st.Imported || st.Via != c.Target.Provider || ip.host == "" || st.Address == ip.host {
		return nil
	}
	ssh := provider.FromConfig(c)
	from := addr{st.Address, ip.port}
	if from.host == "" {
		from, _ = tailnetAddr(c)
	}
	if from.host != "" {
		pins, err := ssh.Pins(knownHostsName(from))
		if err != nil {
			return err
		}
		if len(pins) > 0 {
			if err := ssh.ImportPins([]string{knownHostsName(ip)}, pins); err != nil {
				return err
			}
		}
	}
	st.Address = ip.host
	if err := saveUpState(c.Box, st); err == nil {
		refreshExistingSSHConfig()
	}
	return nil
}

// Only the last, no-replace link registers a usable box. A retry after
// interruption can repeat the state writes and the pin check.
func (b *boxFile) install(again string, data []byte) error {
	unlock, err := lockBox(b.Box, again)
	if err != nil {
		return err
	}
	defer unlock()
	if err := canImport(b.Box); err != nil {
		return err
	}
	c := &b.Config
	state, err := encodeUpState(upState{Via: c.Target.Provider, Stage: stageReady, Address: b.Address, Imported: true, Left: b.Left})
	if err != nil {
		return err
	}
	if err := durable.WriteFile(upStatePath(b.Box), state, 0600); err != nil {
		return err
	}
	if b.Tailnet != nil {
		err = saveRecord(c, *b.Tailnet)
	} else {
		err = clearImportState(recordPath(c))
	}
	if err != nil {
		return err
	}
	if b.Parked != nil {
		err = saveParkMark(b.Box, *b.Parked)
	} else {
		err = clearImportState(parkMarkPath(b.Box))
	}
	if err != nil {
		return err
	}
	if err := clearImportState(destroyedMarkPath(b.Box)); err != nil {
		return err
	}
	if err := provider.FromConfig(c).ImportPins(b.names(), b.pins()); err != nil {
		return err
	}
	return durable.CreateFile(boxConfigPath(b.Box), data, 0600)
}

// Clear a record left by an interrupted import if this file omits it.
// The next durable write in boxes/ flushes any removal as well.
func clearImportState(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
