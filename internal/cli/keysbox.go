package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/runlock"
	"github.com/keelbox/keelbox/internal/system"
	"go.yaml.in/yaml/v3"
)

func keysHereAsRoot(ctx context.Context, request string, out, stderr io.Writer) int {
	var q keyRequest
	if json.Unmarshal([]byte(request), &q) != nil || !boxNameRe.MatchString(q.Box) || q.Add != "" && (!validKeyLine(q.Add) || q.Remove != "") {
		failf(stderr, "invalid key request. See keelbox help keys")
		return 2
	}
	r, err := runKeys(ctx, &system.Real{}, q, lockPath, os.Getenv("KEELBOX_SSH_CONNECTION"))
	if err != nil {
		fail(stderr, err)
		return 1
	}
	if err := json.NewEncoder(out).Encode(r); err != nil {
		return 1
	}
	return 0
}

func validKeyLine(line string) bool {
	return config.PublicKey(line) && plain.Safe(line) && !privateKey(line) && strings.HasPrefix(keyInfo(line).Fingerprint, "SHA256:")
}

// runKeys is also used on a local box. Only root's record and config
// supply managed keys, user names and permissions.
func runKeys(ctx context.Context, x system.Executor, q keyRequest, lockFile, connection string) (keyResult, error) {
	var r keyResult
	l, err := runlock.Apply(lockFile, 0)
	if err != nil {
		return r, fmt.Errorf("cannot take the apply lock on %s (%w). Wait for it to finish and run %s", q.Box, err, q.retry(q.Box))
	}
	defer l.Unlock()
	data, err := x.ReadFile(modules.ConfigPath)
	if err != nil {
		return r, fmt.Errorf("%w. Set up the box with keelbox apply %s", err, q.Box)
	}
	cfg, err := config.Parse(data, modules.ConfigPath)
	if err != nil || cfg.Box != q.Box {
		return r, fmt.Errorf("cannot confirm %s from %s. Check the destination with keelbox status %s", q.Box, modules.ConfigPath, q.Box)
	}
	e := &engine.Env{X: x, Cfg: cfg, SSHConnection: connection}
	var pending keysOnBox
	k, _, err := readKeys(x, &pending)
	if err != nil {
		return r, fmt.Errorf("%w. Inspect the file with sudo cat %s", err, unreadablePath(err))
	}
	if q.Add == "" {
		if fp, _, _ := sshConnections(ctx, e, ""); fp != "" {
			q.Mine = fp
		}
		if q.Remove == "" {
			r.listKeys(e, k, q.Mine)
			return r, nil
		}
	}
	marked, err := removedKeys(x)
	if err != nil {
		return r, fmt.Errorf("%w. Inspect it with sudo cat %s", err, removedKeysPath)
	}
	var adding *keysOnBox
	oldMarks := len(marked)
	if q.Add != "" {
		if q.AgentOnly {
			if cfg.AgentSudo() {
				return r, fmt.Errorf("the agent has sudo on %s. Set users.agent.permissions to auto and run keelbox apply %s", q.Box, q.Box)
			}
			// A key supplied with the machine can also open the admin
			// outside the managed block. Do not promise agent-only access.
			b := modules.AuthorizedKeys(e.AdminUser(), k.Admin)
			text, err := readAuthorized(e, b)
			if err != nil {
				return r, fmt.Errorf("cannot check admin access. Inspect the file with sudo -u %s ls -l %s", b.Owner, b.Path)
			}
			id := keyBlob(q.Add)
			for line := range strings.SplitSeq(text+"\n"+b.Content, "\n") {
				if keyBlob(authorizedLine(line)) == id {
					return r, fmt.Errorf("this key already opens the admin on %s. Choose a different key with keelbox keys --mine", q.Box)
				}
			}
		}
		adding = &pending
		if !q.AgentOnly && !hasSSHKey(k.Admin, q.Add) {
			k.Admin = append(k.Admin, q.Add)
			adding.Admin = addSSHKey(adding.Admin, q.Add)
		}
		if !hasSSHKey(k.Agent, q.Add) {
			k.Agent = append(k.Agent, q.Add)
			adding.Agent = addSSHKey(adding.Agent, q.Add)
		}
		marked = withoutSSHKey(marked, q.Add)
	} else {
		r.Removed, err = selectKey(k, marked, q)
		if err != nil {
			return r, err
		}
		if connection != "" && q.Mine == "" && hasSSHKey(k.Admin, r.Removed) {
			return r, fmt.Errorf("cannot identify the key this computer uses. From a computer with a known admin key run %s", q.retry(q.Box))
		}
		if !validKeyLine(r.Removed) {
			return r, fmt.Errorf("invalid managed key. Check the config and run keelbox apply %s", q.Box)
		}
		k.Admin = withoutSSHKey(k.Admin, r.Removed)
		k.Agent = withoutSSHKey(k.Agent, r.Removed)
		marked = addSSHKey(marked, r.Removed)
	}
	if len(k.Admin) == 0 {
		return r, fmt.Errorf("that is the last admin key on %s. First add another computer with keelbox keys add %s laptop.pub", q.Box, q.Box)
	}
	// A cut after marking a removal must not let a later add put it back.
	for _, key := range marked {
		if hasSSHKey(k.Admin, key) || hasSSHKey(k.Agent, key) {
			return r, fmt.Errorf("finish the interrupted removal first with keelbox keys remove %s %s", q.Box, keyInfo(key).Fingerprint)
		}
	}
	r.Changed, err = writeKeys(e, k, adding, data, marked, oldMarks != len(marked), r.Removed)
	if err != nil {
		return r, fmt.Errorf("%w. Check the files and repeat %s", err, q.retry(q.Box))
	}
	r.Managed = k
	if r.Removed != "" {
		r.Notes = append(r.Notes, endSSHConnections(ctx, e, keyInfo(r.Removed).Fingerprint))
	}
	return r, nil
}

// Match by identity once, even when a key has different comments on
// admin and agent. Only a previously managed key can be selected.
func selectKey(k keysOnBox, marked []string, q keyRequest) (string, error) {
	var matches []string
	find := func(lines []string) {
		for _, line := range lines {
			row := keyInfo(line)
			if row.Comment == q.Remove || row.short() == q.Remove || row.Fingerprint == q.Remove {
				matches = addSSHKey(matches, line)
			}
		}
	}
	find(k.Admin)
	find(k.Agent)
	if len(matches) == 0 {
		find(marked) // lost reply or interrupted removal
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no matching managed key. List them with keelbox keys %s", q.Box)
	case 1:
		key := matches[0]
		if keyInfo(key).Fingerprint == q.Mine {
			return "", fmt.Errorf("this computer uses that key. From another computer with admin access run keelbox keys remove %s %s", q.Box, q.Mine)
		}
		return key, nil
	default:
		var labels []string
		for _, key := range matches {
			labels = append(labels, plain.Line(keyLabel(key)))
		}
		return "", fmt.Errorf("more than one key matches. Choose a fingerprint from\n  %s\nList the keys with keelbox keys %s", strings.Join(labels, "\n  "), q.Box)
	}
}

const maxAuthorizedKeys = 256 << 10

// Skip a single options field, including quoted commands with spaces.
// Never interpret, print or execute the options.
var keyOptions = regexp.MustCompile(`^(?:[^" \t]|"(?:[^"\\]|\\.)*")+[ \t]+`)

func authorizedLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || s[0] == '#' {
		return ""
	}
	for range 2 {
		f := strings.Fields(s)
		if len(f) >= 2 && config.PublicKey(f[0]+" "+f[1]) {
			return s
		}
		s = strings.TrimPrefix(s, keyOptions.FindString(s))
	}
	return ""
}

func readAuthorized(e *engine.Env, b engine.Block) (string, error) {
	data, err := system.ReadData(e.FS(b.Owner), b.Path, maxAuthorizedKeys)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

func (r *keyResult) listKeys(e *engine.Env, k keysOnBox, mine string) {
	r.Keys = []keyRow{}
	for _, b := range []engine.Block{modules.AuthorizedKeys(e.AdminUser(), k.Admin), modules.AuthorizedKeys(e.AgentUser(), k.Agent)} {
		add := func(line string, managed bool) {
			row := keyInfo(line)
			if !managed && len(row.Comment) > 160 {
				row.Comment = plain.Line(row.Comment[:160]) + "..."
			}
			row.User, row.Managed, row.Mine = b.Owner, managed, row.Fingerprint == mine
			r.Keys = append(r.Keys, row)
		}
		for line := range strings.SplitSeq(b.Content, "\n") {
			if line != "" {
				add(line, true)
			}
		}
		text, err := readAuthorized(e, b)
		if err != nil {
			r.Notes = append(r.Notes, "could not check other keys in "+b.Path+". Inspect it with sudo -u "+b.Owner+" ls -l "+b.Path)
			continue
		}
		before, _, after, _ := b.Split(text)
		n := 0
		for line := range strings.SplitSeq(before+after, "\n") {
			key := authorizedLine(line)
			if key == "" || privateKey(key) {
				continue
			}
			if n == 64 {
				r.Notes = append(r.Notes, "showing only the first 64 other keys in "+b.Path)
				break
			}
			add(key, false)
			n++
		}
	}
}

// Keep every unrelated line, including an extra key someone put inside
// the block. It never enters root's record. On removal also drop copies
// of that exact key outside the block, e.g. the image's first admin key.
func renderKeys(b engine.Block, text, remove string) string {
	if remove != "" {
		var kept strings.Builder
		id := keyBlob(remove)
		for line := range strings.SplitAfterSeq(text, "\n") {
			if keyBlob(authorizedLine(line)) != id {
				kept.WriteString(line)
			}
		}
		text = kept.String()
	}
	_, body, _, _ := b.Split(text)
	known := map[string]bool{}
	for line := range strings.SplitSeq(b.Content, "\n") {
		known[keyBlob(line)] = true
	}
	var bodyText strings.Builder
	bodyText.WriteString(b.Content)
	for line := range strings.SplitSeq(body, "\n") {
		if line != "" && !known[keyBlob(line)] {
			bodyText.WriteByte('\n')
			bodyText.WriteString(line)
		}
	}
	b.Content = bodyText.String()
	return b.Render(text)
}

func sameKeys(a, b keysOnBox) bool {
	return slices.Equal(a.Admin, b.Admin) && slices.Equal(a.Agent, b.Agent)
}

// As in apply, the durable record precedes either block and the config
// copy comes last. A retry must also repair a block missed after a cut.
func writeKeys(e *engine.Env, k keysOnBox, adding *keysOnBox, data []byte, marked []string, marksChanged bool, remove string) (bool, error) {
	copied, ok := copyKeys(data)
	if !ok {
		return false, &unreadable{modules.ConfigPath}
	}
	next, err := setKeys(data, k)
	if err != nil {
		return false, err
	}
	type edit struct {
		block         engine.Block
		before, after string
	}
	var files []edit
	changed := marksChanged || !sameKeys(copied, k) || adding != nil && len(adding.Admin)+len(adding.Agent) > 0
	for _, b := range []engine.Block{modules.AuthorizedKeys(e.AdminUser(), k.Admin), modules.AuthorizedKeys(e.AgentUser(), k.Agent)} {
		cur, err := readAuthorized(e, b)
		if err != nil {
			return false, fmt.Errorf("cannot read %s", b.Path)
		}
		after := renderKeys(b, cur, remove)
		if len(after) > maxAuthorizedKeys {
			return false, fmt.Errorf("%s would be too large", b.Path)
		}
		changed = changed || after != cur
		files = append(files, edit{b, cur, after})
	}
	if !changed {
		return false, nil
	}
	if marksChanged {
		raw, err := yaml.Marshal(marked)
		if err != nil {
			return false, err
		}
		if err := e.X.WriteFile(removedKeysPath, append([]byte("# Managed by keelbox. Removed SSH keys.\n"), raw...), 0600, "root", "root"); err != nil {
			return false, err
		}
	}
	if err := writeKeyRecord(e.X, k, adding); err != nil {
		return false, err
	}
	for _, f := range files {
		if f.before != f.after {
			b := f.block
			if err := e.FS(b.Owner).WriteFile(b.Path, []byte(f.after), b.Mode, b.Owner, ""); err != nil {
				return false, fmt.Errorf("cannot write %s", b.Path)
			}
		}
	}
	if err := e.X.WriteFile(modules.ConfigPath, next, 0600, "root", "root"); err != nil {
		return false, err
	}
	for _, f := range files {
		if got, err := readAuthorized(e, f.block); err != nil || got != f.after {
			return false, fmt.Errorf("could not confirm %s", f.block.Path)
		}
	}
	var rec keysRecord
	raw, err := e.X.ReadFile(KeysRecord)
	if err != nil || yaml.Unmarshal(raw, &rec) != nil || rec.Config != sha256Hex(data) || !sameKeys(rec.keysOnBox, k) {
		return false, &unreadable{KeysRecord}
	}
	copyData, err := e.X.ReadFile(modules.ConfigPath)
	if got, ok := copyKeys(copyData); err != nil || !ok || !sameKeys(got, k) {
		return false, &unreadable{modules.ConfigPath}
	}
	if got, err := removedKeys(e.X); err != nil || !slices.Equal(got, marked) {
		return false, &unreadable{removedKeysPath}
	}
	return true, nil
}
