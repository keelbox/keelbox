package pairing

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/provider"
)

const port = "42763"

var (
	listenTCP = net.Listen
	dialTCP   = (*net.Dialer).DialContext
)

type node struct {
	UserID             int64
	Online, ShareeNode bool
	Tags, TailscaleIPs []string
}

func (n node) address(user int64) netip.Addr {
	if user == 0 || n.UserID != user || n.ShareeNode || len(n.Tags) != 0 {
		return netip.Addr{}
	}
	for _, s := range n.TailscaleIPs {
		if ip, err := netip.ParseAddr(s); err == nil && ip.Is4() && config.TailnetAddress(s) {
			return ip
		}
	}
	return netip.Addr{}
}

// Network is a snapshot of this user's untagged devices.
type Network struct {
	self  netip.Addr
	user  int64
	peers []netip.Addr
}

func Discover(ctx context.Context) *Network {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var status struct {
		BackendState string
		TUN          bool
		Self         node
		Peer         map[string]node
	}
	if json.Unmarshal(provider.TailscaleJSON(ctx, "status"), &status) != nil || status.BackendState != "Running" || !status.TUN {
		return nil
	}
	n := &Network{user: status.Self.UserID}
	n.self = status.Self.address(n.user)
	if !n.self.IsValid() {
		return nil
	}
	seen := map[netip.Addr]bool{n.self: true}
	for _, p := range status.Peer {
		if ip := p.address(n.user); p.Online && ip.IsValid() && !seen[ip] {
			seen[ip] = true
			n.peers = append(n.peers, ip)
		}
	}
	return n
}

var dnsLabel = regexp.MustCompile(`(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Ask tailscaled about the actual connection. Status entries may have
// changed since the invitation started. Never display a raw whois field.
func (n *Network) whois(ctx context.Context, remote net.Addr) string {
	addr, err := netip.ParseAddrPort(remote.String())
	if err != nil || !addr.Addr().Is4() || !config.TailnetAddress(addr.Addr().String()) || addr.Addr() == n.self {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var who struct {
		Node struct {
			Name   string
			User   int64
			Tags   []string
			Sharer int64
		}
		UserProfile struct{ ID int64 }
	}
	if json.Unmarshal(provider.TailscaleJSON(ctx, "whois", addr.String()), &who) != nil ||
		who.UserProfile.ID != n.user || who.Node.User != n.user || len(who.Node.Tags) != 0 || who.Node.Sharer != 0 || len(who.Node.Name) > 254 {
		return ""
	}
	name := strings.TrimSuffix(who.Node.Name, ".")
	for label := range strings.SplitSeq(name, ".") {
		if !dnsLabel.MatchString(label) {
			return ""
		}
	}
	short, _, _ := strings.Cut(name, ".")
	return short
}

func (n *Network) dial(ctx context.Context, ip netip.Addr) (net.Conn, error) {
	d := net.Dialer{Timeout: 3 * time.Second, LocalAddr: &net.TCPAddr{IP: n.self.AsSlice()}}
	return dialTCP(&d, ctx, "tcp4", net.JoinHostPort(ip.String(), port))
}
