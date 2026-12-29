package pairing

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/keelbox/keelbox/internal/cpace"
)

const (
	lifetime       = 15 * time.Minute
	handshakeLimit = 8 * time.Second
)

var (
	ErrExpired  = errors.New("invitation expired")
	ErrGuesses  = errors.New("three attempts failed, invitation closed")
	ErrNotFound = errors.New("no invitation matched on your online Tailscale devices")
)

// The certificates establish two ephemeral TLS endpoints. Only CPace
// authenticates them, using this connection's exporter as the session ID.
func channelConfig(server bool) (*tls.Config, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	cert := &x509.Certificate{NotBefore: time.Now(), NotAfter: time.Now().Add(lifetime)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, priv)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
		SessionTicketsDisabled: true,
		Certificates:           []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}},
	}
	if server {
		cfg.ClientAuth = tls.RequireAnyClientCert
	} else {
		cfg.InsecureSkipVerify = true // #nosec G402 -- exporter authenticated by CPace before any application data.
	}
	return cfg, nil
}

func channel(ctx context.Context, raw net.Conn, server bool) (*tls.Conn, []byte, error) {
	cfg, err := channelConfig(server)
	if err != nil {
		return nil, nil, err
	}
	var c *tls.Conn
	if server {
		c = tls.Server(raw, cfg)
	} else {
		c = tls.Client(raw, cfg)
	}
	if err := c.HandshakeContext(ctx); err != nil {
		return nil, nil, err
	}
	state := c.ConnectionState()
	sid, err := state.ExportKeyingMaterial("EXPORTER-keelbox-pair-v1", nil, 32)
	return c, sid, err
}

// Bind whois to the TLS endpoints (draft-21 §10.1.1). Each side uses
// its own view of the connection, in fixed-width joiner, inviter order.
func channelID(raw net.Conn, server bool) ([]byte, error) {
	a, b := raw.LocalAddr(), raw.RemoteAddr()
	if server {
		a, b = b, a
	}
	ci := []byte("keelbox-pair-v1")
	for _, addr := range []net.Addr{a, b} {
		tcp, ok := addr.(*net.TCPAddr)
		if !ok || tcp.IP.To4() == nil {
			return nil, errors.New("expected an IPv4 connection")
		}
		ci = append(ci, tcp.IP.To4()...)
	}
	return ci, nil
}

// authenticate returns an open channel only after both confirmations.
// On failure the caller closes raw, without waiting on a TLS close alert.
func authenticate(ctx context.Context, raw net.Conn, server bool, code string) (net.Conn, bool, error) {
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	if err := raw.SetDeadline(time.Now().Add(handshakeLimit)); err != nil {
		return nil, false, err
	}
	ci, err := channelID(raw, server)
	if err != nil {
		return nil, false, err
	}
	c, sid, err := channel(ctx, raw, server)
	if err != nil {
		return nil, false, err
	}
	var spent bool
	if server {
		spent, err = cpace.Respond(c, code, sid, ci)
	} else {
		err = cpace.Initiate(c, code, sid, ci)
	}
	if err != nil {
		return nil, spent, err
	}
	return c, spent, ctx.Err()
}

// Invite listens only on Self's Tailscale IPv4 address. The code goes
// straight to the terminal, after the bind succeeds.
func (n *Network) Invite(ctx context.Context, show func(string), wrong func(string, int)) (net.Conn, string, error) {
	ln, err := listenTCP("tcp4", net.JoinHostPort(n.self.String(), port))
	if err != nil {
		return nil, "", err
	}
	code := newCode()
	ctx, cancel := context.WithTimeout(ctx, lifetime)
	defer cancel()
	show(code[:3] + "-" + code[3:])
	return accept(ctx, ln, n.whois, code, wrong)
}

func accept(ctx context.Context, ln net.Listener, whois func(context.Context, net.Addr) string, code string, wrong func(string, int)) (net.Conn, string, error) {
	defer func() { _ = ln.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	// One Accept loop owns the entire budget. A queued connection gets
	// neither a share nor a confirmation until the current one has finished.
	for failures := 0; failures < 3; {
		raw, err := ln.Accept()
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, "", ErrExpired
			}
			return nil, "", err
		}
		name := whois(ctx, raw.RemoteAddr())
		if name != "" && ctx.Err() == nil {
			c, spent, err := authenticate(ctx, raw, true, code)
			if err == nil {
				return c, name, nil
			}
			if spent {
				failures++
				wrong(name, 3-failures)
			}
		}
		_ = raw.Close()
	}
	return nil, "", ErrGuesses
}

// Join tries each online device once. Bound concurrent handshakes so a
// silent device need not hold up a real invitation.
func (n *Network) Join(ctx context.Context, code string) (net.Conn, error) {
	return find(ctx, n.peers, n.dial, code)
}

func find(ctx context.Context, peers []netip.Addr, dial func(context.Context, netip.Addr) (net.Conn, error), code string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, lifetime)
	defer cancel()
	jobs := make(chan netip.Addr, len(peers))
	for _, ip := range peers {
		jobs <- ip
	}
	close(jobs)
	found := make(chan net.Conn)
	var workers sync.WaitGroup
	for range min(len(peers), 16) {
		workers.Go(func() {
			for ip := range jobs {
				if ctx.Err() != nil {
					return
				}
				raw, err := dial(ctx, ip)
				if err != nil {
					continue
				}
				c, _, err := authenticate(ctx, raw, false, code)
				if err != nil {
					_ = raw.Close()
					continue
				}
				select {
				case found <- c:
				case <-ctx.Done():
					_ = raw.Close()
				}
				return
			}
		})
	}
	go func() { workers.Wait(); close(found) }()
	if c := <-found; c != nil {
		return c, nil
	}
	return nil, ErrNotFound
}
