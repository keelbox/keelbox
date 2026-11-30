package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// noTailnet makes this machine one with no tailscale.
func noTailnet(t *testing.T) {
	t.Helper()
	old := tailnetStatus
	tailnetStatus = func(context.Context) []byte { return nil }
	t.Cleanup(func() { tailnetStatus = old })
}

// onTailnet makes this machine one on a tailnet with these peers.
func onTailnet(t *testing.T, status string, names map[string][]string) {
	t.Helper()
	oldS, oldL := tailnetStatus, lookupHost
	tailnetStatus = func(context.Context) []byte { return []byte(status) }
	lookupHost = func(_ context.Context, h string) ([]string, error) {
		if a, ok := names[h]; ok {
			return a, nil
		}
		return nil, errors.New("no such host")
	}
	t.Cleanup(func() { tailnetStatus, lookupHost = oldS, oldL })
}

func TestParseRoute(t *testing.T) {
	r := parseRoute("user ubuntu\nhostname 10.123.45.83\nport 22\nproxyjump foundry\nuserknownhostsfile ~/.ssh/known_hosts ~/.ssh/known_hosts2\nglobalknownhostsfile /etc/ssh/ssh_known_hosts /etc/ssh/ssh_known_hosts2\nhostkeyalias none\n")
	if r.Host != "10.123.45.83" || r.Port != 22 || !r.Proxied || r.Alias != "" || len(r.KnownHosts) != 4 || strings.HasPrefix(r.KnownHosts[0], "~") {
		t.Errorf("%+v", r)
	}
	if r.Direct("10.123.45.83", 22) {
		t.Error("a route through a jump host is direct")
	}
	plain := parseRoute("hostname box\nport 22\nproxycommand none\nuserknownhostsfile /dev/null\n")
	if !plain.Direct("box", 0) || plain.Direct("box", 2222) || plain.Direct("other", 22) || len(plain.KnownHosts) != 0 {
		t.Errorf("%+v", plain)
	}
}

// Where a terminal could ask, a key the user's own ssh already trusts for
// the host, or a host that is a machine on the user's tailnet, is pinned
// without asking; anything else is asked about, and only the ed25519 key
// is shown and pinned.
func TestChooseVouchedKeys(t *testing.T) {
	ctx := context.Background()
	pub, fp := genKey(t)
	ed := ParseHostKeys(pub)[0]
	rsa := HostKey{Type: "ssh-rsa", Blob: "AAAAB3NzaC1yc2EAAAADAQABAAAAgQC7"}
	offered := []HostKey{rsa, ed}
	var asked []HostKey
	var why string
	box := func(host string) *SSH {
		asked, why = nil, ""
		return &SSH{Host: host, Port: 22,
			ConfirmKeys: func(_ string, keys []HostKey) bool { asked = keys; return true },
			Vouched:     func(_ string, _ []HostKey, w string) { why = w }}
	}

	noTailnet(t)
	kh := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(kh, []byte("nas.local "+strings.TrimSpace(pub)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keys, err := box("nas.local").choose(ctx, Route{Host: "nas.local", Port: 22, KnownHosts: []string{kh}}, offered)
	if err != nil || len(keys) != 1 || keys[0] != ed || asked != nil || !strings.Contains(why, "your ssh already trusts") {
		t.Errorf("known to the user's ssh: %v %v asked %v why %q", keys, err, asked, why)
	}
	keys, _ = box("other.local").choose(ctx, Route{Host: "other.local", Port: 22, KnownHosts: []string{kh}}, offered)
	if len(asked) != 1 || asked[0].Fingerprint() != fp || len(keys) != 1 || why != "" {
		t.Errorf("another host: asked %v, pinned %v, why %q", asked, keys, why)
	}

	status := `{"BackendState": "Running", "Peer": {
		"a": {"HostName": "anvil", "DNSName": "anvil.tail1.ts.net.", "TailscaleIPs": ["100.91.103.49", "fd7a:115c:a1e0::1"]},
		"b": {"HostName": "guest", "DNSName": "guest.other.ts.net.", "TailscaleIPs": ["100.64.0.9"], "ShareeNode": true}}}`
	onTailnet(t, status, map[string][]string{"anvil": {"100.91.103.49"}, "split": {"100.91.103.49", "192.0.2.4"}, "guest": {"100.64.0.9"}})
	for host, vouched := range map[string]bool{"anvil": true, "100.91.103.49": true, "split": false, "guest": false, "192.0.2.4": false} {
		keys, err := box(host).choose(ctx, Route{Host: host, Port: 22}, offered)
		if err != nil || len(keys) != 1 || keys[0] != ed || (why != "") != vouched || (asked == nil) != vouched {
			t.Errorf("%s: %v %v asked %v why %q", host, keys, err, asked, why)
		}
		if vouched && !strings.Contains(why, "anvil.tail1.ts.net is a machine on your tailnet") {
			t.Errorf("%s: why %q", host, why)
		}
	}
	if box("anvil").choose(ctx, Route{Host: "anvil", Port: 22, Proxied: true}, offered); asked == nil {
		t.Error("through a jump host, the tailnet vouched for a connection it does not carry")
	}
	onTailnet(t, `{"BackendState": "Stopped", "Peer": {"a": {"TailscaleIPs": ["100.91.103.49"]}}}`, nil)
	if box("100.91.103.49").choose(ctx, Route{Host: "100.91.103.49", Port: 22}, offered); asked == nil {
		t.Error("a stopped tailnet vouched")
	}

	// No terminal: nothing vouches, as before.
	onTailnet(t, status, map[string][]string{"anvil": {"100.91.103.49"}})
	s := box("anvil")
	s.ConfirmKeys = nil
	if _, err := s.choose(ctx, Route{Host: "anvil", Port: 22}, offered); err == nil || why != "" {
		t.Errorf("no terminal: %v, why %q", err, why)
	}
}
