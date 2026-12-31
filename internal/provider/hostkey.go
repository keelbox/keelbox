package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/runlock"
	"github.com/keelbox/keelbox/internal/system"
)

// HostKey is one public host key, as a known_hosts or .pub line carries it.
type HostKey struct {
	Type string // ssh-ed25519
	Blob string // base64 key blob
}

// Fingerprint is OpenSSH's SHA256 fingerprint ("SHA256:..."), as
// ssh-keygen -l and the first-connection prompt print it.
func (k HostKey) Fingerprint() string {
	raw, err := base64.StdEncoding.DecodeString(k.Blob)
	if err != nil {
		return "invalid key"
	}
	sum := sha256.Sum256(raw)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// ParseHostKeys reads key lines in known_hosts, ssh-keyscan or .pub form,
// skipping comments and anything that is not a key.
func ParseHostKeys(text string) []HostKey {
	var out []HostKey
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		// .pub lines start with the type; known_hosts and keyscan lines
		// start with the host.
		if !isKeyType(f[0]) {
			f = f[1:]
		}
		if len(f) >= 2 && isKeyType(f[0]) {
			out = append(out, HostKey{Type: f[0], Blob: f[1]})
		}
	}
	return out
}

func isKeyType(s string) bool {
	return strings.HasPrefix(s, "ssh-") || strings.HasPrefix(s, "ecdsa-sha2-") || strings.HasPrefix(s, "sk-")
}

// OpenSSH skips one options field. Only a backslash immediately before
// a double quote escapes it. Never print or execute the options.
func AuthorizedLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || s[0] == '#' || strings.ContainsAny(s, "\v\f\r\x00") {
		return ""
	}
	if isAuthorizedKey(s) {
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
				if isAuthorizedKey(key) {
					return key
				}
				return ""
			}
		}
	}
	return ""
}

func isAuthorizedKey(s string) bool {
	fields := strings.Fields(s)
	return len(fields) >= 2 && isKeyType(fields[0]) && !strings.ContainsAny(fields[0], `=",`)
}

// knownHostsName is how known_hosts names a host: bare on port 22,
// [host]:port otherwise.
func knownHostsName(host string, port int) string {
	if port == 0 || port == 22 {
		return host
	}
	return "[" + host + "]:" + strconv.Itoa(port)
}

// pinName is the name this target's host keys are pinned under.
func (s *SSH) pinName() string {
	if s.HostKeyAlias != "" {
		return s.HostKeyAlias
	}
	return knownHostsName(s.Host, s.Port)
}

// IsKnown reports whether known_hosts already pins the host.
func (s *SSH) IsKnown() bool {
	err := exec.Command("ssh-keygen", "-F", s.pinName(), "-f", s.knownHosts()).Run()
	return err == nil
}

// Pin replaces whatever known_hosts holds for the host with keys.
func (s *SSH) Pin(keys []HostKey) error {
	kh := s.knownHosts()
	if err := os.MkdirAll(filepath.Dir(kh), 0o700); err != nil {
		return err
	}
	return replacePins(kh, s.pinName(), keys)
}

// ForgetHost removes a host's pinned keys, for an address being reused by a
// new server.
func ForgetHost(knownHosts, host string) {
	_ = replacePins(knownHosts, host, nil)
}

// Different boxes share this file. Lock a sibling because ssh-keygen -R
// replaces the file itself. Hold the lock through the append.
func replacePins(kh, name string, keys []HostKey) error {
	lock, err := runlock.Own(kh+".lock", 10*time.Second)
	if err != nil {
		return fmt.Errorf("lock %s: %w", kh, err)
	}
	defer lock.Unlock()
	_ = exec.Command("ssh-keygen", "-R", name, "-f", kh).Run()
	_ = os.Remove(kh + ".old")
	if len(keys) == 0 {
		return nil
	}
	f, err := os.OpenFile(kh, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if _, err := fmt.Fprintf(f, "%s %s %s\n", name, k.Type, k.Blob); err != nil {
			f.Close()
			return err
		}
	}
	return f.Close()
}

// ErrHostKeyUnconfirmed means the user did not accept an unknown host key.
var ErrHostKeyUnconfirmed = errors.New("host key not confirmed")

// HostKeyError is a host whose keys TrustHost did not pin: it does not
// offer the fingerprint asked for (Want), or there was no fingerprint to go
// by and no terminal to confirm one on. The message names the config key;
// a command that has no config yet (keelbox up) words its own from the
// fields.
type HostKeyError struct {
	Host    string
	Want    string // the fingerprint asked for; empty when there was none
	Offered []HostKey
	msg     string
}

func (e *HostKeyError) Error() string { return e.msg }

// Fingerprints lists the keys the host offered, "fingerprint (type)" each:
// the fingerprint first, so what is copied is what target.ssh.host_key and
// --host-key accept.
func (e *HostKeyError) Fingerprints() string { return fingerprints(e.Offered) }

// TrustHost makes sure the host key is pinned before the first connection.
// A key already in known_hosts is trusted (ssh then refuses a changed one).
// Otherwise the offered keys are fetched and pinned only if one matches
// target.ssh.host_key, or, where a terminal could ask (ConfirmKeys), the
// user's own known_hosts already trusts it, the host is a machine of the
// user's own on their tailnet, or the user confirms the fingerprint. With
// none of these, keelbox refuses: it never trusts a key silently.
//
// The keys are fetched the way the user's ssh reaches the host: with
// ssh-keyscan where ssh connects straight to it (at the tailnet address
// checked, for a tailnet peer), and through ssh itself where the ssh
// config sends it through a jump host or a command. A Host alias for
// another address, or a HostKeyAlias, is refused: keelbox pins keys under
// the address it was given, and ssh would look them up under another.
func (s *SSH) TrustHost(ctx context.Context) error {
	if s.IsKnown() {
		return nil
	}
	if s.HostKeyAlias != "" {
		return fmt.Errorf("no host key is pinned for %s at %s", s.HostKeyAlias, knownHostsName(s.Host, s.Port))
	}
	r := RouteTo(ctx, s.User, s.Host, s.Port)
	if !strings.EqualFold(r.Host, s.Host) || r.Alias != "" {
		return &RouteError{Host: s.Host, To: r.Host, Alias: r.Alias}
	}
	var offered []HostKey
	peer := ""
	if r.Direct(s.Host, s.Port) {
		target := s.Host
		if s.ConfirmKeys != nil && s.HostKey == "" {
			if name, addr, ok := tailnetPeer(ctx, r); ok {
				peer, target = name, addr
			}
		}
		keys, err := keyscan(ctx, target, s.Port)
		if err != nil {
			return fmt.Errorf("ssh-keyscan %s: %w", s.Host, err)
		}
		offered = keys
	} else {
		keys, err := sshKeyFetch(ctx, s)
		if err != nil {
			return err
		}
		offered = keys
	}
	if len(offered) > 0 {
		s.Connected(ctx)
	}
	keys, err := s.choose(ctx, r, peer, offered)
	if err != nil {
		return err
	}
	return s.Pin(keys)
}

// keyscan fetches the keys a host offers with ssh-keyscan. Tests replace
// it.
var keyscan = func(ctx context.Context, host string, port int) ([]HostKey, error) {
	out, err := system.ParsedCommand(ctx, "ssh-keyscan", "-T", "10", "-p", strconv.Itoa(firstPort(port)), host).Output()
	if err != nil {
		return nil, err
	}
	return ParseHostKeys(string(out)), nil
}

// RouteError is a host the user's ssh config names as an alias for
// another address, or gives a HostKeyAlias.
type RouteError struct {
	Host, To, Alias string
}

func (e *RouteError) Error() string {
	if e.Alias != "" {
		return fmt.Sprintf("your ssh config gives %s a HostKeyAlias (%s), which keelbox does not use: it pins host keys under the address it is given. Remove the HostKeyAlias for %s, or give keelbox another name for the server", e.Host, e.Alias, e.Host)
	}
	return fmt.Sprintf("%s is a Host in your ssh config for %s, and keelbox pins host keys under the address it is given. Give it the address instead: keelbox up --host %s, or target.ssh.host: %s in the box's config. A ProxyJump for that address still applies", e.Host, e.To, e.To, e.To)
}

// choose decides which offered keys to pin: the one matching the configured
// fingerprint; or, where a terminal could ask, those something the user
// already trusts vouches for (their known_hosts, or peer: the tailnet
// machine the keys were fetched from), or else the ones the user confirms.
func (s *SSH) choose(ctx context.Context, r Route, peer string, offered []HostKey) ([]HostKey, error) {
	if len(offered) == 0 {
		return nil, fmt.Errorf("%s offered no SSH host keys", s.Host)
	}
	if s.HostKey != "" {
		for _, k := range offered {
			if k.Fingerprint() == s.HostKey {
				return []HostKey{k}, nil
			}
		}
		return nil, &HostKeyError{Host: s.Host, Want: s.HostKey, Offered: offered,
			msg: fmt.Sprintf("%s does not offer the pinned host key %s; it offers %s. Refusing to connect. If the server was reinstalled, check the new key in the provider's console and set target.ssh.host_key to it", s.Host, s.HostKey, fingerprints(offered))}
	}
	if s.ConfirmKeys == nil {
		return nil, &HostKeyError{Host: s.Host, Offered: offered,
			msg: fmt.Sprintf("%s is not in %s and no terminal is attached to confirm its host key; set target.ssh.host_key to one of: %s", s.Host, s.knownHosts(), fingerprints(offered))}
	}
	if keys := knownToUser(ctx, r, offered); len(keys) > 0 {
		s.vouched(keys, "the key your ssh already trusts for "+s.Host)
		return keys, nil
	}
	if peer != "" {
		keys := Preferred(offered)
		s.vouched(keys, peer+" is a machine of yours on your tailnet, which Tailscale authenticates")
		return keys, nil
	}
	keys := Preferred(offered)
	if !s.ConfirmKeys(s.Host, keys) {
		return nil, ErrHostKeyUnconfirmed
	}
	return keys, nil
}

func (s *SSH) vouched(keys []HostKey, why string) {
	if s.Vouched != nil {
		s.Vouched(s.Host, keys, why)
	}
}

// Preferred is the one key to show and pin of those a host offers: its
// ed25519 key, which ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub
// prints on the host and ssh prefers; all of them when it has none.
func Preferred(offered []HostKey) []HostKey {
	for _, k := range offered {
		if k.Type == "ssh-ed25519" {
			return []HostKey{k}
		}
	}
	return offered
}

func fingerprints(keys []HostKey) string {
	var fs []string
	for _, k := range keys {
		fs = append(fs, k.Fingerprint()+" ("+k.Type+")")
	}
	return strings.Join(fs, ", ")
}

// RotateHostKeys replaces the box's host keys with fresh ones generated on
// the box and pins the new public keys, read over the current trusted
// connection. Used after a first connection made with a key injected
// through cloud-init, whose private half the provider's metadata service
// still serves.
func (s *SSH) RotateHostKeys(ctx context.Context) error {
	const script = `set -e
sudo -n rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub
sudo -n ssh-keygen -A >/dev/null
if systemctl is-active --quiet ssh.service; then sudo -n systemctl reload ssh.service; fi
cat /etc/ssh/ssh_host_*_key.pub`
	out, err := s.Output(ctx, script)
	if err != nil {
		return fmt.Errorf("rotate host keys: %w", err)
	}
	keys := ParseHostKeys(out)
	if len(keys) == 0 {
		return errors.New("rotate host keys: the box returned no public keys")
	}
	return s.Pin(keys)
}

// GenerateHostKey makes an ed25519 host key pair with ssh-keygen, for a
// server that will receive it through cloud-init. Returns the OpenSSH
// private key and the public key line.
func GenerateHostKey(ctx context.Context, comment string) (private, public string, err error) {
	dir, err := os.MkdirTemp("", "keelbox-hostkey-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "key")
	if out, err := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", comment, "-f", path).CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("ssh-keygen: %w: %s", err, strings.TrimSpace(string(out)))
	}
	priv, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	pub, err := os.ReadFile(path + ".pub")
	if err != nil {
		return "", "", err
	}
	return string(priv), string(pub), nil
}

// CopyPins pins the keys already trusted for another name of the same
// machine (its public address, say) under this target's host name (its
// tailnet name, or a tunnel's port), replacing what that name had: a box
// recreated under the same name keeps its tailnet name but not its keys.
// Connecting then succeeds only if the machine behind the new name presents
// one of the keys keelbox already trusts, so nothing new is trusted. With
// nothing pinned for the other name, this name's pins stay as they are and
// TrustHost asks as for any new host.
func (s *SSH) CopyPins(from string, fromPort int) error {
	return s.CopyPinsFrom(knownHostsName(from, fromPort))
}

// CopyPinsFrom is CopyPins from a name in known_hosts, such as another
// target's HostKeyAlias.
func (s *SSH) CopyPinsFrom(name string) error {
	if name == s.pinName() {
		return nil
	}
	keys, _ := s.Pins(name)
	if len(keys) == 0 {
		return nil
	}
	return s.Pin(keys)
}

// Pins reads a name the same way as CopyPinsFrom, including hashed names.
// An unreadable file must not look like an address with no pins on import.
func (s *SSH) Pins(name string) ([]HostKey, error) {
	kh := s.knownHosts()
	if _, err := os.Stat(kh); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	out, err := system.ParsedCommand(context.Background(), "ssh-keygen", "-F", name, "-f", kh).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("read SSH host keys for %s: %w", name, err)
	}
	// The first field is always the host, even if its name starts "ssh-".
	var keys []HostKey
	for line := range strings.SplitSeq(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if len(f) < 3 || !isKeyType(f[1]) {
			return nil, fmt.Errorf("unrecognised SSH host key entry for %s", name)
		}
		keys = append(keys, HostKey{Type: f[1], Blob: f[2]})
	}
	return keys, nil
}

// ImportPins adds keys for all the box's addresses in one replacement.
// Hold the same lock as Pin from the conflict check through publication.
// Unlike CopyPins this must never replace an existing trust decision.
func (s *SSH) ImportPins(names []string, keys []HostKey) error {
	kh := s.knownHosts()
	lock, err := runlock.Own(kh+".lock", 10*time.Second)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	add, err := s.newPins(names, keys)
	if err != nil || len(add) == 0 {
		return err
	}
	old, err := os.ReadFile(kh)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(old) > 0 && old[len(old)-1] != '\n' {
		old = append(old, '\n')
	}
	return durable.WriteFile(kh, append(old, add...), 0600)
}

// CheckPins reports conflicts before asking the user or writing state.
// ImportPins repeats this under the known_hosts lock.
func (s *SSH) CheckPins(names []string, keys []HostKey) error {
	_, err := s.newPins(names, keys)
	return err
}

// PinConflict names the exact known_hosts entry that prevented a transfer.
type PinConflict struct {
	Name         string
	pinned, keys []HostKey
}

func (e *PinConflict) Error() string {
	return fmt.Sprintf("host key conflict for %s. Pinned here %s. Box keys %s", e.Name, fingerprints(e.pinned), fingerprints(e.keys))
}

func (s *SSH) newPins(names []string, keys []HostKey) ([]byte, error) {
	var add bytes.Buffer
	for _, name := range names {
		pinned, err := s.Pins(name)
		if err != nil {
			return nil, err
		}
		if len(pinned) > 0 {
			if !SamePins(pinned, keys) {
				return nil, &PinConflict{name, pinned, keys}
			}
			continue
		}
		for _, k := range keys {
			fmt.Fprintf(&add, "%s %s %s\n", name, k.Type, k.Blob)
		}
	}
	return add.Bytes(), nil
}

// SamePins compares host keys independently of their order. b must be unique.
func SamePins(a, b []HostKey) bool {
	old := make(map[HostKey]bool)
	for _, k := range a {
		old[k] = true
	}
	for _, k := range b {
		if !old[k] {
			return false
		}
		delete(old, k)
	}
	return len(old) == 0
}
