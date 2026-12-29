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
	b, err := readBoxFile(in)
	if err != nil {
		failf(stderr, "%v. On the first computer check the name with keelbox ls", err)
		return 2
	}
	c := &b.Config
	fmt.Fprintf(stdout, "Box %s (%s) at %s\n", b.Box, c.Target.Provider, strings.Join(b.names(), ", "))
	if b.Parked != nil {
		fmt.Fprintf(stdout, "Parked since %s\n", day(b.Parked.Since))
	}
	for _, key := range b.pins() {
		fmt.Fprintf(stdout, "  %s %s\n", key.Type, key.Fingerprint())
	}
	if err := canImport(b.Box); err != nil {
		fail(stderr, err)
		return 1
	}
	if err := provider.FromConfig(c).CheckPins(b.names(), b.pins()); err != nil {
		failf(stderr, "%v. Verify the host on the first computer with keelbox doctor %s", err, b.Box)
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
	if err := b.install(again); err != nil {
		failf(stderr, "%v. Check the file and host keys before retrying %s", err, again)
		return 1
	}
	fmt.Fprintf(stdout, "Imported %s.\n", b.Box)
	if b.tailnetOnly() && !liveTailnet(ctx) {
		fmt.Fprintln(stdout, "This computer is not on a tailnet. Join the box's tailnet with tailscale up")
	}
	if b.Parked != nil {
		fmt.Fprintf(stdout, "Bring it back with keelbox resume %s\n", b.Box)
	}
	key := myKey("")
	switch {
	case key == "":
		fmt.Fprintln(stdout, "No public key here. Run ssh-keygen -t ed25519 then keelbox keys --mine")
	case hasSSHKey(c.Users.Agent.SSHAuthorizedKeys, key):
		fmt.Fprintf(stdout, "Run keelbox attach %s\n", b.Box)
	default:
		fmt.Fprintf(stdout, "On the first computer run %s\n", keyRequest{Add: key}.retry(b.Box))
	}
	return 0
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

// Only the last, no-replace link registers a usable box. A retry after
// interruption can repeat the state writes and the pin check.
func (b *boxFile) install(again string) error {
	unlock, err := lockBox(b.Box, again)
	if err != nil {
		return err
	}
	defer unlock()
	if err := canImport(b.Box); err != nil {
		return err
	}
	c := &b.Config
	// ApplyDefaults supplies the local default on load. Do not pin
	// even that choice of credential in the imported YAML.
	c.Target.Hetzner.Credential = ""
	data, err := c.Marshal()
	if err != nil {
		return err
	}
	state, err := encodeUpState(upState{Via: c.Target.Provider, Stage: stageReady, Address: b.Address, Imported: true})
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
