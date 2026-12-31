package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/system"
	"go.yaml.in/yaml/v3"
)

// KeysRecord is root's record of the SSH keys applies have put on the
// box, per account, and of the config copy in /etc/keelbox when it was
// written. An apply writes it, under the lock, before any step runs, once
// the check has passed: the record's keys are then all in this apply's
// config, or the user asked for the others to come off. An apply that
// stops partway, after authorized_keys changed, leaves every key it may
// have put there in the record.
const KeysRecord = "/etc/keelbox/ssh-keys.yaml"

// keysOnBox are the keys of the admin and the agent.
type keysOnBox struct {
	Admin []string `yaml:"admin"`
	Agent []string `yaml:"agent"`
}

// keysRecord is the record: the keys, and the sha256 of the config copy
// there when it was written ("" for none).
type keysRecord struct {
	keysOnBox `yaml:",inline"`
	Config    string `yaml:"config_sha256"`
	// Until the copy changes, an interrupted keys add can be finished
	// by applying the previous config. No earlier key gets this exception.
	Adding *keysOnBox `yaml:"adding,omitempty"`
}

// configKeys are the keys a config puts on the box, key files read here.
func configKeys(c *config.Config) (keysOnBox, error) {
	admin, err := c.Users.Admin.AllKeys()
	if err != nil {
		return keysOnBox{}, err
	}
	agent, err := c.Users.Agent.AllKeys()
	if err != nil {
		return keysOnBox{}, err
	}
	return keysOnBox{admin, agent}, nil
}

// unreadable is a record, or a config copy, keelbox cannot read: the
// check cannot pass on it.
type unreadable struct{ path string }

func (u *unreadable) Error() string { return u.path + " is unreadable" }

// lastKeys are the keys applies put on the box. The config copy in
// /etc/keelbox is written late in an apply, by Logbook, after Host has
// changed authorized_keys, so which of the record and the copy holds them
// depends on who wrote the copy last:
//
//   - the copy the record saw: an apply since stopped before writing its
//     own, so the record is what it may have put there, and the copy's
//     other keys are ones the user asked to come off;
//   - another copy: that apply got through, and its keys are the
//     record's, or a keelbox from before the record, run by rollback,
//     wrote it and the record is stale: the copy, either way;
//   - no record: a box set up before it, the copy.
//
// Only the copy's key lists are read, so a key keelbox no longer knows
// elsewhere in it cannot make the check pass by default. found is false
// on a box never applied.
func lastKeys(x keyReader) (keysOnBox, bool, error) {
	return readKeys(x, nil)
}

func readKeys(x keyReader, pending *keysOnBox) (k keysOnBox, found bool, err error) {
	data, rerr := x.ReadFile(KeysRecord)
	var rec keysRecord
	hasRecord := false
	switch {
	case rerr == nil:
		// keelbox always writes both lists; a record without them is
		// not one it wrote.
		var shape map[string]any
		if yaml.Unmarshal(data, &rec) != nil || yaml.Unmarshal(data, &shape) != nil || shape["admin"] == nil && shape["agent"] == nil {
			return keysOnBox{}, true, &unreadable{KeysRecord}
		}
		hasRecord = true
	case !errors.Is(rerr, fs.ErrNotExist):
		return keysOnBox{}, true, &unreadable{KeysRecord}
	}
	data, rerr = x.ReadFile(modules.ConfigPath)
	switch {
	case errors.Is(rerr, fs.ErrNotExist):
		return rec.keysOnBox, hasRecord, nil
	case rerr != nil:
		return keysOnBox{}, true, &unreadable{modules.ConfigPath}
	case hasRecord && rec.Config == sha256Hex(data):
		if pending != nil && rec.Adding != nil {
			*pending = *rec.Adding
		}
		return rec.keysOnBox, true, nil
	}
	c, ok := copyKeys(data)
	if !ok {
		return keysOnBox{}, true, &unreadable{modules.ConfigPath}
	}
	return c, true, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// copyHash is the sha256 of the config copy, "" when there is none.
func copyHash(x interface {
	ReadFile(string) ([]byte, error)
}) (string, error) {
	data, err := x.ReadFile(modules.ConfigPath)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return sha256Hex(data), nil
}

// copyKeys are the key lists of the config an apply left in /etc/keelbox.
func copyKeys(data []byte) (keysOnBox, bool) {
	var last struct {
		Users struct {
			Admin struct {
				Keys []string `yaml:"ssh_authorized_keys"`
			} `yaml:"admin"`
			Agent struct {
				Keys []string `yaml:"ssh_authorized_keys"`
			} `yaml:"agent"`
		} `yaml:"users"`
	}
	if yaml.Unmarshal(data, &last) != nil {
		return keysOnBox{}, false
	}
	return keysOnBox{last.Users.Admin.Keys, last.Users.Agent.Keys}, true
}

// recordKeys writes the record: this apply's keys, and the copy there now.
func recordKeys(e *engine.Env) error {
	now, err := configKeys(e.Cfg)
	if err != nil {
		return err
	}
	return writeRecord(e.X, now)
}

type keyWriter interface {
	ReadFile(string) ([]byte, error)
	WriteFile(string, []byte, fs.FileMode, string, string) error
	MkdirAll(string, fs.FileMode, string, string) error
}

func writeRecord(x keyWriter, k keysOnBox) error {
	return writeKeyRecord(x, k, nil)
}

func writeKeyRecord(x keyWriter, k keysOnBox, adding *keysOnBox) error {
	if k.Admin == nil {
		k.Admin = []string{}
	}
	if k.Agent == nil {
		k.Agent = []string{}
	}
	sum, err := copyHash(x)
	if err != nil {
		return err
	}
	data, err := yaml.Marshal(keysRecord{k, sum, adding})
	if err != nil {
		return err
	}
	if err := x.MkdirAll("/etc/keelbox", 0o755, "root", "root"); err != nil {
		return err
	}
	return x.WriteFile(KeysRecord, append([]byte("# Managed by keelbox: the SSH keys applies put on this box.\n"), data...), 0o600, "root", "root")
}

// An accountKey identifies one public key in one account's config.
type accountKey struct {
	account, key string
}

// keysGate stops an apply, before any change, that would take SSH keys off
// the box that its last apply put there, unless --remove-keys says so. The
// keys from ssh_authorized_key_files are read where keelbox runs, so the
// same config applied from a second computer would otherwise replace the
// first computer's key with its own and lock the first one out. The keys
// applies put there come from root's record (KeysRecord), or on a box set
// up before it, from the config the last apply left in /etc/keelbox; the
// agent's own authorized_keys does not count.
func keysGate(e *engine.Env, removeKeys bool, stderr io.Writer) bool {
	now, err := configKeys(e.Cfg)
	if err != nil {
		failf(stderr, "%v. Check the public key files and run keelbox apply %s", err, e.Cfg.Box)
		return false
	}
	if removeKeys {
		return checkRemoved(e.X, e.Cfg.Box, now, stderr)
	}
	gone, err := keysTakenOff(e, &now, stderr)
	if err != nil {
		path := unreadablePath(err)
		if path == KeysRecord {
			// Without the record, the check reads the config copy, as on a
			// box set up before it.
			failf(stderr, "%v, so keelbox cannot tell which SSH keys applies put on %s. Nothing has changed. See what it holds: sudo cat %s. To check against the config the last apply left instead: sudo rm %s, then: keelbox apply %s\n", err, e.Cfg.Box, path, path, e.Cfg.Box)
		} else {
			failf(stderr, "%v, so keelbox cannot tell which SSH keys applies put on %s. Nothing has changed. See what it holds: sudo cat %s. If this config lists every key the box should have: keelbox apply %s --remove-keys\n", err, e.Cfg.Box, path, e.Cfg.Box)
		}
		return false
	}
	// Include any grants recovered from an interrupted add. A subsequent
	// remove may have marked one before it could replace the record.
	if !checkRemoved(e.X, e.Cfg.Box, now, stderr) {
		return false
	}
	if len(gone) == 0 {
		return true
	}
	box := e.Cfg.Box
	n := distinctKeys(gone)
	one := n == 1
	failf(stderr, "this apply would take %s off %s that an apply put there. Nothing has changed.\n", plural(n, "SSH key", "SSH keys"), box)
	for _, k := range gone {
		fmt.Fprintf(stderr, "  %s: %s\n", k.account, keyLabel(k.key))
	}
	them := "it"
	if !one {
		them = "them"
	}
	fmt.Fprintln(stderr, "\nA key comes off when it was taken out of the config or ssh_authorized_key_files names a different key on this computer.")
	fmt.Fprintln(stderr, "For a computer you no longer use, remove its key from both accounts with the matching command below.")
	seen := map[string]bool{}
	for _, k := range gone {
		fp := keyInfo(k.key).Fingerprint
		if !seen[fp] {
			fmt.Fprintf(stderr, "  keelbox keys remove %s %s\n", box, fp)
			seen[fp] = true
		}
	}
	fmt.Fprintf(stderr, "To keep %s, add each line under the account's ssh_authorized_keys in the box's config on this computer:\n\n", them)
	fmt.Fprint(stderr, keepKeysYAML(gone))
	fmt.Fprintf(stderr, "\nThen: keelbox apply %s\n", box)
	return false
}

// keysTakenOff compares the keys applies put on the box with this
// apply's, for the admin and the agent. A box never applied takes nothing
// off; a record keelbox cannot read is an error.
func keysTakenOff(e *engine.Env, now *keysOnBox, stderr io.Writer) ([]accountKey, error) {
	var pending keysOnBox
	last, found, err := readKeys(e.X, &pending)
	if err != nil || !found {
		return nil, err
	}
	gone := takenOff(last, *now)
	if len(gone) == 0 {
		return nil, nil
	}
	for _, k := range gone {
		list := pending.Admin
		if k.account == "users.agent" {
			list = pending.Agent
		}
		if !hasSSHKey(list, k.key) {
			return gone, nil
		}
	}
	// An add was cut between the record and the config copy. Finish
	// only that addition, including when applying the old copy locally.
	for _, k := range gone {
		acct, keys := &e.Cfg.Users.Admin, &now.Admin
		if k.account == "users.agent" {
			acct, keys = &e.Cfg.Users.Agent.Account, &now.Agent
		}
		notef(stderr, "recovering an interrupted keys add on %s for %s with %s", e.Cfg.Box, k.account, keyLabel(k.key))
		acct.SSHAuthorizedKeys = append(acct.SSHAuthorizedKeys, k.key)
		*keys = append(*keys, k.key)
	}
	return nil, nil
}

// takenOff are the keys in last that now lacks, per account.
func takenOff(last, now keysOnBox) []accountKey {
	var gone []accountKey
	for _, a := range []struct {
		name      string
		was, will []string
	}{
		{"users.admin", last.Admin, now.Admin},
		{"users.agent", last.Agent, now.Agent},
	} {
		keep := map[string]bool{}
		for _, k := range a.will {
			keep[keyBlob(k)] = true
		}
		for _, k := range a.was {
			if !keep[keyBlob(k)] {
				gone = append(gone, accountKey{a.name, k})
			}
		}
	}
	return gone
}

// unreadablePath is the file an unreadable error names.
func unreadablePath(err error) string {
	var u *unreadable
	if errors.As(err, &u) {
		return u.path
	}
	return KeysRecord
}

// distinctKeys counts the keys in gone, a key on both accounts once.
func distinctKeys(gone []accountKey) int {
	seen := map[string]bool{}
	for _, k := range gone {
		seen[keyBlob(k.key)] = true
	}
	return len(seen)
}

// keyBlob is a key's type and data, without its comment: the same key with
// another comment is the same key.
func keyBlob(line string) string {
	f := strings.Fields(line)
	if len(f) < 2 {
		return line
	}
	return f[0] + " " + f[1]
}

// keyLabel is a key as ssh-keygen -l shows it: type, fingerprint, comment.
func keyLabel(line string) string {
	k := keyInfo(line)
	return strings.TrimSpace(k.Type + " " + k.Fingerprint + " " + k.Comment)
}

// keepKeysYAML is a list item per key, under the account it is for.
func keepKeysYAML(gone []accountKey) string {
	var b strings.Builder
	for _, acct := range []string{"users.admin", "users.agent"} {
		var keys []string
		for _, k := range gone {
			if k.account == acct {
				keys = append(keys, k.key)
			}
		}
		if len(keys) == 0 {
			continue
		}
		fmt.Fprintf(&b, "  under %s.ssh_authorized_keys:\n", acct)
		for _, k := range keys {
			fmt.Fprintf(&b, "    - %q\n", k)
		}
	}
	return b.String()
}

// applyKeepingKeys runs apply under the lock with root's record of the
// keys written first. The check runs again here, under the lock: another
// apply may have recorded a key since the first look. Once it passes, the
// record's keys are all in this config, or the user asked for the others
// to come off, so the record is this config's keys: an apply that stops
// partway leaves every key it may have put on the box in it.
func applyKeepingKeys(e *engine.Env, removeKeys bool, stderr io.Writer, apply func() int) int {
	if err := applyBoxSettings(e); err != nil {
		fail(stderr, err)
		return 1
	}
	if !keysGate(e, removeKeys, stderr) {
		return 1
	}
	if err := recordKeys(e); err != nil {
		failf(stderr, "recording the SSH keys before the apply: %v. Nothing has changed. Check that root can write %s (sudo ls -ld /etc/keelbox), then: keelbox apply %s\n", err, KeysRecord, e.Cfg.Box)
		return 1
	}
	return apply()
}

// RollbackConfig is the config rollback applies when the SSH keys of the
// one the apply before left are not the keys on the box.
const RollbackConfig = "/var/lib/keelbox/stage/rollback.yaml"

// rollbackConfig is the config rollback has the older keelbox apply: the
// one the apply before left in /etc/keelbox, with its SSH keys those
// applies put on the box (lastKeys), written to RollbackConfig when they
// differ. That copy lacks a key a later apply added and then failed before
// copying its config, which is when rollback is most often run, and it
// still holds a key a later apply took off; rollback leaves the keys as
// they are and says so. Keys change with an apply. --remove-keys applies
// the config as it is, keys and all. The record is then the keys handed
// over, with the copy there now, so an older keelbox's apply that fails
// too leaves the record standing, and one that gets through, writing its
// own copy, is read from that copy. A record or copy keelbox cannot read
// stops rollback unless --remove-keys.
func rollbackConfig(ctx context.Context, x system.Executor, cfg *config.Config, removeKeys bool, stderr io.Writer) (string, bool) {
	box := cfg.Box
	// Check the incoming config too, under the same lock as the copy.
	incoming, err := configKeys(cfg)
	if err != nil {
		failf(stderr, "%v. Check the public key files and run keelbox rollback %s", err, box)
		return "", false
	}
	if !checkRemoved(x, box, incoming, stderr) {
		return "", false
	}
	last, found, err := lastKeys(x)
	if err != nil && !removeKeys {
		failf(stderr, "%v, so keelbox cannot tell which SSH keys applies put on %s. Nothing has changed. See what it holds: sudo cat %s. To roll back to the config applied before, keys as it lists them: keelbox rollback %s --remove-keys\n", err, box, unreadablePath(err), box)
		return "", false
	}
	data, rerr := x.ReadFile(modules.ConfigPath)
	if rerr != nil {
		failf(stderr, "rollback: %v. Nothing has changed. keelbox rollback needs the config an apply left there; run keelbox apply %s instead\n", rerr, box)
		return "", false
	}
	copied, ok := copyKeys(data)
	if !checkRemoved(x, box, copied, stderr) || !removeKeys && !checkRemoved(x, box, last, stderr) {
		return "", false
	}
	if !ok && !removeKeys {
		failf(stderr, "%s is unreadable, so keelbox cannot tell which SSH keys applies put on %s. Nothing has changed. See what it holds: sudo cat %s. To roll back to the config applied before as it is: keelbox rollback %s --remove-keys\n", modules.ConfigPath, box, modules.ConfigPath, box)
		return "", false
	}
	if err := checkRollbackNetwork(ctx, x, data, cfg); err != nil {
		fail(stderr, err)
		return "", false
	}
	if !ok { // --remove-keys, so the config as it is
		if marks, err := removedKeys(x); err != nil || len(marks) != 0 {
			failf(stderr, "cannot check %s for removed SSH keys. %s", modules.ConfigPath, modules.RepairAppliedConfig(box))
			return "", false
		}
		if rmErr := x.Remove(KeysRecord); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			failf(stderr, "rollback: %v. Nothing has changed. Check that root can remove %s, then: keelbox rollback %s --remove-keys\n", rmErr, KeysRecord, box)
			return "", false
		}
		return modules.ConfigPath, true
	}
	path, handed := modules.ConfigPath, copied
	if found && err == nil && !removeKeys {
		kept, dropped := takenOff(last, copied), takenOff(copied, last)
		if len(kept)+len(dropped) > 0 {
			merged, merr := setKeys(data, last)
			if merr != nil {
				failf(stderr, "rollback: setting the SSH keys on %s in the config applied before: %v. Nothing has changed. To roll back to its keys as they are: keelbox rollback %s --remove-keys\n", box, merr, box)
				return "", false
			}
			if werr := x.WriteFile(RollbackConfig, merged, 0o600, "root", "root"); werr != nil {
				failf(stderr, "rollback: %v. Nothing has changed. Check that root can write %s, then: keelbox rollback %s\n", werr, RollbackConfig, box)
				return "", false
			}
			path, handed = RollbackConfig, last
			notef(stderr, "rollback leaves the SSH keys on %s as applies put them, not as the config applied before lists them:", box)
			for _, k := range kept {
				fmt.Fprintf(stderr, "  keeps %s: %s\n", k.account, keyLabel(k.key))
			}
			for _, k := range dropped {
				fmt.Fprintf(stderr, "  leaves off %s: %s\n", k.account, keyLabel(k.key))
			}
		}
	}
	if werr := writeRecord(x, handed); werr != nil {
		failf(stderr, "rollback: recording the SSH keys: %v. Nothing has changed. Check that root can write %s, then: keelbox rollback %s\n", werr, KeysRecord, box)
		return "", false
	}
	return path, true
}

// setKeys sets a config's ssh_authorized_keys to k, account by account,
// and leaves the rest of it as it is.
func setKeys(data []byte, k keysOnBox) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("not a YAML mapping")
	}
	users, err := yamlMapping(doc.Content[0], "users")
	if err != nil {
		return nil, err
	}
	for _, a := range []struct {
		name string
		keys []string
	}{{"admin", k.Admin}, {"agent", k.Agent}} {
		acct, err := yamlMapping(users, a.name)
		if err != nil {
			return nil, err
		}
		// Older doctors compare bytes. Match Config.Marshal's field
		// order, omitempty and quoting without changing other settings.
		const field = "ssh_authorized_keys"
		name, list := yamlPair(acct, field)
		if list != nil && list.Kind != yaml.SequenceNode && list.Tag != "!!null" {
			return nil, errors.New(field + " is not a list")
		}
		if len(a.keys) == 0 {
			if name != nil {
				i := slices.Index(acct.Content, name)
				acct.Content = slices.Delete(acct.Content, i, i+2)
			}
			continue
		}
		if list == nil {
			i := 0
			if len(acct.Content) > 0 && acct.Content[0].Value == "name" {
				i = 2
			}
			list = &yaml.Node{}
			acct.Content = slices.Insert(acct.Content, i, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: field}, list)
		}
		if err := list.Encode(a.keys); err != nil {
			return nil, err
		}
	}
	return yaml.Marshal(&doc)
}

func yamlMapping(m *yaml.Node, key string) (*yaml.Node, error) {
	_, v := yamlPair(m, key)
	if v == nil {
		v = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, v)
	} else if v.Tag == "!!null" { // "admin:" with nothing after it
		v.Kind, v.Tag, v.Value = yaml.MappingNode, "!!map", ""
	} else if v.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s is not a mapping", key)
	}
	return v, nil
}
