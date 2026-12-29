package pairing

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/keelbox/keelbox/internal/cpace"
)

const testCode = "K7Q2M9"

func TestCode(t *testing.T) {
	if len(alphabet) != 32 {
		t.Fatal(len(alphabet))
	}
	for _, c := range alphabet {
		if strings.Count(alphabet, string(c)) != 1 {
			t.Fatal("duplicate")
		}
	}
	for in, want := range map[string]string{"k7q-2m9": testCode, "K7Q2m9": testCode, "ioL-lO1": "101101", "abcd": "", "ab-cdef": "", "abc--def": "", "abcdefg": "", "ABC12!": "", "ABC12U": "", "\x1b12345": ""} {
		if got, ok := Parse(in); got != want || ok != (want != "") {
			t.Errorf("parse %q", in)
		}
	}
	for range 100 {
		code := newCode()
		if got, ok := Parse(code); !ok || code != got {
			t.Fatal("bad generated code")
		}
	}
}

func TestDiscoverAndWhois(t *testing.T) {
	dir := t.TempDir()
	// Always exit zero, even for unexpected commands. No fallback to a
	// system binary or the Tailscale app.
	script := `#!/bin/sh
case "$*" in
 "status --json") echo "$STATUS" ;;
 "whois --json 100.64.0.2:4000"|"whois --json 100.64.0.1:4000"|"whois --json 192.0.2.1:4000") printf %s "$WHO" ;;
 *) echo '{}' ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	const status = `{"BackendState":"Running","TUN":true,"Self":{"UserID":42,"TailscaleIPs":["fd7a:115c:a1e0::1","100.64.0.1"]},"Peer":{
 "a":{"Online":true,"UserID":42,"TailscaleIPs":["100.64.0.2","100.64.0.3"]},
 "b":{"Online":true,"UserID":42,"TailscaleIPs":["100.64.0.2"]},
 "c":{"Online":true,"UserID":8,"TailscaleIPs":["100.64.0.4"]},
 "d":{"Online":true,"UserID":42,"Tags":["tag:x"],"TailscaleIPs":["100.64.0.5"]},
 "e":{"Online":true,"UserID":42,"ShareeNode":true,"TailscaleIPs":["100.64.0.6"]},
 "f":{"Online":true,"UserID":42,"TailscaleIPs":["127.0.0.1"]},
 "g":{"Online":false,"UserID":42,"TailscaleIPs":["100.64.0.7"]},
 "h":{"Online":true,"UserID":42,"TailscaleIPs":["100.64.0.1"]}}}`
	t.Setenv("STATUS", status)
	n := Discover(t.Context())
	if n == nil || n.self.String() != "100.64.0.1" || !slices.Equal(n.peers, []netip.Addr{netip.MustParseAddr("100.64.0.2")}) {
		t.Fatalf("network %+v", n)
	}
	for old, sub := range map[string]string{"Running": "Starting", `"TUN":true`: `"TUN":false`, "100.64.0.1": "0.0.0.0", `"UserID":42`: `"UserID":0`, `"Self":{`: `"Self":{"Tags":["tag:t"],`} {
		t.Setenv("STATUS", strings.Replace(status, old, sub, 1))
		if Discover(t.Context()) != nil {
			t.Errorf("accepted %s", sub)
		}
	}
	const good = `{"Node":{"Name":"maya-air.tail.ts.net.","User":42},"UserProfile":{"ID":42}}`
	addr := net.TCPAddrFromAddrPort(netip.MustParseAddrPort("100.64.0.2:4000"))
	t.Setenv("WHO", good)
	if got := n.whois(t.Context(), addr); got != "maya-air" {
		t.Fatal(got)
	}
	// The stand-in returns a valid identity for these too. The address
	// check must reject them even if whois would vouch for them.
	for _, source := range []string{"100.64.0.1:4000", "192.0.2.1:4000"} {
		if n.whois(t.Context(), net.TCPAddrFromAddrPort(netip.MustParseAddrPort(source))) != "" {
			t.Errorf("accepted source %s", source)
		}
	}
	for _, bad := range []string{
		"invalid",
		strings.Replace(good, `"User":42`, `"User":99`, 1),
		strings.Replace(good, `"ID":42`, `"ID":99`, 1),
		strings.Replace(good, `"Name":`, `"Sharer":8,"Name":`, 1),
		strings.Replace(good, `"Name":`, `"Tags":["tag:x"],"Name":`, 1),
		strings.Replace(good, "maya", `\u001b`, 1),
		strings.Replace(good, "maya", strings.Repeat("a", 64), 1),
	} {
		t.Setenv("WHO", bad)
		if n.whois(t.Context(), addr) != "" {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestTailnetSockets(t *testing.T) {
	listen, dial := listenTCP, dialTCP
	t.Cleanup(func() { listenTCP, dialTCP = listen, dial })
	n := &Network{self: netip.MustParseAddr("100.64.0.1")}
	var bound, source, dest string
	listenTCP = func(network, addr string) (net.Listener, error) {
		bound = network + " " + addr
		return nil, net.ErrClosed
	}
	dialTCP = func(d *net.Dialer, _ context.Context, network, addr string) (net.Conn, error) {
		if d.LocalAddr != nil {
			source = d.LocalAddr.String()
		}
		dest = network + " " + addr
		return nil, net.ErrClosed
	}
	_, _, _ = n.Invite(t.Context(), nil, nil)
	_, _ = n.dial(t.Context(), netip.MustParseAddr("100.64.0.2"))
	if bound != "tcp4 100.64.0.1:42763" || source != "100.64.0.1:0" || dest != "tcp4 100.64.0.2:42763" {
		t.Fatal(bound, source, dest)
	}
}

func TestChannelConfig(t *testing.T) {
	for _, server := range []bool{true, false} {
		cfg, err := channelConfig(server)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.MinVersion != tls.VersionTLS13 || cfg.MaxVersion != tls.VersionTLS13 || !cfg.SessionTicketsDisabled {
			t.Fatalf("server=%v TLS range %x-%x, tickets disabled=%v", server, cfg.MinVersion, cfg.MaxVersion, cfg.SessionTicketsDisabled)
		}
	}
}

type addressed struct {
	net.Conn
	local, remote *net.TCPAddr
}

func (c addressed) LocalAddr() net.Addr  { return c.local }
func (c addressed) RemoteAddr() net.Addr { return c.remote }

func tcpPipe() (addressed, addressed) {
	client, server := net.Pipe()
	a := &net.TCPAddr{IP: net.IPv4(100, 64, 0, 1), Port: 4000}
	b := &net.TCPAddr{IP: net.IPv4(100, 64, 0, 2), Port: 42763}
	return addressed{client, a, b}, addressed{server, b, a}
}

func TestChannelAddresses(t *testing.T) {
	for _, change := range []string{"neither", "joiner", "inviter"} {
		t.Run(change, func(t *testing.T) {
			client, server := tcpPipe()
			defer server.Close()
			ci, err := channelID(client, false)
			if err != nil || string(ci) != "keelbox-pair-v1\x64\x40\x00\x01\x64\x40\x00\x02" {
				t.Fatalf("channel ID %x: %v", ci, err)
			}
			other := &net.TCPAddr{IP: net.IPv4(100, 64, 0, 3)}
			switch change {
			case "joiner":
				server.remote = other
			case "inviter":
				server.local = other
			}
			done := make(chan error, 1)
			go func() { done <- try(t.Context(), client, testCode) }()
			_, spent, err := authenticate(t.Context(), server, true, testCode)
			clientErr := <-done
			if !spent || (err == nil) != (change == "neither") || (clientErr == nil) != (change == "neither") {
				t.Fatal(spent, err, clientErr)
			}
		})
	}
}

// A queue of independent pipes stands in for the fixed TCP port.
type pipes struct {
	queue chan net.Conn
	done  chan struct{}
	once  sync.Once
	left  []int
}

func (l *pipes) Accept() (net.Conn, error) {
	select {
	case c := <-l.queue:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *pipes) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipes) Addr() net.Addr { return nil }
func (l *pipes) connect() net.Conn {
	client, server := tcpPipe()
	l.queue <- server
	return client
}

func startInvite(t *testing.T, ctx context.Context, who func(context.Context, net.Addr) string) (*pipes, <-chan error) {
	t.Helper()
	l := &pipes{queue: make(chan net.Conn, 5), done: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		c, name, err := accept(ctx, l, who, testCode, func(name string, left int) {
			if name != "maya" {
				t.Errorf("unexpected device %q", name)
			}
			l.left = append(l.left, left)
		})
		if err == nil {
			raw := c.(*tls.Conn)
			if name != "maya" || raw.ConnectionState().Version != tls.VersionTLS13 || len(raw.ConnectionState().PeerCertificates) != 1 {
				err = errors.New("missing TLS 1.3 peer")
			}
			raw.NetConn().Close()
		}
		done <- err
	}()
	return l, done
}
func owner(context.Context, net.Addr) string { return "maya" }
func try(ctx context.Context, raw net.Conn, code string) error {
	defer raw.Close()
	_, _, err := authenticate(ctx, raw, false, code)
	return err
}

func TestWhoisRefusal(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	l, done := startInvite(t, ctx, func(context.Context, net.Addr) string { return "" })
	// Use the right code. A wrong code would also fail without whois.
	if err := try(ctx, l.connect(), testCode); err == nil {
		t.Fatal("joined despite whois refusal")
	}
	cancel()
	if err := <-done; err == nil || len(l.left) != 0 {
		t.Fatal(err, l.left)
	}
}

func TestThreeGuesses(t *testing.T) {
	l, done := startInvite(t, t.Context(), owner)
	for range 3 {
		if err := try(t.Context(), l.connect(), "ABCDEF"); err == nil {
			t.Fatal("wrong code accepted")
		}
	}
	if err := <-done; !errors.Is(err, ErrGuesses) || !slices.Equal(l.left, []int{2, 1, 0}) {
		t.Fatal(err, l.left)
	}
}

func TestCutAfterShareCostsAGuess(t *testing.T) {
	l, done := startInvite(t, t.Context(), owner)
	for range 3 {
		raw := l.connect()
		c, _, err := channel(t.Context(), raw, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = c.Write(bytes.Repeat([]byte{7}, 32)); err != nil {
			t.Fatal(err)
		}
		if _, err = io.ReadFull(c, make([]byte, 96)); err != nil {
			t.Fatal(err)
		}
		raw.Close() // never send a confirmation
	}
	if err := <-done; !errors.Is(err, ErrGuesses) || !slices.Equal(l.left, []int{2, 1, 0}) {
		t.Fatal(err, l.left)
	}
}

func TestOneAtATimeAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, done := startInvite(t, t.Context(), owner)
		first, second := l.connect(), l.connect()
		defer first.Close()
		joined := make(chan error, 1)
		go func() { joined <- try(t.Context(), second, testCode) }()
		synctest.Wait()
		select {
		case <-joined:
			t.Fatal("second connection raced the first")
		default:
		}
		first.Close()
		if err := <-joined; err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		select {
		case <-l.done:
		default:
			t.Fatal("still listening after success")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), lifetime)
		defer cancel()
		l, done := startInvite(t, ctx, owner)
		time.Sleep(lifetime - time.Second)
		c := l.connect()
		defer c.Close()
		if err := <-done; !errors.Is(err, ErrExpired) {
			t.Fatal(err)
		}
	})
}

func TestRelayBetweenTLSConnections(t *testing.T) {
	// A relay terminates both TLS sessions and forwards the complete PAKE
	// response unchanged. The joiner must reject it before sending its tag.
	client, left := tcpPipe()
	right, server := tcpPipe()
	defer left.Close()
	defer right.Close()
	result := make(chan error, 2)
	go func() { result <- try(t.Context(), client, testCode) }()
	go func() {
		defer server.Close()
		_, spent, err := authenticate(t.Context(), server, true, testCode)
		if !spent {
			t.Error("relay cost no guess")
		}
		result <- err
	}()
	a, sidA, err := channel(t.Context(), left, true)
	if err != nil {
		t.Fatal(err)
	}
	b, sidB, err := channel(t.Context(), right, false)
	if err != nil || bytes.Equal(sidA, sidB) {
		t.Fatal("exporters", err)
	}
	if _, err := io.CopyN(b, a, 32); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(a, b, 96); err != nil {
		t.Fatal(err)
	}
	if n, _ := a.Read(make([]byte, 1)); n > 0 {
		t.Fatal("released tag to relay")
	}
	right.Close()
	for range 2 {
		if <-result == nil {
			t.Fatal("relay succeeded")
		}
	}
}

func TestGarbageStallReflection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts [3]atomic.Int32
		peers := []netip.Addr{}
		for i := range attempts {
			peers = append(peers, netip.AddrFrom4([4]byte{100, 64, 0, byte(i)}))
		}
		dial := func(ctx context.Context, ip netip.Addr) (net.Conn, error) {
			raw, listener := tcpPipe()
			i := ip.As4()[3]
			attempts[i].Add(1)
			go func() {
				defer listener.Close()
				if i == 0 {
					io.Copy(io.Discard, listener)
					return
				}
				if i == 1 {
					listener.Read(make([]byte, 4096))
					listener.Write([]byte("garbage"))
					return
				}
				c, _, err := channel(ctx, listener, true)
				if err != nil {
					t.Error(err)
					return
				}
				share := make([]byte, 32)
				if _, err := io.ReadFull(c, share); err != nil {
					t.Error(err)
					return
				}
				response := append(share, make([]byte, 64)...)
				c.Write(response)
				if n, _ := c.Read(make([]byte, 1)); n > 0 {
					t.Error("disclosed more than a share")
				}
			}()
			return raw, nil
		}
		if c, err := find(t.Context(), peers, dial, testCode); c != nil || !errors.Is(err, ErrNotFound) {
			t.Fatal("false listener accepted")
		}
		for i := range attempts {
			if attempts[i].Load() != 1 {
				t.Errorf("device %d contacted %d times", i, attempts[i].Load())
			}
		}
	})
}

// Capture a real, accepted response, including its confirmation. A second
// connection with the same code must reject it without disclosing a tag.
func TestReplay(t *testing.T) {
	var transcript bytes.Buffer
	for round := range 2 {
		client, server := tcpPipe()
		done := make(chan error, 1)
		go func() { done <- try(t.Context(), client, testCode) }()
		c, sid, err := channel(t.Context(), server, true)
		if err != nil {
			t.Fatal(err)
		}
		if round == 0 {
			rw := struct {
				io.Reader
				io.Writer
			}{c, io.MultiWriter(c, &transcript)}
			ci, _ := channelID(server, true)
			if _, err := cpace.Respond(rw, testCode, sid, ci); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err := io.ReadFull(c, make([]byte, 32)); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write(transcript.Bytes()[:96]); err != nil {
				t.Fatal(err)
			}
			if n, _ := c.Read(make([]byte, 1)); n > 0 {
				t.Fatal("released tag on replay")
			}
			if err := <-done; err == nil {
				t.Fatal("accepted replay")
			}
		}
		server.Close()
	}
}

func TestFindInvitationAmidStalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, done := startInvite(t, t.Context(), owner)
		ips := []netip.Addr{netip.MustParseAddr("100.64.0.2"), netip.MustParseAddr("100.64.0.3")}
		dial := func(ctx context.Context, ip netip.Addr) (net.Conn, error) {
			if ip == ips[1] {
				return l.connect(), nil
			}
			client, server := tcpPipe()
			go func() { defer server.Close(); io.Copy(io.Discard, server) }()
			return client, nil
		}
		start := time.Now()
		c, err := find(t.Context(), ips, dial, testCode)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if err := <-done; err != nil || time.Since(start) >= handshakeLimit {
			t.Fatalf("waited for the stalled device: %v", err)
		}
	})
}
