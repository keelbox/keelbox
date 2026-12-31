package modules

import (
	"context"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// These are hints, never inputs to the rules. Read the standard locations
// without following includes. A URL may contain credentials. Only a parsed
// address and port may leave this function.
func ServiceWarnings(ctx context.Context, e *engine.Env) []engine.ImpactItem {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	f := e.Cfg.Host.Firewall
	var items []engine.ImpactItem
	seen := map[netip.AddrPort]bool{}
	add := func(service, detail string, ep netip.AddrPort) {
		ip := ep.Addr()
		if !ip.IsPrivate() && !netip.MustParsePrefix(config.CGNAT).Contains(ip) {
			return
		}
		if ip.Zone() != "" || ep.Port() == 0 || seen[ep] || allows(f, ip, ep.Port()) {
			return
		}
		seen[ep] = true
		target := ep.String()
		if ip.Is6() {
			target = shellQuote(target) // Brackets are shell patterns.
		}
		items = append(items, engine.ImpactItem{
			Group: engine.ImpactCuts, Subject: service,
			Detail: detail + " " + ep.String() + ". An exception applies to every account.",
			Hint:   "keelbox network " + e.Cfg.Box + " --allow " + target,
		})
	}
	// Read only regular files through the account controlling the directory.
	read := func(file string) string {
		if ctx.Err() != nil {
			return ""
		}
		dir, err := e.X.Stat(path.Dir(file))
		if err != nil || dir.IsSymlink {
			return ""
		}
		if dir.Owner != "" && dir.Owner != "root" {
			b, _ := system.ReadData(e.FS(dir.Owner), file, resolvConfMax)
			return string(b)
		}
		st, err := e.X.Stat(file)
		if err != nil || !st.IsRegular || st.Size > resolvConfMax {
			return ""
		}
		b, _ := e.X.ReadFile(file)
		return string(b)
	}
	files := func(dir, suffix string) []string {
		st, err := e.X.Stat(dir)
		if err != nil || st.IsSymlink || st.Owner != "" && st.Owner != "root" {
			return nil
		}
		r, _ := system.Output(ctx, e.X, system.C("find", dir, "-maxdepth", "1", "-type", "f", "-name", "*"+suffix, "-print0"))
		var names []string
		for p := range strings.SplitSeq(r, "\x00") {
			if path.Dir(p) == dir && strings.HasSuffix(p, suffix) {
				names = append(names, p)
			}
		}
		slices.Sort(names)
		return names
	}
	local, forwarder := false, false
	for _, ip := range nameservers(readResolvConf(e.X)) {
		local = local || ip.IsLoopback()
		if ip.IsLoopback() && ip.String() != "127.0.0.53" && ip.String() != "127.0.0.54" {
			forwarder = true
		}
	}
	if local {
		paths := []string{"/etc/dnsmasq.conf", "/etc/unbound/unbound.conf", "/etc/pihole/pihole.toml", "/etc/pihole/setupVars.conf"}
		for _, dir := range []string{"/etc/dnsmasq.d", "/etc/unbound/unbound.conf.d"} {
			paths = append(paths, files(dir, ".conf")...)
		}
		var known bool
		for _, file := range paths {
			for _, ep := range upstreams(read(file)) {
				known = true
				add("dns", "DNS would stop if the local forwarder depends on", ep)
			}
		}
		// A local forwarder can take upstreams from DHCP via resolved.
		// These hints must never add a rule by themselves.
		if forwarder && !known {
			servers, _ := system.Output(ctx, e.X, system.C("resolvectl", "dns"))
			for _, word := range strings.Fields(servers) {
				add("dns", "DNS would stop if the local forwarder depends on", resolverEndpoint(word))
			}
		}
	}
	// apt-config expands the proxy settings in apt.conf and its fragments.
	proxy, _ := system.Output(ctx, e.X, system.C("apt-config", "dump"))
	for _, file := range append(files("/etc/apt/sources.list.d", ".list"), files("/etc/apt/sources.list.d", ".sources")...) {
		proxy += "\n" + read(file)
	}
	for line := range strings.SplitSeq(proxy+"\n"+read("/etc/apt/sources.list"), "\n") {
		l := strings.ToLower(strings.TrimSpace(line))
		isProxy := strings.HasPrefix(l, "acquire::") && strings.Contains(l, "::proxy")
		if !isProxy && !strings.HasPrefix(l, "deb ") && !strings.HasPrefix(l, "deb-src ") && !strings.HasPrefix(l, "uris:") {
			continue
		}
		for _, field := range strings.Fields(line) {
			u, err := url.Parse(strings.Trim(field, "\";"))
			if err != nil || u.Host == "" {
				continue
			}
			ip, err := netip.ParseAddr(u.Hostname())
			if err != nil {
				continue
			}
			port := map[string]uint16{"http": 80, "https": 443, "ftp": 21, "socks5h": 1080}[u.Scheme]
			if u.Port() != "" {
				n, err := strconv.ParseUint(u.Port(), 10, 16)
				if err != nil {
					continue
				}
				port = uint16(n)
			}
			add("apt", "The _apt account would lose access to the mirror or proxy at", netip.AddrPortFrom(ip.Unmap(), port))
		}
	}
	return items
}

var forwardServer = regexp.MustCompile(`(?m)^[ \t]*(?:server\s*=|forward-addr:|PIHOLE_DNS_[0-9]+=)[ \t]*(?:/\S*/)?([^\s]+)`)
var piServers = regexp.MustCompile(`(?m)^[ \t]*upstreams\s*=\s*\[([^\]]*)\]`)

// dnsmasq and Pi-hole use #port. Unbound uses @port#server-name.
func upstreams(data string) []netip.AddrPort {
	var words []string
	for _, m := range forwardServer.FindAllStringSubmatch(data, -1) {
		word := m[1]
		if strings.Contains(m[0], "forward-addr:") {
			word, _, _ = strings.Cut(word, "#")
			word = strings.Replace(word, "@", "#", 1)
		}
		words = append(words, word)
	}
	for _, m := range piServers.FindAllStringSubmatch(data, -1) {
		words = append(words, strings.Split(m[1], ",")...)
	}
	var out []netip.AddrPort
	for _, w := range words {
		host, p, has := strings.Cut(strings.Trim(w, " \"'\t\n\r"), "#")
		ip, err := netip.ParseAddr(host)
		if err != nil {
			continue
		}
		port := uint64(53)
		if has {
			port, err = strconv.ParseUint(p, 10, 16)
		}
		if err == nil {
			out = append(out, netip.AddrPortFrom(ip.Unmap(), uint16(port)))
		}
	}
	return out
}
