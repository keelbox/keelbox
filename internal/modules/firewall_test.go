package modules

import (
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/system"
)

func TestUFWOrderedSSH(t *testing.T) {
	const own = "allow 22/tcp comment 'keelbox ssh'"
	const v6 = "2001:db8::2 50000 2001:db8::1 22"
	for _, tt := range []struct {
		rules, session string
		stop, add      bool
	}{
		{"allow OpenSSH", overPublic, false, false},
		{"allow 'Nginx Full';allow 80,443/tcp", overPublic, false, true},
		{"allow 21:23,80/tcp", overPublic, false, false},
		{"allow from 10.0.0.0/8;deny from 198.51.100.7", overPublic, true, false},
		{"deny out 22/tcp;route reject in on eth0 to any port 22;allow Unknown", overPublic, false, true},
		{"deny from 203.0.113.5;" + own, overPublic, true, false},
		{own + ";deny from 203.0.113.5", overPublic, false, false},
		{"reject from 2001:db8::/32;" + own, overPublic, false, false},
		{"reject from 2001:db8::/32;" + own, v6, true, false},
		{"allow from 2001:db8::/32 to any port 22 proto tcp;deny 22/tcp", v6, false, false},
		{"deny in on tailscale0;" + own, overPublic, false, false},
		{"allow in on tailscale0", overPublic, true, false},
		{"deny in on eth0 to any port 80,443 proto tcp", overPublic, false, true},
		{"allow from 203.0.113.5;reject 22/tcp", overPublic, false, false},
		{"deny from 203.0.113.5 to 192.0.2.11;" + own, overPublic, false, false},
		{"deny to 2001:db8::1 port 22 proto tcp", overPublic, false, true},
		{"limit in on eth0 to any app Unknown", overPublic, true, false},
		{"allow OpenSSH;deny in on eth0 to any app Unknown", overPublic, false, false},
		{"deny from 198.51.100.7 to any app Unknown", overPublic, false, true},
	} {
		t.Run(tt.rules+tt.session, func(t *testing.T) {
			s := newSim(t)
			s.ufw["enable"] = true
			s.OK("ufw app info OpenSSH", "Profile: OpenSSH\nPort:\n  22/tcp\n")
			s.OK("ufw app info Nginx Full", "Profile: Nginx Full\nPorts:\n  80,443/tcp\n")
			s.Fail("ufw app info Unknown")
			for _, r := range strings.Split(tt.rules, ";") {
				s.ufwAdded = append(s.ufwAdded, "ufw "+r)
			}
			e := simEnv(t, s, testConfig(t, ""))
			e.SSHConnection = tt.session
			st, err := firewallStep().Check(t.Context(), e)
			if (err != nil) != tt.stop || strings.Contains(st.Detail, "allow 22/tcp") != tt.add {
				t.Fatalf("plan %q, error %v", st.Detail, err)
			}
		})
	}
}

func TestUFWOwnerAndTailnet(t *testing.T) {
	s := newSim(t)
	owner := []string{"ufw allow 80,443/tcp", "ufw allow from 10.0.0.0/8", "ufw deny from 198.51.100.7"}
	s.ufwAdded = slices.Clone(owner)
	s.ufw["ssh"], s.ufw["enable"] = true, true
	e := simEnv(t, s, testConfig(t, "host: {firewall: {allow: [{name: app, port: 443}]}}\n"))
	if st, err := firewallStep().Check(t.Context(), e); err != nil || !strings.Contains(st.Detail, "allow in on tailscale0 comment keelbox tailnet") {
		t.Errorf("plan %q, error %v", st.Detail, err)
	}
	applyVia(t, e, overPublic, "admin")
	if !s.ufw["tailscale0"] || len(managedAllows(strings.Join(s.ufwAdded, "\n"))) != 4 {
		t.Fatalf("missing rules %v", s.ufwAdded)
	}
	s.tailscale = "Running"
	e.Cfg = testConfig(t, "")
	applyVia(t, e, overTailnet, "admin")
	if !s.publicSSHClosed(t) || !slices.Equal(owner, s.ufwAdded) {
		t.Fatalf("owner rules changed or managed rules left behind: %v", s.ufwAdded)
	}
	if res := applyVia(t, e, overTailnet, "admin"); len(res.Changes) > 0 {
		t.Errorf("second apply: %v", res.Changes)
	}
}

func TestUFWOwnerTailnet(t *testing.T) {
	for _, action := range []string{"allow", "deny"} {
		s := newSim(t)
		s.tailscale = "Running"
		s.ufw["enable"], s.ufw["ssh"] = true, true
		s.ufwAdded = []string{"ufw " + action + " in on tailscale0 to any port 22 proto tcp"}
		e := simEnv(t, s, testConfig(t, ""))
		e.SSHConnection = overTailnet
		st, err := firewallStep().Check(t.Context(), e)
		if (err != nil) != (action == "deny") || strings.Contains(st.Detail, "keelbox tailnet") || action == "allow" && !strings.Contains(st.Detail, "delete allow 22/tcp") {
			t.Errorf("plan %q, error %v", st.Detail, err)
		}
	}
}

func TestUFWInactiveSSH(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{"ufw limit 22/tcp"}
	e := simEnv(t, s, testConfig(t, ""))
	applyVia(t, e, overPublic, "admin")
	if !s.ufw["enable"] || s.ufw["ssh"] || s.ufwAdded[0] != "ufw limit 22/tcp" {
		t.Errorf("changed SSH limit or left UFW off")
	}
}

func TestFirewallPersistentPackages(t *testing.T) {
	for _, pkg := range []string{"iptables-persistent", "netfilter-persistent"} {
		s := newSim(t)
		s.pkgs[pkg] = "1"
		s.conflicts = map[string][]string{"ufw": {pkg}}
		e := simEnv(t, s, testConfig(t, ""))
		e.Adopt = true
		items := impactOf(t, s, "")
		before := s.Paths()
		_, err := engine.Apply(t.Context(), e, All())
		if err == nil || s.Ran("apt-get") || !slices.Equal(before, s.Paths()) {
			t.Errorf("failed to stop before changes for %s: %v", pkg, err)
			continue
		}
		var review string
		for _, it := range items {
			if it.Subject == "access check" {
				review = it.Detail
			}
		}
		for _, want := range []string{"saved", pkg, "host.firewall.enabled: false", "sudo apt remove", "keelbox apply testbox"} {
			if !strings.Contains(err.Error(), want) || !strings.Contains(review, want) {
				t.Errorf("missing %s in %v or %s", want, err, review)
			}
		}
	}
	s := newSim(t)
	s.pkgs["netfilter-persistent"] = "1"
	e := simEnv(t, s, testConfig(t, "host: {packages: [ufw], firewall: {enabled: false}}\n"))
	applyVia(t, e, overPublic, "admin")
	if s.pkgs["ufw"] != "" || s.Ran("ufw ") {
		t.Error("installed or ran UFW with firewall off")
	}
}

func TestRemovedPackages(t *testing.T) {
	s := newSim(t)
	s.Fail("ufw status verbose")
	s.OK("dpkg-query", "ufw rc\niptables-persistent rc\nnetfilter-persistent rc\n")
	e := simEnv(t, s, testConfig(t, ""))
	if err := CheckAccess(t.Context(), e); err != nil {
		t.Fatal(err)
	}
}

func TestLocalWithoutSSHD(t *testing.T) {
	s := newSim(t)
	s.ufw["enable"] = true
	s.ufwAdded = []string{"ufw allow in on docker0"}
	delete(s.pkgs, "openssh-server")
	s.units["ssh.socket"] = false
	s.OnFunc("sshd -T", func(c system.Cmd) (system.Result, error) {
		if s.pkgs["openssh-server"] == "" {
			return failed(c)
		}
		return s.run(c)
	})
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection = ""
	inv := inventory.Collect(t.Context(), s)
	if !slices.Equal(inv.SSHD.Ports, []int{22}) {
		t.Errorf("review shows %v", inv.SSHD.Ports)
	}
	if err := CheckAccess(t.Context(), e); err != nil {
		t.Error(err)
	}
	e.SSHConnection = overPublic
	if err := CheckAccess(t.Context(), e); err == nil {
		t.Fatal("ignored unreadable sshd during an SSH session")
	}
	e.SSHConnection = ""
	_, items := engine.Impact(t.Context(), e, All(), inv)
	if !slices.ContainsFunc(items, func(it engine.ImpactItem) bool {
		return strings.Contains(it.Detail, "OpenSSH Server") && strings.Contains(it.Detail, "keys only")
	}) || s.has(sshdDropIn) {
		t.Error("Review must describe key-only installation without changing sshd.")
	}
	attempts := 0
	s.OnFunc("apt-get", func(c system.Cmd) (system.Result, error) {
		if slices.Contains(c.Args, "openssh-server") {
			attempts++
			if !strings.HasPrefix(s.content(sshdDropIn), sshdConfig("agent")) {
				t.Errorf("SSH lacks key-only settings on install attempt %d.", attempts)
			}
			if attempts == 1 {
				return failed(c)
			}
		}
		return s.run(c)
	})
	if _, err := engine.Apply(t.Context(), e, All()); err == nil {
		t.Fatal("The first installation should fail.")
	}
	if managedAccount(e, "agent", system.User{Name: "agent"}) {
		t.Error("Preparing SSH before installation must not approve an existing agent account on retry.")
	}
	applyVia(t, e, "", "ubuntu")
	applyVia(t, e, "", "ubuntu")
	if attempts != 2 || s.pkgs["openssh-server"] == "" || !s.ufw["ssh"] || !strings.HasPrefix(s.content(sshdDropIn), sshdConfig("agent")) {
		t.Error("Local installation did not start with key-only SSH.")
	}
}

func TestUFWIPv6Order(t *testing.T) {
	s := newSim(t)
	s.ufw["enable"], s.ufw["ssh"] = true, true
	// show added prints shared IPv4 and IPv6 rules once, in IPv4 order.
	s.ufwAdded = []string{"ufw reject from 2001:db8::/32"}
	s.AddFile("/etc/ufw/user6.rules", "### tuple ### reject any any ::/0 any 2001:db8::/32 in\n### tuple ### allow tcp 22 ::/0 any ::/0 in comment=6b65656c626f7820737368\n", 0600)
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection = "2001:db8::2 50000 2001:db8::1 22"
	if err := CheckAccess(t.Context(), e); err == nil {
		t.Fatal("ignored earlier IPv6 reject")
	}
	e.SSHConnection = overPublic
	if err := CheckAccess(t.Context(), e); err != nil {
		t.Errorf("IPv6 reject blocked IPv4: %v", err)
	}
}

func TestUFWOwnerEndpoint(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{"ufw deny from 10.0.0.0/8 to any port 443 proto tcp comment 'owner'"}
	e := simEnv(t, s, testConfig(t, "host: {firewall: {allow: [{port: 443}]}}\n"))
	applyVia(t, e, overPublic, "admin")
	if len(s.ufwAdded) != 4 || s.Ran("ufw allow from 10.0.0.0/8") {
		t.Fatalf("must keep deny and add other networks: %v", s.ufwAdded)
	}
}

func TestUFWImpactProfiles(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{"ufw allow 'Nginx Full'", "ufw allow 8080,8090:8099/tcp"}
	s.OK("ufw app info Nginx Full", "Profile: Nginx Full\nPorts:\n  80,443/tcp\n")
	u := inventory.Collect(t.Context(), s).UFW
	if !u.Admit(443, "tcp") || !u.Admit(8091, "tcp") || u.Admit(8091, "udp") {
		t.Fatalf("impact missed ports: %v", u)
	}
}

func TestUFWInterfaceAndHostRules(t *testing.T) {
	s := newSim(t)
	s.OK("ip -o addr show", "2: enp1s0    inet 192.0.2.10/24 scope global enp1s0\n")
	s.ufwAdded = []string{
		"ufw deny in on br0 to any port 22 proto tcp",
		"ufw allow in on enp1s0 log to any port 22 proto tcp",
		"ufw allow from 192.0.2.13 to any port 8123 proto tcp comment 'keelbox allow home'",
		"ufw limit from 192.0.2.14 to any port 8123 proto tcp",
	}
	e := simEnv(t, s, testConfig(t, "host: {firewall: {allow: [{name: home, port: 8123, from: 192.0.2.13/32}, {name: other, port: 8123, from: 192.0.2.14/32}]}}\n"))
	e.SSHConnection = overPublic
	if st, err := firewallStep().Check(t.Context(), e); err != nil || strings.Contains(st.Detail, "allow 22/tcp") {
		t.Errorf("incorrect SSH plan %+v, %v", st, err)
	}
	if st, err := firewallAllowStep().Check(t.Context(), e); err != nil || !st.OK {
		t.Errorf("single host rules changed: %+v, %v", st, err)
	}
}

func TestUFWStaleLANRule(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{"ufw allow from 203.0.113.0/24 to any port 22 proto tcp comment 'keelbox allow old'", "ufw deny 22/tcp"}
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection = overPublic
	if err := CheckAccess(t.Context(), e); err == nil {
		t.Fatal("relied on a service exception scheduled for deletion")
	}
}

func TestExistingLANSSH(t *testing.T) {
	s := newSim(t)
	s.ufw["enable"] = true
	s.ufwAdded = []string{
		"ufw allow from 203.0.113.5",
		"ufw allow from 192.168.0.0/16 to any port 22 proto tcp comment 'keelbox allow ssh-lan'",
		"ufw deny 22/tcp",
	}
	e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
	applyVia(t, e, "192.168.1.2 50000 192.168.1.3 22", "admin")
	if s.ufw["ssh"] || s.Ran("ufw allow from") || s.Ran("ufw delete") {
		t.Fatal("The existing LAN login should work without changing the SSH rules.")
	}
	e.Cfg = testConfig(t, "")
	if err := CheckAccess(t.Context(), e); err == nil {
		t.Error("The LAN rule is due for removal and cannot prove continued access.")
	}
}

func TestOwnerSSHScope(t *testing.T) {
	for _, rule := range []string{"allow in on tailscale0", "allow from 203.0.113.5", "allow in on tailscale0 to any port 22 proto tcp", "allow from 203.0.113.5 comment 'keelbox ssh'"} {
		for _, mode := range []string{"auto", "open", "lan", "closed"} {
			t.Run(rule+"/"+mode, func(t *testing.T) {
				s := newSim(t)
				s.tailscale = "Running"
				s.ufw["enable"] = true
				s.ufwAdded = []string{"ufw " + rule}
				e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: "+mode+"}}\n"))
				session := overTailnet
				if strings.Contains(rule, "from") {
					session = overPublic
				}
				applyVia(t, e, session, "ubuntu")
				applyVia(t, e, overTailnet, "admin")
				applyVia(t, e, "", "")
				e.Cfg = testConfig(t, "host: {firewall: {public_ssh: open}}\n")
				applyVia(t, e, overTailnet, "admin")
				if s.Ran("ufw allow 22/tcp") || s.Ran("ufw allow from") || s.Ran("ufw delete") || !slices.Equal(s.ufwAdded, []string{"ufw " + rule}) {
					t.Fatalf("The owner rule was widened or replaced. Got %v.", s.ufwAdded)
				}
			})
		}
	}
}

func TestUFWRouteAndWildcard(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{"ufw route allow in on tailscale0 out on eth0"}
	e := simEnv(t, s, testConfig(t, ""))
	st, err := firewallStep().Check(t.Context(), e)
	if err != nil || !strings.Contains(st.Detail, "keelbox tailnet") {
		t.Errorf("A route hid the inbound rule. Got %v, %v.", st, err)
	}
	s.OK("ip -o addr show", "2: eth0 inet 192.0.2.10/24\n")
	s.ufwAdded = []string{"ufw deny in on eth+", "ufw allow 22/tcp"}
	if err := CheckAccess(t.Context(), e); err == nil {
		t.Error("The wildcard deny should match eth0.")
	}
	s.ufwAdded = []string{"ufw allow in on eth+ to any port 22", "ufw deny 22/tcp"}
	if err := CheckAccess(t.Context(), e); err != nil {
		t.Error(err)
	}
}

func TestSSHPlanAndRemedy(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	e.Facts.InvokingUser = "ubuntu"
	st, err := firewallStep().Check(t.Context(), e)
	if err != nil || !strings.Contains(st.Detail, "password") || !strings.Contains(st.Detail, "anywhere") {
		t.Errorf("Missing password warning. Got %+v, %v.", st, err)
	}
	s.ufw["enable"], s.ufw["tailscale0"] = true, true
	for _, conn := range []string{overPublic, "2001:db8::2 50000 2001:db8::1 22"} {
		e.SSHConnection = conn
		fix := "sudo ufw prepend allow from " + strings.Fields(conn)[0] + " to any port 22 proto tcp"
		s.ufwAdded = []string{"ufw deny 22/tcp"}
		if err := CheckAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), fix) {
			t.Errorf("Expected %s. Got %v.", fix, err)
		}
		s.ufwAdded = []string{"ufw limit 22/tcp"}
		st, err := firewallStep().Check(t.Context(), e)
		if err != nil || !st.OK || !strings.Contains(st.Detail, "sixth") || !strings.Contains(st.Detail, "30 seconds") || !strings.Contains(st.Detail, fix) {
			t.Errorf("Missing limit warning. Got %+v, %v.", st, err)
		}
		_, items := engine.Impact(t.Context(), e, All(), inventory.Collect(t.Context(), s))
		if !slices.ContainsFunc(items, func(i engine.ImpactItem) bool { return i.Subject == "ufw" && strings.Contains(i.Detail, fix) }) {
			t.Error("Review omitted the exception for this address.")
		}
	}
	e.SSHConnection = ""
	st, err = firewallStep().Check(t.Context(), e)
	if err != nil || !strings.Contains(st.Detail, "sixth") || !strings.Contains(st.Detail, "prepend allow from ADDRESS") {
		t.Errorf("The console plan omitted the limit. Got %+v, %v.", st, err)
	}
}

func TestLocalSSHWithOldConfig(t *testing.T) {
	const include = "Include /etc/ssh/sshd_config.d/*.conf"
	for _, old := range []string{"", "# " + include + "\n", "PasswordAuthentication yes\n" + include + "\n"} {
		s := newSim(t)
		delete(s.pkgs, "openssh-server")
		s.units["ssh.socket"] = false
		s.Fail("sshd -T")
		s.AddFile("/etc/ssh/sshd_config", old, 0644)
		e := simEnv(t, s, testConfig(t, ""))
		e.SSHConnection = ""
		inv := inventory.Collect(t.Context(), s)
		_, items := engine.Impact(t.Context(), e, All(), inv)
		if inv.SSHD.NewServer || slices.ContainsFunc(items, func(i engine.ImpactItem) bool {
			return strings.Contains(i.Detail, "from the first start")
		}) {
			t.Errorf("Review promised key-only SSH with %q.", old)
		}
		if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), include) || !strings.Contains(err.Error(), "first") || s.Ran("apt-get") || s.ufw["ssh"] || s.has(sshdDropIn) {
			t.Errorf("Setup must stop before installation and explain the first directive. Got %v.", err)
		}
		s.AddFile("/etc/ssh/sshd_config", "# Local settings\n\n  "+include+"\nPasswordAuthentication yes\n", 0644)
		if err := CheckAccess(t.Context(), e); err != nil {
			t.Error(err)
		}
	}
}

func TestLocalUFWPermissions(t *testing.T) {
	const addrs = "1: lo inet 127.0.0.1/8\n2: docker0 inet 172.17.0.1/16\n3: veth1@if2 inet6 fd01::1/64\n"
	for _, spec := range []string{
		"in on lo", "in on docker0", "in on docker+", "in on br-test", "in on veth1", "in on virbr0",
		"in on lxdbr0", "in on incusbr0", "in on podman0", "in on cni0", "in on flannel.1",
		"from 127.0.0.2", "from 127.0.0.0/8", "from ::1", "from 172.17.0.0/16", "from 172.17.2.0/24", "from fd01::2",
	} {
		t.Run(spec, func(t *testing.T) {
			s := newSim(t)
			s.OK("ip -o addr show", addrs)
			s.ufw["enable"] = true
			s.ufwAdded = []string{"ufw allow " + spec}
			e := simEnv(t, s, testConfig(t, ""))
			e.SSHConnection = ""
			st, err := firewallStep().Check(t.Context(), e)
			if err != nil || !strings.Contains(st.Detail, "allow 22/tcp comment keelbox ssh") {
				t.Errorf("The console install needs a login from another computer. Got %v and %v.", st, err)
			}
		})
	}
	for _, spec := range []string{"in on eth0", "from 172.16.0.0/12", "from 172.18.0.0/16", "from fd01::/48", "in on docker0 to any port 22"} {
		s := newSim(t)
		s.OK("ip -o addr show", addrs)
		s.ufw["enable"] = true
		s.ufwAdded = []string{"ufw allow " + spec}
		e := simEnv(t, s, testConfig(t, ""))
		e.SSHConnection = ""
		if st, err := firewallStep().Check(t.Context(), e); err != nil || strings.Contains(st.Detail, "allow 22/tcp comment keelbox ssh") {
			t.Errorf("The owner rule %q must stand. Got %v and %v.", spec, st, err)
		}
	}
}

func TestSSHWithLocalUFWRule(t *testing.T) {
	for _, rule := range []string{"ufw allow in on docker0", "ufw allow in on lo", "ufw allow from 172.17.0.0/16"} {
		t.Run(rule, func(t *testing.T) {
			s := newSim(t)
			s.OK("ip -o addr show", "2: docker0 inet 172.17.0.1/16\n3: eth0 inet 192.168.1.3/24\n")
			s.ufwAdded = []string{rule}
			s.tailscale = "Running"
			e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
			applyVia(t, e, "192.168.1.2 50000 192.168.1.3 22", "admin")
			applyVia(t, e, overTailnet, "admin")
			if !s.publicSSHClosed(t) || len(managedAllows(strings.Join(s.ufwAdded, "\n"))) != 4 {
				t.Errorf("The LAN lost SSH. Got %v.", s.ufwAdded)
			}
			e.Cfg = testConfig(t, "")
			e.Adopt = true
			applyVia(t, e, overTailnet, "admin")
			if f := publicSSHFinding(e, "public-ssh-firewall"); f.Level != engine.LevelOK {
				t.Errorf("A local rule should not admit outside traffic. Got %+v.", f)
			}
			s.tailscale = "Stopped"
			applyVia(t, e, "", "")
			if !s.ufw["ssh"] || s.has(sshdTailnetOnly) {
				t.Error("The console apply did not restore SSH after losing the tailnet.")
			}
			s.tailscale = "Running"
			applyVia(t, e, overTailnet, "admin")
			e.Cfg = testConfig(t, "host: {firewall: {public_ssh: open}}\n")
			applyVia(t, e, overTailnet, "admin")
			if !s.ufw["ssh"] || s.has(sshdTailnetOnly) || !slices.Equal(s.ufwAdded, []string{rule}) {
				t.Errorf("The explicit request to open SSH failed. Got %v.", s.ufwAdded)
			}
		})
	}
}

func TestManagedSSHAllowsLAN(t *testing.T) {
	s := newSim(t)
	s.ufw["enable"], s.ufw["ssh"] = true, true
	s.ufwAdded = []string{"ufw allow from 203.0.113.5"}
	e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
	if st, err := firewallAllowStep().Check(t.Context(), e); err != nil || !strings.Contains(st.Detail, "192.168.0.0/16 22/tcp") {
		t.Errorf("The managed SSH rule already admits the LAN. Got %v and %v.", st, err)
	}
}

func TestRestrictedPublicSSH(t *testing.T) {
	for _, rule := range []string{"ufw allow in on tailscale0", "ufw allow from 203.0.113.5", "ufw allow from 192.168.1.0/24 to any port 22 proto tcp"} {
		t.Run(rule, func(t *testing.T) {
			s := newSim(t)
			s.tailscale = "Running"
			s.ufw["enable"] = true
			s.ufwAdded = []string{rule}
			e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
			applyVia(t, e, overTailnet, "admin")
			if !strings.Contains(rule, "192.168.") {
				for _, f := range verifyPublicSSH(t.Context(), e) {
					if strings.Contains(f.Detail, "open to the LAN") || strings.Contains(f.Detail, "from the LAN") {
						t.Errorf("Doctor claimed LAN access. Got %+v.", f)
					}
				}
			}
			e.Cfg = testConfig(t, "host: {firewall: {public_ssh: open}}\n")
			st, err := firewallStep().Check(t.Context(), e)
			if err != nil {
				t.Fatal(err)
			}
			applyVia(t, e, overTailnet, "admin")
			rec, ok := ReadPublicSSHStatus(s)
			if !ok || rec.State != "restricted" || s.ufw["ssh"] || s.has(sshdTailnetOnly) {
				t.Errorf("The owner's UFW restriction must remain visible. Got %+v.", rec)
			}
			f := publicSSHFinding(e, "public-ssh")
			for _, msg := range []string{st.Detail, f.Detail} {
				if !strings.Contains(msg, "No rule admits other networks") || !strings.Contains(msg, "sudo ufw prepend allow from ADDRESS to any port 22 proto tcp") || strings.Contains(msg, "open subject") {
					t.Errorf("The plan and doctor must explain how to admit another source. Got %q.", msg)
				}
			}
			if f.Level != engine.LevelWarn || len(applyVia(t, e, overTailnet, "admin").Changes) != 0 {
				t.Error("Expected a warning without further changes.")
			}
		})
	}
}

func TestLocalSSHFirstStart(t *testing.T) {
	for _, state := range []string{"absent", "iU", "iF", "ii"} {
		t.Run(state, func(t *testing.T) {
			s := newSim(t)
			s.units["ssh.socket"] = false
			if state != "absent" {
				s.AddFile("/usr/sbin/sshd", "", 0755)
			}
			if state != "ii" {
				delete(s.pkgs, "openssh-server")
			}
			if state == "iF" || state == "ii" {
				s.AddFile("/etc/ssh/sshd_config", "Include /etc/ssh/sshd_config.d/*.conf\nPasswordAuthentication yes\n", 0644)
			}
			s.OnFunc("dpkg-query", func(c system.Cmd) (system.Result, error) {
				r, err := s.run(c)
				if state != "absent" && s.pkgs["openssh-server"] == "" && slices.Contains(c.Args, "openssh-server") {
					r.Stdout += "openssh-server " + state + "\n"
				}
				return r, err
			})
			s.OnFunc("sshd -T", func(c system.Cmd) (system.Result, error) {
				if s.pkgs["openssh-server"] == "" && state != "iF" {
					return failed(c)
				}
				return s.run(c)
			})
			e := simEnv(t, s, testConfig(t, ""))
			e.SSHConnection = ""
			if state == "iU" {
				// On 24.04 the removed server's socket can survive the unpack.
				s.units["ssh.socket"] = true
				err := CheckAccess(t.Context(), e)
				if err == nil || !strings.Contains(err.Error(), "sudo systemctl stop ssh.socket at the machine itself") ||
					strings.Contains(err.Error(), "dpkg --configure") || s.has(sshdDropIn) || s.Ran("apt-get") {
					t.Fatalf("Expected the console fix before setup. Got %v.", err)
				}
				s.units["ssh.socket"] = false
			}
			if err := CheckAccess(t.Context(), e); err != nil || s.has(sshdDropIn) {
				t.Fatalf("Review must plan the first start without changing SSH. Got %v.", err)
			}
			// The package can start SSH and then fail. The next run sees
			// a configured package and a running listener.
			started := false
			s.OnFunc("apt-get", func(c system.Cmd) (system.Result, error) {
				if !started && slices.Contains(c.Args, "install") {
					if s.content(sshdDropIn) != string(initialSSHFile("agent").Content) {
						t.Fatal("The first package operation could start SSH with password login.")
					}
					started = true
					s.pkgs["openssh-server"] = "1"
					s.units["ssh.socket"] = true
					return failed(c)
				}
				return s.run(c)
			})
			if _, err := engine.Apply(t.Context(), e, All()); err == nil || !started {
				t.Fatalf("Expected interruption after the first start. Got %v.", err)
			}
			for range 2 {
				got := applyVia(t, e, "", "ubuntu")
				if slices.ContainsFunc(got.Deferred, func(c engine.Change) bool { return c.Step == "sshd-hardening" }) ||
					!strings.Contains(s.content(sshdDropIn), "PasswordAuthentication no") {
					t.Fatalf("The retry lost key-only SSH. Got %v.", got.Deferred)
				}
			}
		})
	}
}

func TestLocalSSHOwnerListener(t *testing.T) {
	for _, listener := range []string{"ssh.socket", "ssh.service", "sshd"} {
		t.Run(listener, func(t *testing.T) {
			s := newSim(t)
			s.units["ssh.socket"] = false
			s.units[listener] = true
			if listener == "sshd" {
				s.listening = "LISTEN 0 128 *:22 *:* users:((\"sshd\",pid=5,fd=3))\n"
			}
			s.AddFile("/usr/sbin/sshd", "", 0755)
			s.AddFile("/etc/ssh/sshd_config", "Include /etc/ssh/sshd_config.d/*.conf\nPasswordAuthentication yes\n", 0644)
			e := simEnv(t, s, testConfig(t, ""))
			for range 2 {
				got := applyVia(t, e, "", "ubuntu")
				if s.has(sshdDropIn) || !slices.ContainsFunc(got.Deferred, func(c engine.Change) bool { return c.Step == "sshd-hardening" }) {
					t.Fatal("The owner's existing SSH login must survive the console apply.")
				}
			}
			applyVia(t, e, overPublic, "admin")
			if !s.has(sshdDropIn) {
				t.Fatal("The admin login did not finish SSH hardening.")
			}
		})
	}
}

func TestFirstSSHStartWithLoginOverrides(t *testing.T) {
	for _, tc := range []struct{ name, setting string }{
		{"00-owner.conf", "PasswordAuthentication=yes\n"},
		{"50-custom.conf", "Match User sam\n  PasswordAuthentication yes\n  AuthenticationMethods any\n"},
	} {
		s := newSim(t)
		delete(s.pkgs, "openssh-server")
		s.units["ssh.socket"] = false
		s.Fail("sshd -T")
		dir := "/etc/ssh/sshd_config.d"
		if err := s.MkdirAll(dir, 0755, "root", "root"); err != nil {
			t.Fatal(err)
		}
		s.AddFile(dir+"/"+tc.name, tc.setting, 0644)
		e := simEnv(t, s, testConfig(t, ""))
		e.SSHConnection = ""
		if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), tc.name) || s.Ran("apt-get") {
			t.Errorf("An overriding login policy must stop the first start. Got %v.", err)
		}
	}
}

func TestUFWSSHReviewBeforeTightening(t *testing.T) {
	for _, tt := range []struct {
		name, rule, session, scope string
		active, cut                bool
	}{
		{"single client", "allow from 203.0.113.5 to any port 22 proto tcp", overPublic, "203.0.113.5", false, true},
		{"incoming allow", "allow from 203.0.113.0/24", overPublic, "203.0.113.0/24", true, true},
		{"console", "allow from 192.168.1.5 to any port 22 proto tcp", "", "192.168.1.5", false, true},
		{"deny", "deny 22/tcp", "", "all", false, true},
		{"bridge", "allow in on docker0 to any port 22", "", "docker0", false, true},
		{"interface", "allow in on eth0", "", "eth0", false, true},
		{"full allow", "allow 22/tcp", "", "", false, false},
		{"limit", "limit 22/tcp", "", "", false, false},
		{"other service", "deny 23/tcp", "", "", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSim(t)
			s.ufwAdded = []string{"ufw " + tt.rule}
			if tt.active {
				s.OK("ufw status verbose", "Status: active\nDefault: allow (incoming), allow (outgoing)\n")
			}
			e := simEnv(t, s, testConfig(t, "access: {tailscale: {enabled: false}}\n"))
			e.SSHConnection = tt.session
			plan, items := engine.Impact(t.Context(), e, All(), inventory.Collect(t.Context(), s))
			const fix = "sudo ufw prepend allow from ADDRESS to any port 22 proto tcp"
			cut := ""
			for _, it := range items {
				if it.Group == engine.ImpactCuts && it.Gate && strings.Contains(it.Detail, "SSH") {
					cut += it.Detail
				}
			}
			if (cut != "") != tt.cut || tt.cut && (!strings.Contains(cut, tt.scope) || !strings.Contains(cut, fix)) {
				t.Errorf("Review should explain who loses SSH and how to keep it. Got %q.", cut)
			}
			for _, step := range plan {
				if tt.cut && step.Step == "firewall" && (!strings.Contains(step.Detail, fix) || strings.Contains(step.Detail, "allow 22/tcp comment keelbox ssh")) {
					t.Errorf("The plan overlooked the restriction. Got %+v.", step)
				}
			}
			if s.Ran("ufw --force") || s.Ran("ufw default") {
				t.Fatal("Review changed UFW.")
			}
		})
	}
}

func TestUFWSSHReviewOnlyNewRestrictions(t *testing.T) {
	s := newSim(t)
	s.ufw["enable"] = true
	s.ufwAdded = []string{"ufw allow from 203.0.113.5"}
	for _, it := range impactOf(t, s, "") {
		if it.Gate && strings.Contains(it.Detail, "SSH") {
			t.Errorf("The firewall already restricts SSH. Got %+v.", it)
		}
	}
}

func TestUFWIPv6Session(t *testing.T) {
	const session = "2001:db8::2 50000 2001:db8::1 22"
	for _, value := range []string{"no", "", "unexpected", "Yes", "yes", "YES"} {
		works := value == "yes" || value == "YES"
		s := newSim(t)
		s.AddFile("/etc/default/ufw", "IPV6="+value+"\n", 0644)
		e := simEnv(t, s, testConfig(t, ""))
		e.Adopt = true
		e.SSHConnection = session
		state, err := readUFW(t.Context(), e)
		if err != nil {
			t.Fatal(err)
		}
		if ok, _ := state.admits(e, 22, false, false, true); ok != works {
			t.Errorf("An appended rule gave admission %t for IPV6=%s.", ok, value)
		}
		err = CheckAccess(t.Context(), e)
		if works {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "IPV6=yes") || !strings.Contains(err.Error(), "/etc/default/ufw") || !strings.Contains(err.Error(), "IPv4") {
			t.Errorf("Expected an IPv6 refusal for IPV6=%s. Got %v.", value, err)
		}
		e.SSHConnection = overPublic
		if err := CheckAccess(t.Context(), e); err != nil {
			t.Errorf("IPv4 should still work. Got %v.", err)
		}
	}
}

func TestUFWOwnerTailscaleInterface(t *testing.T) {
	s := newSim(t)
	s.ufw["enable"] = true
	s.ufwAdded = []string{"ufw allow in on tailscale0"}
	s.OK("ip -o addr show", "3: tailscale0 inet 100.101.102.103/32\n2: eth0 inet 192.0.2.10/24\n")
	e := simEnv(t, s, testConfig(t, "access: {tailscale: {enabled: false}}\n"))
	e.SSHConnection = overTailnet
	if err := CheckAccess(t.Context(), e); err != nil || !s.Ran("ip -o addr show") {
		t.Errorf("The owner's Tailscale interface admits this login. Got %v.", err)
	}
	e.SSHConnection = overPublic
	if err := CheckAccess(t.Context(), e); err == nil {
		t.Fatal("The interface rule does not admit a public login.")
	}
}

func TestLocalSSHAdmissionOnly(t *testing.T) {
	for _, rule := range []string{
		"allow from 192.168.1.5 to any port 22 proto tcp",
		"deny 22/tcp",
		"allow in on docker0 to any port 22",
		"allow from 192.168.1.5",
	} {
		t.Run(rule, func(t *testing.T) {
			s := newSim(t)
			s.ufwAdded = []string{"ufw " + rule}
			e := simEnv(t, s, testConfig(t, ""))
			e.SSHConnection, e.LocalSSHConnection = "", overPublic
			e.Adopt = true
			_, err := engine.Apply(t.Context(), e, All())
			if err == nil || !strings.Contains(err.Error(), "sudo ufw prepend allow from 203.0.113.5 to any port 22 proto tcp") || s.Ran("apt-get") || s.Ran("ufw --force") {
				t.Errorf("Setup should stop before changes and name the client. Got %v.", err)
			}
		})
	}
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, ""))
	e.LocalSSHConnection = overTailnet
	applyVia(t, e, "", "admin")
	rec, _ := ReadPublicSSHStatus(s)
	if s.has(sshdDropIn) || s.has(sshdTailnetOnly) || rec.Proof != nil || !s.ufw["ssh"] || s.Ran("sshd -T -C") {
		t.Fatalf("A local shell proved an outside login. Got %+v.", rec)
	}
}

func TestLocalSSHAdmissionPortAndIPv6(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{"ufw deny 2222/tcp"}
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection, e.LocalSSHConnection = "", "203.0.113.5 50000 192.0.2.10 2222"
	e.Adopt = true
	if err := CheckAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "port 2222 proto tcp") {
		t.Errorf("The shell port was overlooked. Got %v.", err)
	}
	s.AddFile("/etc/default/ufw", "IPV6=no\n", 0644)
	e.LocalSSHConnection = "2001:db8::2 50000 2001:db8::1 22"
	if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), "IPV6=yes") || s.Ran("apt-get") {
		t.Errorf("The IPv6 shell should stop setup before changes. Got %v.", err)
	}
}

func TestLocalSSHUnknownClient(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{"ufw allow from 192.0.2.5 to any port 22 proto tcp"}
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection, e.SSHClientUnknown = "", true
	_, items := engine.Impact(t.Context(), e, All(), inventory.Collect(t.Context(), s))
	if !slices.ContainsFunc(items, func(it engine.ImpactItem) bool {
		return it.Group == engine.ImpactCuts && strings.Contains(it.Detail, "apply stops before changes") &&
			strings.Contains(it.Detail, "yours is unknown") && strings.Contains(it.Detail, "OpenSSH shell outside tmux, screen, zellij and your editor") &&
			strings.Contains(it.Detail, "without sudo") && strings.Contains(it.Detail, "text console (Ctrl+Alt+F3)") &&
			strings.Contains(it.Detail, "web terminal") && strings.Contains(it.Detail, "ssh localhost") &&
			strings.Contains(it.Detail, "systemd unit, cron, Ansible or cloud-init") && !strings.Contains(it.Detail, "ufw prepend") &&
			strings.Contains(it.Detail, "another computer") && strings.Contains(it.Detail, "keelbox apply testbox")
	}) {
		t.Error("Review should tell the owner how to retry from their login shell.")
	}
	// Neither the review nor --adopt can accept a lockout nobody can see.
	for _, accept := range []func(){func() {}, func() { e.AcceptImpact = true }, func() { e.Adopt = true }} {
		accept()
		if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), "yours is unknown") || strings.Contains(err.Error(), "allow from") || s.Ran("apt-get") {
			t.Fatalf("Setup should stop before changes. Got %v.", err)
		}
	}
	e.SSHClientUnknown, e.LocalSSHConnection = false, "192.0.2.5 50000 192.0.2.10 22"
	applyVia(t, e, "", "ubuntu")
}

func TestLocalSSHUnknownClientOpen(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection, e.SSHClientUnknown = "", true
	if err := CheckApplyAccess(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	applyVia(t, e, "", "ubuntu")
	if !s.ufw["enable"] || !s.ufw["ssh"] {
		t.Fatal("Setup should enable UFW with a public SSH rule.")
	}
}

func TestLocalSSHUnknownPort(t *testing.T) {
	s := newSim(t)
	s.AddFile("/etc/default/ufw", "IPV6=no\n", 0o644)
	s.OK("ip -o addr show", "2: eth0 inet6 2001:db8::1/64 scope global\n")
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection, e.LocalSSHConnection = "", "2001:db8::2 50000 2001:db8::1 bad"
	if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "OpenSSH") || !strings.Contains(err.Error(), "keelbox apply testbox") {
		t.Errorf("An invalid port must give the unknown client a way to retry: %v", err)
	}
}

func TestLocalSSHIPv6Review(t *testing.T) {
	const global = "2: eth0 inet6 2001:db8::5/64 scope global\n"
	for _, tt := range []struct {
		name, session, addresses string
		unknown, active, cut     bool
	}{
		{"console", "", global, false, false, true},
		{"IPv4 shell", overPublic, global, false, false, true},
		{"unknown client", "", global, true, false, true},
		{"already denying", "", global, true, true, false},
		{"only local addresses", "", "1: lo inet6 ::1/128 scope host\n2: eth0 inet6 fe80::5/64 scope link\n", true, false, false},
		{"local bridges", "", "2: lxdbr0 inet6 fd42::1/64 scope global\n3: docker0 inet6 fd00::1/64 scope global\n", true, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSim(t)
			s.ufw["enable"] = tt.active
			s.AddFile("/etc/default/ufw", "IPV6=no\n", 0o644)
			s.OK("ip -o addr show", tt.addresses)
			e := simEnv(t, s, testConfig(t, ""))
			e.SSHConnection, e.LocalSSHConnection, e.SSHClientUnknown = "", tt.session, tt.unknown
			_, items := engine.Impact(t.Context(), e, All(), inventory.Collect(t.Context(), s))
			var cut string
			for _, it := range items {
				if it.Group == engine.ImpactCuts && it.Gate && it.Subject == "SSH access" {
					cut += it.Detail
				}
			}
			if (cut != "") != tt.cut || tt.cut && (!strings.Contains(cut, "IPv6 SSH clients lose access") ||
				!strings.Contains(cut, "IPV6=yes in /etc/default/ufw") || !tt.unknown && strings.Contains(cut, "unknown")) {
				t.Errorf("Unexpected SSH review. Got %q.", cut)
			}
			if err := CheckApplyAccess(t.Context(), e); (err != nil) != tt.cut {
				t.Errorf("Expected a stop only for a new loss of IPv6 access. Got %v.", err)
			}
			e.Adopt = true
			if err := CheckApplyAccess(t.Context(), e); (err != nil) != (tt.cut && tt.unknown) {
				t.Errorf("Only a known session can accept the loss. Got %v.", err)
			}
		})
	}
}

func TestLocalSSHRuleFamilies(t *testing.T) {
	const (
		v4      = "### tuple ### allow tcp 22 0.0.0.0/0 any 0.0.0.0/0 in"
		v6      = "### tuple ### allow tcp 22 ::/0 any ::/0 in"
		managed = " comment=6b65656c626f7820737368"
		shell6  = "2001:db8::2 50000 2001:db8::1 22"
	)
	for _, tt := range []struct {
		name, rules4, rules6, session, loss string
		unknown, add, stop                  bool
	}{
		{"console", v4, "", "", "IPv6", false, false, false},
		{"IPv4 shell", v4, "", overPublic, "IPv6", false, false, false},
		{"IPv6 shell", v4, "", shell6, "IPv6", false, false, true},
		{"unknown client", v4, "", "", "IPv6", true, false, true},
		{"IPv6 only", "", v6, shell6, "IPv4", false, false, false},
		{"both", v4, v6, "", "", true, false, false},
		{"fresh", "", "", "", "", true, true, false},
		{"managed", v4 + managed, "", "", "", true, true, false},
		{"managed IPv6 shell", v4 + managed, "", shell6, "", false, true, false},
		{"managed IPv6 only", "", v6 + managed, "", "", true, true, false},
		{"managed both", v4 + managed, v6 + managed, "", "", true, false, false},
		{"owner limit", v4 + managed, strings.Replace(v6, "allow", "limit", 1), "", "", true, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSim(t)
			s.OK("ip -o addr show", "2: eth0 inet6 2001:db8::1/64 scope global\n")
			s.AddFile("/etc/ufw/user.rules", tt.rules4+"\n", 0600)
			s.AddFile("/etc/ufw/user6.rules", tt.rules6+"\n", 0600)
			if strings.Contains(tt.rules4+tt.rules6, managed) {
				s.ufw["ssh"] = true
			} else if tt.rules4+tt.rules6 != "" {
				s.ufwAdded = []string{"ufw allow 22/tcp"}
			}
			e := simEnv(t, s, testConfig(t, ""))
			e.SSHConnection, e.LocalSSHConnection, e.SSHClientUnknown = "", tt.session, tt.unknown
			plan, err := firewallPlan(t.Context(), e, []int{22})
			add := slices.ContainsFunc(plan.cmds, func(cmd []string) bool {
				return strings.Join(cmd, " ") == "allow 22/tcp comment keelbox ssh"
			})
			if add != tt.add || (err != nil) != tt.stop || (plan.cut != "") != (tt.loss != "") {
				t.Fatalf("Unexpected SSH plan. Got %+v and %v.", plan, err)
			}
			if tt.loss != "" {
				for _, want := range []string{tt.loss + " SSH clients lose access", "IPV6=yes", "sudo ufw allow 22/tcp"} {
					if !strings.Contains(plan.cut, want) || err != nil && !strings.Contains(err.Error(), want) {
						t.Errorf("Expected %q in the review and any refusal. Got %q and %v.", want, plan.cut, err)
					}
				}
			}
			if err := CheckApplyAccess(t.Context(), e); (err != nil) != (tt.loss != "") {
				t.Errorf("Expected consent only for lost access. Got %v.", err)
			}
			e.Adopt = true
			if err := CheckApplyAccess(t.Context(), e); (err != nil) != tt.stop {
				t.Errorf("Consent must not override a refusal. Got %v.", err)
			}
		})
	}
}

func TestLocalSSHRuleFamiliesPerPort(t *testing.T) {
	s := newSim(t)
	s.OK("ip -o addr show", "2: eth0 inet6 2001:db8::1/64 scope global\n")
	s.OK("ufw status verbose", "Status: active\nDefault: allow (incoming), allow (outgoing)\n")
	s.ufwAdded = []string{"ufw allow 22/tcp", "ufw allow 2222/tcp"}
	s.AddFile("/etc/ufw/user.rules", "### tuple ### allow tcp 22 0.0.0.0/0 any 0.0.0.0/0 in\n### tuple ### allow tcp 2222 0.0.0.0/0 any 0.0.0.0/0 in\n", 0600)
	s.AddFile("/etc/ufw/user6.rules", "### tuple ### allow tcp 22 ::/0 any ::/0 in\n", 0600)
	e := simEnv(t, s, testConfig(t, ""))
	if plan, err := firewallPlan(t.Context(), e, []int{22, 2222}); err != nil || plan.cut != "" {
		t.Fatalf("Remote IPv4 setup should proceed. Got %+v and %v.", plan, err)
	}
	e.SSHConnection = ""
	plan, err := firewallPlan(t.Context(), e, []int{22, 2222})
	if err != nil || !strings.Contains(plan.cut, "sudo ufw allow 2222/tcp") || strings.Contains(plan.cut, " 22/tcp") {
		t.Fatalf("Only port 2222 loses IPv6 when switching to default deny. Got %+v and %v.", plan, err)
	}
	// A separate daemon on 2222 gets no new rule in either family.
	s.listening = `tcp LISTEN 0 128 *:2222 *:* users:(("dropbear",pid=5,fd=3))`
	e.SSHClientUnknown, e.Adopt = true, true
	if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "IPv6") ||
		!strings.Contains(err.Error(), "2222/tcp") || !strings.Contains(err.Error(), "yours is unknown") {
		t.Fatalf("The IPv4 rule alone cannot admit an unknown client. Got %v.", err)
	}
}

func TestLocalSSHOwnerRuleWithIPv6Off(t *testing.T) {
	s := newSim(t)
	s.AddFile("/etc/default/ufw", "IPV6=no\n", 0644)
	s.OK("ip -o addr show", "2: eth0 inet6 2001:db8::1/64 scope global\n")
	s.ufwAdded = []string{"ufw allow 22/tcp"}
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection = ""
	for _, session := range []string{"", "2001:db8::2 50000 2001:db8::1 22"} {
		e.LocalSSHConnection = session
		if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "IPV6=yes") ||
			!strings.Contains(err.Error(), "sudo ufw allow 22/tcp") {
			t.Errorf("Turning on IPv6 also needs the owner's rule. Got %v.", err)
		}
	}
}

func TestRemoteSSHIPv6Policy(t *testing.T) {
	s := newSim(t)
	s.AddFile("/etc/default/ufw", "IPV6=no\n", 0o644)
	s.OK("ip -o addr show", "2: eth0 inet6 2001:db8::5/64 scope global\n")
	e := simEnv(t, s, testConfig(t, ""))
	if err := CheckApplyAccess(t.Context(), e); err != nil {
		t.Fatalf("A remote IPv4 apply should still go ahead. Got %v.", err)
	}
	e.SSHConnection = "::1 50000 ::1 22"
	if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "IPV6=yes") {
		t.Errorf("A remote apply still requires IPv6 support even over a forwarded connection. Got %v.", err)
	}
}

func TestLocalSSHUnchangedPolicy(t *testing.T) {
	s := newSim(t)
	s.ufw["enable"] = true
	s.ufwAdded = []string{"ufw allow from 192.168.0.0/16 to any port 22 proto tcp"}
	e := simEnv(t, s, testConfig(t, "access: {tailscale: {enabled: false}}\n"))
	e.SSHConnection = ""
	for _, session := range []string{overTailnet, "100.80.1.2 50000 100.101.102.103 2222"} {
		e.LocalSSHConnection = session
		if st, err := firewallStep().Check(t.Context(), e); err != nil || !st.OK {
			t.Errorf("An unchanged firewall should allow a local apply. Got %+v and %v.", st, err)
		}
	}
	e.LocalSSHConnection = overTailnet
	applyVia(t, e, "", "ubuntu")
	e.SSHConnection, e.LocalSSHConnection = overTailnet, ""
	if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "cannot confirm UFW admits SSH") {
		t.Errorf("Remote apply must still check the client. Got %v.", err)
	}
	e.SSHConnection, e.LocalSSHConnection = "", overTailnet
	e.Adopt = true
	s.ufwAdded = append(s.ufwAdded, "ufw allow from 100.64.0.0/10 to any port 22 proto tcp comment 'keelbox allow old'")
	if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "cannot confirm UFW admits SSH") {
		t.Errorf("Removing the managed exception must still check the client. Got %v.", err)
	}
}

func TestLocalSSHClosingPublicRule(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	s.ufw["enable"], s.ufw["ssh"] = true, true
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection = overTailnet
	if err := publicSSHStateStep().Apply(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	e.SSHConnection, e.LocalSSHConnection, e.Adopt = "", overPublic, true
	if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "cannot confirm UFW admits SSH") {
		t.Errorf("Removing the public rule would block this shell. Got %v.", err)
	}
	e.LocalSSHConnection, e.SSHClientUnknown = "", true
	if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "yours is unknown") {
		t.Errorf("Closing public SSH must stop for an unknown client. Got %v.", err)
	}
}

func TestLocalSSHUnknownRemoval(t *testing.T) {
	for _, tt := range []struct {
		name, port, proto string
		closed, stop      bool
	}{
		{"already closed", "8080", "tcp", true, false},
		{"already restricted", "8080:8090", "tcp", false, false},
		{"UDP", "22", "udp", true, false},
		{"SSH", "22", "tcp", true, true},
		{"second listener", "2220:2222", "tcp", true, true},
		{"exposes a refusal before a global allow", "21:23", "tcp", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSim(t)
			s.ufw["enable"], s.ufw["tailscale0"] = true, true
			s.ufwAdded = []string{"ufw allow from 192.0.2.0/24 to any port " + tt.port + " proto " + tt.proto + " comment 'keelbox allow old'"}
			e := simEnv(t, s, testConfig(t, ""))
			if tt.closed {
				s.tailscale = "Running"
				e.SSHConnection = overTailnet
				if err := publicSSHStateStep().Apply(t.Context(), e); err != nil {
					t.Fatal(err)
				}
			} else if tt.stop {
				s.ufwAdded = append(s.ufwAdded, "ufw deny from 192.0.2.0/24", "ufw allow OpenSSH", "ufw allow 2222/tcp")
			} else {
				s.ufwAdded = append(s.ufwAdded, "ufw allow in on eth0")
			}
			e.SSHConnection, e.SSHClientUnknown, e.Adopt = "", true, true
			_, err := firewallPlan(t.Context(), e, []int{22, 2222})
			if (err != nil) != tt.stop || err != nil && !strings.Contains(err.Error(), "yours is unknown") {
				t.Fatalf("Unexpected decision for an unknown client: %v", err)
			}
			if tt.stop {
				port := "22"
				if tt.port == "2220:2222" {
					port = "2222"
				}
				want := `This apply would remove the UFW rule "keelbox allow old" from 192.0.2.0/24 covering SSH on ` + port + "/tcp. UFW could block SSH clients and yours is unknown."
				if !strings.HasPrefix(err.Error(), want) || !strings.HasSuffix(err.Error(), "run keelbox apply testbox") {
					t.Errorf("Expected the rule, SSH port and fix. Got %v.", err)
				}
			}
		})
	}
}

func TestLocalSSHUnknownRetiredPort(t *testing.T) {
	s := newSim(t)
	s.ufw["enable"], s.ufw["ssh"] = true, true
	s.ufwAdded = []string{"ufw allow 2222/tcp comment 'keelbox ssh'"}
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection, e.SSHClientUnknown = "", true
	const want = `This apply would remove the UFW rule "keelbox ssh" for 2222/tcp. UFW could block SSH clients and yours is unknown.`
	for _, e.Adopt = range []bool{false, true} {
		if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Fatalf("Expected the retired rule and port. Got %v.", err)
		}
	}
}

func TestLocalSSHUnknownSecondDaemon(t *testing.T) {
	for _, tt := range []struct {
		process, port, proto string
		stop, warn           bool
	}{
		{"dropbear", "2222", "tcp", true, false},
		{"sshd", "2220:2223", "tcp", true, false},
		{"sshd", "2222", "udp", false, false},
		{"nginx", "2222", "tcp", false, false},
		{"", "2222", "tcp", false, true},
	} {
		t.Run(tt.process+"/"+tt.proto, func(t *testing.T) {
			s := newSim(t)
			s.ufw["enable"], s.ufw["ssh"] = true, true
			s.ufwAdded = []string{"ufw allow from 192.0.2.0/24 to any port " + tt.port + " proto " + tt.proto + " comment 'keelbox allow old'"}
			s.listening = "tcp LISTEN 0 128 *:2222 *:*"
			if tt.process != "" {
				s.listening += ` users:(("` + tt.process + `",pid=5,fd=3))`
			}
			e := simEnv(t, s, testConfig(t, ""))
			e.SSHConnection, e.SSHClientUnknown, e.Adopt = "", true, true
			if err := CheckApplyAccess(t.Context(), e); (err != nil) != tt.stop {
				t.Errorf("Unexpected decision without an inventory. Got %v.", err)
			}
			inv := inventory.Collect(t.Context(), s)
			s.Calls = nil
			_, items := engine.Impact(t.Context(), e, All(), inv)
			var stop, warn bool
			for _, it := range items {
				if it.Subject == "access check" && strings.Contains(it.Detail, "yours is unknown") &&
					strings.Contains(it.Detail, `"keelbox allow old" from 192.0.2.0/24 covering SSH on 2222/tcp`) {
					stop = true
				}
				if it.RemovesAllow && strings.Contains(it.Detail, "2222/tcp") && strings.Contains(it.Detail, "SSH") {
					warn = true
				}
			}
			if stop != tt.stop || warn != tt.warn || s.Ran("ss ") {
				t.Errorf("Review stopped: %t, warned: %t, repeated the listener probe: %t", stop, warn, s.Ran("ss "))
			}
			e.SSHClientUnknown, e.LocalSSHConnection = false, overPublic
			if err := CheckApplyAccess(t.Context(), e); err != nil {
				t.Errorf("A known client on port 22 can still connect: %v", err)
			}
		})
	}
}

func TestLocalSSHUnknownEnablingUFW(t *testing.T) {
	for _, rule := range []string{
		"allow from 192.0.2.0/24", "allow in on eth0", "allow in on eth0 to any app OpenSSH",
		"allow from 192.0.2.5 to any port 21:23 proto any", "deny in on eth0 to any app Unknown",
	} {
		t.Run(rule, func(t *testing.T) {
			s := newSim(t)
			s.ufwAdded = []string{"ufw " + rule}
			s.Fail("ufw app info Unknown")
			e := simEnv(t, s, testConfig(t, ""))
			e.SSHConnection, e.SSHClientUnknown, e.Adopt = "", true, true
			if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "yours is unknown") {
				t.Errorf("Enabling UFW could block a client: %v", err)
			}
		})
	}
}

func TestLocalSSHListenerCheck(t *testing.T) {
	s := newSim(t)
	s.Fail("ss -Hltunp")
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection, e.SSHClientUnknown, e.Adopt = "", true, true
	if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), "sudo ss -Hltunp") ||
		!strings.Contains(err.Error(), "keelbox apply testbox") || s.Ran("apt-get") || s.ufw["enable"] {
		t.Fatalf("An unreadable listener list must stop setup before changes. Got %v.", err)
	}
	s.Calls = nil
	e.Listeners = []inventory.Listener{{Process: "dropbear", Proto: "tcp", Port: 2222}, {Process: "sshd", Proto: "tcp", Port: 2022}}
	s.ufwAdded = []string{"ufw allow 2222/tcp"}
	if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "2022/tcp") || strings.Contains(err.Error(), "2222/tcp") || s.Ran("ss ") {
		t.Fatalf("The inventory should identify only the restricted listener. Got %v.", err)
	}
	s.ufwAdded = append(s.ufwAdded, "ufw allow 2022/tcp")
	applyVia(t, e, "", "ubuntu")
	if !s.ufw["enable"] || !s.ufw["ssh"] || s.Ran("ufw allow 2222") || s.Ran("ufw allow 2022") {
		t.Fatal("Only the managed SSH port should need a new rule.")
	}
}

func TestRemoteSSHLoopback(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{"ufw deny 22/tcp"}
	e := simEnv(t, s, testConfig(t, ""))
	e.Adopt = true // Accept the restriction on other clients.
	for _, conn := range []string{"127.0.0.1 50000 127.0.0.1 22", "::1 50000 ::1 22"} {
		e.SSHConnection = conn
		if err := CheckApplyAccess(t.Context(), e); err != nil {
			t.Errorf("A remote apply through a loopback forward should still work. Got %v.", err)
		}
	}
	s.AddFile("/etc/default/ufw", "IPV6=no\n", 0o644)
	e.SSHConnection = "::1 50000 ::1 22"
	if err := CheckApplyAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "IPV6=yes") {
		t.Errorf("A remote apply must still check IPv6 support. Got %v.", err)
	}
}

func TestUFWConsoleAcceptsRestriction(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{"ufw deny 22/tcp"}
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection = ""
	if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), "--adopt") || s.Ran("apt-get") {
		t.Fatalf("Expected review before setup. Got %v.", err)
	}
	e.Adopt = true
	applyVia(t, e, "", "ubuntu")
	e.Adopt = false
	applyVia(t, e, "", "ubuntu")
	if !s.ufw["enable"] || s.ufw["ssh"] || !slices.Equal(s.ufwAdded, []string{"ufw deny 22/tcp"}) {
		t.Fatalf("The console apply changed the owner's rules. Got %v.", s.ufwAdded)
	}
}

func TestUFWSSHOrderedCuts(t *testing.T) {
	for _, tt := range []struct {
		rules []string
		scope string
	}{
		{[]string{"ufw deny from 198.51.100.0/24", "ufw allow 22/tcp"}, "198.51.100.0/24"},
		{[]string{"ufw allow 22/tcp", "ufw reject from 198.51.100.0/24"}, ""},
		{[]string{"ufw reject in on eth0 to any port 22"}, "eth0"},
	} {
		s := newSim(t)
		s.ufwAdded = tt.rules
		e := simEnv(t, s, testConfig(t, ""))
		e.SSHConnection = ""
		_, items := engine.Impact(t.Context(), e, All(), inventory.Collect(t.Context(), s))
		var detail string
		for _, it := range items {
			if it.Group == engine.ImpactCuts && it.Gate && it.Subject == "SSH access" {
				detail += it.Detail
			}
		}
		if (detail == "") != (tt.scope == "") || !strings.Contains(detail, tt.scope) {
			t.Errorf("Review overlooked rule order for %q. Got %q.", tt.rules, detail)
		}
	}
}

func TestSSHRestrictionOmitsRemovedSources(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{
		"ufw allow from 192.168.0.0/16 to any port 22 proto tcp comment 'keelbox allow ssh-lan'",
		"ufw allow from 198.51.100.0/24 to any port 21:23 proto tcp comment 'keelbox allow old'",
		"ufw allow from 203.0.113.5 to any port 22 proto tcp",
	}
	e := simEnv(t, s, testConfig(t, ""))
	for _, step := range []engine.Step{accessCheckStep(), firewallStep(), publicSSHStateStep()} {
		st, err := step.Check(t.Context(), e)
		if err != nil || !strings.Contains(st.Detail, "from 203.0.113.5") || strings.Contains(st.Detail, "192.168.") || strings.Contains(st.Detail, "198.51.") {
			t.Errorf("%s should list only the remaining source. Got %q, %v.", step.Name, st.Detail, err)
		}
	}
	s.AddFile(PublicSSHStatusPath, `{"ports":[22],"state":"restricted","reason":"from 192.168.0.0/16"}`, 0644)
	if st, err := publicSSHStateStep().Check(t.Context(), e); err != nil || st.OK {
		t.Errorf("A stale restriction must be updated. Got %+v, %v.", st, err)
	}
}

func TestUFWSSHAdmissionDoesNotAddListeners(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection, e.LocalSSHConnection = "", "203.0.113.5 50000 192.0.2.10 5555"
	st, err := firewallStep().Check(t.Context(), e)
	if err == nil || strings.Contains(st.Detail, "allow 5555/tcp") {
		t.Errorf("A shell variable must not open another port. Got %+v and %v.", st, err)
	}
}

func TestUFWIPV6SettingRequired(t *testing.T) {
	s := newSim(t)
	s.ufw["enable"], s.ufw["ssh"] = true, true
	delete(s.Files, "/etc/default/ufw")
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection = "2001:db8::2 50000 2001:db8::1 22"
	if err := CheckAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "IPV6=yes") {
		t.Errorf("An installed firewall needs an explicit IPv6 setting. Got %v.", err)
	}
}

func TestUFWReviewWithSecondFactor(t *testing.T) {
	s := newSim(t)
	s.ufwAdded = []string{"ufw allow from 203.0.113.5"}
	s.OK("sshd -T", "port 22\nauthenticationmethods publickey,keyboard-interactive:pam publickey\n")
	var subjects []string
	for _, it := range impactOf(t, s, "") {
		if it.Group == engine.ImpactCuts && it.Gate {
			subjects = append(subjects, it.Subject)
		}
	}
	if !slices.Contains(subjects, "SSH access") || !slices.Contains(subjects, "SSH sign-in") {
		t.Fatalf("Review must show both changes. Got %v.", subjects)
	}
}

func TestRetiredSSHPortConsent(t *testing.T) {
	for _, proc := range []string{"sshd", "dropbear", "nginx", ""} {
		t.Run(proc, func(t *testing.T) {
			s := newSim(t)
			e := applied(t, s, "auto")
			ctx := t.Context()
			const rule = "ufw allow 2222/tcp comment 'keelbox ssh'"
			s.ufwAdded = append(s.ufwAdded, rule)
			if proc != "" {
				s.listening = `tcp LISTEN 0 128 *:2222 *:* users:(("` + proc + `",pid=5,fd=3))`
			}
			want := proc == "sshd" || proc == "dropbear"
			if err := CheckApplyAccess(ctx, e); (err != nil) != want || err != nil && !strings.Contains(err.Error(), "keelbox apply testbox --adopt") {
				t.Fatalf("repeat apply without inventory: %v", err)
			}
			inv := inventory.Collect(ctx, s, overPublic)
			s.Calls = nil
			_, items := engine.Impact(ctx, e, All(), inv)
			cut := slices.ContainsFunc(items, func(it engine.ImpactItem) bool {
				return it.Group == engine.ImpactCuts && it.Gate && it.Subject == "SSH access" &&
					strings.Contains(it.Detail, "2222/tcp") && strings.Contains(it.Detail, proc) && strings.Contains(it.Detail, "sudo ufw prepend allow")
			})
			if cut != want || want && s.Ran("ss ") {
				t.Fatalf("review: %+v", items)
			}
			if want {
				if err := firewallStep().Apply(ctx, e); err == nil || !slices.Contains(s.ufwAdded, rule) {
					t.Fatal("removed the live SSH rule without consent")
				}
				e.AcceptImpact = true
			}
			if err := firewallStep().Apply(ctx, e); err != nil || slices.Contains(s.ufwAdded, rule) {
				t.Fatalf("did not retire the rule: %v", err)
			}
		})
	}
}

func TestUFWAtBoot(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	delete(s.units, "enabled:ufw.service")
	s.Calls = nil
	ctx := t.Context()
	doctorRow(t, engine.Doctor(ctx, e, All()), "host", "firewall-active", engine.LevelFail, "ufw.service", "keelbox apply testbox")
	if s.Ran("systemctl enable ufw.service") {
		t.Fatal("doctor changed boot settings")
	}
	if r, err := engine.Apply(ctx, e, All()); err != nil || !s.Ran("systemctl enable ufw.service") || s.Ran("ufw --force enable") {
		t.Fatalf("repair: %v %v", r.Changes, err)
	}
	doctorRow(t, engine.Doctor(ctx, e, All()), "host", "firewall-active", engine.LevelOK, "enabled at boot")
}
