package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/system"
)

// Route is how the user's ssh would reach a host, as ssh -G resolves its
// config: the address it connects to, through a jump host or a command or
// straight, and where the user keeps the keys it trusts.
type Route struct {
	Host       string // the HostName ssh connects to
	Port       int
	Alias      string // HostKeyAlias: the name known_hosts files keep the key under
	Proxied    bool   // ProxyJump or ProxyCommand: ssh does not connect to Host itself
	KnownHosts []string
}

// Direct reports whether ssh connects straight to host and port, so a
// connection keelbox makes itself (a port check, ssh-keyscan) reaches the
// same server ssh does.
func (r Route) Direct(host string, port int) bool {
	return !r.Proxied && strings.EqualFold(r.Host, host) && r.Port == firstPort(port)
}

func firstPort(p int) int {
	if p == 0 {
		return 22
	}
	return p
}

// RouteTo is the route ssh would take to host and port as user ("" for
// ssh's default). When ssh -G cannot say, it is the direct one, which is
// what keelbox assumed before it asked.
func RouteTo(ctx context.Context, user, host string, port int) Route {
	r, err := sshRoute(ctx, user, host, port)
	if err != nil || r.Host == "" {
		return Route{Host: host, Port: firstPort(port)}
	}
	return r
}

// sshRoute runs ssh -G, which prints the configuration ssh would use for
// the destination and connects to nothing. Tests replace it.
var sshRoute = func(ctx context.Context, user, host string, port int) (Route, error) {
	args := []string{"-G", "-p", strconv.Itoa(firstPort(port))}
	if user != "" {
		args = append(args, "-l", user) // a Match user block applies as it will
	}
	out, err := system.ParsedCommand(ctx, "ssh", append(args, host)...).Output()
	if err != nil {
		return Route{}, err
	}
	return parseRoute(string(out)), nil
}

// parseRoute reads ssh -G's "key value" lines.
func parseRoute(text string) Route {
	r := Route{}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		key, val, _ := strings.Cut(sc.Text(), " ")
		val = strings.TrimSpace(val)
		switch strings.ToLower(key) {
		case "hostname":
			r.Host = val
		case "port":
			r.Port, _ = strconv.Atoi(val)
		case "hostkeyalias":
			if val != "none" {
				r.Alias = val
			}
		case "proxyjump", "proxycommand":
			if val != "" && val != "none" {
				r.Proxied = true
			}
		case "userknownhostsfile", "globalknownhostsfile":
			for _, f := range strings.Fields(val) {
				if f != "none" && f != "/dev/null" {
					r.KnownHosts = append(r.KnownHosts, config.ExpandHome(f))
				}
			}
		}
	}
	r.Port = firstPort(r.Port)
	return r
}

// sshKeyFetch asks the host for its key the way the user's ssh reaches
// it, through a jump host if the config says so: an ssh connection that
// offers no way to log in, with a throwaway known_hosts that takes the key
// the host presents. ssh's own reason comes back when there is none, such
// as "Connection timed out". Tests replace it.
var sshKeyFetch = func(ctx context.Context, s *SSH) ([]HostKey, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "keelbox-hostkey-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	kh := filepath.Join(dir, "known_hosts")
	dest := s.Host
	if s.User != "" {
		dest = s.User + "@" + s.Host
	}
	cmd := system.ParsedCommand(ctx, "ssh",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "UserKnownHostsFile="+kh,
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "HashKnownHosts=no",
		"-o", "UpdateHostKeys=no",
		"-o", "CheckHostIP=no",
		"-o", "PreferredAuthentications=none",
		"-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-o", "ConnectTimeout="+strconv.Itoa(connectTimeout(s.ConnectTimeout)),
		"-o", "LogLevel=ERROR",
		"-p", strconv.Itoa(firstPort(s.Port)), dest, "true")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	runErr := cmd.Run() // refused at login: the key is in kh by then
	b, _ := os.ReadFile(kh)
	if keys := ParseHostKeys(string(b)); len(keys) > 0 {
		return keys, nil
	}
	said := strings.TrimSpace(stderr.String())
	if i := strings.LastIndexByte(said, '\n'); i >= 0 {
		said = said[i+1:]
	}
	if said == "" {
		said = fmt.Sprintf("ssh %s: no host key", s.Host)
	}
	if runErr == nil {
		return nil, errors.New(said)
	}
	return nil, fmt.Errorf("%s: %w", said, runErr)
}

// knownToUser are the offered keys that the user's own known_hosts files
// (those ssh -G names) already trust for this host: the user checked them
// at an earlier ssh connection, so keelbox need not ask again. A key any
// of the files marks @revoked is never one of them.
func knownToUser(ctx context.Context, r Route, offered []HostKey) []HostKey {
	name := knownHostsName(r.Host, r.Port)
	var listed, revoked []HostKey
	for _, f := range r.KnownHosts {
		if _, err := os.Stat(f); err != nil {
			continue
		}
		out, err := system.ParsedCommand(ctx, "ssh-keygen", "-F", name, "-f", f).Output()
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(strings.NewReader(string(out)))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			switch {
			case strings.HasPrefix(line, "@revoked"):
				revoked = append(revoked, ParseHostKeys(strings.TrimPrefix(line, "@revoked"))...)
			case strings.HasPrefix(line, "@"): // @cert-authority: not a host key
			default:
				listed = append(listed, ParseHostKeys(line)...)
			}
		}
	}
	var trusted []HostKey
	for _, k := range listed {
		if slices.Contains(offered, k) && !slices.Contains(revoked, k) && !slices.Contains(trusted, k) {
			trusted = append(trusted, k)
		}
	}
	return trusted
}

// tailnetStatus is the local tailscale status --json, nil when there is
// no tailscale here. Tests replace it.
var tailnetStatus = func(ctx context.Context) []byte {
	return TailscaleJSON(ctx, "status")
}

// TailscaleJSON runs a local read-only query, including with the macOS
// app's bundled CLI when there is no working tailscale on PATH.
func TailscaleJSON(ctx context.Context, command string, args ...string) []byte {
	for _, bin := range []string{"tailscale", "/Applications/Tailscale.app/Contents/MacOS/Tailscale"} {
		path, err := exec.LookPath(bin)
		if err != nil {
			continue
		}
		out, err := system.ParsedCommand(ctx, path, append([]string{command, "--json"}, args...)...).Output()
		if err == nil {
			return out
		}
	}
	return nil
}

// lookupHost resolves a name as this machine does. Tests replace it.
var lookupHost = net.DefaultResolver.LookupHost

// tailnetPeer is the machine on the user's tailnet that ssh reaches
// straight at r, and the address to reach it at: the host is a tailnet
// address, or a name every address of which is the same peer's. The
// peer must be owned by the same Tailscale user as this machine (not a
// machine shared in, a tagged one or a colleague's), and this machine
// must route tailnet addresses through Tailscale (not userspace
// networking, where 100.x goes out the default route). Traffic to that
// address is then encrypted to the peer's node key, which Tailscale has
// authenticated, so the host key it offers is that machine's. The caller
// fetches the key from the address returned, so what is checked is what
// is reached.
func tailnetPeer(ctx context.Context, r Route) (name, addr string, ok bool) {
	if r.Proxied {
		return "", "", false
	}
	raw := tailnetStatus(ctx)
	if raw == nil {
		return "", "", false
	}
	type node struct {
		HostName     string
		DNSName      string
		TailscaleIPs []string
		UserID       int64
		Tags         []string
		ShareeNode   bool
	}
	var st struct {
		BackendState string
		TUN          bool
		Self         node
		Peer         map[string]node
	}
	// Every tagged node shares one user (tagged-devices), so a tagged one
	// on either side is owned by nobody in particular: it does not count.
	if json.Unmarshal(raw, &st) != nil || st.BackendState != "Running" || !st.TUN || st.Self.UserID == 0 || len(st.Self.Tags) > 0 {
		return "", "", false
	}
	addrs := []string{r.Host}
	if _, err := netip.ParseAddr(r.Host); err != nil {
		if addrs, err = lookupHost(ctx, r.Host); err != nil || len(addrs) == 0 {
			return "", "", false
		}
	}
	for _, a := range addrs {
		ip, err := netip.ParseAddr(a)
		if err != nil {
			return "", "", false
		}
		found := ""
		for _, p := range st.Peer {
			if p.UserID != st.Self.UserID || len(p.Tags) > 0 || p.ShareeNode {
				continue
			}
			for _, t := range p.TailscaleIPs {
				if pt, err := netip.ParseAddr(t); err == nil && pt == ip.Unmap() {
					found = firstNonEmpty(strings.TrimSuffix(p.DNSName, "."), p.HostName)
				}
			}
		}
		if found == "" || (name != "" && found != name) {
			return "", "", false
		}
		name = found
	}
	return name, addrs[0], true
}

// sshReaches reports whether an ssh server answers at host and port along
// the route the user's ssh takes, through a jump host if the config says
// so: an ssh connection that offers no way to log in and checks no host
// key, since it only asks whether something answers. nil when it does;
// otherwise ssh's own reason, such as "Connection timed out". Tests
// replace it.
var sshReaches = func(ctx context.Context, host string, port int) error {
	cctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	cmd := system.ParsedCommand(cctx, "ssh",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "PreferredAuthentications=none",
		"-o", "ControlMaster=no", "-o", "ControlPath=none",
		"-o", "ConnectTimeout=10",
		"-o", "LogLevel=ERROR",
		"-p", strconv.Itoa(firstPort(port)), host, "true")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	said := strings.TrimSpace(stderr.String())
	if err == nil || strings.Contains(said, "Permission denied") {
		return nil
	}
	if cctx.Err() != nil {
		return fmt.Errorf("ssh: connect to host %s port %d: Connection timed out", host, firstPort(port))
	}
	if i := strings.LastIndexByte(said, '\n'); i >= 0 {
		said = said[i+1:]
	}
	if said == "" {
		return err
	}
	return fmt.Errorf("%s: %w", said, err)
}

// SSHReaches is sshReaches for a host whose route is not direct; for a
// direct one, callers dial the port themselves.
func SSHReaches(ctx context.Context, host string, port int) error { return sshReaches(ctx, host, port) }

// fetchTimeout bounds a key fetch or a look through ssh: ssh's
// ConnectTimeout covers the last hop only, not a jump host on the way.
const fetchTimeout = 60 * time.Second

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}
