package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"

	"github.com/keelbox/keelbox/internal/plain"
	"go.yaml.in/yaml/v3"
)

// Kept separately so an older binary rewriting KeysRecord leaves this
// list alone. Keep public lines so an interrupted remove can be retried
// by comment even after the record and both blocks have changed.
const removedKeysPath = "/etc/keelbox/removed-ssh-keys.yaml"

type keyReader interface{ ReadFile(string) ([]byte, error) }

func removedKeysError() error {
	return fmt.Errorf("%w. Restore the list of removed public keys from backup or repair the YAML list on the box with sudoedit %s", &unreadable{removedKeysPath}, removedKeysPath)
}

func removedKeys(x keyReader) ([]string, error) {
	data, err := x.ReadFile(removedKeysPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var keys []string
	if err != nil || yaml.Unmarshal(data, &keys) != nil || keys == nil {
		return nil, removedKeysError()
	}
	for _, key := range keys {
		if !validKeyLine(key) {
			return nil, removedKeysError()
		}
	}
	return keys, nil
}

func hasSSHKey(keys []string, k string) bool {
	id := keyBlob(k)
	return slices.ContainsFunc(keys, func(line string) bool { return keyBlob(line) == id })
}

func addSSHKey(keys []string, k string) []string {
	if hasSSHKey(keys, k) {
		return keys
	}
	return append(keys, k)
}

func withoutSSHKey(keys []string, k string) []string {
	id := keyBlob(k)
	return slices.DeleteFunc(keys, func(line string) bool { return keyBlob(line) == id })
}

// checkRemoved runs even with --remove-keys and before handing any config
// to an older binary. Neither flag nor rollback grants access again.
func checkRemoved(x keyReader, box string, k keysOnBox, stderr io.Writer) bool {
	removed, err := removedKeys(x)
	if err != nil {
		failf(stderr, "on %s, %v", box, err)
		return false
	}
	for _, key := range removed {
		if hasSSHKey(k.Admin, key) || hasSSHKey(k.Agent, key) {
			q := keyRequest{Add: key, AgentOnly: !hasSSHKey(k.Admin, key)}
			failf(stderr, "%s was removed from %s. Take its line out of ssh_authorized_keys or ssh_authorized_key_files and run keelbox apply %s. To give it access again, run %s", plain.Line(keyLabel(key)), box, box, q.retry(box))
			return false
		}
	}
	return true
}
