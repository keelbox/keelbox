package modules

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/logbook"
	snap "github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
)

const internetConfig = `host:
  firewall:
    outbound: internet-only
    outbound_allow:
      - {to: 10.1.1.4, port: 443, why: Git}
      - {to: 'fd01:1::/64', why: Lab}
      - {to: 169.254.169.254, why: Ignored}
      - {to: 127.0.0.1, why: Ignored}
`

func newNetworkSim(t *testing.T) *sim {
	s := newSim(t)
	s.netLinks = `[{"ifname":"br-lan","addr_info":[{"local":"10.0.0.5","prefixlen":24},{"local":"2001:db8:1::5","prefixlen":64}]},
		{"ifname":"eth1","link_type":"ether","flags":["BROADCAST"]},{"ifname":"br-abc123abc123","addr_info":[{"local":"172.17.1.1","prefixlen":24}]}]`
	s.netRoutes4 = `[{"dst":"198.51.100.0/24","dev":"eth1","scope":"link"},{"dst":"default","gateway":"10.0.0.1","dev":"eth0"}]`
	s.netRoutes6 = `[{"dst":"2001:db8:2::/64","dev":"eth1","protocol":"ra"},{"dst":"2001:db8:3::/64","gateway":"fe80::1","dev":"eth0"},{"dst":"fe80::/64","dev":"eth0"}]`
	s.AddFile(resolvConfPath, "nameserver 127.0.0.53\nnameserver 10.0.0.1\n", 0644)
	s.netDNS = "Link 2 (eth0): fd00::53 192.168.1.1"
	return s
}

func networkBox(t *testing.T) (*sim, *engine.Env) {
	s := newNetworkSim(t)
	e := simEnv(t, s, testConfig(t, internetConfig))
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	return s, e
}

func TestInternetOnlyPaths(t *testing.T) {
	s, e := networkBox(t)
	if r, err := engine.Apply(t.Context(), e, All()); err != nil || len(r.Changes) != 0 {
		t.Fatalf("second apply: %v %v", r.Changes, err)
	}
	for _, line := range strings.Split(s.nftLoaded, "\n") {
		f := strings.Fields(line)
		if len(f) > 1 && strings.HasPrefix(line, "\t\t") && f[0] != "type" && (!strings.Contains(line, "counter ") || !strings.Contains(line, " comment ")) {
			t.Error(line)
		}
	}
	if strings.Contains(s.nftLoaded, "Ignored") {
		t.Fatal("used free text in a rule")
	}
	check := func(p packet, dst, want string) {
		t.Helper()
		p.dst = netip.MustParseAddrPort(dst)
		if got := verdict(t, s.nftLoaded, p); got != want {
			t.Errorf("%+v: %s, want %s", p, got, want)
		}
	}
	for _, p := range []packet{
		{uid: uint32(e.AgentUser().UID), owned: true}, {uid: 165540, owned: true},
		{uid: 1000, owned: true}, {uid: 65534, owned: true},
		{in: "docker0"}, {in: "br-abc123abc123"},
	} {
		p.proto = "tcp"
		check(p, "[fe80::1]:443", "reject")
		check(p, "169.254.233.2:443", "reject")
		check(p, "[fd00:ec2::254]:80", "reject")
		for _, dst := range []string{"10.0.0.1:80", "10.1.1.4:80", "172.18.0.2:443", "192.168.1.7:53", "100.100.100.100:443", "[fd7a:115c:a1e0::1]:443", "[fc00::2]:443", "198.51.100.7:443", "[2001:db8:1::4]:80", "[2001:db8:2::5]:80", "[fd00::53]:853"} {
			check(p, dst, "reject")
		}
		for _, dst := range []string{"127.0.0.1:5000", "[::1]:4000", "10.1.1.4:443", "[fd01:1::80]:23", "10.0.0.1:53", "[fd00::53]:53", "[2001:db8:3::7]:443", "203.0.113.7:443"} {
			check(p, dst, "accept")
		}
		p.proto = "udp"
		check(p, "192.168.1.1:53", "accept")
		check(p, "10.0.0.2:53", "reject")
		check(p, "10.1.1.4:443", "accept")
		check(p, "10.0.0.2:123", "reject")
		p.out = "br-lan"
		check(p, "192.168.1.2:88", "reject")
		for _, p.out = range []string{"docker0", "br-abc123abc123"} {
			check(p, "172.17.1.2:88", "accept")
		}
		p.out = "tailscale0"
		p.reply = true
		check(p, "100.64.0.8:45678", "accept")
	}
	check(packet{owned: true, proto: "tcp"}, "192.168.1.7:80", "accept")
	check(packet{owned: true, uid: 1001, proto: "tcp", out: "lo", local: true}, "172.17.1.1:80", "accept")
	check(packet{owned: true, uid: 1001, proto: "tcp", out: "eth0"}, "172.17.1.1:80", "reject")
	check(packet{proto: "tcp", in: "eth0"}, "192.168.1.7:80", "accept")
	check(packet{owned: true, uid: 997, proto: "udp"}, "10.0.0.1:123", "accept")
	check(packet{owned: true, uid: 998, proto: "udp"}, "10.0.0.1:67", "accept")
	check(packet{owned: true, uid: 998, proto: "udp"}, "[fd00::4]:547", "accept")
	check(packet{owned: true, local: true, uid: 1001, proto: "tcp"}, "127.0.0.1:22", "reject")
	check(packet{owned: true, uid: 1001, proto: "tcp"}, "169.254.169.254:80", "reject")
}

func TestInternetOnlyCustomDockerBridges(t *testing.T) {
	const network = "docker -H " + inventory.DockerSocket + " network "
	s := newNetworkSim(t)
	s.units["docker.service"] = true
	s.netLinks = strings.Replace(s.netLinks, `"br-lan"`, `"br-lan"},{"ifname":"br-corp"`, 1)
	s.OK(network+"ls", "abc\n")
	s.OK(network+"inspect", "docker0\nlxdbr7\nbr-corp\ndocker2\nbad+\nbad bridge\nlxdbr7\n")
	e := simEnv(t, s, testConfig(t, `host:
  firewall:
    outbound: internet-only
    outbound_allow: [{to: 10.1.1.4, port: 443, why: Git}]
runtime: {docker: false}
`))
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	if err := logbook.Append(s, logbook.Record{Box: e.Cfg.Box, Release: e.M.Release, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	if s.guardLoaded || !strings.Contains(s.nftLoaded, "hook forward priority filter - 1") ||
		strings.Count(s.nftLoaded, `comment "custom Docker bridge"`) != 3 {
		t.Fatal("expected three custom inputs without an inbound guard", s.nftLoaded)
	}
	check := func(in, out, dest, want string) {
		t.Helper()
		p := packet{proto: "tcp", in: in, out: out, dst: netip.MustParseAddrPort(dest)}
		if got := verdict(t, s.nftLoaded, p); got != want {
			t.Errorf("%s to %s via %s: %s, want %s", in, dest, out, got, want)
		}
	}
	for _, dev := range []string{"lxdbr7", "br-corp", "docker2"} {
		check(dev, "eth1", "10.1.1.4:80", "reject")
		check(dev, "eth1", "169.254.169.254:80", "reject")
		check(dev, "eth1", "[fd00::1]:80", "reject")
		check(dev, dev, "172.20.0.3:80", "accept")
		check(dev, "eth1", "10.1.1.4:443", "accept")
		check(dev, "eth1", "203.0.113.7:443", "accept")
	}
	check("lxdbr0", "eth1", "10.1.1.4:80", "accept")
	check("br-lan", "eth1", "10.1.1.4:80", "accept")
	// An interrupted change can leave different names on disk and live.
	s.Files[agentNetRules].Data = []byte(strings.ReplaceAll(s.nftLoaded, "docker2", "saved"))
	s.AddFile(dockerBridges, "# Managed by keelbox.\nextra\n", 0600)
	var log strings.Builder
	e.Log = &log
	s.On(network+"inspect", system.Result{ExitCode: 1, Stdout: "partial\n"})
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatalf("failed inspection blocked apply: %v", err)
	}
	if !strings.Contains(log.String(), "warning") || !strings.Contains(log.String(), "Docker") {
		t.Error("no warning about failed discovery", log.String())
	}
	for _, dev := range []string{"docker2", "saved", "extra"} {
		check(dev, "eth1", "192.168.1.2:80", "reject")
	}
	check("partial", "eth1", "192.168.1.2:80", "accept")
	s.units["docker.service"] = false
	s.Calls = nil
	if err := RefreshOutbound(t.Context(), e); err != nil || s.Ran(network) {
		t.Fatalf("refresh must leave Docker stopped: %v", err)
	}
	check("extra", "eth1", "192.168.1.2:80", "reject")
	check("docker2", "eth1", "192.168.1.2:80", "reject")
	if got := verdict(t, s.nftLoaded, packet{owned: true, uid: 1001, out: "extra", proto: "tcp", dst: netip.MustParseAddrPort("10.1.1.4:80")}); got != "reject" {
		t.Error("a cached interface name opened a route for the agent")
	}
	s.units["docker.service"] = true
	s.OK(network+"ls", "")
	if err := RefreshOutbound(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	check("lxdbr7", "eth1", "10.1.1.4:80", "accept")
}

func TestInternetOnlyDockerRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		box, e := networkBox(t)
		s := &dnsSim{sim: box}
		var log strings.Builder
		e.X, e.Log = s, &log
		const network = "docker -H " + inventory.DockerSocket + " network "
		s.Calls = nil
		s.OK(network+"ls", "abc\n")
		s.OnFunc(network+"inspect", func(c system.Cmd) (system.Result, error) {
			time.Sleep(6 * time.Second)
			s.OK(network+"inspect", "br0\n")
			return failed(c)
		})
		n, err := outboundFacts(t.Context(), e)
		if err != nil || !slices.Equal(n.bridges, []string{"br0"}) || log.Len() != 0 ||
			strings.Count(strings.Join(s.Commands(), "\n"), network+"ls") != 2 {
			t.Fatalf("expected a fresh discovery after one failure: %v %v %s", n.bridges, err, log.String())
		}
		deadline, _ := s.deadlines[0].Deadline()
		if time.Until(deadline) != 5*time.Second {
			t.Errorf("address discovery had %v left", time.Until(deadline))
		}
		s.OnFunc(network+"ls", func(c system.Cmd) (system.Result, error) {
			time.Sleep(6 * time.Second)
			return failed(c)
		})
		s.Calls = nil
		start := time.Now()
		watchNetwork(t.Context(), e)
		// Two tries, or one each for the refresh and the snapshot, would
		// leave too little of the unit's minute for a DNS rollback.
		if count := strings.Count(strings.Join(s.Commands(), "\n"), network+"ls"); count != 1 || time.Since(start) > 10*time.Second {
			t.Errorf("watch listed Docker networks %d times in %v", count, time.Since(start))
		}
		deadline, _ = s.deadlines[len(s.deadlines)-1].Deadline()
		if time.Until(deadline) != 5*time.Second {
			t.Errorf("watch address discovery had %v left", time.Until(deadline))
		}
	})
}

func TestInternetOnlyDockerRemoved(t *testing.T) {
	s, e := networkBox(t)
	s.units["docker.service"] = false
	s.AddFile(dockerBridges, "# Managed by keelbox.\nbr0\n", 0600)
	s.OK("systemctl show -p LoadState --value docker.service", "loaded\n")
	if err := refreshAgentNet(t.Context(), e); err != nil || !strings.Contains(s.nftLoaded, "custom Docker bridge") {
		t.Fatal("stopped Docker lost custom inputs", err)
	}
	s.OK("systemctl show -p LoadState --value docker.service", "not-found\n")
	s.Calls = nil
	if err := refreshAgentNet(t.Context(), e); err != nil || s.Ran("docker ") || strings.Contains(s.nftLoaded, "custom Docker bridge") {
		t.Fatal("removed Docker left custom inputs", err)
	}
}

func TestInternetOnlyStartsExistingDocker(t *testing.T) {
	// Docker was stopped at the host step. Neither a 0.7.0 guard nor an
	// old outbound table can tell us about its custom bridge.
	for _, via := range []string{"service", "packages"} {
		t.Run(via, func(t *testing.T) {
			s, e := networkBox(t)
			s.units["docker.service"] = false
			s.units[dockerGuardName] = false
			if via == "packages" {
				delete(s.pkgs, "docker-ce")
			}
			const network = "docker -H " + inventory.DockerSocket + " network "
			s.OK(network+"ls", "abc\n")
			s.OK(network+"inspect", "docker2\n")
			for pass := range 2 {
				r, err := engine.Apply(t.Context(), e, All())
				if err != nil || len(r.Failed) != 0 || pass == 1 && len(r.Changes) != 0 {
					t.Fatalf("apply %d: %v, failures %v, changes %v", pass+1, err, r.Failed, r.Changes)
				}
				p := packet{in: "docker2", out: "eth1", proto: "tcp", dst: netip.MustParseAddrPort("10.1.1.4:80")}
				if !s.units["docker.service"] || verdict(t, s.nftLoaded, p) != "reject" {
					t.Fatal("the apply which started Docker missed its custom bridge")
				}
			}
		})
	}
}

func TestInternetOnlyDoctorAndRepair(t *testing.T) {
	s, e := networkBox(t)
	ctx := t.Context()
	check := func(want engine.Level) {
		t.Helper()
		if f := agentNetFinding(t, ctx, e); f.Level != want {
			t.Fatalf("doctor: %+v", f)
		}
	}
	if s.rejected != 0 {
		t.Fatal("apply probed the network")
	}
	check(engine.LevelOK)
	if s.rejected != 1 {
		t.Fatal("missing local probe")
	}
	s.probeFails = true
	check(engine.LevelFail)
	s.probeFails = false
	for _, match := range []string{"meta skuid != 0 counter jump outbound", "iifname \"docker0\"", "ct direction reply", "192.168.0.0/16", "10.1.1.4 tcp dport 443"} {
		s.nftLoaded = strings.Replace(s.nftLoaded, match, "wrong", 1)
		check(engine.LevelFail)
		if _, err := engine.Apply(ctx, e, All()); err != nil {
			t.Fatal(err)
		}
		check(engine.LevelOK)
	}
	s.netDNS = "Global: 10.0.0.9"
	check(engine.LevelFail)
	if err := refreshAgentNet(ctx, e); err != nil {
		t.Fatal(err)
	}
	check(engine.LevelOK)
	e.Cfg.Host.Firewall.Outbound = config.OutboundOpen
	check(engine.LevelFail)
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.nftLoaded, "jump outbound") {
		t.Error("stale rules")
	}
	check(engine.LevelOK)
}

func TestNetworkEditAndWatch(t *testing.T) {
	s, e := networkBox(t)
	ctx := t.Context()
	if err := logbook.Append(s, logbook.Record{Box: e.Cfg.Box, Release: e.M.Release, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	s.netDNS = "Link 2: fd00::8"
	if err := RefreshOutbound(ctx, e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.nftLoaded, "ip6 daddr fd00::8 udp dport 53") || !strings.Contains(s.content(PrimerPath), "keelbox network") {
		t.Fatal("refresh or primer missing")
	}
	watchTick(t, e)
	if st, found, err := snap.Read(s); err != nil || !found || st.Network == nil || len(st.Network.Refused) != 1 {
		t.Fatalf("snapshot: %+v %v", st.Network, err)
	}
	s.AddFile("/etc/hostname", "pending", 0644)
	e.Cfg.Host.Firewall.Outbound = config.OutboundOpen
	if err := ApplyNetwork(ctx, e); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Parse([]byte(s.content(ConfigPath)), ConfigPath)
	if err != nil || saved.Host.Firewall.Outbound != config.OutboundOpen || strings.Contains(s.nftLoaded, "jump outbound") || strings.Contains(s.content(PrimerPath), "Internet-only is on") || s.content("/etc/hostname") != "pending" {
		t.Fatal("scoped update did not preserve pending drift")
	}
}

func TestNetworkListing(t *testing.T) {
	x, _ := typicalBox()
	rules := typicalRules(t)
	listed := strings.NewReplacer(
		"counter ", "counter packets 1 bytes 20 ",
		"skuid != 0", `skuid != "root"`,
		"{ 1001, 165536-231071 }", `{ 165536-231071, "agent" }`,
		"{ fe80::/10, fd00:ec2::254 }", "{ fd00:ec2::254, fe80::/10 }",
		"l4proto ipv6-icmp", "l4proto 58",
		"priority filter;", "priority 0;",
	).Replace(rules)
	if netListing(x, rules) != netListing(x, listed) {
		t.Fatal("different spellings of the same rules should agree")
	}
}

func TestInternetOnlyWithoutProbeAddress(t *testing.T) {
	s, e := networkBox(t)
	s.netLinks = `[{"ifname":"eth0","addr_info":[{"local":"fd01:1::2","prefixlen":64}]}]`
	if err := ApplyNetwork(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if f := agentNetFinding(t, t.Context(), e); f.Level != engine.LevelOK || s.rejected != 0 {
		t.Fatalf("no local address outside the exceptions: %+v", f)
	}
}

func TestInternetOnlyImpact(t *testing.T) {
	it, ok := impactItem(impactOf(t, homeServer(t), internetConfig), "internet-only")
	if !ok || it.Group != engine.ImpactCuts || !it.Gate || !strings.Contains(it.Hint, "outbound_allow") || !strings.Contains(it.Detail, "system Docker containers on bridge networks") || !strings.Contains(it.Detail, "db, scratch, web") {
		t.Fatalf("missing network impact: %+v", it)
	}
	it, ok = impactItem(impactOf(t, newSim(t), internetConfig), "internet-only")
	if !ok || it.Gate || !strings.Contains(it.Detail, "system Docker containers on bridge networks") {
		t.Fatalf("wrong network impact without running containers: %+v", it)
	}
}

func TestInternetOnlyLocalTraffic(t *testing.T) {
	s, e := networkBox(t)
	s.AddUser("avahi", 120)
	s.netLinks = strings.Replace(s.netLinks, `"br-lan"`, `"br-lan"},{"ifname":"br-corp"`, 1)
	if err := ApplyNetwork(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	check := func(p packet, dst, want string) {
		t.Helper()
		p.dst = netip.MustParseAddrPort(dst)
		if got := verdict(t, s.nftLoaded, p); got != want {
			t.Errorf("%+v: %s, want %s", p, got, want)
		}
	}
	const fresh = "br-fedcba987654"
	for _, p := range []packet{{owned: true, uid: 1001, proto: "udp"}, {in: "docker0", proto: "udp"}, {in: fresh, proto: "udp"}} {
		for _, dst := range []string{"255.255.255.255:67", "224.0.0.251:5353", "239.255.255.250:1900", "[ff02::fb]:5353", "[ff02::1:2]:547"} {
			check(p, dst, "reject")
		}
		check(p, "10.1.2.3:443", "reject")
		p.out = fresh
		check(p, "172.22.1.8:9000", "accept")
		check(p, "224.0.0.251:5353", "reject")
		p.out = "br-corp"
		check(p, "10.1.2.3:443", "reject")
	}
	for _, dev := range []string{"br-corp", "br-lan", "virbr0", "br-libvirt", "lxdbr0", "br-lxd"} {
		check(packet{in: dev, proto: "tcp"}, "10.0.0.1:443", "accept")
	}
	for _, uid := range []uint32{992, 120} {
		p := packet{owned: true, uid: uid, proto: "udp"}
		check(p, "224.0.0.251:5353", "accept")
		check(p, "[ff02::fb]:5353", "accept")
		check(p, "224.0.0.251:1234", "reject")
	}
	check(packet{owned: true, uid: 992, proto: "udp"}, "224.0.0.252:5355", "accept")
	check(packet{owned: true, uid: 998, proto: "udp"}, "255.255.255.255:67", "accept")
	check(packet{owned: true, uid: 998, proto: "udp"}, "[ff02::1:2]:547", "accept")
	check(packet{owned: true, uid: 998, proto: protoICMPv6}, "[ff02::1]:0", "accept")
	check(packet{proto: protoICMPv6}, "[ff02::1]:0", "accept")
	p := packet{uid: 1001, owned: true, local: true, out: "lo", proto: "tcp"}
	for _, dst := range []string{"10.0.0.5:8080", "[2001:db8:1::5]:80", "100.64.1.1:443", "[fe80::4]:443"} {
		check(p, dst, "accept")
	}
	check(p, "10.0.0.5:22", "reject")
	check(p, "10.0.0.5:0", "reject")
}

func TestInternetOnlyVPN(t *testing.T) {
	s, e := networkBox(t)
	s.netLinks = `[{"ifname":"eth0","link_type":"ether","flags":["BROADCAST"],"addr_info":[{"local":"203.0.113.5","prefixlen":24},{"local":"11.0.0.8","prefixlen":8},{"local":"2001:beef::1","prefixlen":32}]},{"ifname":"wg0","link_type":"none","flags":["POINTOPOINT"],"addr_info":[{"local":"10.2.1.3","prefixlen":32}]}]`
	s.netRoutes4 = `[{"dst":"0.0.0.0/1","dev":"tun0"},{"dst":"128.0.0.0/1","dev":"tun0"},{"dst":"8.0.0.0/7","dev":"wg0","scope":"link"},{"dst":"192.0.2.0/24","dev":"wg0","scope":"link"},{"dst":"2.0.0.0/8","dev":"eth0","scope":"link"},{"dst":"1.1.1.0/24","dev":"eth0","scope":"link"},{"dst":"9.9.9.0/24","dev":"eth0"}]`
	s.netRoutes6 = `[{"dst":"2000::/3","dev":"wg0"},{"dst":"2001:db8::/64","dev":"eth0","protocol":"ra"}]`
	if err := ApplyNetwork(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	for _, cidr := range []string{"0.0.0.0/1", "128.0.0.0/1", "8.0.0.0/7", "192.0.2.0/24", "11.0.0.0/8", "2.0.0.0/8", "2001:beef::/32", "2000::/3", "9.9.9.0/24"} {
		if strings.Contains(s.nftLoaded, "daddr "+cidr+" ") {
			t.Errorf("blocked %s", cidr)
		}
	}
	for _, cidr := range []string{"203.0.113.0/24", "1.1.1.0/24", "2001:db8::/64"} {
		if !strings.Contains(s.nftLoaded, "daddr "+cidr+" ") {
			t.Errorf("missed %s", cidr)
		}
	}
	for _, f := range (Host{}).Verify(t.Context(), e) {
		if f.Level == engine.LevelWarn && strings.Contains(f.Detail, "11.0.0.0/8") && strings.Contains(f.Detail, "2001:beef::/32") {
			return
		}
	}
	t.Error("no warning for broad public prefixes")
}

func TestInternetOnlyDNS(t *testing.T) {
	s, e := networkBox(t)
	s.netDNS = "Global: 10.3.4.5:8053#router.example [fd00::5]:9953#v6.example\nLink 2 (eth0): 10.3.4.6#name fd00::6\nLink 3 (eth1): 10.3.4.7"
	s.OK("resolvectl dnsovertls", "Global: no\nLink 2 (eth0): opportunistic\nLink 3 (eth1): no")
	if err := ApplyNetwork(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ dst, proto, want string }{
		{"10.3.4.5:8053", "udp", "accept"}, {"[fd00::5]:9953", "tcp", "accept"}, {"10.3.4.5:53", "udp", "reject"},
		{"10.3.4.6:853", "tcp", "accept"}, {"[fd00::6]:853", "tcp", "accept"}, {"10.3.4.6:853", "udp", "reject"},
		{"10.3.4.7:853", "tcp", "reject"}, {"10.3.4.7:53", "tcp", "accept"}, {"10.3.4.8:853", "tcp", "reject"},
	} {
		if got := verdict(t, s.nftLoaded, packet{uid: 1001, owned: true, proto: tc.proto, dst: netip.MustParseAddrPort(tc.dst)}); got != tc.want {
			t.Errorf("%s %s got %s", tc.proto, tc.dst, got)
		}
	}
}

func TestInternetOnlyServiceWarnings(t *testing.T) {
	s := homeServer(t)
	s.AddFile(resolvConfPath, "nameserver 127.0.0.1\n", 0644)
	s.AddFile("/etc/dnsmasq.conf", "server=/office/192.168.4.1#5353\n", 0644)
	s.AddFile("/etc/unbound/unbound.conf", "forward-addr: fd00::9@853#router\n", 0644)
	s.AddFile("/etc/pihole/pihole.toml", "[dns]\nupstreams = [\"10.10.1.4\"]\n", 0644)
	s.AddFile("/etc/apt/sources.list", "deb http://name:secret@192.168.1.200/ubuntu noble main\n", 0644)
	s.AddFile("/etc/apt/sources.list.d/local.sources", "Types: deb\nURIs: https://[fd00::10]/debian\n", 0644)
	s.OK("apt-config dump", `Acquire::http::Proxy "http://user:secret@10.0.0.12:3142";`)
	var found string
	for _, it := range impactOf(t, s, internetConfig) {
		found += it.Detail + " " + it.Hint + "\n"
	}
	for _, target := range []string{"192.168.4.1:5353", "'[fd00::9]:853'", "10.10.1.4:53", "192.168.1.200:80", "'[fd00::10]:443'", "10.0.0.12:3142"} {
		if !strings.Contains(found, "keelbox network testbox --allow "+target) {
			t.Errorf("no exception for %s", target)
		}
	}
	if strings.Contains(found, "secret") || !strings.Contains(found, "_apt") || !strings.Contains(found, "DNS") {
		t.Error("service warning missing or exposed credentials")
	}
}

func TestInternetOnlyRefreshMissing(t *testing.T) {
	s, e := networkBox(t)
	if err := logbook.Append(s, logbook.Record{Box: e.Cfg.Box, Release: e.M.Release, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	s.nftLoaded = ""
	s.units[agentNetName] = false
	if err := RefreshOutbound(t.Context(), e); err != nil || !strings.Contains(s.nftLoaded, "jump outbound") {
		t.Fatal("missing table without unit", err)
	}
}

func TestInternetOnlyWatchDrift(t *testing.T) {
	s, e := networkBox(t)
	e.Cfg.Host.Firewall.Outbound = config.OutboundOpen
	watchTick(t, e)
	b := s.content(snap.Path)
	if !strings.Contains(b, "internet-only") || !strings.Contains(b, `"drift"`) || strings.Contains(b, "Ignored") {
		t.Error("snapshot did not report live mode and drift or leaked reasons")
	}
	e.Cfg.Host.Firewall.Outbound = config.InternetOnly
	s.netLinks = "bad"
	watchTick(t, e)
	if !strings.Contains(s.content(snap.Path), `"refresh_error"`) {
		t.Error("missing refresh error")
	}
	s.netLinks = `[{"ifname":"lo"}]`
	for _, f := range (Host{}).Verify(t.Context(), e) {
		if strings.Contains(f.Detail, "refresh failed") {
			return
		}
	}
	t.Error("doctor missed refresh error")
}

func TestInternetOnlyPublicMaskNoProbe(t *testing.T) {
	s, e := networkBox(t)
	s.netLinks = `[{"ifname":"eth0","addr_info":[{"local":"11.0.0.1","prefixlen":8}]}]`
	if err := ApplyNetwork(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if f := agentNetFinding(t, t.Context(), e); f.Level != engine.LevelOK || s.rejected != 0 {
		t.Fatal("probe on an omitted prefix", f)
	}
}

func TestInternetOnlyResolverSyntax(t *testing.T) {
	s, e := networkBox(t)
	s.netDNS = "Global: 10.1.2.3:9053%eth0#name [fd00::7]:853%eth0#dns.example fe80::1%eth0#router [fe80::2]:9953%eth0#local"
	s.OK("resolvectl dnsovertls", "Global: yes")
	if err := ApplyNetwork(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if got := verdict(t, s.nftLoaded, packet{uid: 992, owned: true, proto: "udp", dst: netip.MustParseAddrPort("[fe80::2]:9953")}); got != "accept" {
		t.Error("custom link-local resolver did not receive UDP")
	}
	for _, tc := range []struct {
		uid       uint32
		dst, want string
	}{
		{1001, "10.1.2.3:9053", "accept"}, {1001, "[fd00::7]:853", "accept"}, {992, "[fe80::1]:853", "accept"}, {1001, "[fe80::1]:853", "reject"}, {992, "[fe80::2]:853", "reject"},
	} {
		if got := verdict(t, s.nftLoaded, packet{uid: tc.uid, owned: true, proto: "tcp", dst: netip.MustParseAddrPort(tc.dst)}); got != tc.want {
			t.Errorf("%d %s got %s", tc.uid, tc.dst, got)
		}
	}
}

func TestInternetOnlyWarnBeforeLoad(t *testing.T) {
	s, e := networkBox(t)
	s.AddFile(resolvConfPath, "nameserver 127.0.0.1\n", 0644)
	s.AddFile("/etc/dnsmasq.d/office.conf", "server=192.168.3.1\n", 0644)
	s.AddFile("/etc/apt/sources.list", "deb https://10.1.1.4/ubuntu noble main\n", 0644)
	var out strings.Builder
	e.Log = &out
	s.OnFunc("nft -f ", func(c system.Cmd) (system.Result, error) {
		if !strings.Contains(out.String(), "local forwarder depends on 192.168.3.1:53") || strings.Contains(out.String(), "10.1.1.4:443") {
			t.Error("missing forwarder warning or allowed mirror reported", out.String())
		}
		return s.run(c)
	})
	if err := ApplyNetwork(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "keelbox network testbox --allow 192.168.3.1:53") != 1 {
		t.Errorf("missing or repeated forwarder command: %s", out.String())
	}
}

func TestInternetOnlySnapshotRecovery(t *testing.T) {
	s, e := networkBox(t)
	s.netLinks = "bad"
	watchTick(t, e)
	if !strings.Contains(s.content(snap.Path), "interface addresses") {
		t.Error("snapshot lost the cause of the failure")
	}
	s.netLinks = `[{"ifname":"eth0","addr_info":[{"local":"203.0.113.7","prefixlen":24}]}]`
	if err := logbook.Append(s, logbook.Record{Box: e.Cfg.Box, Release: e.M.Release, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	watchTick(t, e)
	if strings.Contains(s.content(snap.Path), "refresh_error") {
		t.Fatal("stale refresh error")
	}
}

func TestInternetOnlyLiveNetwork(t *testing.T) {
	s, e := networkBox(t)
	if n := NetworkStatus(t.Context(), e); n.Drift || n.Outbound != config.InternetOnly || len(n.Targets) != 4 {
		t.Fatal(n)
	}
	s.nftLoaded = strings.Replace(s.nftLoaded, "meta skuid != 0 counter jump outbound", "meta skuid != 0 counter return", 1)
	if n := NetworkStatus(t.Context(), e); !n.Drift || n.Outbound == config.InternetOnly || len(n.Targets) != 0 {
		t.Fatal("only the probe still uses the chain", n)
	}
}

func TestInternetOnlyLocalForwarder(t *testing.T) {
	s, e := networkBox(t)
	s.AddFile(resolvConfPath, "nameserver 127.0.0.1\n", 0644)
	s.netDNS = "Link 2 (eth0): 192.168.1.1"
	for _, it := range ServiceWarnings(t.Context(), e) {
		if it.Subject == "dns" && strings.Contains(it.Hint, "keelbox network testbox --allow 192.168.1.1:53") {
			return
		}
	}
	t.Fatal("no hint for the local forwarder's upstream")
}

func TestNetworkRefreshRepairsBaseTable(t *testing.T) {
	s, e := networkBox(t)
	e.Cfg.Host.Firewall.Outbound = config.OutboundOpen
	if err := ApplyNetwork(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if err := logbook.Append(s, logbook.Record{Box: e.Cfg.Box, Release: e.M.Release, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	for _, active := range []bool{true, false} {
		s.nftLoaded = ""
		s.units[agentNetName] = active
		if err := RefreshOutbound(t.Context(), e); err != nil || s.nftLoaded != s.content(agentNetRules) {
			t.Fatalf("missing base table with active=%v: %v", active, err)
		}
	}
}

func TestOutboundKeepsExistingSSHAndUFW(t *testing.T) {
	s := newNetworkSim(t)
	s.units["ssh.socket"] = true
	s.OK("systemctl show -p Listen", "ActiveState=active\nListen=[::]:2022 (Stream) 0.0.0.0:2222 (Stream)\n")
	s.ufw["enable"] = true
	owner := []string{"ufw allow from 203.0.113.5", "ufw limit 2222/tcp", "ufw deny out to 192.168.1.9 port 443 proto tcp"}
	s.ufwAdded = slices.Clone(owner)
	e := simEnv(t, s, testConfig(t, internetConfig+"access: {tailscale: {enabled: false}}\n"))
	ctx := t.Context()
	applyVia(t, e, "203.0.113.5 50000 192.0.2.10 2022", "admin")
	for _, mode := range []string{config.InternetOnly, config.OutboundOpen, config.InternetOnly} {
		e.Cfg.Host.Firewall.Outbound = mode
		if err := ApplyNetwork(ctx, e); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(s.ufwAdded, owner) || s.Ran("ufw default") || s.Ran("ufw allow") {
			t.Fatalf("%s changed the owner's firewall: %v", mode, s.ufwAdded)
		}
		if n := NetworkStatus(ctx, e); n.Drift || n.Outbound != mode {
			t.Fatalf("%s: %+v", mode, n)
		}
		if f := verifyAgentNet(ctx, e); f.Level != engine.LevelOK {
			t.Fatal(f.Detail)
		}
		for _, port := range []string{"2022", "2222", "22"} {
			p := packet{owned: true, uid: 1001, proto: "tcp", local: true, out: "lo", dst: netip.MustParseAddrPort("127.0.0.1:" + port)}
			if got := verdict(t, s.nftLoaded, p); (got == "reject") != (port != "22") {
				t.Errorf("%s: local connection to %s got %s", mode, port, got)
			}
		}
	}
}

func TestPlanRemovingLiveLimit(t *testing.T) {
	s, e := networkBox(t)
	for _, extra := range []string{"", "host: {firewall: {outbound: open}}\n"} {
		e.Cfg = testConfig(t, extra)
		st, err := agentNetRulesStep(e.Cfg.Users.Agent.Name).Check(t.Context(), e)
		if err != nil || st.OK || !strings.Contains(st.Detail, "remove the internet-only limit") {
			t.Errorf("plan %v %v", st, err)
		}
		it, ok := impactItem(impactOf(t, s, extra), "internet-only")
		if !ok || !strings.Contains(it.Detail, "internet-only limit") || !strings.Contains(it.Hint, "keelbox network testbox --internet-only") {
			t.Errorf("impact %+v", it)
		}
	}
}

func TestApplyCannotLiftLiveOrAppliedLimit(t *testing.T) {
	s, e := networkBox(t)
	limited := s.content(ConfigPath)
	live := s.nftLoaded
	e.Cfg = testConfig(t, "host: {firewall: {outbound: open}}\n")
	if err := ApplyNetwork(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	open, base := s.content(ConfigPath), s.nftLoaded
	for _, pair := range []struct{ applied, table string }{{open, live}, {limited, base}, {limited, ""}} {
		s.AddFile(ConfigPath, pair.applied, 0600)
		s.nftLoaded = pair.table
		for _, extra := range []string{"", "host: {firewall: {outbound: open}}\n"} {
			e.Cfg = testConfig(t, extra)
			err := CheckOutbound(t.Context(), e)
			if err == nil || !strings.Contains(err.Error(), "keelbox network testbox --internet-only") || !strings.Contains(err.Error(), "keelbox network testbox --open") {
				t.Errorf("applied limit %t, live limit %t, config %q: %v", pair.applied == limited, pair.table == live, extra, err)
			}
		}
	}
}

func TestInternetOnlyIPv6OnLink(t *testing.T) {
	s, e := networkBox(t)
	s.netRoutes6 = `[{"dst":"2001:db8:4::/64","dev":"eth1","protocol":"kernel"},
		{"dst":"2001:db8:5::/64","dev":"eth1","protocol":"static"},
		{"dst":"2001:db8:6::/64","dev":"eth1","protocol":"static","gateway":"fe80::1"},
		{"dst":"2001:db8:7::/64","dev":"wg0","protocol":"kernel"}]`
	if err := ApplyNetwork(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	for dst, want := range map[string]string{"[2001:db8:4::1]:80": "reject", "[2001:db8:5::1]:80": "reject", "[2001:db8:6::1]:80": "accept", "[2001:db8:7::1]:80": "accept", "168.63.129.16:80": "accept", "[64:ff9b::c0a8:101]:80": "accept"} {
		if got := verdict(t, s.nftLoaded, packet{owned: true, uid: 1001, proto: "tcp", dst: netip.MustParseAddrPort(dst)}); got != want {
			t.Errorf("%s: %s, want %s", dst, got, want)
		}
	}
}

func TestOutboundRepairChecksLiveLimit(t *testing.T) {
	s, e := networkBox(t)
	e.Cfg = testConfig(t, "")
	s.AddFile(ConfigPath, "version: [", 0600)
	err := CheckOutbound(t.Context(), e)
	if err == nil || !strings.Contains(err.Error(), "keelbox ssh testbox --admin") ||
		!strings.Contains(err.Error(), "sudo mv "+ConfigPath+" "+ConfigPath+".bad") ||
		!strings.HasSuffix(err.Error(), "keelbox apply testbox") {
		t.Fatalf("Missing repair instructions. Got %v.", err)
	}
	delete(s.Files, ConfigPath)
	if err := CheckOutbound(t.Context(), e); err == nil || !strings.Contains(err.Error(), "keelbox network testbox --open") {
		t.Fatalf("Moving the broken copy must leave the live limit in force. Got %v.", err)
	}
}

func TestNetworkFailureAfterPartialChange(t *testing.T) {
	const retry = "keelbox network testbox --remove '[fd00::1]:443'"
	for _, err := range []error{
		errors.New("saving the applied config failed"),
		networkIssue("Cannot read connected networks. Check ip route show and run keelbox apply testbox"),
		errors.Join(errors.New("change rolled back. Run keelbox apply testbox"), errors.New("logbook failed")),
	} {
		got := NetworkFailure(err, "testbox", retry)
		if strings.Contains(got, "keelbox apply") || strings.Count(got, retry) != 1 || !strings.HasSuffix(got, retry) {
			t.Errorf("Expected one retry after the diagnosis. Got %s.", got)
		}
	}
	if got := NetworkFailure(errors.New("refresh failed"), "testbox", ""); !strings.HasSuffix(got, "keelbox apply testbox") {
		t.Errorf("A watch failure should still suggest apply. Got %s.", got)
	}
}
