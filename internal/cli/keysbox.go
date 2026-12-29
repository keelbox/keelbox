package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/runlock"
	"github.com/keelbox/keelbox/internal/system"
	"go.yaml.in/yaml/v3"
)

func keysHereAsRoot(ctx context.Context, request string, out, stderr io.Writer) int {
	return serveKeyRequest(ctx, &system.Real{}, lockPath, request, out, stderr)
}

func serveKeyRequest(ctx context.Context, x system.Executor, lockFile, request string, out, stderr io.Writer) int {
	var q keyRequest
	if json.Unmarshal([]byte(request), &q) != nil || !boxNameRe.MatchString(q.Box) || q.Add != "" && (!validKeyLine(q.Add) || privateKey(q.Add) || q.Remove != "") ||
		q.AgentOnly && q.Add == "" || !plain.Safe(q.Remove) || privateKey(q.Remove) {
		failf(stderr, "invalid key request. See keelbox help keys")
		return 2
	}
	connection := os.Getenv("KEELBOX_SSH_CONNECTION")
	if connection == "" {
		connection = os.Getenv("SSH_CONNECTION")
		if connection == "" && q.Remove != "" && os.Getenv("SUDO_USER") != "" && os.Getenv(envChild) == "" {
			failf(stderr, "sudo may have dropped the SSH connection details. Try again without sudo by running %s", q.retry(q.Box))
			return 1
		}
		if connection != "" || os.Getenv("TMUX") != "" || os.Getenv("STY") != "" {
			// A public key found on the box cannot identify its SSH client.
			// An old pane may have no SSH_CONNECTION at all.
			q.localSession = true
			q.Mine = ""
		}
	}
	r, err := runKeys(ctx, x, q, lockFile, connection)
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
	return config.PublicKey(line) && plain.Safe(line) && strings.HasPrefix(keyInfo(line).Fingerprint, "SHA256:")
}

// runKeys is also used on a local box. Only root's record and config
// supply managed keys, user names and permissions.
func runKeys(ctx context.Context, x system.Executor, q keyRequest, lockFile, connection string) (keyResult, error) {
	var r keyResult
	var l *runlock.Lock
	var err error
	if q.Add == "" && q.Remove == "" {
		l, err = runlock.SharedWait(lockFile, 2*time.Second)
	} else {
		l, err = runlock.Apply(lockFile, 30*time.Second)
	}
	if err != nil {
		return r, fmt.Errorf("cannot take the apply lock on %s (%w). Wait for it to finish and run %s", q.Box, err, q.retry(q.Box))
	}
	defer l.Unlock()
	data, err := x.ReadFile(modules.ConfigPath)
	if err != nil {
		return r, fmt.Errorf("%w. Set up the box with keelbox apply %s", err, q.Box)
	}
	cfg, err := config.Parse(data, modules.ConfigPath)
	if err != nil {
		return r, fmt.Errorf("cannot read the config on %s: %w. Run keelbox self-update, then %s", q.Box, err, q.retry(q.Box))
	}
	if cfg.Box != q.Box {
		return r, fmt.Errorf("cannot confirm %s from %s. Check the destination with keelbox status %s", q.Box, modules.ConfigPath, q.Box)
	}
	e := &engine.Env{X: x, Cfg: cfg, SSHConnection: connection}
	var pending keysOnBox
	k, _, err := readKeys(x, &pending)
	if err != nil {
		return r, fmt.Errorf("%w. Inspect the file with sudo cat %s", err, unreadablePath(err))
	}
	marked, err := removedKeys(x)
	if err != nil {
		return r, err
	}
	if q.Add == "" {
		if fp, _, _ := sshConnections(ctx, e, "", nil); fp != "" {
			q.Mine = fp
		} else if connection != "" && !q.ExplicitIdentity {
			// ssh-agent may have supplied a different key from the default.
			q.Mine = ""
		}
		if q.Remove == "" {
			r.listKeys(e, k, marked, q.Mine)
			return r, nil
		}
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
			id := keyBlob(q.Add)
			for _, b := range authorizedFiles(e.AdminUser(), k.Admin) {
				text, err := r.readAuthorized(e, b, true)
				if err != nil {
					return r, fmt.Errorf("cannot check admin access. %w", err)
				}
				for line := range strings.SplitSeq(text+"\n"+b.Content, "\n") {
					if keyBlob(authorizedLine(line)) == id {
						return r, fmt.Errorf("this key already opens the admin on %s. Choose a different key with keelbox keys --mine", q.Box)
					}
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
		if (connection != "" || q.localSession) && q.Mine == "" && hasSSHKey(k.Admin, r.Removed) {
			if q.localSession {
				return r, fmt.Errorf("cannot identify the key this computer uses. In a shell outside tmux or screen, or from another computer with admin access, run %s", q.retry(q.Box))
			}
			return r, fmt.Errorf("cannot identify the key this computer uses. On your computer set target.ssh.identity_file to the path of your admin private key, then run %s", q.retry(q.Box))
		}
		// An older config can contain non-printing characters in a comment.
		if !plain.Safe(r.Removed) {
			r.Removed = strings.TrimSpace(keyBlob(r.Removed) + " " + keyInfo(r.Removed).Comment)
		}
		if !validKeyLine(r.Removed) {
			return r, fmt.Errorf("invalid managed key. Check the config and run keelbox apply %s", q.Box)
		}
		// A cut can leave a pending addition in the record alone. Even
		// if the mark already exists, the retry must clear that grant.
		r.Changed = hasSSHKey(k.Admin, r.Removed) || hasSSHKey(k.Agent, r.Removed)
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
	r.Changed, err = r.writeKeys(e, k, adding, data, marked, oldMarks != len(marked))
	if err != nil {
		if r.Changed && q.Add != "" {
			return r, fmt.Errorf("%w.%s", err, q.addWarning(q.Box))
		}
		return r, fmt.Errorf("%w. Check the files and repeat %s", err, q.retry(q.Box))
	}
	r.Managed = k
	if r.Removed != "" {
		fp := keyInfo(r.Removed).Fingerprint
		// Close connections before the agent can delay its edits, then
		// check again for logins made while those files still held the key.
		signalled := make(map[int]uint64)
		_, before, _ := sshConnections(ctx, e, fp, signalled)
		agent := e.AgentUser()
		for _, b := range authorizedFiles(agent, k.Agent) {
			edit, err := r.prepareEdit(e, b)
			fix := "Restore directory access with " + shellWords([]string{"sudo", "-u", agent.Name, "chmod", "700", agent.Home + "/.ssh"})
			if err != nil {
				fix += ". If needed, set the file aside and disable its other keys with " + shellWords([]string{"sudo", "-u", agent.Name, "mv", "-i", b.Path, b.Path + ".bak"})
			} else {
				err = edit.apply(e)
			}
			if err != nil {
				r.AgentErrors = append(r.AgentErrors, fmt.Sprintf("%v. The key may still open %s. %s. Then run keelbox keys remove %s %s", err, agent.Name, fix, q.Box, fp))
			}
		}
		_, after, unknown := sshConnections(ctx, e, fp, signalled)
		r.Notes = append(r.Notes, connectionNote(before, after, unknown))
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

// OpenSSH can skip whitespace in the blob or stop at a NUL.
const ambiguousSpace = "\v\f\r\x00"

// OpenSSH skips one options field. Only a backslash immediately before
// a double quote escapes it. Never print or execute the options.
func authorizedLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || s[0] == '#' || strings.ContainsAny(s, ambiguousSpace) {
		return ""
	}
	if config.PublicKey(keyBlob(s)) {
		return s
	}
	quoted := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i+1 < len(s) && s[i+1] == '"' {
				i++
			}
		case '"':
			quoted = !quoted
		case ' ', '\t':
			if !quoted {
				key := strings.TrimSpace(s[i:])
				if config.PublicKey(keyBlob(key)) {
					return key
				}
				return ""
			}
		}
	}
	return ""
}

// Only the first of sshd's two default files has a managed block.
func authorizedFiles(user system.User, keys []string) [2]engine.Block {
	b := modules.AuthorizedKeys(user, keys)
	return [2]engine.Block{b, {Path: b.Path + "2", Owner: b.Owner, Mode: b.Mode}}
}

func readAuthorized(e *engine.Env, b engine.Block) (string, error) {
	data, err := system.ReadData(e.FS(b.Owner), b.Path, maxAuthorizedKeys)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

func (r *keyResult) readAuthorized(e *engine.Env, b engine.Block, requireMatch bool) (string, error) {
	text, err := readAuthorized(e, b)
	if err != nil {
		if b.Owner == e.Cfg.Users.Admin.Name {
			if st, _ := e.FS(b.Owner).Stat(b.Path); st.IsSymlink {
				copyFile := shellWords([]string{"sudo", "-u", b.Owner, "sh", "-c", `tmp=$(mktemp "$0.XXXXXXXX") && cat "$0" >"$tmp" && mv -T "$tmp" "$0"`, b.Path})
				return "", fmt.Errorf("%s is a symbolic link. To replace it with a regular copy, run %s", b.Path, copyFile)
			}
		}
		return "", fmt.Errorf("cannot read %s. Inspect it with sudo -u %s ls -l %s", b.Path, b.Owner, b.Path)
	}
	bad := 0
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		if key := authorizedLine(line); key == "" || !validKeyLine(keyBlob(key)) {
			if requireMatch && strings.ContainsAny(line, ambiguousSpace) {
				return text, fmt.Errorf("cannot check a key with embedded whitespace or NUL in %s. Repair the line with sudo -u %s nano %s", b.Path, b.Owner, b.Path)
			}
			bad++
		}
	}
	if bad > 0 {
		note := fmt.Sprintf("could not parse %s in %s. Check with sudo -u %s less %s", plural(bad, "line", "lines"), b.Path, b.Owner, b.Path)
		if !slices.Contains(r.Notes, note) {
			r.Notes = append(r.Notes, note)
		}
	}
	return text, nil
}

func (r *keyResult) listKeys(e *engine.Env, k keysOnBox, marked []string, mine string) {
	r.Keys = []keyRow{}
	removed := map[string]bool{}
	for _, line := range marked {
		removed[keyBlob(line)] = true
	}
	for _, files := range [][2]engine.Block{authorizedFiles(e.AdminUser(), k.Admin), authorizedFiles(e.AgentUser(), k.Agent)} {
		for _, b := range files {
			r.listFile(e, b, removed, mine)
		}
	}
}

func (r *keyResult) listFile(e *engine.Env, b engine.Block, removed map[string]bool, mine string) {
	text, err := r.readAuthorized(e, b, false)
	if err != nil {
		r.Notes = append(r.Notes, err.Error())
	}
	before, body, after, _ := b.Split(text)
	present := map[string]bool{}
	for line := range strings.SplitSeq(body, "\n") {
		present[keyBlob(authorizedLine(line))] = true
	}
	managed := map[string]bool{}
	add := func(key string, recorded bool) {
		id := keyBlob(key)
		row := keyInfo(key)
		if !recorded && len(row.Comment) > 160 {
			row.Comment = plain.Line(row.Comment[:160]) + "..."
		}
		row.User, row.File, row.Managed, row.Mine = b.Owner, b.Path, recorded, row.Fingerprint == mine
		row.Unchecked = err != nil
		row.Missing = recorded && !row.Unchecked && !present[id]
		row.Removed = removed[id]
		r.Keys = append(r.Keys, row)
	}
	for line := range strings.SplitSeq(b.Content, "\n") {
		if line != "" {
			managed[keyBlob(line)] = true
			add(line, true)
		}
	}
	// Keep scanning after the display limit. Report every distinct
	// removed key still present, even if the file is full of duplicates.
	warned := map[string]bool{}
	n := 0
	for i, section := range []string{before, body, after} {
		for line := range strings.SplitSeq(section, "\n") {
			key := authorizedLine(line)
			if key == "" {
				continue
			}
			id := keyBlob(key)
			warn := removed[id] && !warned[id]
			if warn {
				warned[id] = true
				fp := keyInfo(key).Fingerprint
				r.Notes = append(r.Notes, fmt.Sprintf("REMOVED key %s is still in %s. Run keelbox keys remove %s %s", fp, b.Path, e.Cfg.Box, fp))
			}
			if i == 1 && managed[id] {
				continue
			}
			if n < 64 || warn {
				add(key, false)
			}
			n++
		}
	}
	if n > 64 {
		r.Notes = append(r.Notes, "showing only the first 64 other keys and any remaining removed keys in "+b.Path)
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
	if b.ID == "" {
		return text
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

type keyEdit struct {
	block         engine.Block
	before, after string
	unconfirmed   error
}

func (r *keyResult) prepareEdit(e *engine.Env, b engine.Block) (keyEdit, error) {
	cur, err := r.readAuthorized(e, b, r.Removed != "")
	// Only an ambiguous line returns the file with an error. On the
	// agent, remove exact matches before reporting that uncertainty.
	if err != nil && (cur == "" || b.Owner != e.Cfg.Users.Agent.Name) {
		return keyEdit{}, err
	}
	after := renderKeys(b, cur, r.Removed)
	if len(after) > maxAuthorizedKeys {
		return keyEdit{}, fmt.Errorf("%s would be too large", b.Path)
	}
	return keyEdit{b, cur, after, err}, nil
}

func (f keyEdit) apply(e *engine.Env) error {
	b := f.block
	if f.before != f.after {
		if err := e.FS(b.Owner).WriteFile(b.Path, []byte(f.after), b.Mode, b.Owner, ""); err != nil {
			return fmt.Errorf("cannot write %s", b.Path)
		}
	}
	if got, err := readAuthorized(e, b); err != nil || got != f.after {
		return fmt.Errorf("could not confirm %s", b.Path)
	}
	return f.unconfirmed
}

// The record precedes the blocks. On removal only the admin's files
// participate here. Agent failures must never hold up the config copy.
// The bool reports whether writes started, even if a later check failed.
func (r *keyResult) writeKeys(e *engine.Env, k keysOnBox, adding *keysOnBox, data []byte, marked []string, marksChanged bool) (bool, error) {
	copied, ok := copyKeys(data)
	if !ok {
		return false, &unreadable{modules.ConfigPath}
	}
	next, err := setKeys(data, k)
	if err != nil {
		return false, err
	}
	files := authorizedFiles(e.AdminUser(), k.Admin)
	if r.Removed == "" {
		files[1] = modules.AuthorizedKeys(e.AgentUser(), k.Agent)
	}
	var edits []keyEdit
	changed := r.Changed || marksChanged || !sameKeys(copied, k) || adding != nil && len(adding.Admin)+len(adding.Agent) > 0
	for _, b := range files {
		edit, err := r.prepareEdit(e, b)
		if err != nil {
			return false, err
		}
		changed = changed || edit.before != edit.after
		edits = append(edits, edit)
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
			return true, err
		}
	}
	if err := writeKeyRecord(e.X, k, adding); err != nil {
		return true, err
	}
	for _, edit := range edits {
		if err := edit.apply(e); err != nil {
			return true, err
		}
	}
	if err := e.X.WriteFile(modules.ConfigPath, next, 0600, "root", "root"); err != nil {
		return true, err
	}
	var rec keysRecord
	raw, err := e.X.ReadFile(KeysRecord)
	if err != nil || yaml.Unmarshal(raw, &rec) != nil || rec.Config != sha256Hex(data) || !sameKeys(rec.keysOnBox, k) {
		return true, &unreadable{KeysRecord}
	}
	copyData, err := e.X.ReadFile(modules.ConfigPath)
	if got, ok := copyKeys(copyData); err != nil || !ok || !sameKeys(got, k) {
		return true, &unreadable{modules.ConfigPath}
	}
	if got, err := removedKeys(e.X); err != nil || !slices.Equal(got, marked) {
		return true, &unreadable{removedKeysPath}
	}
	return true, nil
}
