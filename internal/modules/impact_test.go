package modules

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/system"
)

// homeServer seeds the sim with a machine in use: Samba and a Python app
// listening, Docker Engine with a published container (restart policy) and
// one without a policy, the owner's account with a password and sudo,
// tmux and Claude Code running as the owner, UFW off.
func homeServer(t *testing.T) *sim {
	t.Helper()
	s := newSim(t)
	for _, p := range dockerPackages {
		s.pkgs[p] = "5:29.9.3-1~ubuntu.26.04~resolute"
	}
	s.units["docker.service"] = true
	s.OK("ss -Hltunp", "tcp LISTEN 0 50 0.0.0.0:445 0.0.0.0:* users:((\"smbd\",pid=1,fd=4))\n"+
		"tcp LISTEN 0 5 0.0.0.0:8095 0.0.0.0:* users:((\"python3\",pid=2,fd=3))\n"+
		"tcp LISTEN 0 4096 0.0.0.0:8080 0.0.0.0:* users:((\"docker-proxy\",pid=3,fd=7))\n"+
		"tcp LISTEN 0 4096 127.0.0.1:5432 0.0.0.0:* users:((\"docker-proxy\",pid=4,fd=7))\n"+
		"tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:((\"sshd\",pid=5,fd=3))\n")
	s.AddFile("/proc/1/status", "Name:\tsmbd\nUid:\t0\t0\t0\t0\n", 0o444)
	s.OK("docker -H "+inventory.DockerSocket+" ps", "web\trunning\t0.0.0.0:8080->80/tcp, [::]:8080->80/tcp\nscratch\trunning\t\ndb\trunning\t127.0.0.1:5432->5432/tcp\n")
	s.OK("docker -H "+inventory.DockerSocket+" inspect", "/web unless-stopped\n/scratch no\n/db always\n")
	s.AddUser("sam", 1001)
	s.groups["sudo"] = append(s.groups["sudo"], "sam")
	shadow, _ := s.ReadFile("/etc/shadow")
	s.AddFile("/etc/shadow", string(shadow)+"sam:$y$j9T$salt$hash:20000:0:99999:7:::\n", 0o640)
	s.OK("getent passwd", "root:x:0:0:root:/root:/bin/bash\nubuntu:x:1000:1000::/home/ubuntu:/bin/bash\nsam:x:1001:1001::/home/sam:/bin/bash\n")
	s.OK("getent group", "sudo:x:27:ubuntu,sam\n")
	s.OK("ps -eo", "sam tmux: server\nsam claude\nroot sshd\n")
	return s
}

// An account with a password that also logs in with a key is not cut off
// when passwords go: its key is in the files sshd reads, or keelbox runs
// from its SSH session.
func TestImpactKeyLoginIsNotCutOff(t *testing.T) {
	s := homeServer(t)
	s.Files["/home/sam/.ssh"] = &system.FakeFile{Dir: true, Mode: 0o700, Owner: "sam", Group: "sam"}
	s.Files["/home/sam/.ssh/authorized_keys"] = &system.FakeFile{Data: []byte("ssh-ed25519 AAAAC3Nza sam@laptop\n"), Mode: 0o600, Owner: "sam", Group: "sam"}
	found := false
	for _, it := range impactOf(t, s, "") {
		if it.Module == "host" && it.Subject == "sam" {
			found = true
			if it.Gate || it.Group != engine.ImpactChanges || !strings.Contains(it.Detail, "logs in over SSH with a key") {
				t.Errorf("with a key: %+v", it)
			}
		}
	}
	if !found {
		t.Error("sam not in the report")
	}
	s = homeServer(t)
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection, e.Facts.InvokingUser = "192.168.1.5 50000 192.168.1.20 22", "sam"
	ctx := context.Background()
	_, items := engine.Impact(ctx, e, All(), inventory.Collect(ctx, s))
	for _, it := range items {
		if it.Module == "host" && it.Subject == "sam" && it.Gate {
			t.Errorf("keelbox's own SSH account: %+v", it)
		}
	}
}

func impactOf(t *testing.T, s *sim, extra string) []engine.ImpactItem {
	t.Helper()
	e := simEnv(t, s, testConfig(t, extra))
	ctx := context.Background()
	_, items := engine.Impact(ctx, e, All(), inventory.Collect(ctx, s))
	return items
}

func describe(items []engine.ImpactItem) []string {
	var out []string
	for _, it := range items {
		g := " "
		if it.Gate {
			g = "*"
		}
		out = append(out, g+" "+string(it.Group)+" "+it.Module+" "+it.Subject)
	}
	sort.Strings(out)
	return out
}

func TestImpactOnAHomeServer(t *testing.T) {
	s := homeServer(t)
	items := impactOf(t, s, "")
	got := strings.Join(describe(items), "\n")
	want := strings.Join([]string{
		"  changes doctor doctor",
		"  changes host hostname",
		"  changes host limits",
		"  changes host network",
		"  changes host reboots",
		"  changes host root",
		"  changes host ufw",
		"  cuts host ubuntu",
		"  keeps host sam",
		"  keeps runtime docker",
		"  keeps sessions sam",
		"  restarts host sshd",
		"  restarts runtime docker updates",
		"* cuts host 8095/tcp",
		"* cuts host sam",
		"* cuts host samba",
		"* cuts runtime 8080/tcp",
		"* restarts runtime docker",
	}, "\n")
	// sam has a password and SSH allows it: listed as cut off, not kept.
	want = strings.Replace(want, "  keeps host sam\n", "", 1)
	if got != want {
		t.Errorf("impact:\n%s\nwant:\n%s", got, want)
	}
	for _, it := range items {
		switch it.Subject {
		case "reboots":
			if !strings.Contains(it.Detail, "01:00 to 06:00 UTC") || !strings.Contains(it.Hint, "host.auto_reboot: never") {
				t.Errorf("reboots: %+v", it)
			}
		case "8080/tcp":
			if it.Keep == nil || it.Keep.Name != "web" || it.Keep.Port != config.Port(8080) || !strings.Contains(it.Detail, "Docker guard") {
				t.Errorf("container port: %+v", it)
			}
		case "samba":
			if it.Keep == nil || it.Keep.Service != "samba" || !strings.Contains(it.Detail, "Samba file sharing (smbd) listens on 445/tcp now") ||
				!strings.Contains(it.Hint, "{service: samba} keeps it, and opens 139/tcp, 137/udp and 138/udp as well") {
				t.Errorf("samba: %+v", it)
			}
		case "docker":
			if it.Group == engine.ImpactRestarts && (!strings.Contains(it.Detail, "db, web come back") || !strings.Contains(it.Detail, "scratch has no restart policy and stays stopped") ||
				!strings.Contains(it.Hint, "docker update --restart unless-stopped scratch")) {
				t.Errorf("docker restart: %+v", it)
			}
		case "hostname":
			if !strings.Contains(it.Detail, "ubuntu becomes testbox") || !strings.Contains(it.Detail, "Samba's network name") {
				t.Errorf("hostname: %+v", it)
			}
		case "sam":
			if it.Module == "sessions" && !strings.Contains(it.Detail, "claude and tmux run as sam") {
				t.Errorf("sessions: %+v", it)
			}
		}
	}
	for _, c := range s.Calls {
		cmd := c.String()
		for _, change := range []string{"apt-get", "useradd", "usermod", "gpasswd", "hostnamectl", "ufw allow", "ufw default", "ufw --force", "systemctl restart", "systemctl enable", "systemctl stop", "docker -H " + inventory.DockerSocket + " update"} {
			if strings.HasPrefix(cmd, change) {
				t.Errorf("impact changed something: %s", cmd)
			}
		}
	}
}

func TestImpactKeptByConfig(t *testing.T) {
	s := homeServer(t)
	items := impactOf(t, s, "host:\n  hostname: ubuntu\n  firewall:\n    allow:\n      - {name: samba, port: 445}\n      - {name: py, port: 8095}\n      - {name: web, port: 8080, from: 192.168.1.0/24}\n")
	var gated []string
	for _, it := range engine.Gated(items) {
		gated = append(gated, it.Subject)
	}
	sort.Strings(gated)
	if strings.Join(gated, " ") != "docker sam" {
		t.Errorf("still gated: %v\n%s", gated, strings.Join(describe(items), "\n"))
	}
	kept := map[string]string{}
	for _, it := range items {
		if it.Group == engine.ImpactKeeps {
			kept[it.Subject] = it.Detail
		}
		if it.Subject == "hostname" {
			t.Errorf("hostname kept by config, still listed: %+v", it)
		}
	}
	if !strings.Contains(kept["8080/tcp"], "stays open to 192.168.1.0/24 (host.firewall.allow web)") || !strings.Contains(kept["samba"], "Samba file sharing (smbd) stays open to the LAN (host.firewall.allow samba)") {
		t.Errorf("kept: %v", kept)
	}
}

func TestImpactUFWAlreadyOn(t *testing.T) {
	s := homeServer(t)
	s.OK("ufw status verbose", "Status: active\nDefault: deny (incoming), allow (outgoing), disabled (routed)\n\nTo Action From\n-- ------ ----\n8095/tcp ALLOW IN Anywhere\n")
	for _, it := range impactOf(t, s, "") {
		if it.Subject == "445/tcp" || it.Subject == "8095/tcp" {
			t.Errorf("UFW already blocks or admits it, keelbox changes nothing there: %+v", it)
		}
		if it.Subject == "ufw" && (it.Group != engine.ImpactKeeps || !strings.Contains(it.Detail, "its 1 rule stays")) {
			t.Errorf("ufw: %+v", it)
		}
		if it.Subject == "8080/tcp" && !it.Gate {
			t.Errorf("Docker bypasses UFW, so the guard still cuts the container: %+v", it)
		}
	}
}

func TestImpactUFWOffWithRules(t *testing.T) {
	s := homeServer(t)
	s.OK("ufw show added", "Added user rules (see 'ufw status' for running firewall):\nufw allow 8095/tcp\n")
	for _, it := range impactOf(t, s, "") {
		if it.Subject == "8095/tcp" && (it.Group != engine.ImpactKeeps || !strings.Contains(it.Detail, "existing rules admits it")) {
			t.Errorf("a rule UFW applies once it is on: %+v", it)
		}
	}
}

func TestImpactDockerIO(t *testing.T) {
	s := homeServer(t)
	for _, p := range dockerPackages {
		delete(s.pkgs, p)
	}
	s.pkgs["docker.io"], s.pkgs["containerd"], s.pkgs["runc"] = "1", "1", "1"
	var rep *engine.ImpactItem
	for _, it := range impactOf(t, s, "") {
		if it.Group == engine.ImpactReplaces {
			rep = &it
		}
		if it.Group == engine.ImpactRestarts && it.Subject == "docker" {
			t.Errorf("a replaced daemon is not also a restart: %+v", it)
		}
	}
	if rep == nil || !rep.Gate || !rep.NeedsAdopt || !strings.Contains(rep.Detail, "docker.io containerd runc is replaced") || !strings.Contains(rep.Detail, "3 running containers (db, scratch, web) stop") {
		t.Errorf("replaces: %+v", rep)
	}
}

func TestImpactExistingAgentAccount(t *testing.T) {
	s := homeServer(t)
	s.AddUser("agent", 1002)
	s.groups["sudo"] = append(s.groups["sudo"], "agent")
	s.groups["docker"] = []string{"agent"}
	s.OK("getent passwd", "agent:x:1002:1002::/home/agent:/bin/bash\n")
	s.OK("getent group", "sudo:x:27:agent\ndocker:x:990:agent\n")
	var it *engine.ImpactItem
	for _, x := range impactOf(t, s, "") {
		if x.Subject == "agent" && x.Module == "host" {
			it = &x
		}
	}
	if it == nil || !it.Gate || it.Account != "agent" || it.Reuse == "" || !strings.Contains(it.Detail, "Groups: docker, sudo") || !strings.Contains(it.Detail, "sudo lists a rule") {
		t.Errorf("agent: %+v", it)
	}
}

func TestImpactNotifyChannels(t *testing.T) {
	s := homeServer(t)
	s.AddFile("/home/u/.config/keelbox/topic", "t", 0o600)
	var it *engine.ImpactItem
	for _, x := range impactOf(t, s, "notify:\n  channels:\n    - {name: phone, type: ntfy, topic_file: /home/u/.config/keelbox/topic}\n") {
		if x.Subject == "notify" {
			it = &x
		}
	}
	if it == nil || it.Gate || !strings.Contains(it.Detail, "go to phone (ntfy)") {
		t.Errorf("notify: %+v", it)
	}
}

func TestImpactFreshServerHasNoGate(t *testing.T) {
	s := newSim(t)
	s.OK("getent passwd", "root:x:0:0:root:/root:/bin/bash\nubuntu:x:1000:1000::/home/ubuntu:/bin/bash\n")
	s.OK("ss -Hltunp", "tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:*\nudp UNCONN 0 0 127.0.0.54:53 0.0.0.0:*\n")
	if g := engine.Gated(impactOf(t, s, "")); len(g) > 0 {
		t.Errorf("a fresh cloud server gates: %+v", g)
	}
}

func TestImpactLANSSHSession(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection = "192.168.1.5 50000 192.168.1.20 22"
	ctx := context.Background()
	_, items := engine.Impact(ctx, e, All(), inventory.Collect(ctx, s))
	found := false
	for _, it := range items {
		if it.Subject == "ssh" {
			found = true
			if it.Gate || it.KeepSSH != "lan" || !strings.Contains(it.Detail, "192.168.1.5") {
				t.Errorf("ssh: %+v", it)
			}
		}
	}
	if !found {
		t.Error("LAN SSH closing not listed")
	}
	e.SSHConnection = "100.101.1.2 50000 100.100.1.1 22"
	_, items = engine.Impact(ctx, e, All(), inventory.Collect(ctx, s))
	for _, it := range items {
		if it.Subject == "ssh" {
			t.Errorf("over the tailnet nothing closes: %+v", it)
		}
	}
}

// A home server running containers: Jellyfin and Portainer published by system Docker,
// UniFi on the host network, Samba native. Each is one item, kept with one
// entry; a port a service uses beyond its preset is its own item.
func containerHost(t *testing.T) *sim {
	t.Helper()
	s := newSim(t)
	for _, p := range dockerPackages {
		s.pkgs[p] = "5:29.9.3-1~ubuntu.26.04~resolute"
	}
	s.units["docker.service"] = true
	s.OK("ss -Hltunp", strings.Join([]string{
		`tcp LISTEN 0 4096 0.0.0.0:8096 0.0.0.0:* users:(("docker-proxy",pid=10,fd=7))`,
		`udp UNCONN 0 0 0.0.0.0:7359 0.0.0.0:* users:(("docker-proxy",pid=11,fd=7))`,
		`tcp LISTEN 0 4096 0.0.0.0:9443 0.0.0.0:* users:(("docker-proxy",pid=12,fd=7))`,
		`tcp LISTEN 0 100 *:8080 *:* users:(("java",pid=20,fd=40))`,
		`tcp LISTEN 0 100 *:8443 *:* users:(("java",pid=20,fd=41))`,
		`udp UNCONN 0 0 *:3478 *:* users:(("java",pid=20,fd=42))`,
		`udp UNCONN 0 0 *:10001 *:* users:(("java",pid=20,fd=43))`,
		`udp UNCONN 0 0 *:5514 *:* users:(("java",pid=20,fd=44))`,
		`tcp LISTEN 0 50 0.0.0.0:445 0.0.0.0:* users:(("smbd",pid=30,fd=4))`,
	}, "\n"))
	s.AddFile("/proc/30/status", "Name:\tsmbd\nUid:\t0\t0\t0\t0\n", 0o444)
	s.AddFile("/proc/20/cgroup", "0::/system.slice/docker-cafe00000001aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.scope\n", 0o444)
	s.OK("docker -H "+inventory.DockerSocket+" ps", "jellyfin\trunning\t0.0.0.0:8096->8096/tcp, 0.0.0.0:7359->7359/udp\tjellyfin/jellyfin:10.10.3\tbeef00000001\n"+
		"portainer\trunning\t0.0.0.0:9443->9443/tcp\tportainer/portainer-ce:2.21.4\tbeef00000002\n"+
		"unifi\trunning\t\tjacobalberty/unifi:v9.0\tcafe00000001\n")
	s.OK("docker -H "+inventory.DockerSocket+" inspect", "/jellyfin unless-stopped\n/portainer always\n/unifi unless-stopped\n")
	return s
}

func TestImpactNamesKnownServices(t *testing.T) {
	s := containerHost(t)
	items := impactOf(t, s, "")
	by := map[string]engine.ImpactItem{}
	for _, it := range items {
		if it.Group == engine.ImpactCuts || it.Group == engine.ImpactKeeps {
			by[string(it.Group)+" "+it.Subject] = it
		}
	}
	for key, want := range map[string]string{
		"cuts unifi":     "UniFi Network Application (container unifi, host network) listens on 8080/tcp, 8443/tcp, 3478/udp and 10001/udp now; the firewall would block them from the LAN",
		"cuts jellyfin":  "Jellyfin (container jellyfin) publishes 8096/tcp and 7359/udp to the network now; keelbox's Docker guard would drop connections from the LAN",
		"cuts portainer": "Portainer (container portainer) publishes 9443/tcp",
		"cuts samba":     "Samba file sharing (smbd) listens on 445/tcp now",
		"cuts 5514/udp":  "UniFi Network Application (container unifi, host network) listens on the network now",
	} {
		it, ok := by[key]
		if !ok || !strings.Contains(it.Detail, want) || !it.Gate {
			t.Errorf("%s: %+v, want %q", key, it, want)
		}
	}
	u := by["cuts unifi"]
	if u.Keep == nil || u.Keep.Service != "unifi" || u.Module != "host" || strings.Join(u.Ports, " ") != "8080/tcp 8443/tcp 3478/udp 10001/udp" ||
		!strings.Contains(u.Hint, "opens 1900/udp, 6789/tcp, 8880-8882/tcp and 8843/tcp as well") || !strings.Contains(u.Hint, "10001, 1900/udp are how devices and apps find it on the LAN") {
		t.Errorf("unifi: %+v", u)
	}
	if j := by["cuts jellyfin"]; j.Module != "runtime" || j.Keep.Service != "jellyfin" {
		t.Errorf("jellyfin: %+v", j)
	}

	// The keep entries the report suggests keep everything, by name.
	items = impactOf(t, s, "host:\n  firewall:\n    allow:\n      - {service: unifi}\n      - {service: jellyfin}\n      - {service: portainer}\n      - {service: samba}\n      - {name: unifi-syslog, port: 5514, proto: udp}\n")
	for _, it := range items {
		if it.Gate && it.Group == engine.ImpactCuts && it.Subject != "sam" {
			t.Errorf("still cut off: %+v", it)
		}
		if it.Subject == "unifi" && (it.Group != engine.ImpactKeeps || it.Detail != "UniFi Network Application (container unifi, host network) stays open to the LAN (host.firewall.allow unifi)") {
			t.Errorf("unifi kept: %+v", it)
		}
	}
}

// From the first apply on, unattended-upgrades restarts the system Docker
// daemon at each Docker Engine update and tailscaled at each Tailscale
// update (ADR 0106). Like the nightly reboot, neither gates: the Docker
// item names the containers that would stay stopped, with the fix.
func TestImpactUnattendedRestarts(t *testing.T) {
	find := func(items []engine.ImpactItem, subject string) *engine.ImpactItem {
		for _, it := range items {
			if it.Subject == subject {
				return &it
			}
		}
		return nil
	}
	s := homeServer(t)
	s.AddFile(dockerDaemon, `{"log-driver": "json-file", "log-opts": {"max-file": "3", "max-size": "10m"}}`+"\n", 0o644)
	s.units["tailscaled.service"] = true
	items := impactOf(t, s, "")
	if it := find(items, "docker"); it != nil && it.Group == engine.ImpactRestarts {
		t.Fatalf("apply restarts a configured daemon: %+v", it)
	}
	it := find(items, "docker updates")
	if it == nil || it.Group != engine.ImpactRestarts || it.Gate ||
		!strings.Contains(it.Detail, "Docker Engine updates in the 29 series once a day (06:00 to 07:00 UTC)") ||
		!strings.Contains(it.Detail, "db, web come back (restart policy); scratch has no restart policy and stays stopped") ||
		it.Hint != "sudo docker update --restart unless-stopped scratch brings it back" {
		t.Errorf("docker updates: %+v", it)
	}
	ts := find(items, "tailscaled")
	if ts == nil || ts.Group != engine.ImpactRestarts || ts.Gate || ts.Module != "access" ||
		!strings.Contains(ts.Detail, "restarts tailscaled") || !strings.Contains(ts.Hint, "apt-mark hold tailscale") {
		t.Errorf("tailscaled: %+v", ts)
	}

	// Beside apply's own restart, and when Docker is replaced.
	if it := find(impactOf(t, homeServer(t), ""), "docker updates"); it == nil || it.Gate {
		t.Errorf("docker updates beside apply's restart: %+v", it)
	}
	s = homeServer(t)
	for _, p := range dockerPackages {
		delete(s.pkgs, p)
	}
	s.pkgs["docker.io"] = "1"
	if it := find(impactOf(t, s, ""), "docker updates"); it == nil || it.Gate || !strings.HasPrefix(it.Detail, "after that, unattended-upgrades installs") || !strings.Contains(it.Detail, "scratch has no restart policy") {
		t.Errorf("docker updates when docker.io is replaced: %+v", it)
	}
	// Two that stay stopped: "them".
	if h := restartPolicyHint([]string{"a", "b"}); h != "sudo docker update --restart unless-stopped a b brings them back" {
		t.Errorf("hint for two: %s", h)
	}

	// No unattended updates, no such restarts.
	s = homeServer(t)
	s.units["tailscaled.service"] = true
	items = impactOf(t, s, "host:\n  unattended_upgrades: false\n")
	if it := find(items, "docker updates"); it != nil {
		t.Errorf("unattended_upgrades: false: %+v", it)
	}
	if it := find(items, "tailscaled"); it != nil {
		t.Errorf("unattended_upgrades: false: %+v", it)
	}
}

func runtimeImpactItem(items []engine.ImpactItem, subject string) (engine.ImpactItem, bool) {
	for _, it := range items {
		if it.Module == "runtime" && it.Subject == subject {
			return it, true
		}
	}
	return engine.ImpactItem{}, false
}

func TestImpactUnmanagedDockerPorts(t *testing.T) {
	items := impactOf(t, homeServer(t), "runtime: {docker: false}\n")
	it, ok := runtimeImpactItem(items, "8080/tcp")
	if !ok || it.Gate || it.Group != engine.ImpactKeeps || !strings.Contains(it.Detail, "web") || !strings.Contains(it.Detail, "reachable past UFW") {
		t.Errorf("missing exposed port: %+v", it)
	}
	if _, ok := runtimeImpactItem(items, "5432/tcp"); ok {
		t.Fatal("loopback listed as reachable")
	}
}

func TestImpactManagedAllowRemoval(t *testing.T) {
	s := newSim(t)
	const rules = "host: {firewall: {allow: [{name: media, port: 8096}, {port: 9000-9002, proto: udp, from: 192.168.1.5/32}]}}\n"
	e := simEnv(t, s, testConfig(t, rules))
	applyVia(t, e, overPublic, "admin")
	s.ufwAdded = append(s.ufwAdded, "ufw allow 1234/tcp comment 'owner'")
	cuts := func(extra string) []string {
		var got []string
		for _, it := range impactOf(t, s, extra) {
			if it.Group == engine.ImpactCuts && it.Gate && it.Keep != nil {
				got = append(got, it.Subject+" "+fromWhere(*it.Keep))
				if !strings.Contains(it.Detail, fromWhere(*it.Keep)) {
					t.Errorf("Review omitted who loses access. Got %+v.", it)
				}
			}
		}
		sort.Strings(got)
		return got
	}
	if got := strings.Join(cuts(""), ", "); got != "8096/tcp the LAN, 9000-9002/udp 192.168.1.5/32" {
		t.Errorf("Review must list each lost permission once, even without listeners. Got %q.", got)
	}
	if got := cuts(strings.Replace(rules, "media", "renamed", 1)); len(got) != 0 {
		t.Errorf("A new label does not cut off access. Got %v.", got)
	}
}

func TestImpactWithdrawLANSSH(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
	applyVia(t, e, overTailnet, "admin")
	for _, tt := range []struct {
		mode, conn string
		cut        bool
	}{
		{"auto", overTailnet, true},
		{"closed", overTailnet, true},
		{"lan", overTailnet, false},
		{"open", overTailnet, false},
		{"auto", "192.168.1.2 50000 192.168.1.3 22", false},
	} {
		e.Cfg = testConfig(t, "host: {firewall: {public_ssh: "+tt.mode+"}}\n")
		e.SSHConnection = tt.conn
		_, items := engine.Impact(t.Context(), e, All(), inventory.Collect(t.Context(), s, tt.conn))
		var cuts int
		for _, it := range items {
			if it.Subject == "ufw" && tt.cut && (it.Group != engine.ImpactChanges || strings.Contains(it.Detail, "only its own public SSH rules")) {
				t.Errorf("Misleading review: %s", it.Detail)
			}
			if it.Group == engine.ImpactCuts && it.Gate {
				cuts++
				if it.Keep != nil || it.KeepSSH != "lan" || !strings.Contains(it.Detail, "home network") || !strings.Contains(it.Detail, "host.firewall.public_ssh: lan") {
					t.Errorf("Expected the lost SSH path and how to keep it. Got %+v.", it)
				}
			}
		}
		if (cuts == 1) != tt.cut || cuts > 1 {
			t.Errorf("%s via %s: got %d cuts", tt.mode, tt.conn, cuts)
		}
		if err := CheckApplyAccess(t.Context(), e); (err != nil) != tt.cut || err != nil && !strings.Contains(err.Error(), "--adopt") {
			t.Errorf("%s via %s: unexpected consent decision: %v", tt.mode, tt.conn, err)
		}
		e.AcceptImpact = true
		if err := CheckApplyAccess(t.Context(), e); err != nil {
			t.Errorf("Review should allow the change: %v", err)
		}
		e.AcceptImpact = false
	}
}

func TestImpactPortForwards(t *testing.T) {
	s := newSim(t)
	s.OK("iptables -w 10 -t nat -S", `
-A DOCKER -p tcp --dport 8181 -j DNAT --to-destination 172.17.0.2:80
-A DOCKER-INGRESS -p tcp --dport 8182 -j DNAT --to-destination 172.17.0.3:80
-A OUTPUT -p tcp --dport 8183 -j DNAT --to-destination 10.1.0.2:80
-A PREROUTING -i tailscale0 -p tcp --dport 8184 -j DNAT --to-destination 10.1.0.2:80
-A PREROUTING ! -i docker0 -p tcp -m tcp --dport 8443 -m comment --comment "old --dport 123" -j DNAT --to-destination 10.1.0.3:443
-A MY-VM -p udp -m multiport --dports 53,5353 -j DNAT --to-destination 10.1.0.4
-A POSTROUTING -j MASQUERADE`)
	s.OK("ip6tables -w 10 -t nat -S", "-A PREROUTING -p tcp --dport 2222 -j DNAT --to-destination [fd00::2]:22")
	var cuts []string
	for _, it := range engine.Gated(impactOf(t, s, "")) {
		if it.Group == engine.ImpactCuts && it.Module == "runtime" {
			cuts = append(cuts, it.Subject+" "+it.Detail)
		}
	}
	if len(cuts) != 3 {
		t.Fatalf("Want only the owner's three forwards, got %v", cuts)
	}
	for _, want := range []string{"8443/tcp", "10.1.0.3:443", "53,5353/udp", "10.1.0.4", "2222/tcp", "[fd00::2]:22"} {
		if !strings.Contains(strings.Join(cuts, "\n"), want) {
			t.Errorf("Missing %s in %v", want, cuts)
		}
	}
	s.Fail("ip6tables -w 10 -t nat -S")
	var report string
	for _, it := range impactOf(t, s, "") {
		if it.Group == engine.ImpactCuts {
			report += it.Subject + " " + it.Detail + "\n"
		}
	}
	if !strings.Contains(report, "could not check") || !strings.Contains(report, "ip6tables") || !strings.Contains(report, "10.1.0.3:443") {
		t.Errorf("One unreadable family: %s", report)
	}
	for _, it := range impactOf(t, s, "runtime: {docker: false}\n") {
		if it.Module == "runtime" && it.Group == engine.ImpactCuts {
			t.Errorf("No guard: %+v", it)
		}
	}
}

func TestImpactForwardRoutes(t *testing.T) {
	s := homeServer(t)
	s.OK("iptables -w 10 -t nat -S", `
-A KUBE-SEP-API -p tcp -j DNAT --to-destination 192.0.2.11:6443
-A PREROUTING -p tcp -j DNAT --to-destination 127.0.0.53:53
-A KUBE-SEP-ONE -p tcp -j DNAT --to-destination 10.1.0.1:8000
-A PREROUTING -j DNAT --to-destination 10.1.0.2
-A PREROUTING -j DNAT --to-destination 10.1.0.3:80
-A KUBE-SEP-TWO -j DNAT --to-destination 10.1.0.4:80
-A PREROUTING -j DNAT --to-destination 10.1.0.5:80
-A PREROUTING -j DNAT --to-destination 10.1.0.6:80
-A PREROUTING -j DNAT --to-destination 10.1.0.7-10.1.0.9`)
	s.OK("ip6tables -w 10 -t nat -S", `
-A KUBE-SEP-V6 -j DNAT --to-destination [fd00::1]:80
-A PREROUTING -j DNAT --to-destination fd00::2`)
	s.OK("docker -H "+inventory.DockerSocket+" network ls", "abc\n")
	s.OK("docker -H "+inventory.DockerSocket+" network inspect", "lxdbr7\n")
	s.OK("ip route get 192.0.2.11", "local 192.0.2.11 dev lo src 192.0.2.11 uid 0\n    cache <local>\n")
	s.OK("ip route get 127.0.0.53", "local 127.0.0.53 dev lo src 127.0.0.1 uid 0\n    cache <local>\n")
	s.OK("ip route get 10.1.0.1", "10.1.0.1 dev cali123 src 10.1.0.254")
	s.OK("ip route get 10.1.0.2", "10.1.0.2 via 10.1.0.1 dev enp1s0")
	s.OK("ip route get 10.1.0.3", "10.1.0.3 dev lxdbr7")
	s.OK("ip route get 10.1.0.4", "10.1.0.4 dev br-custom")
	s.Fail("ip route get 10.1.0.5")
	s.OK("ip route get 10.1.0.6", "unreachable")
	s.OK("ip route get fd00::1", "fd00::1 dev cni0 metric 256")
	s.OK("ip route get fd00::2", "fd00::2 dev wg0")
	var cuts []string
	for _, it := range engine.Gated(impactOf(t, s, "")) {
		if it.Subject == "DNAT" {
			cuts = append(cuts, it.Detail)
		}
	}
	if len(cuts) != 5 || s.Ran("ip route get 10.1.0.7") {
		t.Errorf("Want only the discovered Docker bridge, br-, failed, unknown and range: %v", cuts)
	}
	for _, want := range []string{"10.1.0.3:80", "10.1.0.4:80", "10.1.0.5:80", "10.1.0.6:80", "10.1.0.7-10.1.0.9"} {
		if !strings.Contains(strings.Join(cuts, "\n"), want) {
			t.Errorf("Missing %s in %v", want, cuts)
		}
	}
}

func TestImpactManyForwardRoutes(t *testing.T) {
	s := newSim(t)
	s.OK("iptables -w 10 -t nat -S", strings.Repeat("-A KUBE-SEP-ONE -j DNAT --to-destination 10.1.0.1:80\n", 105))
	s.Fail("ip route get 10.1.0.1")
	var cuts []string
	for _, it := range engine.Gated(impactOf(t, s, "")) {
		if it.Subject == "DNAT" {
			cuts = append(cuts, it.Detail)
			if !strings.Contains(it.Hint, "before the first apply") {
				t.Errorf("Misleading guard opt-out: %s", it.Hint)
			}
		}
	}
	if len(cuts) != 6 || !strings.Contains(cuts[5], "100 more") {
		t.Errorf("Want five forwards and a count, got %d items", len(cuts))
	}
	n := 0
	for _, c := range s.Calls {
		if c.String() == "ip route get 10.1.0.1" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("Got %d lookups for one address", n)
	}
}

func TestImpactRestrictedListeners(t *testing.T) {
	s := newSim(t)
	s.AddFile("/proc/1/status", "Name:\tsmbd\nUid:\t0\t0\t0\t0\n", 0o444)
	s.OK("ss -Hltunp", `tcp LISTEN 0 128 *:5432 *:* users:(("postgres",pid=3,fd=1))
tcp LISTEN 0 50 *:445 *:* users:(("smbd",pid=1,fd=4))
tcp LISTEN 0 50 *:5433 *:* users:(("postgres",pid=3,fd=4))
udp UNCONN 0 0 *:8095 *:* users:(("python3",pid=2,fd=3))`)
	s.ufwAdded = []string{
		"ufw allow from 192.168.1.5 to any port 5432",
		"ufw allow from 10.1.0.0/16 to any port 445 proto tcp",
		"ufw deny from 192.168.1.0/24 to any port 8095 proto udp",
		"ufw allow 8095/udp",
		"ufw reject 5433/tcp",
		"ufw allow 5433/tcp",
	}
	items := impactOf(t, s, "")
	for key, scope := range map[string]string{"5432/tcp": "from 192.168.1.5", "samba": "from 10.1.0.0/16", "8095/udp": "from 192.168.1.0/24", "5433/tcp": "blocks all clients"} {
		found := false
		for _, it := range items {
			if it.Subject == key {
				found = it.Group == engine.ImpactCuts && it.Gate && it.Restricted && strings.Contains(it.Detail, scope) && !strings.Contains(it.Detail, "stays reachable")
			}
		}
		if !found {
			t.Errorf("missing restricted access for %s in %+v", key, items)
		}
	}
}

func TestListenerRestrictionWithSingleClientBan(t *testing.T) {
	l := inventory.Listener{Port: 8123, Proto: "tcp"}
	for _, tc := range []struct {
		rules      string
		restricted bool
	}{
		{"ufw deny from 203.0.113.9", false},
		{"ufw reject from 203.0.113.9/32", false},
		{"ufw deny from 2001:db8::9/128", false},
		{"ufw deny from 203.0.113.0/24", true},
		{"ufw deny from 203.0.113.9\nufw allow from 192.168.1.5 to any port 8123", true},
	} {
		u := inventory.UFW{Inbound: inventory.InboundRules(t.Context(), nil, tc.rules)}
		if got := listenerRestriction(u, l); (got != "") != tc.restricted {
			t.Errorf("For %q, the restriction was %q.", tc.rules, got)
		}
	}
}

func TestImpactUFWForwarding(t *testing.T) {
	const uplink = "2: eth0 inet 192.0.2.1/24\n"
	const docker = "3: docker0 inet 172.17.0.1/16\n4: br-123456789abc inet 172.18.0.1/16\n5: veth12@if9 inet 172.18.0.2/16\n6: lxdbr7 inet 172.19.0.1/24\n"
	for _, tc := range []struct {
		name, extra, input string
		v6, active         bool
		noDocker, plain    bool
		note, noRoutes     bool
	}{
		{name: "Docker alone"},
		{name: "Docker and Tailscale", extra: "7: tailscale0 inet 100.64.0.7/32"},
		{name: "Docker, cable and Wi-Fi", extra: "7: wlan0 inet 198.51.100.9/24"},
		{name: "Docker and LAN", extra: "7: eth1 inet 192.168.50.1/24", input: "eth1", note: true},
		{name: "Tailscale and LAN", extra: "7: eth1 inet 192.168.50.1/24\n8: tailscale0 inet 100.64.0.7/32", input: "eth1", noDocker: true, note: true},
		{name: "Docker and unknown routes", extra: "7: eth1 inet 192.168.50.1/24", noRoutes: true},
		{name: "Docker and LAN with UFW active", extra: "7: eth1 inet 192.168.50.1/24", active: true},
		{name: "Docker and LAN bridge", extra: "7: br0 inet 198.51.100.9/24"},
		{name: "Docker and IPv6 uplink", extra: "7: vmbr0 inet6 2001:db8::2/64", v6: true},
		{name: "Tailscale and LAN bridge", extra: "7: br0 inet 198.51.100.9/24\n8: tailscale0 inet 100.64.0.7/32", noDocker: true},
		{name: "guest and LAN bridge", extra: "7: br0 inet 198.51.100.9/24\n8: br1 inet 10.9.0.1/24", input: "br1"},
		{name: "guest", extra: "7: lxdbr0 inet 10.9.0.1/24", input: "lxdbr0"},
		{name: "VPN", extra: "7: wg0 inet 10.9.0.1/24", input: "wg0"},
		{name: "LAN", extra: "7: enp1s0 inet 10.9.0.1/24", input: "enp1s0", noDocker: true, plain: true},
		{name: "two uplinks", extra: "7: br0 inet 198.51.100.9/24", input: "br0", noDocker: true, plain: true},
		{name: "two uplinks with UFW active", extra: "7: br0 inet 198.51.100.9/24", noDocker: true, active: true},
		{name: "IPv6 only", extra: "7: incusbr0 inet6 fd00::1/64", input: "incusbr0", v6: true},
		{name: "existing box", extra: "7: virbr0 inet 10.9.0.1/24", input: "virbr0", active: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSim(t)
			s.units["docker.service"] = !tc.noDocker
			s.OK("docker -H "+inventory.DockerSocket+" network ls", "id")
			s.OK("docker -H "+inventory.DockerSocket+" network inspect", "lxdbr7\n")
			addrs := uplink + docker + tc.extra
			if tc.noDocker {
				addrs = uplink + tc.extra
			}
			s.OK("ip -o addr show", addrs)
			s.OK("ip route show default", "default via 192.0.2.254 dev eth0\ndefault via 198.51.100.1 dev br0 metric 100\ndefault via 198.51.100.1 dev wlan0 metric 200")
			s.OK("ip -6 route show default", "default via fe80::1 dev vmbr0 proto ra")
			if tc.noRoutes {
				s.On("ip route show default", system.Result{ExitCode: 1, Stdout: "default dev eth0"})
				s.Fail("ip -6 route show default")
			}
			path := "/proc/sys/net/ipv4/ip_forward"
			if tc.v6 {
				path = "/proc/sys/net/ipv6/conf/all/forwarding"
			}
			s.AddFile(path, "1\n", 0644)
			s.ufw["enable"], s.ufw["ssh"] = tc.active, tc.active
			if tc.input == "lxdbr0" {
				s.listening = `udp UNCONN 0 0 0.0.0.0%lxdbr0:67 0.0.0.0:* users:(("dnsmasq",pid=1,fd=3))`
			}
			items := impactOf(t, s, "")
			found := false
			for _, it := range items {
				if it.Subject != "routing" {
					continue
				}
				found = true
				if tc.note {
					if it.Gate || it.Hint != "" || !strings.Contains(it.Detail, "routed traffic on "+tc.input) || strings.Contains(it.Detail, "eth0") {
						t.Errorf("Expected only a warning for %s. Got %+v.", tc.input, it)
					}
					continue
				}
				if it.Gate == tc.active || (it.Group == engine.ImpactCuts) == tc.active || !strings.Contains(it.Detail, tc.input) ||
					strings.Contains(it.Detail, "lxdbr7") || strings.Contains(it.Detail, "docker0") || strings.Contains(it.Hint, " on br0") ||
					tc.plain && it.Hint != "" || !tc.plain && !strings.Contains(it.Hint, "sudo ufw route allow in on "+tc.input) {
					t.Errorf("routing review: %+v", it)
				}
				if !tc.plain && guestBridge.MatchString(tc.input) && (!strings.Contains(it.Hint, "port 67 proto udp") || !strings.Contains(it.Hint, "port 53") || tc.v6 && !strings.Contains(it.Hint, "port 547 proto udp")) {
					t.Errorf("missing DHCP or DNS advice: %+v", it)
				}
			}
			if found != (tc.input != "") {
				t.Fatalf("routing review present: %t", found)
			}
			if tc.input == "lxdbr0" && !strings.Contains(strings.Join(describe(items), "\n"), "* cuts host 67/udp") {
				t.Fatal("missing DHCP listener")
			}
			e := simEnv(t, s, testConfig(t, ""))
			gate := found && !tc.active && !tc.note
			if err := CheckApplyAccess(t.Context(), e); (err != nil) != gate {
				t.Fatalf("access review: %v", err)
			} else if err != nil && tc.plain && !strings.Contains(err.Error(), "accepts it. To accept the change") {
				t.Errorf("Consent without a routing hint: %v", err)
			} else if err != nil && !tc.plain && !strings.Contains(err.Error(), "sudo ufw route allow in on "+tc.input) {
				t.Errorf("Missing routing hint: %v", err)
			}
			if gate {
				if err := firewallStep().Apply(t.Context(), e); err == nil || s.ufw["enable"] {
					t.Fatal("enabled UFW before consent")
				}
				e.AcceptImpact = true
				if err := firewallStep().Apply(t.Context(), e); err != nil || !s.ufw["enable"] || s.Ran("ufw route") {
					t.Fatalf("after review: %v", err)
				}
			}
		})
	}
}
