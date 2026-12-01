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
	keys, err := box("nas.local").choose(ctx, Route{Host: "nas.local", Port: 22, KnownHosts: []string{kh}}, "", offered)
	if err != nil || len(keys) != 1 || keys[0] != ed || asked != nil || !strings.Contains(why, "your ssh already trusts") {
		t.Errorf("known to the user's ssh: %v %v asked %v why %q", keys, err, asked, why)
	}
	keys, _ = box("other.local").choose(ctx, Route{Host: "other.local", Port: 22, KnownHosts: []string{kh}}, "", offered)
	if len(asked) != 1 || asked[0].Fingerprint() != fp || len(keys) != 1 || why != "" {
		t.Errorf("another host: asked %v, pinned %v, why %q", asked, keys, why)
	}

	// A tailnet peer the caller found vouches, and is named.
	keys, err = box("anvil").choose(ctx, Route{Host: "anvil", Port: 22}, "anvil.tail1.ts.net", offered)
	if err != nil || len(keys) != 1 || keys[0] != ed || asked != nil || !strings.Contains(why, "anvil.tail1.ts.net is a machine of yours on your tailnet") {
		t.Errorf("tailnet peer: %v %v asked %v why %q", keys, err, asked, why)
	}
	// No terminal: nothing vouches, as before.
	s := box("anvil")
	s.ConfirmKeys = nil
	if _, err := s.choose(ctx, Route{Host: "anvil", Port: 22}, "anvil.tail1.ts.net", offered); err == nil || why != "" {
		t.Errorf("no terminal: %v, why %q", err, why)
	}
}

// A tailnet address vouches only for a peer owned by this machine's own
// Tailscale user, with Tailscale routing the tailnet here, and a name only
// when every address it resolves to is that one peer's.
func TestTailnetPeer(t *testing.T) {
	ctx := context.Background()
	status := func(tun bool) string {
		return `{"BackendState": "Running", "TUN": ` + map[bool]string{true: "true", false: "false"}[tun] + `, "Self": {"UserID": 7, "TailscaleIPs": ["100.64.0.1"]}, "Peer": {
		"a": {"HostName": "anvil", "DNSName": "anvil.tail1.ts.net.", "TailscaleIPs": ["100.91.103.49", "fd7a:115c:a1e0::1"], "UserID": 7},
		"b": {"HostName": "guest", "DNSName": "guest.other.ts.net.", "TailscaleIPs": ["100.64.0.9"], "UserID": 99},
		"c": {"HostName": "ci", "DNSName": "ci.tail1.ts.net.", "TailscaleIPs": ["100.64.0.10"], "UserID": 12},
		"d": {"HostName": "runner", "DNSName": "runner.tail1.ts.net.", "TailscaleIPs": ["100.64.0.11"], "UserID": 7, "Tags": ["tag:ci"]}}}`
	}
	names := map[string][]string{"anvil": {"100.91.103.49", "fd7a:115c:a1e0::1"}, "split": {"100.91.103.49", "192.0.2.4"}, "guest": {"100.64.0.9"}}
	onTailnet(t, status(true), names)
	for host, want := range map[string]string{"anvil": "100.91.103.49", "100.91.103.49": "100.91.103.49", "split": "", "guest": "", "100.64.0.10": "", "100.64.0.11": "", "192.0.2.4": "", "unknown": ""} {
		name, addr, ok := tailnetPeer(ctx, Route{Host: host, Port: 22})
		if ok != (want != "") || addr != want || (ok && name != "anvil.tail1.ts.net") {
			t.Errorf("%s: %q %q %v, want %q", host, name, addr, ok, want)
		}
	}
	if _, _, ok := tailnetPeer(ctx, Route{Host: "anvil", Port: 22, Proxied: true}); ok {
		t.Error("through a jump host, the tailnet vouched for a connection it does not carry")
	}
	// On a tagged machine every tagged peer has the same user: none counts.
	onTailnet(t, `{"BackendState": "Running", "TUN": true, "Self": {"UserID": 2147455555, "Tags": ["tag:ci"]}, "Peer": {"a": {"DNSName": "x.tail1.ts.net.", "TailscaleIPs": ["100.91.103.49"], "UserID": 2147455555, "Tags": ["tag:srv"]}}}`, nil)
	if _, _, ok := tailnetPeer(ctx, Route{Host: "100.91.103.49", Port: 22}); ok {
		t.Error("a tagged peer vouched on a tagged machine")
	}
	onTailnet(t, status(false), names)
	if _, _, ok := tailnetPeer(ctx, Route{Host: "100.91.103.49", Port: 22}); ok {
		t.Error("userspace networking (no TUN) vouched: 100.x leaves by the default route")
	}
	onTailnet(t, `{"BackendState": "Stopped", "TUN": true, "Self": {"UserID": 7}, "Peer": {"a": {"TailscaleIPs": ["100.91.103.49"], "UserID": 7}}}`, nil)
	if _, _, ok := tailnetPeer(ctx, Route{Host: "100.91.103.49", Port: 22}); ok {
		t.Error("a stopped tailnet vouched")
	}
}

// TrustHost fetches with ssh-keyscan on a direct route (at the checked
// tailnet address for a peer) and through ssh on a jump host's, and
// refuses a Host alias or a HostKeyAlias.
func TestTrustHostRoutes(t *testing.T) {
	ctx := context.Background()
	pub, _ := genKey(t)
	keys := ParseHostKeys(pub)
	var scanned, fetched string
	oldScan, oldFetch, oldRoute := keyscan, sshKeyFetch, sshRoute
	t.Cleanup(func() { keyscan, sshKeyFetch, sshRoute = oldScan, oldFetch, oldRoute })
	keyscan = func(_ context.Context, host string, _ int) ([]HostKey, error) { scanned = host; return keys, nil }
	sshKeyFetch = func(_ context.Context, s *SSH) ([]HostKey, error) { fetched = s.Host; return keys, nil }
	route := map[string]Route{}
	sshRoute = func(_ context.Context, _, host string, _ int) (Route, error) { return route[host], nil }
	onTailnet(t, `{"BackendState": "Running", "TUN": true, "Self": {"UserID": 7}, "Peer": {"a": {"DNSName": "anvil.tail1.ts.net.", "TailscaleIPs": ["100.91.103.49"], "UserID": 7}}}`, map[string][]string{"anvil": {"100.91.103.49"}})
	trust := func(host string) (*SSH, error) {
		scanned, fetched = "", ""
		s := &SSH{Host: host, Port: 22, KnownHosts: filepath.Join(t.TempDir(), "kh"), ConfirmKeys: func(string, []HostKey) bool { return true }}
		return s, s.TrustHost(ctx)
	}

	route["nas"] = Route{Host: "nas", Port: 22}
	if s, err := trust("nas"); err != nil || scanned != "nas" || fetched != "" || !s.IsKnown() {
		t.Errorf("direct: %v scanned %q fetched %q", err, scanned, fetched)
	}
	route["anvil"] = Route{Host: "anvil", Port: 22}
	if _, err := trust("anvil"); err != nil || scanned != "100.91.103.49" {
		t.Errorf("tailnet peer: %v scanned %q, want the checked address", err, scanned)
	}
	route["10.123.45.83"] = Route{Host: "10.123.45.83", Port: 22, Proxied: true}
	if s, err := trust("10.123.45.83"); err != nil || scanned != "" || fetched != "10.123.45.83" || !s.IsKnown() {
		t.Errorf("jump host: %v scanned %q fetched %q", err, scanned, fetched)
	}
	var re *RouteError
	route["box"] = Route{Host: "10.0.0.5", Port: 22}
	if s, err := trust("box"); !errors.As(err, &re) || s.IsKnown() || !strings.Contains(err.Error(), "keelbox up --host 10.0.0.5") {
		t.Errorf("alias: %v", err)
	}
	// ssh -G lowers a name's case: the same name, not an alias.
	route["MyBox.example.com"] = Route{Host: "mybox.example.com", Port: 22}
	if _, err := trust("MyBox.example.com"); err != nil || scanned != "MyBox.example.com" {
		t.Errorf("a name with capitals: %v scanned %q", err, scanned)
	}
	route["kbx"] = Route{Host: "kbx", Port: 22, Alias: "other"}
	if _, err := trust("kbx"); !errors.As(err, &re) || !strings.Contains(err.Error(), "HostKeyAlias") {
		t.Errorf("HostKeyAlias: %v", err)
	}
}

// A key the user's known_hosts holds for the host on another port, or
// marks @revoked anywhere, does not vouch.
func TestKnownToUserPortsAndRevoked(t *testing.T) {
	ctx := context.Background()
	pub, _ := genKey(t)
	k := ParseHostKeys(pub)[0]
	line := strings.TrimSpace(pub)
	dir := t.TempDir()
	user, global := filepath.Join(dir, "user"), filepath.Join(dir, "global")
	_ = os.WriteFile(user, []byte("[nas]:2222 "+line+"\nlab "+line+"\n"), 0o600)
	if got := knownToUser(ctx, Route{Host: "nas", Port: 2222, KnownHosts: []string{user}}, []HostKey{k}); len(got) != 1 {
		t.Errorf("port 2222: %v", got)
	}
	if got := knownToUser(ctx, Route{Host: "nas", Port: 22, KnownHosts: []string{user}}, []HostKey{k}); len(got) != 0 {
		t.Errorf("port 22 vouched by the port 2222 entry: %v", got)
	}
	_ = os.WriteFile(global, []byte("@revoked lab "+line+"\n"), 0o600)
	if got := knownToUser(ctx, Route{Host: "lab", Port: 22, KnownHosts: []string{global, user}}, []HostKey{k}); len(got) != 0 {
		t.Errorf("a revoked key vouched: %v", got)
	}
}
