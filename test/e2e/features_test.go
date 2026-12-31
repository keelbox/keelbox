//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/manifest"
)

// upgradeFrom applies the box first with keelbox built from an older commit
// (KEELBOX_E2E_UPGRADE_FROM), then with this tree, as an owner upgrading
// would. The old binary gets the config without keys it does not know.
func upgradeFrom(t *testing.T, commit, cfg, bootstrap, host, box string) {
	t.Helper()
	dir := filepath.Join(workDir, "old-src")
	if out, err := exec.Command("git", "-C", "../..", "worktree", "add", "--detach", dir, commit).CombinedOutput(); err != nil {
		t.Fatalf("worktree %s: %v\n%s", commit, err, out)
	}
	defer func() { _ = exec.Command("git", "-C", "../..", "worktree", "remove", "--force", dir).Run() }()
	old := filepath.Join(workDir, "keelbox-old")
	b := exec.Command("go", "build", "-o", old, "./cmd/keelbox")
	b.Dir = dir
	b.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", commit, err, out)
	}
	data, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	oldCfg := filepath.Join(workDir, "old.yaml")
	stripped := data
	// A keelbox older than target.ssh.host_key cannot read it; one that
	// knows it needs it to trust the fresh VM without a terminal.
	if exec.Command("git", "-C", dir, "grep", "-q", `yaml:"host_key`, "--", "internal/config").Run() != nil {
		stripped = regexp.MustCompile(`(?m)^\s*host_key:.*\n`).ReplaceAll(data, nil)
	}
	// Keys newer than the old keelbox: it parses strictly.
	if i := bytes.Index(stripped, []byte(newKeysMarker)); i >= 0 {
		stripped = stripped[:i]
	}
	if err := os.WriteFile(oldCfg, stripped, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, old, "apply", oldCfg, "--ssh-user", bootstrap); err != nil {
		t.Fatalf("apply with keelbox at %s: %v\n%s", commit, err, out)
	}
	logf(t, "PASS apply with keelbox at %s", commit)

	// A preview the old keelbox published, on a stand-in tailnet, so the
	// upgrade has a Caddy config of the old keelbox's to rewrite.
	if !haveTailnetKey() {
		must(t, host, "agent", `mkdir -p ~/e2e-www && echo kb-preview-ok > ~/e2e-www/index.html && `+
			`(setsid python3 -m http.server 3000 --bind 127.0.0.1 --directory ~/e2e-www >/dev/null 2>&1 < /dev/null &) && sleep 1`)
		_, _, cleanup := previewTailnet(t, host, box)
		must(t, host, "agent", "keelbox expose 3000 --name web", ":8401/")
		before := must(t, host, "admin", "sudo cat /var/lib/keelbox/previews/caddy.json")
		defer func() {
			must(t, host, "agent", "keelbox expose --remove web")
			_, _ = sshRun(t, host, "agent", nil, "pkill -f 'http.server 3000'; rm -rf ~/e2e-www")
			cleanup()
		}()
		defer func() {
			after := must(t, host, "admin", "sudo cat /var/lib/keelbox/previews/caddy.json")
			switch {
			case !strings.Contains(after, "X-Forwarded-Host") || !strings.Contains(after, `"localhost:3000"`):
				t.Errorf("the upgrade apply left the old Caddy config:\n%s", after)
			case after == before:
				// The old keelbox already wrote this config.
				logf(t, "PASS upgrade kept the Caddy config of a running preview, already current (Host localhost:3000, X-Forwarded-Host)")
			default:
				logf(t, "PASS upgrade rewrote the Caddy config of a running preview (Host localhost:3000, X-Forwarded-Host)")
			}
		}()
	}
	out, err := kb(t, "apply", cfg)
	if err != nil {
		t.Fatalf("upgrade apply: %v\n%s", err, out)
	}
	// What this tree changes on a box that older keelbox set up: the run
	// log of a detached apply, Remote Control's output off the journal, the
	// bwrap profile where Ubuntu lacks one (24.04).
	must(t, host, "admin", `id=$(cat /var/lib/keelbox/runs/current) && tail -n 1 /var/lib/keelbox/runs/$id.jsonl`, `"result":"ok"`)
	must(t, host, "agent", "cat ~/.config/systemd/user/keelbox-claude-remote-control.service", "StandardOutput=null")
	if strings.Contains(must(t, host, "admin", ". /etc/os-release && echo $VERSION_ID"), "24.04") {
		must(t, host, "admin", "test -e /etc/apparmor.d/keelbox-bwrap && sudo aa-status", "bwrap")
		// The copy older keelbox wrote is replaced by Ubuntu's own.
		must(t, host, "admin", "head -n 1 /etc/apparmor.d/keelbox-bwrap", "Ubuntu's own bwrap-userns-restrict profile")
	}
	logf(t, "PASS upgrade: run log ended ok, Remote Control unit updated, bwrap profile where needed")
	want := []string{"keelbox-binary"}
	// From a commit without rootless Docker for the agent, these change too.
	if exec.Command("git", "-C", dir, "grep", "-q", "agent-not-in-docker-group", "--", "internal").Run() != nil {
		want = append(want, "agent-not-in-docker-group", "agent-docker-enabled")
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("upgrade apply did not change %s:\n%s", w, out)
		}
	}
	logf(t, "PASS upgrade from %s to this tree", commit)
}

// run is kb for another binary.
func run(t *testing.T, bin string, args ...string) (string, error) {
	t.Helper()
	saved := keelbox
	keelbox = bin
	defer func() { keelbox = saved }()
	return kb(t, args...)
}

// vmPoolChecks exercises the guest watch with a rootless container, then
// lets the same guest go idle and wakes it on attach.
func vmPoolChecks(t *testing.T, h vmHome, agent func(int, string) string, admin func(string) string) {
	t.Helper()
	want(t, h.run(0, "pool", "idle", "kb-one"), "Idle shutdown is off")
	h.run(0, "pool", "idle", "kb-one", "60")
	defer h.run(0, "pool", "awake", "kb-one")
	agent(0, "docker run -d --rm --name kb-pool-check busybox sleep 600")
	admin("systemctl start keelbox-watch.service")
	want(t, h.run(0, "pool", "idle", "kb-one"), "a container is running")

	// Turning off Docker management leaves the existing daemon and
	// container running. Reset the idle policy to require a fresh sample.
	h.run(0, "pool", "idle", "kb-one", "61")
	admin(`set -eu
cfg=/etc/keelbox/keelbox.yaml
saved=$(mktemp /etc/keelbox/pool-check.XXXXXX)
cp -p "$cfg" "$saved"
trap 'mv -f "$saved" "$cfg"' EXIT
sed -i 's/^\([[:space:]]*docker:\) true$/\1 false/' "$cfg"
grep -q '^[[:space:]]*docker: false$' "$cfg"
systemctl start keelbox-watch.service`)
	want(t, h.run(0, "pool", "idle", "kb-one"), "a container is running")
	agent(0, "docker stop -t 1 kb-pool-check")

	// A quiet job behind a detached prompt.
	agent(0, "tmux new-window -d -n kb-job && tmux send-keys -t kb-job 'sleep 1200 &' Enter && sleep 2")
	h.run(0, "pool", "idle", "kb-one", "62")
	// An open login would answer first. keelbox keeps its connection for a
	// minute, and Lima's closes five minutes after the VM starts.
	var idle string
	for range 6 {
		admin("systemd-run --quiet --on-active=75s --timer-property=AccuracySec=1s systemctl start keelbox-watch.service")
		time.Sleep(90 * time.Second)
		if idle = h.run(0, "pool", "idle", "kb-one"); !strings.Contains(idle, "a login is open") {
			break
		}
	}
	want(t, idle, "pane process sleep")
	agent(0, "tmux kill-window -t kb-job; pkill -x sleep || true")

	h.run(0, "pool", "4")
	defer h.run(0, "pool", "off")
	h.run(0, "pool", "idle", "kb-one", "2")
	// Start the first check just after this login closes. Poll only on
	// the host: reading the idle status over SSH would reset the timer.
	admin("systemd-run --quiet --on-active=15s --timer-property=AccuracySec=1s systemctl start keelbox-watch.service")
	for deadline := time.Now().Add(10 * time.Minute); ; time.Sleep(5 * time.Second) {
		if out, err := h.command("pool").Output(); err == nil && strings.Contains(string(out), "kb-one  stopped") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("kb-one stayed on: %s", h.run(0, "pool", "idle", "kb-one"))
		}
	}
	h.attached("kb-one", `
set timeout 180
want {\$ }`)
	admin("grep -q idle-shutdown /var/lib/keelbox/logbook.jsonl")
}

// vmSSHChecks checks the admin's authorised keys and Lima's idle
// connection after the guest has rebooted and been stopped and started.
func vmSSHChecks(t *testing.T, admin func(string) string, gateway string) {
	t.Helper()
	if owners := strings.Fields(admin("stat -c %U ~admin/.ssh ~admin/.ssh/authorized_keys")); strings.Join(owners, " ") != "admin admin" {
		t.Errorf("owners of .ssh and authorized_keys: %v", owners)
	}
	// The starts have not put the admin's key beside the block apply keeps,
	// where it would outlive its removal from the config.
	if n := strings.TrimSpace(admin("grep -c keelbox-e2e ~admin/.ssh/authorized_keys")); n != "1" {
		t.Errorf("the admin's key is there %s times", n)
	}

	// Lima's idle connection does not stay as a login.
	want(t, admin("sshd -T -C user=admin,host=host,addr="+gateway+",lport=22"), "unusedconnectiontimeout 300")
}

// subuidProbe is a shell command for the agent that opens a TCP connection
// from one of its subordinate uids while staying on the box's own network:
// rootlesskit maps /etc/subuid's range into a user namespace without a
// network namespace, and setpriv switches to uid 1 there. It prints
// subuid=1 from inside, then kb-open or kb-closed, or no-rootlesskit when
// the box lacks either tool.
func subuidProbe(hostPort string) string {
	return `if command -v rootlesskit >/dev/null && command -v setpriv >/dev/null; then ` +
		`rootlesskit --net=host sh -c 'setpriv --reuid=1 --regid=1 --clear-groups sh -c "echo subuid=\$(id -u); ` +
		`timeout 5 bash -c \"exec 3<>/dev/tcp/` + hostPort + `\" 2>&1 && echo kb-open || echo kb-closed"' 2>&1; ` +
		`else echo no-rootlesskit; fi`
}

// isolationChecks cover what the box enforces between the agent, the admin
// and the network. Each claim in the primer has a check here.
func isolationChecks(t *testing.T, host, bootstrap string) {
	t.Helper()
	expect := func(name, user, remote string, want ...string) {
		t.Helper()
		out, _ := sshRun(t, host, user, nil, remote)
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: output lacks %q:\n%s", name, w, out)
				return
			}
		}
		logf(t, "PASS %s: %s", name, firstLine(out))
	}
	expect("agent docker is rootless", "agent", "docker info --format '{{.SecurityOptions}}'", "rootless")
	expect("agent cannot use the system daemon", "agent", "docker -H unix:///var/run/docker.sock ps 2>&1", "permission denied")
	if out, _ := sshRun(t, host, "agent", nil, "id -nG"); strings.Contains(" "+out+" ", " docker ") {
		t.Errorf("agent is in the docker group: %s", out)
	}

	ssh := "ssh -o BatchMode=yes -o ConnectTimeout=5 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"
	expect("agent cannot ssh to the box (loopback)", "agent", ssh+" admin@127.0.0.1 true 2>&1; echo rc=$?", "Connection refused", "rc=255")
	expect("agent cannot ssh to the box (its address)", "agent", ssh+" admin@"+host+" true 2>&1; echo rc=$?", "Connection refused", "rc=255")
	expect("agent container cannot reach box SSH", "agent",
		"docker run --rm busybox sh -c 'nc -w 5 "+host+" 22 </dev/null >/dev/null 2>&1 && echo open || echo closed'", "closed")
	expect("agent may reach SSH elsewhere (github.com:22)", "agent",
		"timeout 10 bash -c '</dev/tcp/github.com/22' && echo reachable", "reachable")
	expect("ssh-agent forwarding off for the agent", "admin", "sudo sshd -T -C user=agent,host=localhost,addr=127.0.0.1 | grep -i allowagentforwarding", "allowagentforwarding no")
	// The agent's subordinate uids are the agent's too. Nothing may listen
	// at the metadata address (an LXD VM), where that half shows little.
	for _, c := range [][2]string{{"SSH on the box", "127.0.0.1/22"}, {"the metadata address", "169.254.169.254/80"}} {
		name := "agent's subordinate uid cannot reach " + c[0]
		out, _ := sshRun(t, host, "agent", nil, subuidProbe(c[1]))
		switch {
		case strings.Contains(out, "no-rootlesskit"):
			logf(t, "SKIP %s: no rootlesskit or setpriv on the box", name)
		case !strings.Contains(out, "subuid=1") || !strings.Contains(out, "kb-closed") || strings.Contains(out, "kb-open"):
			t.Errorf("%s: want subuid=1 and kb-closed:\n%s", name, out)
		default:
			logf(t, "PASS %s (rootlesskit --net=host, setpriv --reuid=1)", name)
		}
	}
	everyAccountChecks(t, host)

	// Published ports: rootless (agent) and rootful (root) containers on all
	// interfaces answer on the box and not from this machine.
	ports := map[string]string{
		"rootless": "docker run -d --name e2e-port -p 18082:8080 busybox httpd -f -p 8080",
		"rootful":  "sudo docker run -d --name e2e-port -p 18083:8080 busybox httpd -f -p 8080",
	}
	users := map[string]string{"rootless": "agent", "rootful": "admin"}
	port := map[string]string{"rootless": "18082", "rootful": "18083"}
	for _, kind := range []string{"rootless", "rootful"} {
		if out, err := sshRun(t, host, users[kind], nil, ports[kind]+" >/dev/null && sleep 2 && timeout 5 bash -c '</dev/tcp/127.0.0.1/"+port[kind]+"' && echo local-ok"); err != nil || !strings.Contains(out, "local-ok") {
			t.Errorf("%s published port not reachable on the box: %v\n%s", kind, err, out)
			continue
		}
		c, err := net.DialTimeout("tcp", net.JoinHostPort(host, port[kind]), 5*time.Second)
		if err == nil {
			_ = c.Close()
			t.Errorf("%s published port %s reachable from outside the box", kind, port[kind])
		} else {
			logf(t, "PASS %s published port: reachable on the box, not from outside (%v)", kind, err)
		}
		docker := "docker"
		if kind == "rootful" {
			docker = "sudo docker"
		}
		_, _ = sshRun(t, host, users[kind], nil, docker+" rm -f e2e-port")
	}

	if bootstrap != "root" {
		if out, err := sshRun(t, host, bootstrap, nil, "true"); err == nil {
			t.Errorf("cloud default user %s can still log in", bootstrap)
		} else {
			logf(t, "PASS cloud default user %s locked: %s", bootstrap, firstLine(out))
		}
	}
	// root is never expired: cron refuses an expired root's jobs.
	if out, err := sshRun(t, host, "admin", nil, "sudo chage -l root | grep '^Account expires'"); err != nil || !strings.Contains(out, "never") {
		t.Errorf("root's account expires: %v %s", err, out)
	} else {
		logf(t, "PASS root not expired")
	}
}

// everyAccountChecks cover the network limits as they apply to every
// account but root, not the agent alone (ADR 0076): an account that is
// neither (nobody) is refused the box's SSH port and the metadata address,
// root is not, and what the box itself needs from link-local services
// still works with the table loaded: names, time and apt.
func everyAccountChecks(t *testing.T, host string) {
	t.Helper()
	// probe opens a TCP connection and prints bash's own error, then
	// kb-open or kb-closed.
	probe := func(sudo, hostPort string) string {
		return sudo + ` timeout 5 bash -c 'exec 3<>/dev/tcp/` + hostPort + `' 2>&1 && echo kb-open || echo kb-closed`
	}
	admin := func(remote string) string {
		t.Helper()
		out, _ := sshRun(t, host, "admin", nil, remote)
		return out
	}
	listing := admin("sudo nft list table inet keelbox_agent")
	if !strings.Contains(listing, "chain linklocal") || !strings.Contains(listing, "fib daddr type local") {
		t.Errorf("the loaded table is not the one that limits every account but root:\n%s", listing)
	}
	logf(t, "the loaded table as nft lists it:\n%s", listing)

	for _, c := range []struct{ name, hostPort, also string }{
		{"SSH on the box (loopback)", "127.0.0.1/22", "refused"},
		{"SSH on the box (its address)", host + "/22", "refused"},
		// Nothing may listen at the metadata address (an LXD VM); the
		// reject answers before anything there could.
		{"the metadata address", "169.254.169.254/80", ""},
	} {
		name := "an account that is neither root nor the agent (nobody) cannot reach " + c.name
		out := admin(probe("sudo -u nobody", c.hostPort))
		if !strings.Contains(out, "kb-closed") || strings.Contains(out, "kb-open") || !strings.Contains(out, c.also) {
			t.Errorf("%s: want kb-closed:\n%s", name, out)
			continue
		}
		logf(t, "PASS %s: %s", name, firstLine(out))
	}
	if out := admin(probe("sudo", "127.0.0.1/22")); !strings.Contains(out, "kb-open") {
		t.Errorf("root cannot reach SSH on the box:\n%s", out)
	} else {
		logf(t, "PASS root reaches SSH on the box (loopback)")
	}
	// Root keeps the metadata service, which cloud-init and the clouds'
	// guest agents use. Which cloud this is: what cloud-init found, and the
	// machine's vendor as the hypervisor states it.
	what := strings.ToLower(strings.Join(strings.Fields(admin("cloud-id 2>/dev/null; cat /sys/class/dmi/id/sys_vendor 2>/dev/null")), " "))
	cloud := ""
	for _, c := range []string{"aws", "amazon", "gce", "google", "hetzner", "digitalocean"} {
		if strings.Contains(what, c) {
			cloud = c
			break
		}
	}
	if cloud == "" {
		logf(t, "SKIP root reaches the metadata address: this machine (%s) is on none of the clouds whose metadata service this test knows", what)
	} else if out := admin(probe("sudo", "169.254.169.254/80")); !strings.Contains(out, "kb-open") {
		t.Errorf("root cannot reach the metadata address (%s):\n%s", what, out)
	} else {
		logf(t, "PASS root reaches the metadata address (%s)", what)
	}

	// Names, with the resolver's cache emptied first so the answers come
	// from the resolver the network gave the box (link-local on Google
	// Cloud), through systemd-resolved where the box uses it.
	resolved := strings.Contains(admin("systemctl is-active --quiet systemd-resolved && echo kb-resolved"), "kb-resolved")
	if resolved {
		logf(t, "systemd-resolved's servers: %s", strings.Join(strings.Fields(admin("sudo resolvectl flush-caches; resolvectl dns")), " "))
	}
	for _, user := range []string{"agent", "admin"} {
		cmd, who := "getent hosts example.com", user
		if user == "admin" {
			cmd, who = "sudo "+cmd, "root"
		}
		if out, err := sshRun(t, host, user, nil, cmd); err != nil || !strings.Contains(out, "example.com") {
			t.Errorf("%s cannot resolve example.com: %v\n%s", who, err, out)
		} else {
			logf(t, "PASS %s resolves names: %s", who, firstLine(out))
		}
	}
	if resolved {
		if out, err := sshRun(t, host, "admin", nil, "sudo resolvectl flush-caches; resolvectl query example.org"); err != nil || !strings.Contains(out, "example.org:") {
			t.Errorf("resolvectl query example.org: %v\n%s", err, out)
		} else {
			logf(t, "PASS systemd-resolved answers a name it had not cached: %s", firstLine(out))
		}
	} else {
		logf(t, "SKIP resolvectl query: systemd-resolved is not in use on this box")
	}

	// Time. The clock stays synchronised, and the time service gets an
	// answer from its source after a restart, so with the table loaded:
	// that source is link-local on AWS and Google Cloud.
	out := admin(`if systemctl is-active --quiet systemd-timesyncd; then echo kb-time=timesyncd; sudo systemctl restart systemd-timesyncd; ` +
		`for i in $(seq 1 45); do timedatectl timesync-status 2>/dev/null | grep -q 'Packet count: [1-9]' && break; sleep 2; done; ` +
		`timedatectl timesync-status 2>&1 | grep -E 'Server:|Packet count:'; ` +
		`elif systemctl is-active --quiet chrony || systemctl is-active --quiet chronyd; then echo kb-time=chrony; ` +
		`sudo chronyc waitsync 30 0 0 2 >/dev/null 2>&1; sudo chronyc -n sources 2>&1; ` +
		`else echo kb-time=none; fi; timedatectl show -p NTPSynchronized`)
	answered := strings.Contains(out, "Packet count:") // timesyncd: a reply since the restart
	if strings.Contains(out, "kb-time=chrony") {
		answered = strings.Contains(out, "\n^*") // chrony: a source it is synchronised to now
	}
	switch {
	case strings.Contains(out, "kb-time=none"):
		logf(t, "SKIP the clock is synchronised: neither systemd-timesyncd nor chrony runs on this box")
	case !strings.Contains(out, "NTPSynchronized=yes") || !answered:
		t.Errorf("the clock is not synchronised, or the time service got no answer from its source with the table loaded:\n%s", out)
	default:
		logf(t, "PASS the clock is synchronised and its source answers: %s", strings.Join(strings.Fields(out), " "))
	}

	// apt's downloads run as the account _apt, which is neither root nor
	// excepted: its names go through the box's resolver.
	if out, err := sshRun(t, host, "admin", nil, "sudo apt-get update 2>&1"); err != nil ||
		strings.Contains(out, "Failed to fetch") || strings.Contains(out, "Temporary failure") || strings.Contains(out, "Could not resolve") || strings.Contains(out, "Could not connect") {
		t.Errorf("apt-get update as root: %v\n%s", err, out)
	} else {
		logf(t, "PASS apt-get update as root")
	}
}

// paneOOMCheck fills memory in a tmux pane until the kernel stops the
// process, and looks whether its neighbour in the pane is still there
// (ADR 0081). The pane's systemd unit is capped first, so the box itself
// does not run short. tmux puts each pane in a scope of its own; tmux 3.6
// (Ubuntu 26.04) does so a moment after the pane starts, so the check
// waits for it, and takes the tmux service for a tmux that makes none.
func paneOOMCheck(t *testing.T, host string) {
	t.Helper()
	defer func() {
		_, _ = sshRun(t, host, "agent", nil, `export XDG_RUNTIME_DIR=/run/user/$(id -u); tmux kill-session -t kb-oom 2>/dev/null; `+
			`systemctl --user set-property --runtime keelbox-tmux.service MemoryMax=infinity MemorySwapMax=infinity; true`)
	}()
	out := must(t, host, "agent", `export XDG_RUNTIME_DIR=/run/user/$(id -u); tmux kill-session -t kb-oom 2>/dev/null; tmux new-session -d -s kb-oom; `+
		`p=$(tmux display -p -t kb-oom '#{pane_pid}'); `+
		`for i in $(seq 1 20); do cg=$(sed -n 's/^0:://p' /proc/$p/cgroup); case "$cg" in */tmux-spawn-*.scope) break;; esac; sleep 0.25; done; u=$(basename "$cg"); `+
		`case "$u" in tmux-spawn-*.scope|keelbox-tmux.service) ;; *) echo "the pane is in neither a scope of its own nor the tmux service: $cg"; exit 1;; esac; `+
		`systemctl --user set-property --runtime "$u" MemoryMax=150M MemorySwapMax=0; `+
		`tmux send-keys -t kb-oom 'sleep 613 & python3 -c "a=[b\"x\"*(10<<20) for i in range(4096)]"' Enter; `+
		`ev=/sys/fs/cgroup$cg/memory.events; `+
		`for i in $(seq 1 40); do grep -q '^oom_kill [1-9]' "$ev" && break; sleep 0.5; done; sleep 2; `+
		`echo "unit=$u policy=$(systemctl --user show -p OOMPolicy --value "$u") $(grep '^oom_kill ' "$ev")"; `+
		`pgrep -P "$p" -x sleep >/dev/null && echo neighbour=alive || echo neighbour=gone; tmux has-session -t main && echo main=there || echo main=gone`,
		"policy=continue")
	if !regexp.MustCompile(`oom_kill [1-9]`).MatchString(out) {
		t.Errorf("the kernel stopped nothing in the pane, so the check proved nothing:\n%s", out)
	}
	if !strings.Contains(out, "neighbour=alive") || !strings.Contains(out, "main=there") {
		t.Errorf("a process in the pane was stopped for memory and more went with it:\n%s", out)
	} else {
		logf(t, "PASS a tmux pane and the other sessions keep running when the kernel stops one of the pane's processes for memory (%s)", strings.Fields(out)[0])
	}
}

// terminfoChecks log in as the agent with the TERM names Ghostty (and
// cmux) and kitty send over ssh: tmux starts in a terminal script(1)
// provides and tput moves the cursor, while a name with no entry still
// fails as tmux does. Every account reads the entries (ADR 0094).
func terminfoChecks(t *testing.T, host string) {
	t.Helper()
	must(t, host, "agent", "stat -c '%n %a %U' /etc/terminfo/x /etc/terminfo/x/xterm-ghostty /usr/share/terminfo/x/xterm-kitty",
		"/etc/terminfo/x 755 root", "/etc/terminfo/x/xterm-ghostty 644 root", "/usr/share/terminfo/x/xterm-kitty 644 root")
	tmux := func(term string) (string, error) {
		return sshRun(t, host, "agent", nil, "TERM="+term+" script -qec 'tmux -L kb-term new-session true' /dev/null </dev/null")
	}
	ok := true
	for _, term := range []string{"xterm-ghostty", "xterm-kitty"} {
		if out, err := sshRun(t, host, "agent", nil, "TERM="+term+" tput cup 0 0"); err != nil {
			ok = false
			t.Errorf("TERM=%s: tput failed for the agent: %v\n%s", term, err, out)
		}
		if out, err := tmux(term); err != nil {
			ok = false
			t.Errorf("TERM=%s: the agent's tmux did not start: %v\n%s", term, err, out)
		}
	}
	// The control: the same tmux, with a TERM no entry has.
	if out, err := tmux("xterm-kb-none"); err == nil || !strings.Contains(out, "missing or unsuitable terminal") {
		ok = false
		t.Errorf("tmux with a TERM no entry has did not fail as tmux does, so the check proves nothing: %v\n%s", err, out)
	}
	if !ok {
		return
	}
	logf(t, "PASS over ssh with TERM xterm-ghostty and xterm-kitty, the agent's tmux starts and tput works; the entries are readable by every account")
}

// statusLineChecks read the status line of the agent's session from the
// running tmux server (the one the watch run brought back, so it started
// with this keelbox's config): the box's name on the left, how to leave on
// the right, and the prefix and the user's own settings as they were.
func statusLineChecks(t *testing.T, host, box string) {
	t.Helper()
	// The options as set: the right side has the whole hint for 100 columns
	// and more ("#," is a comma inside a tmux conditional).
	must(t, host, "agent", "tmux show-options -gv status-left; tmux show-options -gv status-right",
		"#{l:"+box+"}", "keelbox", " Ctrl-b d ", "leave#, everything keeps running", " Scrolling ", "scroll")
	// As tmux draws it for session main, for whichever client is attached or
	// none (no width: the narrowest form). Either way it names the box (cut
	// to 12 or 16 characters) and shows the key.
	short := box
	if len(short) > 12 {
		short = short[:11]
	}
	drawn := must(t, host, "agent", "tmux display-message -p -t main '#{T:status-left}|#{T:status-right}'", " "+short, " Ctrl-b d ")
	if strings.Contains(drawn, "#{") || strings.Contains(drawn, "Scrolling") {
		t.Errorf("the status line has a format tmux did not expand, or a state it is not in:\n%s", drawn)
	}
	must(t, host, "agent", "tmux show-options -gv prefix", "C-b")
	must(t, host, "agent", "tmux list-keys -T prefix g", "display-popup", "keelbox status")
	logf(t, "PASS the tmux status line names the box and says how to leave (Ctrl-b d), lists the keys and scrolling, Ctrl-b g shows the status, and the prefix is tmux's own")
	// Pane titles follow the number of panes, in a server on its own socket
	// with keelbox's config, so the agent's sessions are not touched.
	out, err := sshRun(t, host, "agent", nil, `set -e; grep -v run-shell ~/.config/tmux/keelbox.conf > /tmp/kb-base.conf; `+
		`tmux -L kb-panes -f /tmp/kb-base.conf new-session -d -s p -x 100 -y 30; tmux -L kb-panes display-message -p -t p '#{pane-border-status}'; `+
		`tmux -L kb-panes split-window -t p; tmux -L kb-panes display-message -p -t p '#{pane-border-status}'; `+
		`tmux -L kb-panes kill-pane -t p.1; tmux -L kb-panes display-message -p -t p '#{pane-border-status}'; `+
		`tmux -L kb-panes kill-server; rm -f /tmp/kb-base.conf`)
	if err != nil || strings.Fields(out) == nil || strings.Join(strings.Fields(out), " ") != "off top off" {
		t.Errorf("pane titles do not show only in a split window (want off top off): %v\n%s", err, out)
	} else {
		logf(t, "PASS a split window titles its panes and a single pane gives up no row")
	}
	// A window at a shell prompt is named after its directory, ~ at home.
	out, err = sshRun(t, host, "agent", nil, `set -e; grep -v run-shell ~/.config/tmux/keelbox.conf > /tmp/kb-base.conf; `+
		`tmux -L kb-names -f /tmp/kb-base.conf new-session -d -s n -c /tmp bash; tmux -L kb-names new-window -d -t n -c ~ bash; sleep 1; `+
		`tmux -L kb-names send-keys -t n:1 Enter; tmux -L kb-names send-keys -t n:2 Enter; sleep 3; `+
		`tmux -L kb-names list-windows -t n -F '#W'; tmux -L kb-names kill-server; rm -f /tmp/kb-base.conf`)
	if err != nil || strings.Join(strings.Fields(out), " ") != "tmp ~" {
		t.Errorf("windows at a shell are not named after their directory (want tmp ~): %v\n%s", err, out)
	} else {
		logf(t, "PASS a window at a shell prompt is named after its directory")
	}
	// What the user sets after keelbox's source-file line wins: a server on
	// its own socket reads keelbox's config as ~/.tmux.conf does, then one
	// line of the user's. The plugins are left out, so this
	// second server neither saves nor restores the agent's real sessions.
	out, err = sshRun(t, host, "agent", nil, `set -e; grep -v run-shell ~/.config/tmux/keelbox.conf > /tmp/kb-base.conf; `+
		`printf 'source-file -q /tmp/kb-base.conf\nset -g status-right "mine"\n' > /tmp/kb-tmux.conf; `+
		`tmux -L kb-own -f /tmp/kb-tmux.conf new-session -d -s own; tmux -L kb-own show-options -gv status-right; tmux -L kb-own show-options -gv status-left; `+
		`tmux -L kb-own kill-server; rm -f /tmp/kb-tmux.conf /tmp/kb-base.conf`)
	if err != nil || !strings.HasPrefix(out, "mine\n") || !strings.Contains(out, "#{l:"+box+"}") {
		t.Errorf("a status-right set after keelbox's config does not replace keelbox's, or took status-left with it: %v\n%s", err, out)
	} else {
		logf(t, "PASS a tmux setting after keelbox's source-file line replaces keelbox's")
	}
}

// welcomeChecks start a session as the agent and read its panes: the first
// pane begins with keelbox's welcome, built from this box (its name, the
// agent without sudo, both agent CLIs, the projects directory, the way out
// and back, the way to root), once; a second window and a shell without a
// terminal get nothing.
func welcomeChecks(t *testing.T, host, box string) {
	t.Helper()
	defer func() { _, _ = sshRun(t, host, "agent", nil, "tmux kill-session -t kb-welcome 2>/dev/null; true") }()
	// Nobody is attached: the session is as wide as it is told to be, here
	// wide enough for every line's whole wording whatever the box is called.
	first := must(t, host, "agent", `tmux kill-session -t kb-welcome 2>/dev/null; tmux new-session -d -s kb-welcome -x 160 -y 30; `+
		`for i in $(seq 1 30); do tmux capture-pane -p -t kb-welcome | grep -q 'Come back' && break; sleep 0.5; done; sleep 1; tmux capture-pane -p -t kb-welcome`,
		box, "you are the agent, an account keelbox gives no sudo", "Ubuntu ",
		"Start an agent   claude    codex",
		"Your work        ~/projects",
		"Leave            Ctrl-b then d: everything here keeps running",
		"Come back        keelbox attach "+box+" --session kb-welcome   (from your computer)",
		"Packages         keelbox install NAME: an Ubuntu package, without sudo",
		"Need root?       from your computer: keelbox ssh "+box+" --admin")
	if n := strings.Count(first, "Come back"); n != 1 {
		t.Errorf("a new session's first pane shows the welcome %d times:\n%s", n, first)
	}
	if lines := strings.Split(strings.TrimRight(first, "\n"), "\n"); len(lines) != 8 || !strings.Contains(lines[7], "$") {
		t.Errorf("the first pane is not seven lines of welcome and a prompt:\n%s", first)
	}
	logf(t, "PASS a new tmux session's first pane starts with the welcome, once, built from this box")

	// A second window, once its shell is at a prompt, and a nested shell
	// in the first pane: nothing more. The mark is gone.
	out, err := sshRun(t, host, "agent", nil, `w=$(tmux new-window -d -t kb-welcome: -P -F '#{window_id}'); `+
		`for i in $(seq 1 30); do tmux capture-pane -p -t "$w" | grep -q '\$' && break; sleep 0.5; done; tmux capture-pane -p -t "$w"; `+
		`tmux send-keys -t kb-welcome:1 bash Enter; sleep 3; echo "first: $(tmux capture-pane -p -t kb-welcome:1 | grep -c 'Come back')"; `+
		`echo "mark: [$(tmux show-options -qv -t kb-welcome @keelbox-welcome)]"`)
	if err != nil || !strings.Contains(out, "$") || strings.Count(out, "Come back") != 0 || strings.Contains(out, "Need root?") || !strings.Contains(out, "first: 1\n") || !strings.Contains(out, "mark: []") {
		t.Errorf("a second window, or a second shell in the first pane, shows the welcome again: %v\n%s", err, out)
	} else {
		logf(t, "PASS a second window and a second shell in the first pane show no welcome")
	}

	// As the agent with no terminal: the command the shell runs (it is in
	// the agent's ~/.bashrc) exits 0 and prints nothing, and a command
	// over ssh, which reads ~/.bashrc up to its interactive guard, gets no
	// welcome either.
	must(t, host, "agent", "grep -c '/usr/local/bin/keelbox welcome --box .*"+box+".* --agent .*agent.* --projects .*projects.* --session ' ~/.bashrc", "1")
	out, err = sshRun(t, host, "agent", nil, "/usr/local/bin/keelbox welcome --box "+box+" --agent agent --projects projects --session main </dev/null; echo \"exit=$?\"")
	if err != nil || out != "exit=0\n" {
		t.Errorf("keelbox welcome as the agent without a terminal: %v\n%q", err, out)
	}
	if out, err := sshRun(t, host, "agent", nil, "true"); err != nil || strings.Contains(out, "Come back") || strings.Contains(out, "keelbox attach") {
		t.Errorf("ssh agent@box true prints the welcome: %v\n%q", err, out)
	} else {
		logf(t, "PASS keelbox welcome exits 0 and prints nothing without a terminal, and ssh agent@box command prints nothing")
	}
}

// firstAttachChecks cover the session a box's first apply starts: the tmux
// server came up, with session main, before keelbox and the agent CLIs were
// installed, so main's first shell could not print the welcome and left
// "retry" in the session's mark. The first attach starts that untouched
// shell again, and it prints the welcome with both agent CLIs.
func firstAttachChecks(t *testing.T, host, box, cfg string) {
	t.Helper()
	mark, _ := sshRun(t, host, "agent", nil, "tmux show-options -qv -t main @keelbox-welcome")
	logf(t, "session main's welcome mark after the first apply: %q", strings.TrimSpace(mark))
	if before, _ := sshRun(t, host, "agent", nil, "tmux capture-pane -p -t main"); strings.Contains(before, "Come back") && !strings.Contains(before, "claude    codex") {
		t.Errorf("session main printed its welcome before the agent CLIs were installed:\n%s", before)
	}
	// attach needs a terminal; script(1) provides one. Its input stays
	// open, so no end-of-file reaches the shell in main.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close(); _ = r.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "script", "-qec", fmt.Sprintf("%s attach %s", keelbox, cfg), "/dev/null")
	cmd.Dir = workDir
	cmd.Stdin = r
	_ = cmd.Run()
	out, err := sshRun(t, host, "agent", nil, "tmux capture-pane -p -t main; echo \"mark: [$(tmux show-options -qv -t main @keelbox-welcome)]\"")
	if err != nil || strings.Count(out, "Come back") != 1 || !strings.Contains(out, box) || !strings.Contains(out, "Start an agent") || !strings.Contains(out, "claude    codex") || !strings.Contains(out, "mark: []") {
		t.Errorf("the first attach to the session the first apply started does not show the welcome once, with both agent CLIs: %v\n%s", err, out)
	} else {
		logf(t, "PASS the first attach after the first apply shows the welcome in session main, once, with both agent CLIs")
	}
}

// welcomeAfterRebootChecks count the welcome in every pane of the sessions
// tmux-resurrect brought back. A restored session skips the welcome.
// A new session created after the restore still shows it once.
func welcomeAfterRebootChecks(t *testing.T, host string) {
	t.Helper()
	out := must(t, host, "agent", `for s in $(tmux list-sessions -F '#{session_id}'); do n=0; `+
		`for p in $(tmux list-panes -s -t "$s" -F '#{pane_id}'); do n=$((n + $(tmux capture-pane -p -S - -t "$p" | grep -c 'Come back'))); done; `+
		`echo "session $(tmux display-message -p -t "$s" '#{session_name}') welcomes=$n"; done`, "session main welcomes=")
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasSuffix(l, "welcomes=0") {
			t.Errorf("a restored session shows the welcome:\n%s", out)
			return
		}
	}
	logf(t, "PASS restored sessions skip the welcome")
	out, err := sshRun(t, host, "agent", nil, `tmux new-session -d -s kb-after -x 160 -y 30; `+
		`for i in $(seq 1 30); do tmux capture-pane -p -t kb-after | grep -q 'Come back' && break; sleep 0.5; done; tmux capture-pane -p -t kb-after | grep -c 'Come back'; tmux kill-session -t kb-after`)
	if err != nil || strings.TrimSpace(out) != "1" {
		t.Errorf("a session created after the reboot does not start with the welcome: %v\n%s", err, out)
	} else {
		logf(t, "PASS a session created after the reboot starts with the welcome")
	}
}

//go:embed tmux-restore.sh
var restoreScript string

func restoreChecks(t *testing.T, host string) {
	t.Helper()
	for _, mode := range []string{
		"busy-manual", "busy-expire", "busy-start", "tmpdir",
		"default-command", "exec-shell", "helper", "default-shell",
		"normal", "other", "together", "slow", "race", "unit", "crash", "manual", "partial", "small", "timeout", "manual-timeout",
		"killed", "empty", "unreadable", "only-empty", "only-unreadable", "invalid", "stop", "mark", "limit", "replaced", "sessionless", "held", "busy", "restart", "blocked", "inaccessible",
	} {
		// The unit runs under the user manager, so give its bwrap the
		// same private directory to mount over /tmp.
		out, err := sshRun(t, host, "agent", nil, `private=$(mktemp -d "$HOME/kb-restore.XXXXXXXX") || exit 1
trap 'rm -rf "$private"' EXIT
bwrap --dev-bind / / --bind "$private" /tmp -- bash -s -- `+mode+` "$private" <<'CHECK'
`+restoreScript+"CHECK")
		if err != nil {
			j, _ := sshRun(t, host, "agent", nil, "journalctl --user -b --no-pager -u keelbox-tmux.service -n 30")
			t.Errorf("tmux restore (%s): %v\n%s\n%s", mode, err, out, j)
		} else {
			logf(t, "PASS tmux restore (%s)", mode)
		}
	}
}

// sessionChecks drive the laptop-side session commands.
func sessionChecks(t *testing.T, host, box, cfg string) {
	t.Helper()
	out, err := kb(t, "sessions", cfg)
	if err != nil || !strings.Contains(out, "main") {
		t.Errorf("sessions: %v\n%s", err, out)
	}
	must(t, host, "agent", "tmux new-session -d -s kb-café")
	out, err = kb(t, "status", cfg)
	must(t, host, "agent", "tmux kill-session -t kb-café")
	if err != nil || !strings.Contains(out, "kb-café") {
		t.Errorf("Status lost the UTF-8 session name. Got %v and %s.", err, out)
	}
	// attach needs a terminal; script(1) provides one. The session is created
	// on attach and outlives the client, which timeout ends.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "script", "-qec", fmt.Sprintf("%s attach %s --session e2e", keelbox, cfg), "/dev/null")
	cmd.Dir = workDir
	_ = cmd.Run()
	out, err = kb(t, "sessions", cfg)
	if err != nil || !strings.Contains(out, "e2e") {
		t.Errorf("attach did not create session e2e: %v\n%s", err, out)
	} else {
		logf(t, "PASS attach and sessions")
	}
	// A session started with a command runs no login shell: it has only
	// what the tmux server got from the agent's user manager, which
	// lingering started before apply wrote environment.d. Before any
	// reboot, it finds the agent CLIs, which the vendors' installers put in
	// ~/.local/bin, and the mise tools, whose shims come first.
	envOut, err := sshRun(t, host, "agent", nil, `tmux new-session -d -s kb-env 'for c in claude codex node pnpm; do command -v $c >/dev/null && echo "$c found" || echo "$c missing"; done > /tmp/kb-env.out 2>&1'; `+
		`for i in 1 2 3 4 5 6 7 8 9 10; do [ -s /tmp/kb-env.out ] && break; sleep 1; done; cat /tmp/kb-env.out; rm -f /tmp/kb-env.out; systemctl --user show-environment | grep '^PATH='`)
	if err != nil || strings.Contains(envOut, "missing") || strings.Count(envOut, " found") != 4 || !strings.Contains(envOut, "PATH=/home/agent/.local/share/mise/shims:") || !strings.Contains(envOut, "/home/agent/.local/bin:") {
		t.Errorf("a tmux session started with a command lacks the agent's PATH: %v\n%s", err, envOut)
	} else {
		logf(t, "PASS a fresh tmux session started with a command finds claude, codex, node and pnpm before any reboot")
	}
	// The server the watch run brought back (watchdogChecks) has the
	// agent's own PATH from its user manager, not the fixed PATH keelbox
	// gives the commands it runs as the agent (ADR 0053).
	must(t, host, "agent", "tmux show-environment -g PATH", "/.local/share/mise/shims:", "/.local/bin")
	logf(t, "PASS the tmux server keeps the agent's own PATH")
	statusLineChecks(t, host, box)
	terminfoChecks(t, host)
	paneOOMCheck(t, host)
	welcomeChecks(t, host, box)
	restoreChecks(t, host)
	if out, err := kb(t, "login", cfg); err == nil || !strings.Contains(out, "needs a terminal") {
		t.Errorf("login without a terminal: %v\n%s", err, out)
	} else {
		logf(t, "PASS login refuses to run without a terminal")
	}
}

// upgradeChecks exercise the release guard and rollback.
func upgradeChecks(t *testing.T, host, cfg string) {
	t.Helper()
	// Pretend the box was last applied by a newer release.
	forge := `sudo sed -i '$ s/"release":"[^"]*"/"release":"2099.1.0"/' /var/lib/keelbox/logbook.jsonl`
	if out, err := sshRun(t, host, "admin", nil, forge); err != nil {
		t.Fatalf("forge logbook: %v\n%s", err, out)
	}
	out, err := kb(t, "apply", cfg)
	if err == nil || !strings.Contains(out, "--allow-downgrade") {
		t.Errorf("apply over a newer release was not refused: %v\n%s", err, out)
	} else {
		logf(t, "PASS downgrade refused without --allow-downgrade")
	}
	if out, err := kb(t, "apply", cfg, "--allow-downgrade"); err != nil {
		t.Errorf("apply --allow-downgrade: %v\n%s", err, out)
	} else {
		logf(t, "PASS apply --allow-downgrade")
	}

	// A second keelbox build replaces the first, which rollback restores.
	next := filepath.Join(workDir, "keelbox-next")
	b := exec.Command("go", "build", "-ldflags", "-X github.com/keelbox/keelbox/internal/version.Version=v0.0.0-e2e", "-o", next, "../../cmd/keelbox")
	b.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build next: %v\n%s", err, out)
	}
	if out, err := run(t, next, "apply", cfg); err != nil || !strings.Contains(out, "keelbox-binary") {
		t.Fatalf("apply with the next build: %v\n%s", err, out)
	}
	if out, _ := sshRun(t, host, "admin", nil, "keelbox version"); !strings.Contains(out, "v0.0.0-e2e") {
		t.Errorf("box did not install the next build: %s", out)
	}
	if out, err := sshRun(t, host, "admin", nil, "sudo keelbox rollback"); err != nil {
		t.Errorf("rollback: %v\n%s", err, out)
	}
	if out, _ := sshRun(t, host, "admin", nil, "keelbox version"); strings.Contains(out, "v0.0.0-e2e") {
		t.Errorf("rollback left the next build installed: %s", out)
	} else {
		logf(t, "PASS rollback restored the previous keelbox: %s", firstLine(out))
	}
	if out, _ := sshRun(t, host, "admin", nil, "sudo cmp -s /var/lib/keelbox/keelbox.previous /usr/local/bin/keelbox || echo swapped"); !strings.Contains(out, "swapped") {
		t.Errorf("rollback did not keep the replaced keelbox as the previous one")
	}
	// From the laptop, a second rollback undoes the first. It replaces the
	// staged keelbox while that binary is running.
	if out, err := kb(t, "rollback", cfg); err != nil {
		t.Errorf("rollback from the laptop: %v\n%s", err, out)
	} else if out, _ := sshRun(t, host, "admin", nil, "keelbox version"); !strings.Contains(out, "v0.0.0-e2e") {
		t.Errorf("a second rollback, from the laptop, did not return to the next build: %s", out)
	} else {
		logf(t, "PASS rollback from the laptop undid the first rollback")
	}
	if out, err := kb(t, "apply", cfg); err != nil {
		t.Errorf("apply after rollback: %v\n%s", err, out)
	}
}

// miseGlobalChecks: a tool the agent adds with mise use -g survives the
// next apply, and the release's Node still comes from keelbox's conf.d
// fragment; mise use -g node edits the fragment, and apply puts it back
// (ADR 0107).
func miseGlobalChecks(t *testing.T, host, cfg string) {
	t.Helper()
	must(t, host, "agent", "mise use -g jq@1.7.1 >/dev/null 2>&1; jq --version", "jq-1.7.1")
	out, err := kb(t, "apply", cfg)
	if err != nil || !strings.Contains(out, "No changes.") {
		t.Fatalf("apply after mise use -g (%v):\n%s", err, out)
	}
	must(t, host, "agent", "cat ~/.config/mise/config.toml; jq --version; mise ls node", `jq = "1.7.1"`, "jq-1.7.1", "~/.config/mise/conf.d/keelbox.toml")
	logf(t, "PASS mise use -g jq as the agent survives an apply; node still from conf.d/keelbox.toml")

	// For Node, which the fragment declares, mise use -g edits the
	// fragment, and the next apply puts the release's pin back (the primer
	// says so).
	m, err := manifest.ForChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	must(t, host, "agent", "mise use -g node@22 >/dev/null 2>&1; grep '^node' ~/.config/mise/conf.d/keelbox.toml; node --version", `node = "22"`, "v22.")
	out, err = kb(t, "apply", cfg)
	if err != nil || !strings.Contains(out, "change  mise-config:") {
		t.Fatalf("apply after mise use -g node (%v):\n%s", err, out)
	}
	must(t, host, "agent", "grep '^node' ~/.config/mise/conf.d/keelbox.toml; node --version", `node = "`+m.Node+`"`, "v"+m.Node)
	logf(t, "PASS mise use -g node edits conf.d/keelbox.toml and apply puts the release's Node back")
}

// symlinkChecks replay an agent-to-root attack: the agent points ~/.config
// at /etc, so an apply that chowned through the link would give it
// /etc/docker, and with it the system Docker daemon's config. apply
// touches the agent's home only as the agent, so the run
// stops at the agent's own permission error and /etc is unchanged. A link
// from ~/.bashrc to /etc/shadow must not copy the shadow file anywhere the
// agent can read. Afterwards the agent's home is restored and re-applied.
func symlinkChecks(t *testing.T, host, cfg string) {
	t.Helper()
	etc := func() string {
		out, err := sshRun(t, host, "admin", nil, "sudo stat -c '%U:%G %a' /etc/docker /etc/docker/daemon.json; sudo find /etc -user agent -o -group agent | head")
		if err != nil {
			t.Fatalf("inspect /etc: %v\n%s", err, out)
		}
		return out
	}
	before := etc()
	if strings.Contains(before, "agent") {
		t.Fatalf("/etc already has agent-owned entries:\n%s", before)
	}
	for _, tc := range []struct{ name, plant, restore string }{
		{"~/.config -> /etc", "mv ~/.config ~/.config.e2e && ln -s /etc ~/.config", "rm ~/.config && mv ~/.config.e2e ~/.config"},
		{"~/.bashrc -> /etc/shadow", "mv ~/.bashrc ~/.bashrc.e2e && ln -s /etc/shadow ~/.bashrc", "rm ~/.bashrc && mv ~/.bashrc.e2e ~/.bashrc"},
	} {
		if out, err := sshRun(t, host, "agent", nil, tc.plant); err != nil {
			t.Fatalf("%s: plant: %v\n%s", tc.name, err, out)
		}
		passed := true
		fail := func(format string, args ...any) {
			t.Helper()
			t.Errorf(format, args...)
			passed = false
		}
		out, err := kb(t, "apply", cfg)
		if err == nil {
			fail("%s: apply through the planted link succeeded:\n%s", tc.name, out)
		} else if !strings.Contains(out, "as agent") || !strings.Contains(out, "the rest of the box is applied") {
			fail("%s: apply failed for another reason, or stopped the whole run:\n%s", tc.name, out)
		}
		if out, err := kb(t, "doctor", cfg); err == nil {
			fail("%s: doctor passed with the agent's home broken:\n%s", tc.name, out)
		}
		if after := etc(); after != before {
			fail("%s: /etc changed:\nbefore:\n%s\nafter:\n%s", tc.name, before, after)
		}
		// No regular file in the agent's home may hold a copy of /etc/shadow.
		copies, err := sshRun(t, host, "admin", nil, `sudo find /home/agent -xdev -type f -size -1M -exec cmp -s /etc/shadow {} \; -print`)
		if err != nil || strings.TrimSpace(copies) != "" {
			fail("%s: /etc/shadow copied into the agent's home: %v %s", tc.name, err, copies)
		}
		if out, err := sshRun(t, host, "agent", nil, tc.restore); err != nil {
			t.Fatalf("%s: restore: %v\n%s", tc.name, err, out)
		}
		if passed {
			logf(t, "PASS agent symlink %s: apply refused as the agent, the rest applied, doctor fails, /etc unchanged", tc.name)
		}
	}
	if out, err := kb(t, "apply", cfg); err != nil {
		t.Fatalf("apply after restoring the agent's home: %v\n%s", err, out)
	}
}

// allowChecks open two ports to the LAN with host.firewall.allow, one a
// plain listener and one a system Docker container's published port (which
// bypasses UFW and meets keelbox's DOCKER-USER guard instead), and check
// from this machine, on the LXD bridge's private network, that exactly
// those two are reachable, then that both close when the entries go.
func allowChecks(t *testing.T, host, cfg string) {
	t.Helper()
	must(t, host, "admin", "sudo systemd-run --unit kb-e2e-listen-a -p DynamicUser=yes python3 -m http.server 8090 >/dev/null; "+
		"sudo systemd-run --unit kb-e2e-listen-b -p DynamicUser=yes python3 -m http.server 8091 >/dev/null; "+
		"sudo docker run -d --name kb-e2e-web-a -p 8092:80 busybox httpd -f -p 80 >/dev/null; "+
		"sudo docker run -d --name kb-e2e-web-b -p 8093:80 busybox httpd -f -p 80 >/dev/null; sleep 2; "+
		"for p in 8090 8091 8092 8093; do curl -sS -o /dev/null http://127.0.0.1:$p/ || exit 1; done")
	reachable := func(port string) bool {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 4*time.Second)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	}
	expect := func(when string, open map[string]bool) {
		t.Helper()
		for _, p := range []string{"8090", "8091", "8092", "8093"} {
			if got := reachable(p); got != open[p] {
				t.Errorf("%s: port %s reachable %v, want %v", when, p, got, open[p])
			}
		}
	}
	expect("before allow", map[string]bool{})
	data, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	editConfig(t, cfg, func(s string) string {
		return s + "host:\n  firewall:\n    allow:\n      - {name: e2e-plain, port: 8090}\n      - {name: e2e-docker, port: 8092}\n      - {service: unifi}\n      - {name: e2e-clash, port: 8405}\n"
	})
	if out, err := kb(t, "apply", cfg); err != nil {
		t.Fatalf("apply with allow: %v\n%s", err, out)
	}
	expect("with allow", map[string]bool{"8090": true, "8092": true})
	must(t, host, "admin", "sudo ufw status", "8090/tcp", "keelbox allow e2e-plain", "8443/tcp")
	// A port kept open inside the preview range (this config's 8401-8410;
	// UniFi's 8443 in the default 8401-8499): previews skip it, and doctor
	// says so rather than failing.
	if out, err := kb(t, "doctor", cfg); err != nil || !strings.Contains(out, "previews skip 8405, kept open to the LAN by host.firewall.allow (e2e-clash)") {
		t.Errorf("doctor with 8405 kept open: %v\n%s", err, out)
	} else {
		logf(t, "PASS doctor with a LAN port inside previews.ports: previews skip 8405, no failure")
	}
	previewSourceChecks(t, host, cfg)
	if err := os.WriteFile(cfg, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := kb(t, "plan", cfg, "--impact"); err != nil || !strings.Contains(out, "Cuts off") || !strings.Contains(out, "8090/tcp") || !strings.Contains(out, "{name: e2e-plain, port: 8090}") {
		t.Errorf("Review did not list the managed LAN permission. Got %v and %s.", err, out)
	}
	if out, err := kb(t, "apply", cfg); err != nil {
		t.Fatalf("apply without allow: %v\n%s", err, out)
	}
	expect("after removing allow", map[string]bool{})
	must(t, host, "admin", "sudo systemctl stop kb-e2e-listen-a kb-e2e-listen-b; sudo docker rm -f kb-e2e-web-a kb-e2e-web-b >/dev/null; echo cleaned", "cleaned")
	logf(t, "PASS host.firewall.allow: only the allowed ports, plain and Docker, reach the LAN")
}

func previewSourceChecks(t *testing.T, host, cfg string) {
	t.Helper()
	subnet := strings.TrimSpace(must(t, host, "admin", "ip -4 route show dev docker0 scope link | awk 'NR==1 {print $1}'"))
	if _, _, err := net.ParseCIDR(subnet); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{"in on lo", "in on docker0", "from " + subnet} {
		must(t, host, "admin", "sudo ufw allow "+rule)
		defer must(t, host, "admin", "sudo ufw delete allow "+rule)
	}
	if out, err := kb(t, "doctor", cfg); err != nil || strings.Contains(out, "admits preview ports") {
		t.Errorf("Doctor rejected local traffic. Got %v and %s.", err, out)
	}
	const external = "from 192.168.1.5 to any port 8406 proto tcp"
	must(t, host, "admin", "sudo ufw allow "+external)
	defer must(t, host, "admin", "sudo ufw delete allow "+external)
	if out, err := kb(t, "doctor", cfg); exit(err) != 1 || !strings.Contains(out, "admits preview ports") || !strings.Contains(out, "192.168.1.5") {
		t.Errorf("Doctor missed a LAN source. Got %v and %s.", err, out)
	}
}

// permissionsChecks cover users.agent.permissions: auto, the default: as
// the agent, keelbox install gets a small package from Ubuntu's archive
// installed through root's install service, and nothing else gets through
// it: a deny-listed name, a version, an option, a local file, a removal, a
// request written by hand past keelbox install's own checks, and a link in
// place of the request file. Afterwards the agent still has no sudo, and
// the logbook has the requests.
func permissionsChecks(t *testing.T, host, cfg string) {
	t.Helper()
	agent := func(remote string) string {
		out, _ := sshRun(t, host, "agent", nil, remote)
		return out
	}
	// hello is in Ubuntu's main, small, and puts one program on PATH.
	if out := agent(`keelbox install hello --why "e2e: a small package from main" 2>&1; echo rc=$?`); !strings.Contains(out, "Installed hello.") || !strings.Contains(out, "rc=0") {
		t.Fatalf("keelbox install hello as the agent:\n%s", out)
	}
	if out := agent("command -v hello && hello"); !strings.Contains(out, "/usr/bin/hello") || !strings.Contains(out, "Hello, world!") {
		t.Errorf("hello is not on the agent's PATH after the install:\n%s", out)
	} else {
		logf(t, "PASS keelbox install as the agent: hello installed and on PATH")
	}
	if out := agent("keelbox install hello 2>&1; echo rc=$?"); !strings.Contains(out, "Already installed: hello.") || !strings.Contains(out, "rc=0") {
		t.Errorf("a second keelbox install hello:\n%s", out)
	}

	for _, c := range []struct{ name, cmd, says, rc string }{
		{"a deny-listed name", "keelbox install sudo", "sudo is on keelbox's deny-list (privilege tools)", "rc=1"},
		{"the SSH server", "keelbox install openssh-server", "on keelbox's deny-list (remote login)", "rc=1"},
		{"a version", "keelbox install hello=2.10-3", "is not a package name", "rc=1"},
		{"an option keelbox does not have", "keelbox install --reinstall hello", "keelbox: install has no flag --reinstall; list its flags: keelbox help install", "rc=2"},
		{"an option after --", "keelbox install -- --reinstall hello", "is an option, not a package name", "rc=1"},
		{"a local file", "keelbox install ./hello.deb", "is not a package name", "rc=1"},
		{"a removal", "keelbox install ufw-", "apt has no package named ufw-", "rc=1"},
		{"a package apt does not have", "keelbox install keelbox-e2e-no-such-package", "apt has no package named keelbox-e2e-no-such-package", "rc=1"},
	} {
		out := agent(c.cmd + " 2>&1; echo rc=$?")
		if !strings.Contains(out, c.says) || !strings.Contains(out, c.rc) {
			t.Errorf("%s (%s): want %q and %s:\n%s", c.name, c.cmd, c.says, c.rc, out)
			continue
		}
		logf(t, "PASS keelbox install refuses %s: %s", c.name, firstLine(out))
	}
	must(t, host, "admin", "dpkg-query -W -f='${db:Status-Abbrev}' ufw", "ii")

	// A request written by hand: what counts is the service's checks, not
	// keelbox install's. Root names the request itself, so the ID in the
	// file is not the one its record shows.
	out := agent(`f=~/.local/state/keelbox/install-request.json; ` +
		`printf '{"v":1,"id":"e2e0bad1","time":"%s","packages":["--allow-downgrades","sudo"]}' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" > "$f"; ` +
		`for i in $(seq 30); do keelbox install --status | grep -q -- --allow-downgrades && break; sleep 1; done; keelbox install --status`)
	if !strings.Contains(out, `"--allow-downgrades" is an option, not a package name`) || regexp.MustCompile(`(?m)^e2e0bad1 `).MatchString(out) {
		t.Errorf("a request written by hand was not refused by the service:\n%s", out)
	} else {
		logf(t, "PASS a hand-written request with an option is refused by the install service")
	}
	// A link to a root-only file in place of the request: not followed.
	out = agent(`f=~/.local/state/keelbox/install-request.json; ln -sf /etc/shadow "$f"; sleep 6; cat /var/lib/keelbox/installs/requests.json; rm -f "$f"`)
	if strings.Contains(out, "root:") {
		t.Errorf("root's record of the requests carries /etc/shadow:\n%s", out)
	}
	must(t, host, "admin", "sudo journalctl -u keelbox-install.service --no-pager -o cat | tail -n 40", "symbolic link")
	logf(t, "PASS a link in place of the request file is not followed")

	// The limits on the agent are as before.
	if out := agent("sudo -n true 2>&1; echo rc=$?"); strings.Contains(out, "rc=0") {
		t.Errorf("the agent has sudo after keelbox install:\n%s", out)
	}
	if out := agent("id -nG"); strings.Contains(" "+strings.TrimSpace(out)+" ", " sudo ") || strings.Contains(" "+strings.TrimSpace(out)+" ", " docker ") {
		t.Errorf("the agent's groups after keelbox install: %s", out)
	}
	if out := agent("keelbox approve e2e0bad1 2>&1; echo rc=$?"); !strings.Contains(out, "runs on the owner's laptop") || !strings.Contains(out, "rc=2") {
		t.Errorf("keelbox approve as the agent:\n%s", out)
	}
	logf(t, "PASS the agent has no sudo, is in neither the sudo nor the docker group, and cannot approve")

	// Every request is in the logbook; the laptop sees what was installed.
	// A refusal is there in keelbox's own words: the names of a request
	// refused before apt was asked about them are the agent's text, so the
	// line ends at the reason (the quote closes the JSON string), and names
	// apt has no package for are counted.
	must(t, host, "admin", `sudo grep '"kind":"install"' /var/lib/keelbox/logbook.jsonl`,
		"installed hello for agent", `refused agent's request: on the deny-list (privilege tools)"`, `refused agent's request: on the deny-list (remote login)"`,
		`refused agent's request: an option, not a package name"`, `refused agent's request: not a package name"`, "refused agent's request: no install candidate (1 named)")
	logf(t, "PASS the logbook has the installs and the refusals")
	if out, err := kb(t, "status", cfg); err != nil || !strings.Contains(out, "agent-installed: hello (1)") || !strings.Contains(out, "- hello") {
		t.Errorf("status does not list the package or the YAML that keeps it: %v\n%s", err, out)
	}
	if out, err := kb(t, "doctor", cfg); err != nil || !strings.Contains(out, "auto: keelbox install installs Ubuntu packages for the agent") || !strings.Contains(out, "keelbox-install.path active") {
		t.Errorf("doctor's permissions rows: %v\n%s", err, out)
	}
	if out, err := kb(t, "requests", cfg); err != nil || !strings.Contains(out, "0 waiting for approval") {
		t.Errorf("requests: %v\n%s", err, out)
	}
	logf(t, "PASS status, doctor and requests report the agent's packages")
}

// manualPermissionsChecks cover users.agent.permissions: manual: as the
// agent, keelbox install records a request and installs nothing; the laptop
// lists it with the agent's reason, keelbox approve has root's service
// install it, and keelbox deny turns another down. A session's welcome says
// that keelbox install asks the owner. The agent still has no sudo, and the
// logbook has each step. The config goes back to auto at the end.
func manualPermissionsChecks(t *testing.T, host, box, cfg string) {
	t.Helper()
	agent := func(remote string) string {
		out, _ := sshRun(t, host, "agent", nil, remote)
		return out
	}
	data, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	editConfig(t, cfg, func(s string) string {
		return strings.Replace(s, "\nagents: [", "\n    permissions: manual\nagents: [", 1)
	})
	if out, err := kb(t, "apply", cfg); err != nil {
		t.Fatalf("apply with users.agent.permissions: manual: %v\n%s", err, out)
	}
	defer func() {
		if err := os.WriteFile(cfg, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := kb(t, "apply", cfg); err != nil {
			t.Fatalf("apply back to users.agent.permissions: auto: %v\n%s", err, out)
		}
		if out := agent("keelbox install --status | head -n 1"); !strings.Contains(out, "users.agent.permissions: auto") {
			t.Errorf("the box is not back on auto:\n%s", out)
		}
	}()
	if out, err := kb(t, "doctor", cfg); err != nil || !strings.Contains(out, "manual: keelbox install records a request; nothing is installed until keelbox approve "+box) {
		t.Errorf("doctor's permissions row with manual: %v\n%s", err, out)
	}

	// tree and pv are small, in Ubuntu's archive and on no box by default.
	requestID := regexp.MustCompile(`Request ([0-9a-f]{8}) is recorded: `)
	ask := func(pkg string) string {
		t.Helper()
		out := agent(`keelbox install ` + pkg + ` --why "e2e: the owner decides" 2>&1; echo rc=$?`)
		m := requestID.FindStringSubmatch(out)
		if m == nil || !strings.Contains(out, "is recorded: "+pkg+". Nothing is installed yet.") ||
			!strings.Contains(out, "keelbox approve "+box+" "+m[1]) || !strings.Contains(out, "rc=3") {
			t.Fatalf("keelbox install %s as the agent with manual: want a recorded request, the approve command and rc=3:\n%s", pkg, out)
		}
		return m[1]
	}
	id := ask("tree")
	if out := agent("command -v tree; dpkg-query -W -f='${db:Status-Abbrev}' tree 2>&1; echo"); strings.Contains(out, "/tree") || strings.Contains(out, "ii") {
		t.Errorf("tree is installed before the owner approved the request:\n%s", out)
	}
	if out := agent("keelbox install --status"); !regexp.MustCompile(`(?m)^`+id+` .* pending +tree$`).MatchString(out) || !strings.Contains(out, "1 waiting for approval") {
		t.Errorf("the agent's keelbox install --status does not show request %s waiting:\n%s", id, out)
	}
	logf(t, "PASS manual: keelbox install as the agent records request %s and installs nothing", id)

	if out, err := kb(t, "requests", cfg); err != nil || !strings.Contains(out, "1 waiting for approval on "+box+".") ||
		!regexp.MustCompile(`(?m)^`+id+` .* pending +tree$`).MatchString(out) || !strings.Contains(out, "the agent's reason: e2e: the owner decides") {
		t.Errorf("requests with one waiting: %v\n%s", err, out)
	}
	// Welcomed in a new session: keelbox install asks the owner.
	welcome := agent(`tmux kill-session -t kb-manual 2>/dev/null; tmux new-session -d -s kb-manual -x 160 -y 30; ` +
		`for i in $(seq 1 30); do tmux capture-pane -p -t kb-manual | grep -q 'Come back' && break; sleep 0.5; done; sleep 1; tmux capture-pane -p -t kb-manual; tmux kill-session -t kb-manual`)
	if !strings.Contains(welcome, "Packages         keelbox install NAME asks you; answer from your computer: keelbox requests "+box) ||
		!strings.Contains(welcome, "Need root?       from your computer: keelbox ssh "+box+" --admin") {
		t.Errorf("a session's welcome with manual lacks the Packages or the Need root? line:\n%s", welcome)
	} else {
		logf(t, "PASS manual: a new session's welcome says keelbox install asks the owner")
	}

	out, err := kb(t, "approve", cfg, id)
	if err != nil || !strings.Contains(out, "Approved request "+id+": installing tree for agent...") ||
		!strings.Contains(out, "Request "+id+": installed tree.") || !strings.Contains(out, "0 waiting for approval on "+box+".") {
		t.Fatalf("approve %s: %v\n%s", id, err, out)
	}
	if out := agent("command -v tree && tree --version; keelbox install --status"); !strings.Contains(out, "/usr/bin/tree") || !strings.Contains(out, "tree v") ||
		!regexp.MustCompile(`(?m)^`+id+` .* installed +tree$`).MatchString(out) {
		t.Errorf("tree is not installed and on the agent's PATH after keelbox approve:\n%s", out)
	} else {
		logf(t, "PASS manual: keelbox approve from the laptop has request %s installed", id)
	}

	denied := ask("pv")
	if out, err := kb(t, "deny", cfg, denied); err != nil || !strings.Contains(out, "Denied request "+denied+" (pv); nothing was installed.") {
		t.Errorf("deny %s: %v\n%s", denied, err, out)
	}
	if out := agent("dpkg-query -W -f='${db:Status-Abbrev}' pv 2>&1; echo"); strings.Contains(out, "ii") {
		t.Errorf("pv is installed although the owner denied it:\n%s", out)
	}
	if out := agent("keelbox install --status"); !regexp.MustCompile(`(?m)^` + denied + ` .* denied +pv$`).MatchString(out) {
		t.Errorf("the agent's keelbox install --status does not show request %s denied:\n%s", denied, out)
	} else {
		logf(t, "PASS manual: keelbox deny turns request %s down and nothing is installed", denied)
	}

	// The limits on the agent are as before, and it cannot decide for the owner.
	if out := agent("sudo -n true 2>&1; echo rc=$?"); strings.Contains(out, "rc=0") {
		t.Errorf("the agent has sudo with users.agent.permissions: manual:\n%s", out)
	}
	if out := agent("keelbox approve " + id + " 2>&1; echo rc=$?"); !strings.Contains(out, "runs on the owner's laptop") || !strings.Contains(out, "rc=2") {
		t.Errorf("keelbox approve as the agent:\n%s", out)
	}
	must(t, host, "admin", `sudo grep '"kind":"install"' /var/lib/keelbox/logbook.jsonl`,
		"agent asked for tree; waiting for approval", "installed tree for agent, approved by the owner", "the owner denied agent's request for pv")
	logf(t, "PASS manual: the agent has no sudo and cannot approve, and the logbook has the request, the approval and the denial")
}

// keysChecks applies the box's config as a second computer would: its
// ssh_authorized_key_files names a file that holds another key there. The
// apply stops before any change, and both accounts keep the first key.
// Only the agent's key file changes, so the admin, which the harness
// logs in as, keeps its key even if the check ever failed to stop.
// With both keys listed it adds the second; --remove-keys takes the
// second off again, and the first stays (ADR 0097).
func keysChecks(t *testing.T, host, cfg string) {
	t.Helper()
	h := newUpHome(t)
	second := filepath.Join(h.dir, ".ssh", "id_ed25519")
	if err := os.MkdirAll(filepath.Dir(second), 0700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "kb-e2e-second", "-f", second).CombinedOutput(); err != nil {
		t.Fatalf("second key: %v %s", err, out)
	}
	data, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(workDir, "kb-e2e-second-computer.yaml")
	defer os.Remove(other)
	write := func(files string) {
		t.Helper()
		admin, agent, ok := strings.Cut(string(data), "\n  agent:\n")
		if !ok {
			t.Fatalf("no agent in the config:\n%s", data)
		}
		s := admin + "\n  agent:\n" + strings.Replace(agent, "ssh_authorized_key_files: ["+keyPath+".pub]", "ssh_authorized_key_files: ["+files+"]", 1)
		if s == string(data) {
			t.Fatalf("the agent's key file is not in the config:\n%s", data)
		}
		if err := os.WriteFile(other, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keys := func() string {
		t.Helper()
		return must(t, host, "admin", "sudo cat /home/admin/.ssh/authorized_keys /home/agent/.ssh/authorized_keys")
	}
	first, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	firstKey := strings.Fields(string(first))[1]

	write(second + ".pub")
	out, err := kb(t, "apply", other)
	if err == nil || !strings.Contains(out, "this apply would take 1 SSH key off") || !strings.Contains(out, "keelbox keys remove ") {
		t.Fatalf("an apply from a second computer did not stop: %v\n%s", err, out)
	}
	if got := keys(); strings.Count(got, firstKey) != 2 || strings.Contains(got, "kb-e2e-second") {
		t.Fatalf("authorized_keys changed after the stop:\n%s", got)
	}
	logf(t, "PASS a second computer's apply stops before taking the first computer's key off")

	write(keyPath + ".pub, " + second + ".pub")
	if out, err := kb(t, "apply", other); err != nil {
		t.Fatalf("apply with both keys: %v\n%s", err, out)
	}
	if got := keys(); strings.Count(got, "kb-e2e-second") != 1 {
		t.Fatalf("the second key was not added to the agent:\n%s", got)
	}
	if out, err := kb(t, "apply", cfg, "--remove-keys"); err != nil {
		t.Fatalf("apply --remove-keys: %v\n%s", err, out)
	}
	if got := keys(); strings.Count(got, firstKey) != 2 || strings.Contains(got, "kb-e2e-second") {
		t.Fatalf("--remove-keys did not leave only the first key:\n%s", got)
	}
	logf(t, "PASS both keys listed adds the second; --remove-keys takes it off and keeps the first")

	// Leave cfg as the other computer's stale copy. Only the key command
	// edits the working copy. No apply is needed for either SSH login.
	if err := os.WriteFile(other, data, 0600); err != nil {
		t.Fatal(err)
	}
	ssh := func(ctx context.Context, user, cmd string) *exec.Cmd {
		return exec.CommandContext(ctx, "ssh", "-F", "/dev/null", "-i", second, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes",
			"-o", "StrictHostKeyChecking=accept-new", "-o", "UserKnownHostsFile="+second+".hosts", user+"@"+host, "--", cmd)
	}
	login := func(user, cmd string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		out, err := ssh(ctx, user, cmd).CombinedOutput()
		return string(out), err
	}
	if out, err := kb(t, "keys", "add", other, second+".pub", "--agent-only", "--yes"); err != nil {
		t.Fatalf("keys add --agent-only: %v\n%s", err, out)
	}
	if out, err := login("agent", "true"); err != nil {
		t.Fatalf("agent-only login: %v %s", err, out)
	}
	if out, err := login("admin", "true"); err == nil || !strings.Contains(out, "Permission denied") {
		t.Fatalf("expected admin refusal: %v %s", err, out)
	}
	if out, err := kb(t, "keys", "add", other, second+".pub", "--yes"); err != nil || !strings.Contains(out, "Added") {
		t.Fatalf("keys add: %v\n%s", err, out)
	}
	if out, err := login("admin", "sudo -n true"); err != nil {
		t.Fatalf("second admin: %v %s", err, out)
	}
	const pane = "tmux display-message -p -t =kb-keys: '#{pane_pid}'"
	out, err = login("agent", "tmux new-session -d -s kb-keys && "+pane)
	if err != nil {
		t.Fatalf("second agent: %v %s", err, out)
	}
	pid := strings.TrimSpace(out)
	defer sshRun(t, host, "agent", nil, "tmux kill-session -t =kb-keys")
	if os.Getenv("KEELBOX_E2E_TARGET") == "lxd" {
		secondComputerChecks(t, h, host, strings.TrimSuffix(filepath.Base(cfg), ".yaml"), other)
	}
	if out, err := kb(t, "apply", cfg); err == nil || !strings.Contains(out, "this apply would take 1 SSH key off") {
		t.Fatalf("stale apply: %v\n%s", err, out)
	}
	withBoth, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}
	// Wait for proof of login before removal. A refusal to log in
	// afterwards alone does not show that an open connection ended.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	live := ssh(ctx, "admin", "echo connected && exec sleep 180")
	pipe, err := live.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := live.Start(); err != nil {
		t.Fatal(err)
	}
	ready, err := bufio.NewReader(pipe).ReadString('\n')
	done := make(chan error, 1)
	go func() { done <- live.Wait() }()
	if err != nil || ready != "connected\n" {
		t.Fatalf("live admin login: %q %v", ready, err)
	}
	select {
	case err := <-done:
		t.Fatalf("connection closed before removal: %v", err)
	default:
	}
	if out, err := kb(t, "keys", "remove", other, "kb-e2e-second"); err != nil || !strings.Contains(out, "Removed") {
		t.Fatalf("keys remove: %v\n%s", err, out)
	}
	select {
	case err := <-done:
		if err == nil || ctx.Err() != nil {
			t.Fatalf("unexpected ssh exit: %v, context %v", err, ctx.Err())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("removed key's live admin connection stayed open")
	}
	for _, user := range []string{"admin", "agent"} {
		if out, err := login(user, "true"); err == nil || !strings.Contains(out, "Permission denied") {
			t.Fatalf("expected refusal for %s: %v %s", user, err, out)
		}
	}
	must(t, host, "admin", "sudo -n true")
	if got := strings.TrimSpace(must(t, host, "agent", pane)); got == "" || got != pid {
		t.Fatalf("tmux pane changed from %q to %q", pid, got)
	}
	if err := os.WriteFile(other, withBoth, 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := kb(t, "apply", other, "--remove-keys"); err == nil || !strings.Contains(out, "was removed from") {
		t.Fatalf("applied removed key: %v\n%s", err, out)
	}
	logf(t, "PASS agent-only and admin access, removal closes live SSH, first key and tmux pane survive, stale applies refused")
}

func secondComputerChecks(t *testing.T, h *upHome, host, box, cfg string) {
	t.Helper()
	file := filepath.Join(h.dir, box+".keelbox")
	if out, err := kb(t, "export", cfg, file); err != nil {
		t.Fatalf("export: %v\n%s", err, out)
	}
	// OpenSSH looks up its home in passwd. Give only the second key to
	// both clients. Leave host key checking entirely to keelbox.
	for _, name := range []string{"ssh", "scp"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\nexec \"" + path + "\" -F /dev/null -i \"$HOME/.ssh/id_ed25519\" -o IdentitiesOnly=yes -o IdentityAgent=none \"$@\"\n"
		if err := os.WriteFile(filepath.Join(h.dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	h.env = append(h.env, "PATH="+h.dir+":"+os.Getenv("PATH"), "TERM=xterm-256color")
	if out, code := h.kb(t, "import", file, "--yes"); code != 0 || !strings.Contains(out, "keelbox attach "+box) {
		t.Fatalf("import: %d\n%s", code, out)
	}
	if out, code := h.kb(t, "doctor", box); code != 0 {
		t.Fatalf("doctor after import: %d\n%s", code, out)
	}
	// Keep the terminal open until the box sees the new client.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "script", "-qec", keelbox+" attach "+box+" --session kb-keys", "/dev/null")
	cmd.Dir, cmd.Env, cmd.Stdin = workDir, h.env, r
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	out, attachErr := sshRun(t, host, "agent", nil, `for i in $(seq 1 60); do
  if [ "$(tmux display-message -p -t =kb-keys: '#{session_attached}')" = 1 ]; then
    tmux detach-client -s kb-keys
    exit $?
  fi
  sleep 0.5
done
exit 1`)
	if err := cmd.Wait(); err != nil || attachErr != nil {
		t.Fatalf("attach after import: %v, %v\n%s", err, attachErr, out)
	}
	if out, code := h.kb(t, "apply", box); code != 0 || !strings.Contains(out, "No changes.") {
		t.Fatalf("apply after import: %d\n%s", code, out)
	}
	logf(t, "PASS second HOME imports, runs doctor, attaches and applies without changes")
}

// unattendedChecks: unattended-upgrades updates from the vendor
// repositories keelbox added (Tailscale, Docker, GitHub CLI) besides
// Ubuntu's, and Docker Engine stays in the release's series (ADR 0106).
// The proof is unattended-upgrade's own dry run: gh is moved back to
// Ubuntu's older package, and the dry run must fetch the vendor's from
// cli.github.com. gh is put back afterwards.
func unattendedChecks(t *testing.T, host string) {
	t.Helper()
	m, err := manifest.ForChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	sites := []string{"pkgs.tailscale.com", "download.docker.com", "cli.github.com"}
	conf := must(t, host, "admin", "cat /etc/apt/apt.conf.d/52keelbox-unattended-upgrades")
	for _, s := range sites {
		if !strings.Contains(conf, `"site=`+s+`";`) {
			t.Errorf("52keelbox-unattended-upgrades lacks site=%s:\n%s", s, conf)
		}
	}
	// apt joins every file's list: Ubuntu's origins stay, keelbox's are added.
	must(t, host, "admin", "apt-config dump Unattended-Upgrade",
		`Unattended-Upgrade::Allowed-Origins:: "${distro_id}:${distro_codename}-security";`,
		`Unattended-Upgrade::Origins-Pattern:: "site=download.docker.com";`)
	cands := must(t, host, "admin", "apt-cache policy docker-ce docker-ce-cli docker-ce-rootless-extras | grep Candidate:")
	if lines := strings.Split(strings.TrimSpace(cands), "\n"); len(lines) != 3 {
		t.Errorf("want three Candidate lines:\n%s", cands)
	} else {
		for _, l := range lines {
			if !strings.HasPrefix(strings.TrimSpace(l), "Candidate: 5:"+m.Docker.Series+".") {
				t.Errorf("Docker candidate outside the %s series: %s", m.Docker.Series, l)
			}
		}
	}
	logf(t, "PASS unattended-upgrades config: vendor sites added to Ubuntu's origins; Docker candidates in the %s series", m.Docker.Series)
	pinChecks(t, host, m.Docker.Series)
	unattendedDockerChecks(t, host, m.Docker.Series)

	apt := "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 install -y -q"
	out := must(t, host, "admin", `older=$(apt-cache madison gh | grep -v cli.github.com | head -1 | cut -d'|' -f2 | tr -d ' ')
if [ -z "$older" ]; then echo no-ubuntu-gh; exit 0; fi
`+apt+` --allow-downgrades "gh=$older" >/dev/null 2>&1
for i in 1 2 3 4 5 6; do
	if sudo unattended-upgrade --dry-run --debug >/tmp/kb-uu.log 2>&1 && grep -q '^Allowed origins are:' /tmp/kb-uu.log; then break; fi
	sleep 20
done
`+apt+` gh >/dev/null 2>&1
grep -E "^Allowed origins are:|^Marking not allowed.*site='cli.github.com'|DescURI: 'https://cli.github.com/" /tmp/kb-uu.log
echo "gh now $(dpkg-query -W -f='${Version}' gh)"`)
	if strings.Contains(out, "no-ubuntu-gh") {
		logf(t, "SKIP unattended-upgrade dry run: Ubuntu has no gh package to move back to")
		return
	}
	for _, w := range append([]string{"o=Ubuntu,a=", "-security"}, sites...) {
		if !strings.Contains(out, w) {
			t.Errorf("unattended-upgrade's allowed origins lack %q:\n%s", w, out)
		}
	}
	// Allowed, the vendor's gh is fetched; not allowed, the repository is
	// marked so and the dry run stays on Ubuntu's.
	if strings.Contains(out, "Marking not allowed") || !strings.Contains(out, "DescURI: 'https://cli.github.com/packages/pool/") {
		t.Errorf("unattended-upgrade would not take gh from cli.github.com:\n%s", out)
	}
	if got := must(t, host, "admin", "apt-cache policy gh | grep -A1 '[*][*][*]'"); !strings.Contains(got, "cli.github.com") {
		t.Errorf("gh not back on the vendor's package:\n%s", got)
	}
	logf(t, "PASS unattended-upgrade --dry-run takes gh from cli.github.com: %s", firstLine(out))
}

// unattendedDockerChecks run a real unattended-upgrade over a Docker Engine
// one version behind in the series: it must come back to the newest, a
// system container with a restart policy must be running again, the
// inbound guard must be back in DOCKER-USER (doctor's docker-inbound-guard
// check), and the agent's rootless daemon must not have restarted.
func unattendedDockerChecks(t *testing.T, host, series string) {
	t.Helper()
	apt := "sudo DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 install -y -q"
	vers := must(t, host, "admin", `newest=$(apt-cache madison docker-ce | cut -d'|' -f2 | tr -d ' ' | grep '^5:`+series+`\.' | head -1)
prev=$(apt-cache madison docker-ce | cut -d'|' -f2 | tr -d ' ' | grep '^5:`+series+`\.' | sed -n 2p)
echo "installed=$(dpkg-query -W -f='${Version}' docker-ce) newest=$newest prev=$prev"`)
	var installed, newest, prev string
	for _, f := range strings.Fields(vers) {
		k, v, _ := strings.Cut(f, "=")
		switch k {
		case "installed":
			installed = v
		case "newest":
			newest = v
		case "prev":
			prev = v
		}
	}
	if installed != newest {
		t.Errorf("want the newest %s.x installed: %s", series, vers)
		return
	}
	if prev == "" {
		logf(t, "SKIP real unattended Docker update: the %s series has one release here, none to move back to", series)
		return
	}
	must(t, host, "admin", apt+` --allow-downgrades docker-ce=`+prev+` docker-ce-cli=`+prev+` >/dev/null 2>&1; dpkg-query -W -f='${Version}' docker-ce`, prev)
	must(t, host, "admin", "sudo docker rm -f e2e-uu >/dev/null 2>&1; sudo docker run -d --name e2e-uu --restart unless-stopped busybox sleep 1d >/dev/null && echo started", "started")
	pid := strings.TrimSpace(must(t, host, "agent", "systemctl --user show -p MainPID --value docker.service"))
	if pid == "" || pid == "0" {
		t.Fatalf("the agent's rootless Docker is not running: %q", pid)
	}
	sysPID := strings.TrimSpace(must(t, host, "admin", "systemctl show -p MainPID --value docker.service"))
	if sysPID == "" || sysPID == "0" {
		t.Fatalf("the system Docker daemon is not running: %q", sysPID)
	}

	// unattended-upgrade gives up at once when apt or dpkg is locked (by
	// apt-daily, say): wait for the locks before each try, and run each
	// try as a unit of its own.
	// One deadline for all of it, well inside the e2e timeout: a go test
	// timeout panics without running t.Cleanup, which deletes the server.
	deadline := time.Now().Add(25 * time.Minute)
	waitLocks := func(steps int) string {
		return fmt.Sprintf(`command -v fuser >/dev/null || { echo nofuser; exit 0; }; for i in $(seq %d); do sudo fuser /var/lib/dpkg/lock-frontend /var/lib/dpkg/lock /var/lib/apt/lists/lock /var/cache/apt/archives/lock /var/run/unattended-upgrades.lock >/dev/null 2>&1 || { echo free; exit 0; }; sleep 5; done; echo busy`, steps)
	}
	got := ""
	for try := 0; try < 4 && got != newest && time.Now().Before(deadline); try++ {
		if try > 0 {
			time.Sleep(30 * time.Second)
		}
		// 5-second steps, under sshRun's 10 minutes and the deadline.
		steps := min(110, int(time.Until(deadline)/(5*time.Second)))
		if steps < 1 {
			break
		}
		switch out, _ := sshRun(t, host, "admin", nil, waitLocks(steps)); {
		case strings.Contains(out, "nofuser"):
			logf(t, "no fuser on the box: unattended-upgrade runs without waiting for apt's locks (try %d)", try+1)
		case !strings.Contains(out, "free"):
			logf(t, "apt still locked after %d seconds (try %d): %s", steps*5, try+1, firstLine(out))
		}
		unit := fmt.Sprintf("kb-e2e-uu-%d-%d", try, time.Now().Unix())
		must(t, host, "admin", "sudo systemd-run --quiet --collect --unit="+unit+" unattended-upgrade && echo started", "started")
		for time.Now().Before(deadline) {
			// An SSH error (sshd restarted by the upgrade) counts as still running.
			out, err := sshRun(t, host, "admin", nil, "systemctl is-active "+unit+".service; true")
			if st := strings.TrimSpace(out); err == nil && st != "active" && st != "activating" && st != "deactivating" {
				break
			}
			time.Sleep(15 * time.Second)
		}
		got = strings.TrimSpace(must(t, host, "admin", "dpkg-query -W -f='${Version}' docker-ce"))
		if got != newest {
			lock, _ := sshRun(t, host, "admin", nil, "sudo journalctl -u "+unit+".service --no-pager | grep -c 'Lock could not be acquired'; true")
			logf(t, "unattended-upgrade try %d left docker-ce at %s (lock messages: %s)", try+1, got, strings.TrimSpace(lock))
		}
	}
	if got != newest {
		t.Errorf("unattended-upgrade left docker-ce at %s, want %s:\n%s", got, newest, must(t, host, "admin", "sudo tail -20 /var/log/unattended-upgrades/unattended-upgrades.log"))
		return
	}
	running := ""
	for i := 0; i < 20; i++ {
		running = strings.TrimSpace(must(t, host, "admin", "sudo docker inspect -f '{{.State.Running}}' e2e-uu 2>&1; sudo iptables -w 10 -n -L DOCKER-USER 2>&1 | grep -q KEELBOX-DOCKER && echo guard; true"))
		if running == "true\nguard" {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if running != "true\nguard" {
		t.Errorf("after the Docker update, want the container running and DOCKER-USER jumping to KEELBOX-DOCKER, got:\n%s", running)
	}
	if after := strings.TrimSpace(must(t, host, "admin", "systemctl show -p MainPID --value docker.service")); after == sysPID || after == "0" {
		t.Errorf("the system Docker daemon did not restart: MainPID %s, then %s", sysPID, after)
	}
	if after := strings.TrimSpace(must(t, host, "agent", "systemctl --user show -p MainPID --value docker.service")); after != pid {
		t.Errorf("the agent's rootless Docker restarted: MainPID %s, then %s", pid, after)
	}
	must(t, host, "admin", "sudo docker rm -f e2e-uu >/dev/null && echo removed", "removed")
	logf(t, "PASS unattended-upgrade moved docker-ce %s to %s and restarted the system daemon (PID %s before); the restart-policy container is running, DOCKER-USER jumps to KEELBOX-DOCKER again, the rootless daemon kept PID %s", prev, newest, sysPID, pid)
}

// pinChecks read apt's own priorities for docker-ce: the newest version in
// the series at 990, and a version of the series before at -1 where the
// repository has one (Docker publishes none before 29 for Ubuntu 26.04).
func pinChecks(t *testing.T, host, series string) {
	t.Helper()
	n, err := strconv.Atoi(series)
	if err != nil {
		t.Fatalf("series %q", series)
	}
	policy := must(t, host, "admin", "apt-cache policy docker-ce")
	prio := map[string]string{}
	var order []string
	for _, l := range strings.Split(policy, "\n") {
		f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(l), "*** "))
		if len(f) == 2 && strings.HasPrefix(f[0], "5:") {
			prio[f[0]] = f[1]
			order = append(order, f[0])
		}
	}
	newest, older := "", ""
	for _, v := range order {
		if newest == "" && strings.HasPrefix(v, "5:"+series+".") {
			newest = v
		}
		if older == "" && strings.HasPrefix(v, fmt.Sprintf("5:%d.", n-1)) {
			older = v
		}
	}
	if newest == "" || prio[newest] != "990" {
		t.Errorf("want the newest %s.x at priority 990 (%s at %q):\n%s", series, newest, prio[newest], policy)
	}
	switch {
	case older == "":
		logf(t, "PASS apt pin: %s at 990", newest)
		logf(t, "SKIP pin below the series: the repository has no %d.x here", n-1)
	case prio[older] != "-1":
		t.Errorf("want %s at priority -1, got %q:\n%s", older, prio[older], policy)
	default:
		logf(t, "PASS apt pin: %s at 990, %s at -1", newest, older)
	}
}

// A rule outside keelbox's files and a drop-in before its SSH settings.
// Only list sudo rights. The test never runs the permitted command.
func doctorOverrideChecks(t *testing.T, host, cfg string) {
	t.Helper()
	// Before planting a rule, exercise sudo under systemd in auto mode.
	// start waits for the oneshot. A skipped run leaves last.json untouched,
	// and a completed run records only warnings and failures by name.
	must(t, host, "admin", `set -eu
last=/var/lib/keelbox/doctor/last.json
before=$(mktemp)
trap 'rm -f "$before"' EXIT
sudo systemctl start keelbox-doctor.service
test "$last" -nt "$before"
jq -e '.time and .ok > 0 and all(.findings[]?; .check != "permissions/agent-sudo")' "$last" || { cat "$last"; exit 1; }`)
	logf(t, "PASS scheduled doctor wrote a fresh result without an agent-sudo warning or failure")

	const sudoFile = "/etc/sudoers.d/zz-keelbox-e2e"
	const sshFile = "/etc/ssh/sshd_config.d/00-keelbox-e2e.conf"
	denied := regexp.MustCompile(`(?m)^  ok    agent-sudo +the agent has no sudo$`)
	check := func(file, line, row, message, fix string, wantExit int) {
		t.Helper()
		must(t, host, "admin", "test ! -e "+file+" && echo '"+line+"' | sudo install -m 0440 /dev/stdin "+file)
		out, err := kb(t, "doctor", cfg)
		if exit(err) != wantExit || !strings.Contains(out, row) || !strings.Contains(out, message) || !strings.Contains(out, fix+file) {
			t.Errorf("doctor with %s: %v\n%s", file, err, out)
		}
		// Outside full mode, apply stops while the agent has any sudo rule
		// (ADR 0143). An sshd override only earns a warning.
		stops := file == sudoFile
		if stops {
			out, err := kb(t, "apply", cfg)
			if exit(err) != 1 || !strings.Contains(out, "apply stops: "+message) || !strings.Contains(out, fix+file) {
				t.Errorf("apply with %s should stop and name the fix: %v\n%s", file, err, out)
			}
			// The logbook's word on that apply: it failed and changed nothing.
			if out, err := kb(t, "doctor", cfg); exit(err) != 1 || !regexp.MustCompile(`(?m)^  FAIL  last-apply +failed, 0 change\(s\)`).MatchString(out) {
				t.Errorf("doctor after the stopped apply with %s: %v\n%s", file, err, out)
			}
		} else if out, err := kb(t, "apply", cfg); err != nil || !strings.Contains(out, "warning: "+message) || !strings.Contains(out, fix+file) || strings.Contains(out, "The box matches the config") {
			t.Errorf("apply with %s: %v\n%s", file, err, out)
		}
		must(t, host, "admin", "sudo rm -- "+file)
		if stops {
			if out, err := kb(t, "apply", cfg); err != nil {
				t.Errorf("apply after removing %s: %v\n%s", file, err, out)
			}
		}
		if out, err := kb(t, "doctor", cfg); err != nil || !denied.MatchString(out) || strings.Contains(out, row) {
			t.Fatalf("doctor after removing %s: %v\n%s", file, err, out)
		}
		logf(t, "PASS doctor reports %s and clears it once %s is removed", row, file)
	}
	check(sudoFile, "agent ALL=(root) NOPASSWD: /usr/bin/id", "FAIL  agent-sudo", "sudo lists a rule for agent", "sudo visudo -f ", 1)
	check(sshFile, "PasswordAuthentication yes", "FAIL  ssh-password-auth", "SSH password authentication is on", "sudoedit ", 1)
	check(sshFile, "ChallengeResponseAuthentication yes", "FAIL  ssh-kbd-interactive", "SSH keyboard-interactive authentication is on", "sudoedit ", 1)
	check(sshFile, "X11Forwarding yes", "warn  ssh-x11", "SSH X11 forwarding is on", "sudoedit ", 0)
	doctorRetainedGroupCheck(t, host, cfg, denied)

	// On Ubuntu 26.04 sudo-rs skips the digest, while sudo.ws lists the rule.
	sum := strings.TrimSpace(must(t, host, "admin", "if test -e /usr/bin/sudo.ws; then sha256sum /usr/bin/id; else echo absent; fi"))
	if sum == "absent" {
		logf(t, "SKIP the digest rule because sudo.ws is absent.")
		return
	}
	digest, _, _ := strings.Cut(sum, " ")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(digest) {
		t.Fatalf("unexpected sha256sum output: %q", sum)
	}
	check(sudoFile, "agent ALL=(root) NOPASSWD: sha256:"+digest+" /usr/bin/id", "FAIL  agent-sudo", "/usr/bin/sudo.ws lists a rule for agent", "sudo visudo -f ", 1)
}

func doctorRetainedGroupCheck(t *testing.T, host, cfg string, denied *regexp.Regexp) {
	t.Helper()
	group := "kb-e2e-" + randomHex(t, 6)
	file, unit := "/etc/sudoers.d/"+group, group+".service"
	must(t, host, "admin", "sudo test ! -e "+file+" && ! getent group "+group)
	defer func() {
		// Attempt every cleanup even if setup or another cleanup failed.
		for _, cmd := range []string{
			"sudo rm -f -- " + file,
			"if systemctl is-active --quiet " + unit + "; then sudo systemctl stop " + unit + "; fi",
			"if getent group " + group + " >/dev/null; then sudo groupdel " + group + "; fi",
		} {
			if out, err := sshRun(t, host, "admin", nil, cmd); err != nil {
				t.Errorf("cleaning up %s: %v\n%s", group, err, out)
			}
		}
	}()

	// Type=exec waits for sleep to start with the original memberships.
	must(t, host, "admin", "sudo groupadd "+group+" && sudo gpasswd -a agent "+group+
		" && echo '%"+group+" ALL=(root) NOPASSWD: /usr/bin/id' | sudo install -m 0440 /dev/stdin "+file+
		" && sudo systemd-run --quiet --collect --unit="+unit+" --service-type=exec --uid=agent /usr/bin/sleep 600"+
		" && sudo gpasswd -d agent "+group)
	out, err := kb(t, "doctor", cfg)
	if exit(err) != 1 || !regexp.MustCompile(`(?m)^  FAIL  agent-sudo +.*\b`+group+`\b.*keelbox reboot `).MatchString(out) {
		t.Errorf("doctor while the process holds %s: %v\n%s", group, err, out)
	}
	// Keep the rule and the same numeric IDs, now held only by a process
	// in a container on the system daemon.
	must(t, host, "admin", "sudo systemctl stop "+unit)
	must(t, host, "admin", "sudo docker run -d --rm --name "+group+
		" --user $(id -u agent):$(id -g agent) --group-add $(getent group "+group+" | cut -d: -f3) busybox sleep 600")
	defer must(t, host, "admin", "sudo docker rm -f "+group)
	if out, err := kb(t, "doctor", cfg); err != nil || !denied.MatchString(out) {
		t.Fatalf("doctor with only a system container holding %s: %v\n%s", group, err, out)
	}
}

// Each test owns one VM. Run individually, for example with
// KEELBOX_E2E_TARGET=lxd go test -tags e2e -run '^TestExistingPort2222$' -timeout 45m ./test/e2e
func existingServer(t *testing.T) (string, func(string) string, func(string, ...string) (string, int)) {
	t.Helper()
	if os.Getenv("KEELBOX_E2E_TARGET") != "lxd" {
		t.Skip("set KEELBOX_E2E_TARGET=lxd")
	}
	ensureKey(t)
	build(t)
	h := newUpHome(t)
	box := fmt.Sprintf("kb-existing-%d", time.Now().UnixNano())
	ip, fpr := detachVM(t, box)
	t.Cleanup(func() { deleteVM(t, box) })
	console := func(script string) string {
		t.Helper()
		return lxc(t, "exec", box, "--", "sh", "-eu", "-c", script)
	}
	up := func(host string, extra ...string) (string, int) {
		args := []string{"up", box, "--provider", "ssh", "--host", host, "--ssh-user", "ubuntu", "--host-key", fpr, "--ssh-key", keyPath, "--tailscale=false", "--agents", "none", "--gh=false", "--skip-sign-in", "--yes"}
		return h.kb(t, append(args, extra...)...)
	}
	return ip, console, up
}

func TestExistingSSHConfigWithoutServer(t *testing.T) {
	if os.Getenv("KEELBOX_E2E_TARGET") != "lxd" {
		t.Skip("This test needs an LXD VM.")
	}
	build(t)
	box := fmt.Sprintf("kb-existing-%d", time.Now().UnixNano())
	detachVM(t, box)
	defer deleteVM(t, box)
	lxc(t, "file", "push", keelbox, box+"/usr/local/bin/keelbox", "--mode", "0755")
	lxc(t, "exec", box, "--", "sh", "-eu", "-c", `
apt-get remove -y openssh-server
echo 'PasswordAuthentication yes' >/etc/ssh/sshd_config
cat >/root/test.yaml <<'CONFIG'
version: 1
box: test
target: {provider: local}
users:
  admin: {ssh_authorized_keys: ["`+ensureKey(t)+`"]}
CONFIG
if keelbox apply --local /root/test.yaml >/root/result 2>&1; then exit 1; fi
# On 24.04 either unit can outlive the removed SSH server.
set --
for unit in ssh.service ssh.socket; do
  if systemctl is-active -q "$unit"; then set -- "$@" "$unit"; fi
done
if [ "$#" -gt 0 ]; then
  grep -F "sudo systemctl stop $* at the machine itself" /root/result
  systemctl stop "$@"
  if keelbox apply --local /root/test.yaml >/root/result 2>&1; then exit 1; fi
fi
grep -F 'Include /etc/ssh/sshd_config.d/*.conf' /root/result
test ! -e /usr/sbin/sshd
test ! -e /etc/ssh/sshd_config.d/01-keelbox.conf`)
}

func TestExistingPort2222(t *testing.T) {
	ip, console, up := existingServer(t)
	// Ubuntu's ssh.socket sets BindIPv6Only=ipv6-only: a bare port would
	// listen on IPv6 alone.
	console(`mkdir -p /etc/systemd/system/ssh.socket.d /etc/docker
printf '[Socket]\nListenStream=\nListenStream=0.0.0.0:2222\nListenStream=[::]:2222\n' >/etc/systemd/system/ssh.socket.d/zz-keelbox-port.conf
echo '{"log-driver":"journald"}' >/etc/docker/daemon.json
systemctl stop ssh.service ssh.socket
systemctl daemon-reload
systemctl start ssh.socket
systemctl show -p Listen ssh.socket | grep 2222`)
	out, code := up(ip + ":2222")
	if code != 0 || !strings.Contains(out, "2222/tcp") {
		t.Fatalf("up: %d\n%s", code, out)
	}
	for _, user := range []string{"admin", "agent"} {
		if out, err := sshRun(t, ip, user, []string{"-p", "2222"}, "true"); err != nil {
			t.Fatalf("%s login: %v\n%s", user, err, out)
		}
	}
	console(`ufw status verbose | grep '^2222/tcp .*ALLOW IN'
! ufw status verbose | grep '^22/tcp .*ALLOW IN'
nft list table inet keelbox_agent | grep 'tcp dport 2222 fib daddr type local'
grep -q journald /etc/docker/daemon.json
if runuser -u agent -- timeout 4 bash -c 'exec 3<>/dev/tcp/127.0.0.1/2222'; then exit 1; fi`)
}

func TestExistingAllowUsers(t *testing.T) {
	ip, console, up := existingServer(t)
	console(`echo 'AllowUsers ubuntu' >/etc/ssh/sshd_config.d/00-owner.conf
sshd -t && systemctl reload ssh`)
	out, code := up(ip, "--adopt")
	if code == 0 || !strings.Contains(out, "AllowUsers ubuntu admin") {
		t.Fatalf("up: %d\n%s", code, out)
	}
	must(t, ip, "ubuntu", "sudo -n test ! -e /etc/ssh/sshd_config.d/01-keelbox.conf && ! id admin")
	console(`echo 'AllowUsers ubuntu admin' >/etc/ssh/sshd_config.d/00-owner.conf
sshd -t && systemctl reload ssh`)
	if out, code := up(ip); code != 0 || !strings.Contains(out, "SSH refuses agent") {
		t.Fatalf("Expected an agent login warning after allowing the admin. Got %d and %s", code, out)
	}
	must(t, ip, "admin", "sudo -n sshd -T", "permitrootlogin no")
}

// Exercise the limit on the login port itself, without a source exemption.
func TestExistingUFWLimit(t *testing.T) {
	ip, console, up := existingServer(t)
	console("ufw limit 22/tcp\nufw --force enable")
	// Keep the Tailscale status check and the final apply on the public port.
	out, code := up(ip, "--tailscale=true")
	if code != 0 || !strings.Contains(out, "is set up") || strings.Contains(out, "sign-in was not checked") ||
		strings.Contains(out, "could not read the box's tailnet state") || strings.Contains(out, "refuses SSH on port") {
		t.Fatalf("Setup with an SSH limit exited %d.\n%s", code, out)
	}
	console(`ufw status verbose | grep '^22/tcp .*LIMIT IN'
if ufw status verbose | grep -q '^22/tcp .*ALLOW IN'; then exit 1; fi`)
}

func TestExistingTunedUFW(t *testing.T) {
	ip, console, up := existingServer(t)
	peer := strings.TrimSpace(must(t, ip, "ubuntu", `echo "${SSH_CONNECTION%% *}"`))
	script := `ufw default deny incoming
ufw default deny outgoing
ufw logging high
ufw allow from ` + peer + `
ufw limit 2222/tcp
ufw allow 80,443/tcp
ufw allow out 53
ufw --force enable`
	console(script)
	before := console("ufw status verbose")
	if out, code := up(ip, "--adopt"); code == 0 || !strings.Contains(out, "outgoing") {
		t.Fatalf("up: %d\n%s", code, out)
	}
	if after := console("ufw status verbose"); after != before {
		t.Fatalf("rules changed:\n%s\n%s", before, after)
	}
	must(t, ip, "ubuntu", "sudo -n true")
	console("ufw default allow outgoing")
	// UFW calls the routed policy disabled while the kernel forwards nothing.
	// Docker turns forwarding on, and the policy, still DROP, shows as deny.
	const forward = "grep ^DEFAULT_FORWARD_POLICY= /etc/default/ufw; iptables -S FORWARD | head -n 1"
	policy := console(forward)
	if policy != "DEFAULT_FORWARD_POLICY=\"DROP\"\n-P FORWARD DROP\n" {
		t.Fatalf("forward policy before: %s", policy)
	}
	before = strings.Replace(console("ufw status verbose"), "disabled (routed)", "deny (routed)", 1)
	if out, code := up(ip); code != 0 {
		t.Fatalf("up: %d\n%s", code, out)
	}
	must(t, ip, "admin", "sudo -n true")
	if after := console(forward); after != policy {
		t.Fatalf("forward policy changed:\n%s\n%s", policy, after)
	}
	if after := console("ufw status verbose"); after != before {
		t.Fatalf("rules changed:\n%s\n%s", before, after)
	}
}

// Peer 1 reaches peer 2 over an ordinary link and peer 3 over a bridge
// named like LXD's. Only the DNAT to the unknown link should stop working.
func TestExistingRouter(t *testing.T) {
	ip, console, up := existingServer(t)
	console(`echo net.ipv4.ip_forward=1 >/etc/sysctl.d/99-router.conf
sysctl -p /etc/sysctl.d/99-router.conf
ufw default allow routed
ufw allow 22/tcp
ufw --force enable`)
	installSystemDocker(t, ip)
	const links = `for n in 1 2 3; do
  ip netns add peer$n
  ip link add link$n type veth peer name eth0 netns peer$n
  dev=link$n
  if [ "$n" = 3 ]; then
    dev=lxdbr0
    ip link add "$dev" type bridge
    ip link set link3 master "$dev"
    ip link set "$dev" up
  fi
  ip addr add 10.77.$n.1/24 dev "$dev"
  ip link set link$n up
  ip -n peer$n addr add 10.77.$n.2/24 dev eth0
  ip -n peer$n link set eth0 up
  ip -n peer$n route add default via 10.77.$n.1
done
mkdir -p /run/kb-peer
for n in 2 3; do
  systemd-run --unit=kb-peer$n ip netns exec peer$n python3 -m http.server 8080 --bind 10.77.$n.2 --directory /run/kb-peer
done
iptables -w 10 -t nat -A PREROUTING -i link1 -p tcp --dport 18080 -j DNAT --to-destination 10.77.2.2:8080
iptables -w 10 -t nat -A PREROUTING -i link1 -p tcp --dport 18084 -j DNAT --to-destination 10.77.3.2:8080`
	console(links)
	console(`docker network create -o com.docker.network.bridge.name=lxdbr7 before
docker run -d --restart unless-stopped -p 18081:80 nginx:alpine
docker run -d --restart unless-stopped --network before --name kb-web -p 18082:80 nginx:alpine`)
	check := func(when string, guarded bool) {
		t.Helper()
		console(`test "$(sysctl -n net.ipv4.ip_forward)" = 1
iptables -w 10 -S FORWARD | grep -x -- '-P FORWARD ACCEPT'
ip netns exec peer1 curl -fsS --retry 10 --retry-delay 1 --retry-connrefused --max-time 3 http://10.77.2.2:8080/ >/dev/null
ip netns exec peer1 curl -fsS --retry 10 --retry-delay 1 --retry-connrefused --max-time 3 http://10.77.1.1:18084/ >/dev/null`)
		const forward = "ip netns exec peer1 curl -fsS --max-time 3 http://10.77.1.1:18080/ >/dev/null"
		ports := []int{18081, 18082}
		if guarded {
			console("if " + forward + "; then exit 1; fi")
			console(`test "$(stat -c '%U:%a' /var/lib/keelbox/docker-bridges)" = root:600
grep -x lxdbr7 /var/lib/keelbox/docker-bridges
systemctl is-enabled --quiet keelbox-docker-guard-early.service
for ipt in iptables ip6tables; do
  "$ipt" -w 10 -C FORWARD -j DOCKER-USER
  "$ipt" -w 10 -S DOCKER-USER 1 | grep -Fx -- '-A DOCKER-USER -j KEELBOX-DOCKER'
  "$ipt" -w 10 -C KEELBOX-DOCKER -i lxdbr7 -o lxdbr7 -j RETURN
  "$ipt" -w 10 -C KEELBOX-DOCKER -o lxdbr7 -m conntrack --ctstate NEW -j DROP
done`)
			ports = append(ports, 18083)
		} else {
			console(forward)
		}
		for _, port := range ports {
			// A stopped or unready container would also look closed from outside.
			console(fmt.Sprintf("curl -fsS --retry 10 --retry-delay 1 --retry-connrefused --max-time 3 http://127.0.0.1:%d/ >/dev/null", port))
			if reachable(ip, port) == guarded {
				t.Errorf("%s: external access to %d, want reachable=%v", when, port, !guarded)
			}
		}
	}
	check("before apply", false)
	if out, code := up(ip, "--lan-ports", "none"); code != 2 || !strings.Contains(out, "18080/tcp") || !strings.Contains(out, "10.77.2.2:8080") || strings.Contains(out, "10.77.3.2:8080") || !strings.Contains(out, "--adopt") {
		t.Fatalf("Review of the owner's forward: %d\n%s", code, out)
	}
	if out, code := up(ip, "--lan-ports", "none", "--adopt"); code != 0 {
		t.Fatalf("up: %d\n%s", code, out)
	}
	// A second bridge named like a routed interface needs its own drop
	// before publication. The first bridge still needs local and outbound HTTP.
	console(`docker network create -o com.docker.network.bridge.name=lxdbr8 later
cfg=/etc/keelbox/keelbox.yaml
if keelbox doctor --local "$cfg" >/root/guard-check; then exit 1; fi
grep 'FAIL  docker-inbound-guard .*lxdbr8' /root/guard-check
keelbox apply --local "$cfg"
iptables -w 10 -C KEELBOX-DOCKER -o lxdbr8 -m conntrack --ctstate NEW -j DROP
modprobe br_netfilter
sysctl -w net.bridge.bridge-nf-call-iptables=1
docker run --rm --network before nginx:alpine sh -ec '
  wget -q -T 5 -O /dev/null http://kb-web/
  wget -q -T 5 -O /dev/null http://10.77.2.2:8080/'`)
	console(`docker network create -o com.docker.network.bridge.name=kb-after after
docker run -d --restart unless-stopped --network after -p 18083:80 nginx:alpine`)
	check("after apply", true)
	console(`for action in reload disable enable; do
  ufw --force "$action"
  for ipt in iptables ip6tables; do
    "$ipt" -w 10 -C FORWARD -j DOCKER-USER
    "$ipt" -w 10 -C DOCKER-USER -j KEELBOX-DOCKER
    "$ipt" -w 10 -C KEELBOX-DOCKER -o docker+ -m conntrack --ctstate NEW -j DROP
  done
done`)
	// Keep trying from outside through both service starts. The custom
	// bridge matches a RETURN prefix, so this also exercises the cache.
	noPublishedConnections(t, ip, func() {
		console(`early=keelbox-docker-guard-early.service
before=$(systemctl show -p ExecMainExitTimestampMonotonic --value "$early")
systemctl restart docker
for i in $(seq 1 100); do
  if systemctl is-active -q keelbox-docker-guard.service; then break; fi
  sleep 0.1
done
systemctl is-active --quiet keelbox-docker-guard.service
test "$(systemctl show -p Result --value "$early")" = success
ended=$(systemctl show -p ExecMainExitTimestampMonotonic --value "$early")
test "$ended" -gt "$before"
test "$ended" -le "$(systemctl show -p ExecMainStartTimestampMonotonic --value docker.service)"`)
	})
	check("after restart", true)
	reboot(t, ip)
	console(links)
	check("after reboot", true)
	console("iptables -w 10 -C KEELBOX-DOCKER -o kb-after -m conntrack --ctstate NEW -j DROP")
	// A native counter in INPUT can make an unqualified -S fail, even
	// though all three chains used by the guard are still readable.
	console(`for ipt in iptables ip6tables; do
  "$ipt" -V | grep -q nf_tables || continue
  family=ip
  if [ "$ipt" = ip6tables ]; then family=ip6; fi
  nft add rule "$family" filter INPUT ct state established counter
  if "$ipt" -w 10 -S >/root/filter-check 2>&1; then exit 1; fi
  grep incompatible /root/filter-check
done
systemctl restart keelbox-docker-guard.service
keelbox doctor --local /etc/keelbox/keelbox.yaml >/root/guard-check
grep 'ok    docker-inbound-guard .*IPv4 and IPv6' /root/guard-check`)
}

// A TCP handshake is a failure even if the server never answers HTTP.
// The measured restart window was about 10 ms. Try each port independently.
func noPublishedConnections(t *testing.T, ip string, restart func()) {
	t.Helper()
	var probes sync.WaitGroup
	stop := make(chan struct{})
	defer probes.Wait()
	defer close(stop)
	for _, port := range []int{18081, 18082, 18083} {
		addr := net.JoinHostPort(ip, strconv.Itoa(port))
		ready := make(chan struct{})
		probes.Go(func() {
			close(ready)
			for {
				select {
				case <-stop:
					return
				default:
				}
				if conn, err := net.DialTimeout("tcp", addr, 2*time.Millisecond); err == nil {
					conn.Close()
					t.Errorf("external TCP connection to %s succeeded during Docker restart", addr)
					return
				}
			}
		})
		<-ready
	}
	restart()
}

func TestExistingDockerReplacement(t *testing.T) {
	ip, console, up := existingServer(t)
	console("apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y containerd")
	if out, code := up(ip); code != 2 || !strings.Contains(out, "--adopt") {
		t.Fatalf("up: %d\n%s", code, out)
	}
	console(`dpkg-query -W -f='${db:Status-Abbrev}' containerd | grep '^ii'
test ! -e /etc/keelbox/admin.account`)
	must(t, ip, "ubuntu", "sudo -n true")
}

func TestExistingConfiguredLogin(t *testing.T) {
	ip, console, _ := existingServer(t)
	h := newUpHome(t)
	fpr := strings.Fields(console("ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub"))[1]
	cfg := filepath.Join(workDir, "configured-login.yaml")
	body := fmt.Sprintf(`version: 1
box: configured-login
target:
  provider: ssh
  ssh: {host: %s, user: ubuntu, host_key: %s, identity_file: %s}
users:
  admin: {ssh_authorized_key_files: [%s.pub]}
runtime: {docker: false, node: false, gh: false}
access: {tailscale: {enabled: false}}
agents: []
`, ip, fpr, keyPath, keyPath)
	if err := os.WriteFile(cfg, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"apply", "status"} {
		if out, code := h.kb(t, cmd, cfg); code != 0 {
			t.Fatalf("%s: %d\n%s", cmd, code, out)
		}
	}
	for _, user := range []string{"ubuntu", "admin"} {
		must(t, ip, user, "sudo -n true")
	}
}

func TestExistingSecondFactor(t *testing.T) {
	ip, console, up := existingServer(t)
	// Keep the bootstrap login usable while admin requires a PAM challenge.
	console(`printf 'Match User admin\n  KbdInteractiveAuthentication yes\n  AuthenticationMethods publickey,keyboard-interactive:pam\n' >/etc/ssh/sshd_config.d/00-owner.conf
sshd -t && systemctl reload ssh`)
	out, code := up(ip)
	if code == 0 || !strings.Contains(out, "second factor") || !strings.Contains(out, "keyboard-interactive:pam") {
		t.Fatalf("review: %d\n%s", code, out)
	}
	if out, code := up(ip, "--adopt"); code == 0 {
		t.Fatalf("overrode required challenge:\n%s", out)
	}
	must(t, ip, "ubuntu", "sudo -n test ! -e /etc/ssh/sshd_config.d/01-keelbox.conf && sudo -n sshd -T -C user=admin,addr=192.0.2.1,host=test", "authenticationmethods publickey,keyboard-interactive:pam")
}

// Run each TestExistingAccount* alone on its own LXD VM (see existingServer).
func TestExistingAccountReview(t *testing.T) {
	ip, console, up := existingServer(t)
	fp := strings.TrimSpace(console(`getent group admin >/dev/null || groupadd admin
useradd -m -g admin -s /bin/bash admin
useradd -m -U -s /bin/bash agent
ssh-keygen -q -t ed25519 -N '' -C previous-owner -f /root/old
for user in admin agent; do
  install -d -o "$user" -m 700 /home/"$user"/.ssh
  { printf 'command="echo private-option" '; cat /root/old.pub; } | install -o "$user" -m 600 /dev/stdin /home/"$user"/.ssh/authorized_keys
done
ssh-keygen -lf /root/old.pub | awk '{print $2}'`))
	out, code := up(ip, "--adopt")
	if code != 2 || fp == "" || strings.Count(out, fp) < 2 || strings.Contains(out, "private-option") {
		t.Fatalf("existing login review: %d\n%s", code, out)
	}
	for _, want := range []string{"previous-owner", "passwordless sudo", "users.admin.reuse_existing:", "users.agent.reuse_existing:", "users.admin.name:", "users.agent.name:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in review:\n%s", want, out)
		}
	}
	console(`test ! -e /etc/sudoers.d/90-keelbox-admin
test ! -e /etc/keelbox/admin.account
test ! -e /etc/keelbox/agent.account
test ! -e /var/lib/keelbox/logbook.jsonl
if id -nG admin | grep -qw sudo; then exit 1; fi
grep previous-owner /home/admin/.ssh/authorized_keys
grep previous-owner /home/agent/.ssh/authorized_keys`)
}

func TestExistingAccountGrants(t *testing.T) {
	ip, console, _ := existingServer(t)
	h := newUpHome(t)
	fpr := strings.Fields(console("ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub"))[1]
	cfg := filepath.Join(workDir, "grants.yaml")
	body := fmt.Sprintf(`version: 1
box: grants
target:
  provider: ssh
  ssh: {host: %s, host_key: %s, identity_file: %s}
users:
  admin: {ssh_authorized_key_files: [%s.pub]}
  agent: {permissions: manual, ssh_authorized_key_files: [%s.pub]}
runtime: {docker: false, node: false, gh: false}
access: {tailscale: {enabled: false}}
agents: [codex]
`, ip, fpr, keyPath, keyPath, keyPath)
	if err := os.WriteFile(cfg, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(fix string) {
		t.Helper()
		for _, cmd := range []string{"apply", "doctor"} {
			out, code := h.kb(t, cmd, cfg, "--ssh-user", "ubuntu", "--verbose")
			if code != 1 || !strings.Contains(out, fix) || cmd == "doctor" && !strings.Contains(out, "FAIL") {
				t.Fatalf("%s missed %s: %d\n%s", cmd, fix, code, out)
			}
		}
		console(`tail -1 /var/lib/keelbox/logbook.jsonl | jq -e '.result=="failed" and (.error | contains("` + fix + `"))'
test ! -e /home/agent/.local/bin/codex
test ! -e /home/agent/.ssh/authorized_keys`)
	}
	console(`echo 'agent ALL=(root) NOPASSWD: ALL' | install -m 440 /dev/stdin /etc/sudoers.d/80-local`)
	check("sudo visudo -f /etc/sudoers.d/80-local")
	console(`grep -q NOPASSWD /etc/sudoers.d/80-local
rm /etc/sudoers.d/80-local
getent group lxd >/dev/null || groupadd lxd
usermod -aG lxd agent`)
	check("sudo gpasswd -d agent lxd")
	console(`id -nG agent | grep -qw lxd
gpasswd -d agent lxd
test ! -e /var/run/docker.sock
systemd-run --quiet --unit=kb-test-socket /usr/bin/python3 -c '
import os, socket, time
s = socket.socket(socket.AF_UNIX)
os.umask(0o111)
s.bind("/var/run/docker.sock")
s.listen()
time.sleep(1800)'
for i in $(seq 1 50); do test ! -S /var/run/docker.sock || break; sleep 0.1; done
test -S /var/run/docker.sock`)
	check("sudo setfacl -m u:agent:--- /var/run/docker.sock")
}

// Check the configuration before dpkg can start SSH and at every
// ssh.service start, including socket activation after the retry.
func TestLocalInterruptedOpenSSH(t *testing.T) {
	if os.Getenv("KEELBOX_E2E_TARGET") != "lxd" {
		t.Skip("This test needs an LXD VM.")
	}
	build(t)
	box := fmt.Sprintf("kb-existing-%d", time.Now().UnixNano())
	ip, _ := detachVM(t, box)
	defer deleteVM(t, box)
	lxc(t, "file", "push", keelbox, box+"/usr/local/bin/keelbox", "--mode", "0755")
	lxc(t, "exec", box, "--", "sh", "-eu", "-c", `
export DEBIAN_FRONTEND=noninteractive
cd /root
apt-get update -qq
apt-get install -y openssh-server
apt-get download openssh-server
apt-get purge -y openssh-server
dpkg --unpack ./openssh-server_*.deb
test ! -e /etc/ssh/sshd_config
dpkg-query -W -f='${db:Status-Abbrev}' openssh-server | grep '^iU'
mkdir -p /etc/systemd/system/ssh.service.d
cat >/etc/systemd/system/ssh.service.d/test.conf <<'UNIT'
[Service]
ExecStartPre=/bin/sh -ec '/usr/sbin/sshd -T | grep -qx "passwordauthentication no" || touch /root/passwords-on'
UNIT
systemctl daemon-reload
cat >/etc/apt/apt.conf.d/99check-ssh <<'APT'
DPkg::Pre-Invoke { "grep -qx 'PasswordAuthentication no' /etc/ssh/sshd_config.d/01-keelbox.conf"; };
APT
cat >/root/test.yaml <<'CONFIG'
version: 1
box: test
target: {provider: local}
users:
  admin: {ssh_authorized_keys: ["`+ensureKey(t)+`"]}
runtime: {docker: false, node: false, gh: false}
access: {tailscale: {enabled: false}}
agents: []
CONFIG
keelbox plan --local /root/test.yaml --impact >/root/review
test ! -e /etc/ssh/sshd_config.d/01-keelbox.conf
keelbox apply --local /root/test.yaml --adopt
keelbox apply --local /root/test.yaml >/root/retry
if grep 'Deferred host/sshd-hardening' /root/retry; then exit 1; fi`)
	must(t, ip, "admin", "sudo test ! -e /root/passwords-on && sudo sshd -T", "passwordauthentication no", "authenticationmethods publickey")
}

func TestSecondComputerAllow(t *testing.T) {
	ensureKey(t)
	build(t)
	cfg, host := minimalBox(t, "agents: []\nruntime: {docker: false, node: false, gh: false}\naccess: {tailscale: {enabled: false}}\nhost: {firewall: {allow: [{name: media, port: 8096}]}}\n", "")
	box := strings.TrimSuffix(filepath.Base(cfg), ".yaml")
	fpr := strings.Fields(must(t, host, "admin", "ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub"))[1]
	up := func() (string, int) {
		return newUpHome(t).kb(t, "up", box, "--provider", "ssh", "--host", host, "--ssh-user", "admin", "--host-key", fpr, "--ssh-key", keyPath, "--tailscale=false", "--agents", "none", "--gh=false", "--skip-sign-in", "--yes")
	}
	// A live rule missing from the copy must still stop unattended up.
	const rule = "allow from 192.168.1.0/24 to any port 8097 proto tcp"
	must(t, host, "admin", "sudo ufw "+rule+" comment 'keelbox allow extra'")
	out, code := up()
	if code != 2 || !strings.Contains(out, "Cuts off") || !strings.Contains(out, "8097/tcp") || !strings.Contains(out, "192.168.1.0/24") || !strings.Contains(out, "port: 8097") {
		t.Fatalf("The second computer missed a cut. Got exit %d and %s.", code, out)
	}
	must(t, host, "admin", "sudo ufw show added", "keelbox allow extra", "keelbox allow media")
	must(t, host, "admin", "sudo ufw delete "+rule)
	if out, code := up(); code != 0 {
		t.Fatalf("The new config should keep the media port. Got exit %d and %s.", code, out)
	}
	must(t, host, "admin", "sudo ufw show added", "port 8096 proto tcp comment 'keelbox allow media'")
}

// The owner runs the local commands inside an existing SSH session.
// Keep the VM console available independently of the rule under test.
func TestLocalSSHFirewall(t *testing.T) {
	if os.Getenv("KEELBOX_E2E_TARGET") != "lxd" {
		t.Skip("This test needs an LXD VM.")
	}
	build(t)
	box := fmt.Sprintf("kb-existing-%d", time.Now().UnixNano())
	ip, _ := detachVM(t, box)
	defer deleteVM(t, box)
	lxc(t, "file", "push", keelbox, box+"/usr/local/bin/keelbox", "--mode", "0755")
	console := func(script string) string {
		t.Helper()
		return lxc(t, "exec", box, "--", "sh", "-eu", "-c", script)
	}
	console(`cat >/etc/test.yaml <<'CONFIG'
version: 1
box: test
target: {provider: local}
users:
  admin: {ssh_authorized_keys: ["` + ensureKey(t) + `"]}
runtime: {docker: false, node: false, gh: false}
access: {tailscale: {enabled: false}}
agents: []
CONFIG
apt-get update -qq
DEBIAN_FRONTEND=noninteractive apt-get install -y tmux dtach curl
ufw status | grep 'Status: inactive'`)
	// Ubuntu has no zellij package. Check the upstream release in the guest.
	must(t, ip, "ubuntu", `set -eu
case "$(uname -m)" in
    x86_64)  sum=d67bee93df7f870fabc1803c8520c250316f6821038ce44dbee007931c2f1c3f ;;
    aarch64) sum=1afea91eb2306c74816b26f1d0ac75e60c59596138eb65435779379c85d09c02 ;;
esac
curl -fsSL --retry 3 "https://github.com/zellij-org/zellij/releases/download/v0.46.2/zellij-no-web-$(uname -m)-unknown-linux-musl.tar.gz" -o zellij.tar.gz
echo "$sum  zellij.tar.gz" | sha256sum -c -
tar -xzf zellij.tar.gz zellij`)
	const plan = "keelbox plan --local /etc/test.yaml --impact"
	const apply = "keelbox apply --local /etc/test.yaml --adopt"
	const withoutClient = "sudo -n env -u SSH_CONNECTION " + plan
	const tmux = `tmux -L "review-$$" -f /dev/null new-session -d`
	const zellij = `~/zellij attach --create-background --close-on-exit "review-$$" --`
	// The detached server has no sshd ancestor. Start keelbox as the
	// login without SSH_CONNECTION, so calling sudo itself cannot help.
	detached := func(start, command string, want ...string) string {
		t.Helper()
		return must(t, ip, "ubuntu", `set -eu
rm -f ~/review.done
`+start+` sh -c 'env -u SSH_CONNECTION `+command+` >~/review.tmp 2>&1; echo "Exit status $?." >>~/review.tmp; mv ~/review.tmp ~/review.done'
timeout 60 sh -c 'until test -f ~/review.done; do sleep 0.2; done'
cat ~/review.done`, want...)
	}
	detachedPlan := func(start string) string {
		t.Helper()
		return detached(start, plan, "keelbox plan --impact")
	}
	if out := must(t, ip, "ubuntu", withoutClient, "allow 22/tcp comment keelbox ssh"); strings.Contains(out, "* SSH access") {
		t.Fatalf("An open SSH rule should need no client address. Got %s.", out)
	}
	if out := detachedPlan(tmux); !strings.Contains(out, "allow 22/tcp comment keelbox ssh") || strings.Contains(out, "yours is unknown") {
		t.Fatalf("A fresh box should need no client address inside tmux. Got %s.", out)
	}
	const rule = "allow from 192.0.2.5 to any port 22 proto tcp"
	console("ufw " + rule)
	peer := strings.TrimSpace(must(t, ip, "ubuntu", `echo "${SSH_CONNECTION%% *}"`))
	fix := "sudo ufw prepend allow from " + peer + " to any port 22 proto tcp"
	for _, cmd := range []string{
		apply,
		"keelbox up test --provider local --tailscale=false --agents none --gh=false --lan-ports none --yes --adopt",
	} {
		if out, err := sshRun(t, ip, "ubuntu", nil, cmd); err == nil || !strings.Contains(out, fix) {
			t.Fatalf("Expected refusal with %q. Got %v and %s.", fix, err, out)
		}
	}
	const retry = "Retry without sudo in a fresh OpenSSH shell outside tmux, screen, zellij and your editor."
	if out, err := sshRun(t, ip, "ubuntu", nil, withoutClient); err == nil || !strings.Contains(out, "apply stops before changes") || !strings.Contains(out, retry) {
		t.Fatalf("A missing SSH client should stop the plan and explain how to retry. Got %v and %s.", err, out)
	}
	for _, start := range []string{tmux, zellij, `dtach -n ~/review-$$.sock`} {
		if out := detachedPlan(start); !strings.Contains(out, "yours is unknown") || !strings.Contains(out, retry) ||
			!strings.Contains(out, "keelbox apply test") {
			t.Fatalf("The detached server started by %s must not count as a console. Got %s.", start, out)
		}
	}
	detached(zellij, apply, "Exit status 1.", "yours is unknown", retry)
	console("ufw status | grep 'Status: inactive'")
	if out, err := sshRun(t, ip, "ubuntu", []string{"-S", "none"}, "true"); err != nil {
		t.Fatalf("A new SSH login failed after the detached apply. Got %v and %s.", err, out)
	}
	if out, err := sshRun(t, ip, "ubuntu", nil, "sudo -n env -u SSH_CONNECTION "+apply); err == nil || !strings.Contains(out, "yours is unknown") {
		t.Fatalf("--adopt must not accept a lockout for an unknown client. Got %v and %s.", err, out)
	}
	must(t, ip, "ubuntu", fix)
	must(t, ip, "ubuntu", plan, "Cuts off", "* SSH access", "192.0.2.5", "sudo ufw prepend allow from ADDRESS")
	if out := console(plan); !strings.Contains(out, "* SSH access") || strings.Contains(out, "yours is unknown") {
		t.Fatalf("The console should report the network restriction alone. Got %s.", out)
	}
	console(`ufw status | grep 'Status: inactive'
test ! -e /etc/keelbox/admin.account
ufw default allow incoming
ufw --force enable`)
	if out, err := sshRun(t, ip, "ubuntu", nil, "keelbox apply --local /etc/test.yaml"); err == nil || !strings.Contains(out, "--adopt") {
		t.Fatalf("Tightening incoming access needs review even for an admitted peer. Got %v and %s.", err, out)
	}
	console(`ufw status verbose | grep -F 'allow (incoming)'
test ! -e /etc/keelbox/admin.account
ufw disable`)

	// With no source restrictions, only IPv6 clients lose access.
	console("ufw delete " + rule)
	console("ufw delete allow from " + peer + " to any port 22 proto tcp")
	console(`sed -i 's/^IPV6=.*/IPV6=no/' /etc/default/ufw
grep -qx IPV6=no /etc/default/ufw
dev=$(ip -4 route show default | awk 'NR == 1 {print $5}')
ip -6 addr add 2001:db8::5/128 dev "$dev" nodad
ip -6 addr add 2001:db8::6/128 dev "$dev" nodad`)
	if out := console(plan); !strings.Contains(out, "* SSH access") || !strings.Contains(out, "IPv6 SSH clients lose access") || !strings.Contains(out, "IPV6=yes in /etc/default/ufw") {
		t.Fatalf("The console review should explain how to keep IPv6 SSH. Got %s.", out)
	}
	if out, err := sshRun(t, ip, "ubuntu", nil, "keelbox apply --local /etc/test.yaml"); err == nil || !strings.Contains(out, "IPv6 SSH clients lose access") || !strings.Contains(out, "--adopt") {
		t.Fatalf("Applying over IPv4 should still require review. Got %v and %s.", err, out)
	}
	// Start IPv6 SSH sessions inside the guest, even on an IPv4-only host.
	// The second address stands for another computer. A login from the
	// address it connects to could hide one.
	console(`ssh-keygen -q -t ed25519 -N '' -f /root/client
cat /root/client.pub >>/home/ubuntu/.ssh/authorized_keys
if ssh -6 -b 2001:db8::6 -o BatchMode=yes -o StrictHostKeyChecking=accept-new -i /root/client ubuntu@2001:db8::5 \
    'keelbox apply --local /etc/test.yaml --adopt' >/root/result 2>&1; then exit 1; fi
grep -F IPV6=yes /root/result
grep -F IPv4 /root/result
if ssh -6 -b 2001:db8::5 -o BatchMode=yes -i /root/client ubuntu@2001:db8::5 \
    'keelbox apply --local /etc/test.yaml --adopt' >/root/result 2>&1; then exit 1; fi
grep -F IPV6=yes /root/result
grep -F 'yours is unknown' /root/result
ufw status | grep 'Status: inactive'
test ! -e /etc/keelbox/admin.account`)

	// Re-enabling IPv6 does not copy existing IPv4 rules into user6.rules.
	console(`ufw allow 22/tcp
sed -i 's/^IPV6=.*/IPV6=yes/' /etc/default/ufw
grep -F '### tuple ### allow tcp 22 ' /etc/ufw/user.rules
if grep -F '### tuple ### allow tcp 22 ' /etc/ufw/user6.rules; then exit 1; fi`)
	const restore = "sudo ufw allow 22/tcp"
	for _, out := range []string{console(plan), must(t, ip, "ubuntu", plan)} {
		if !strings.Contains(out, "* SSH access") || !strings.Contains(out, restore) || strings.Contains(out, "allow 22/tcp comment keelbox ssh") {
			t.Fatalf("The owner must decide whether to extend the rule to IPv6. Got %s.", out)
		}
	}
	console(`if ssh -6 -o BatchMode=yes -i /root/client ubuntu@2001:db8::5 \
    'sudo -n env -u SSH_CONNECTION keelbox apply --local /etc/test.yaml --adopt' >/root/result 2>&1; then exit 1; fi
grep -F 'yours is unknown' /root/result
grep -F 'sudo ufw allow 22/tcp' /root/result
ufw status | grep 'Status: inactive'
test ! -e /etc/keelbox/admin.account
ufw allow 22/tcp
grep -F '### tuple ### allow tcp 22 ' /etc/ufw/user6.rules`)
	if out := detachedPlan(tmux); strings.Contains(out, "* SSH access") || strings.Contains(out, "yours is unknown") {
		t.Fatalf("An open rule for both families should allow setup inside tmux. Got %s.", out)
	}
	console(`ufw delete allow 22/tcp
sed -i 's/^IPV6=.*/IPV6=no/' /etc/default/ufw
ufw allow 22/tcp comment 'keelbox ssh'
sed -i 's/^IPV6=.*/IPV6=yes/' /etc/default/ufw`)
	if out := must(t, ip, "ubuntu", withoutClient, "allow 22/tcp comment keelbox ssh"); strings.Contains(out, "* SSH access") {
		t.Fatalf("Restoring keelbox's IPv6 rule should need no consent. Got %s.", out)
	}
}
