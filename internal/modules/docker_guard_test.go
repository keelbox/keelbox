package modules

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/system"
)

func TestDockerGuardUpgrade(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	const early = "keelbox-docker-guard-early.service"
	const unit = "/etc/systemd/system/" + early
	delete(s.Files, unit)
	delete(s.units, "enabled:"+early)
	delete(s.units, early)
	s.AddFile(dockerGuardScript, "old guard", 0755)
	s.Calls = nil
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	if !s.units["enabled:"+early] || s.Ran("systemctl restart docker.service") {
		t.Error("upgrade must enable the early guard without restarting Docker")
	}
	for _, want := range []string{"Before=docker.service", "After=ufw.service", "WantedBy=docker.service", "ExecStart=" + dockerGuardScript + " early"} {
		if !strings.Contains(s.content(unit), want) {
			t.Errorf("early guard missing %s", want)
		}
	}
	for _, file := range []string{unit, dockerGuardUnit} {
		if !strings.Contains(s.content(file), "TimeoutStartSec=140") {
			t.Errorf("%s lacks time for discovery and both families", file)
		}
	}
	script := s.content(dockerGuardScript)
	if !s.Ran("systemctl restart "+dockerGuardName) || !strings.Contains(script, "--ctstate DNAT") ||
		strings.Contains(script, "-A KEELBOX-DOCKER -m conntrack --ctstate NEW -j DROP") {
		t.Errorf("Expected an immediate upgrade without a live flush or blanket drop:\n%s", script)
	}
}

func TestDockerGuardScript(t *testing.T) {
	script := dockerGuardScriptText(testConfig(t, "host: {firewall: {allow: [{port: 8001, from: 192.168.1.0/24}, {port: 8002, from: 'fd00::/8'}]}}\n"))
	dir := t.TempDir()
	script = strings.NewReplacer("/var/lib/keelbox", dir, "/run/keelbox-", dir+"/keelbox-").Replace(script)
	for _, bin := range []string{"mktemp", "mv", "rm"} {
		path, err := exec.LookPath(bin)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(dir, bin)); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("timeout", `
[ "$1 $2" = "20 docker" ] || exit 2
shift
export TIMED=yes
exec "$@"`)
	write("docker", `
[ "$TIMED" = yes ] || exit 2
echo "$*" >> "$0.$FAIL"
case "$*" in
  *"network ls"*driver=bridge*) [ "$FAIL" != ls ] || exit 1; [ "$FAIL" != empty ] || exit 0; echo abc; echo def ;;
  *"network inspect"*com.docker.network.bridge.name*"abc def"*)
    [ "$FAIL" != inspect ] || { echo partial; exit 1; }
    printf '%s\n' 'kb1_2.3-4' 'abcdefghijklmno' 'lxdbr7' 'bad bridge' 'bad+' 'bad;rule' 'abcdefghijklmnop' ;;
  *) exit 2 ;;
esac`)
	for _, ipt := range []string{"iptables", "ip6tables"} {
		write(ipt, `
echo "$*" >> "$0.$FAIL"
[ "$1 $2" = "-w 10" ] || exit 2
shift 2
incompatible() {
  echo "iptables v1.8.10 (nf_tables): table 'filter' is incompatible, use 'nft' tool." >&2
  exit 1
}
case "$FAIL:${0##*/}:$*" in
  no6:ip6tables:*|no4:iptables:*) echo "table unavailable" >&2; exit 3 ;;
  lock:iptables:*|lock6:ip6tables:*|"probe:ip6tables:-S FORWARD") echo "Another app is currently holding the xtables lock." >&2; exit 4 ;;
  "input:"*":-S"|"input:"*":-S INPUT"|"forward:"*":-S"|"forward:"*":-S FORWARD") incompatible ;;
  "badforward:ip6tables:-S FORWARD"|"baduser:ip6tables:-S DOCKER-USER") incompatible ;;
esac
case "$*" in
  "-S FORWARD") echo "-P FORWARD DROP" ;;
  "-S DOCKER-USER")
    case "$FAIL:${0##*/}" in
      cold:*) echo "iptables: No chain/target/match by that name." >&2; exit 1 ;;
      early:*|badforward:ip6tables|probe:ip6tables) echo "iptables v1.8.10 (nf_tables): chain 'DOCKER-USER' in table 'filter' does not exist" >&2; exit 1 ;;
    esac
    echo "-N DOCKER-USER"
    case "$FAIL" in
      ls) echo "-A DOCKER-USER -j RETURN"; echo "-A DOCKER-USER -j KEELBOX-DOCKER" ;;
      inspect) echo "-A DOCKER-USER -j KEELBOX-DOCKER" ;;
    esac ;;
  "-N DOCKER-USER") [ "$FAIL" = early ] || [ "$FAIL" = cold ] ;;
  "-D DOCKER-USER -j KEELBOX-DOCKER"|"-F KEELBOX-DOCKER"|"-X KEELBOX-DOCKER"|"-X DOCKER-USER") exit 0 ;;
  *) exit 2 ;;
esac`)
		write(ipt+"-restore", `
[ "$*" = "-w 10 --noflush" ] || exit 2
while IFS= read -r line; do printf '%s\n' "$line"; done > "$0.$FAIL"`)
	}
	cache := filepath.Join(dir, "docker-bridges")
	run := func(fail, mode string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", script, "guard", mode)
		cmd.Env = []string{"PATH=" + dir, "FAIL=" + fail}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Docker failure=%s: %v\n%s", fail, err, out)
		}
	}
	for _, fail := range []string{"cold", "no", "ls", "inspect", "early", "empty", "input", "forward"} {
		if fail == "early" {
			// Revalidate the cache even if something else has written it.
			if err := os.WriteFile(cache, []byte("kb1_2.3-4\nabcdefghijklmno\nlxdbr7\nbad+\nbad rule\nabcdefghijklmnop\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if fail == "cold" || fail == "early" {
			run(fail, "early")
			if _, err := os.Stat(filepath.Join(dir, "docker."+fail)); !os.IsNotExist(err) {
				t.Fatalf("%s touched the Docker socket", fail)
			}
		} else {
			run(fail, "")
			wantCache := "# Managed by keelbox.\nkb1_2.3-4\nabcdefghijklmno\nlxdbr7\n"
			if fail == "empty" {
				wantCache = "# Managed by keelbox.\n"
			}
			data, err := os.ReadFile(cache)
			if err != nil || string(data) != wantCache {
				t.Fatalf("%s cache %q, %v", fail, data, err)
			}
			if st, err := os.Stat(cache); err != nil || st.Mode().Perm() != 0600 {
				t.Fatalf("cache permissions: %v %v", st, err)
			}
		}
		for _, ipt := range []string{"iptables", "ip6tables"} {
			calls, err := os.ReadFile(filepath.Join(dir, ipt+"."+fail))
			if err != nil {
				t.Fatal(err)
			}
			// A live rebuild must never flush a chain or manipulate FORWARD.
			wantCalls := "-w 10 -S DOCKER-USER\n"
			if fail == "early" || fail == "cold" {
				wantCalls += "-w 10 -S FORWARD\n-w 10 -N DOCKER-USER\n"
			}
			if string(calls) != wantCalls {
				t.Errorf("%s, %s commands: %s, want %s", ipt, fail, calls, wantCalls)
			}
			data, err := os.ReadFile(filepath.Join(dir, ipt+"-restore."+fail))
			if err != nil {
				t.Fatal(err)
			}
			allow := "-s 192.168.1.0/24 -p tcp -m conntrack --ctorigdstport 8001 -j RETURN"
			if ipt == "ip6tables" {
				allow = "-s fd00::/8 -p tcp -m conntrack --ctorigdstport 8002 -j RETURN"
			}
			// Compare the entire transaction, including drop order and the
			// absence of invalid names, extra jumps and other chain declarations.
			want := `*filter
:KEELBOX-DOCKER - [0:0]
-A KEELBOX-DOCKER -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN
-A KEELBOX-DOCKER -i tailscale0 -j RETURN
-A KEELBOX-DOCKER -i docker0 -j RETURN
-A KEELBOX-DOCKER -i br-+ -j RETURN
-A KEELBOX-DOCKER ` + allow + `
-A KEELBOX-DOCKER -o docker+ -m conntrack --ctstate NEW -j DROP
-A KEELBOX-DOCKER -o br-+ -m conntrack --ctstate NEW -j DROP
`
			if fail != "empty" && fail != "cold" {
				want += `-A KEELBOX-DOCKER -i kb1_2.3-4 -o kb1_2.3-4 -j RETURN
-A KEELBOX-DOCKER -o kb1_2.3-4 -m conntrack --ctstate NEW -j DROP
-A KEELBOX-DOCKER -i abcdefghijklmno -o abcdefghijklmno -j RETURN
-A KEELBOX-DOCKER -o abcdefghijklmno -m conntrack --ctstate NEW -j DROP
-A KEELBOX-DOCKER -i lxdbr7 -o lxdbr7 -j RETURN
-A KEELBOX-DOCKER -o lxdbr7 -m conntrack --ctstate NEW -j DROP
`
			}
			for _, pattern := range strings.Fields("eno+ enp+ ens+ enx+ enP+ end+ enX+ enu+ eth0+ eth1+ eth2+ eth3+ eth4+ eth5+ eth6+ eth7+ eth8+ eth9+ wlan+ wlp+ wlo+ wls+ wlx+ wwan+ wwp+ wwo+ wws+ wwx+ bond+ wg+ tun+ tap+ ppp+ tailscale+ zt+ cni+ flannel+ cali+ vxlan.calico vxlan-v6.calico wireguard.cali cilium+ lxc+ kube+ virbr+ vnet+ lxdbr+ incusbr+ vmbr+") {
				want += "-A KEELBOX-DOCKER -o " + pattern + " -m conntrack --ctstate NEW -m conntrack --ctstate DNAT -j RETURN\n"
			}
			want += "-A KEELBOX-DOCKER -m conntrack --ctstate NEW -m conntrack --ctstate DNAT -j DROP\n"
			if fail == "ls" { // Move a displaced jump in the same transaction.
				want += "-D DOCKER-USER -j KEELBOX-DOCKER\n"
			}
			if fail != "inspect" {
				want += "-I DOCKER-USER 1 -j KEELBOX-DOCKER\n"
			}
			want += "COMMIT\n"
			if got := strings.ReplaceAll(string(data), "\n\n", "\n"); got != want {
				t.Errorf("%s, Docker failure=%s:\n%s\nwant:\n%s", ipt, fail, got, want)
			}
		}
	}
	for _, tc := range []struct{ mode, ipt string }{
		{"no6", "ip6tables"}, {"no4", "iptables"}, {"lock", "iptables"}, {"lock6", "ip6tables"},
		{"probe", "ip6tables"}, {"badforward", "ip6tables"}, {"baduser", "ip6tables"},
	} {
		cmd := exec.Command("/bin/sh", "-c", script, "guard", "early")
		cmd.Env = []string{"PATH=" + dir, "FAIL=" + tc.mode}
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		if tc.mode == "no6" {
			if err != nil || strings.Count(stderr.String(), "\n") != 1 || !strings.Contains(stderr.String(), "ip6tables") {
				t.Errorf("unavailable IPv6: %v, stderr %q", err, stderr.String())
			}
		} else if err == nil {
			t.Errorf("%s: expected failed guard", tc.mode)
		}
		calls, _ := os.ReadFile(filepath.Join(dir, tc.ipt+"."+tc.mode))
		want := "-w 10 -S DOCKER-USER\n"
		if !strings.HasPrefix(tc.mode, "lock") {
			want += "-w 10 -S FORWARD\n"
		}
		if _, err := os.Stat(filepath.Join(dir, tc.ipt+"-restore."+tc.mode)); !os.IsNotExist(err) || string(calls) != want {
			t.Errorf("%s: changed an unreadable table: %s", tc.mode, calls)
		}
	}
	// A failed early restore must reach systemd. Still try the other family.
	write("iptables-restore", "exit 1")
	cmd := exec.Command("/bin/sh", "-c", script, "guard", "early")
	cmd.Env = []string{"PATH=" + dir, "FAIL=broken"}
	if err := cmd.Run(); err == nil {
		t.Error("early restore failure reported success")
	}
	if _, err := os.Stat(filepath.Join(dir, "ip6tables-restore.broken")); err != nil {
		t.Error("failed IPv4 restore skipped IPv6")
	}
	// Only a chain created by the guard may be removed, and never flush it.
	// Uninstall feeds the current script to sh, even on 0.7.0.
	cmd = exec.Command("/bin/sh", "-s", "--", "remove")
	cmd.Env = []string{"PATH=" + dir, "FAIL=remove"}
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
	for _, file := range []string{cache, filepath.Join(dir, filepath.Base(dockerMarker4)), filepath.Join(dir, filepath.Base(dockerMarker6))} {
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Errorf("guard remove left %s: %v", file, err)
		}
	}
	run("again", "remove")
	for _, ipt := range []string{"iptables", "ip6tables"} {
		got, _ := os.ReadFile(filepath.Join(dir, ipt+".remove"))
		again, _ := os.ReadFile(filepath.Join(dir, ipt+".again"))
		if strings.Count(string(got), "-w 10 ") != 4 || strings.Count(string(again), "-w 10 ") != 3 {
			t.Errorf("cleanup skipped lock wait: %s, again: %s", got, again)
		}
		if !strings.Contains(string(got), "-D DOCKER-USER -j KEELBOX-DOCKER") || !strings.Contains(string(got), "-X KEELBOX-DOCKER") ||
			!strings.Contains(string(got), "-X DOCKER-USER") || strings.Contains(string(again), "-X DOCKER-USER") || strings.Contains(string(got), "-F DOCKER-USER") {
			t.Errorf("unexpected %s cleanup: %s, again: %s", ipt, got, again)
		}
	}
}

func TestDoctorDockerGuard(t *testing.T) {
	const guard = "docker-inbound-guard"
	for _, ipt := range []string{"iptables", "ip6tables"} {
		for _, tc := range []struct{ chain, rules string }{
			{"FORWARD", "-P FORWARD DROP"},
			{"DOCKER-USER", "-N DOCKER-USER"},
			{"DOCKER-USER", "-A DOCKER-USER -j ACCEPT\n-A DOCKER-USER -j KEELBOX-DOCKER"},
			{"DOCKER-USER", "-A DOCKER-USER -i lo -j KEELBOX-DOCKER"},
			{"KEELBOX-DOCKER", strings.Replace(simDockerGuard, "-o docker+", "-o docker0", 1)},
			{"KEELBOX-DOCKER", strings.Replace(simDockerGuard, "--ctstate DNAT -j DROP", "--ctstate DNAT -j RETURN", 1)},
		} {
			s := newSim(t)
			e := applied(t, s, "auto")
			s.OK(ipt+" -w 10 -S "+tc.chain, tc.rules)
			want := []string{ipt, "sudo systemctl restart " + dockerGuardName}
			if tc.chain == "FORWARD" {
				want = []string{ipt, "restart docker.service", "stops containers without a restart policy"}
			}
			doctorRow(t, verifyDocker(t.Context(), e), "runtime", guard, engine.LevelFail, want...)
		}
	}
	s := newSim(t)
	e := applied(t, s, "auto")
	doctorRow(t, verifyDocker(t.Context(), e), "runtime", guard, engine.LevelOK)
	s.Fail("systemctl is-enabled --quiet " + dockerGuardName)
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "runtime", guard, engine.LevelWarn, "enable", "keelbox apply testbox")
	s.OK("systemctl is-enabled --quiet "+dockerGuardName, "")
	s.Fail("docker -H " + inventory.DockerSocket + " network ls")
	s.AddFile("/var/lib/keelbox/docker-bridges", "# Managed by keelbox.\nlxdbr7\n", 0600)
	doctorRow(t, verifyDocker(t.Context(), e), "runtime", guard, engine.LevelFail, "lxdbr7")
	delete(s.Files, "/var/lib/keelbox/docker-bridges")
	s.OK("systemctl is-failed --quiet keelbox-docker-guard-early.service", "")
	doctorRow(t, verifyDocker(t.Context(), e), "runtime", guard, engine.LevelFail, "early")
}

func TestDockerGuardFamilies(t *testing.T) {
	for _, ipt := range []string{"iptables", "ip6tables"} {
		s := newSim(t)
		e := applied(t, s, "auto")
		s.Fail(ipt)
		f := verifyDockerGuard(t.Context(), e)
		if (ipt == "ip6tables" && f.Level != engine.LevelWarn) || (ipt == "iptables" && f.Level != engine.LevelFail) ||
			!strings.Contains(f.Detail, ipt) || strings.Contains(f.Detail, "restart docker.service") {
			t.Errorf("unreadable %s filter: %+v", ipt, f)
		}
		if ipt == "ip6tables" {
			s.units["failed:"+dockerGuardEarly] = true
			doctorRow(t, verifyDocker(t.Context(), e), "runtime", "docker-inbound-guard", engine.LevelFail, "early")
			delete(s.units, "failed:"+dockerGuardEarly)
			s.AddFile("/proc/sys/net/ipv6/conf/all/disable_ipv6", "1\n", 0644)
			s.AddFile("/proc/net/if_inet6", "20010db8000000000000000000000001 02 40 00 80 eth0\n", 0444)
			doctorRow(t, verifyDocker(t.Context(), e), "runtime", "docker-inbound-guard", engine.LevelWarn, "IPv6 unguarded")
			s.AddFile("/proc/net/if_inet6", "", 0444)
			doctorRow(t, verifyDocker(t.Context(), e), "runtime", "docker-inbound-guard", engine.LevelOK, "IPv6", "disabled")
			delete(s.Files, "/proc/sys/net/ipv6/conf/all/disable_ipv6")
			s.AddFile("/sys/module/ipv6/parameters/disable", "1\n", 0444)
			doctorRow(t, verifyDocker(t.Context(), e), "runtime", "docker-inbound-guard", engine.LevelOK, "IPv6", "disabled")
			delete(s.Files, "/sys/module/ipv6/parameters/disable")
		}
		s.On(ipt, system.Result{ExitCode: 4, Stderr: "Another app is currently holding the xtables lock."})
		if f := verifyDockerGuard(t.Context(), e); f.Level != engine.LevelFail || strings.Contains(f.Detail, "restart") {
			t.Errorf("lock failure misdiagnosed: %+v", f)
		}
		s.OK(ipt, "-P FORWARD ACCEPT")
		s.AddFile(dockerDaemon, `{"`+ipt+`": false}`, 0644)
		doctorRow(t, verifyDocker(t.Context(), e), "runtime", "docker-inbound-guard", engine.LevelOK, ipt, "false", "unguarded")
	}
	s := newSim(t)
	e := applied(t, s, "auto")
	s.AddFile(dockerDaemon, `{"firewall-backend":"nftables"}`, 0644)
	s.Fail("iptables")
	f := verifyDockerGuard(t.Context(), e)
	if f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "nftables") || !strings.Contains(f.Detail, "does not apply") ||
		!strings.Contains(f.Detail, "sudoedit "+dockerDaemon) || strings.Contains(f.Detail, "restart docker.service") {
		t.Errorf("native backend: %+v", f)
	}
	s.AddFile(dockerDaemon, `{"iptables":false,`, 0644)
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "runtime", "docker-daemon-json", engine.LevelWarn, "not valid JSON")
	if f := verifyDockerGuard(t.Context(), e); strings.Contains(f.Detail, "restart docker.service") {
		t.Errorf("malformed daemon.json: %+v", f)
	}
	delete(s.Files, dockerDaemon)
	delete(s.units, "docker.service")
	s.OK("iptables -w 10 -S FORWARD", "-P FORWARD ACCEPT")
	if f := verifyDockerGuard(t.Context(), e); f.Level != engine.LevelFail || strings.Contains(f.Detail, "restart docker.service") {
		t.Errorf("no system Docker service: %+v", f)
	}
}

func TestDockerGuardNativeRules(t *testing.T) {
	for _, ipt := range []string{"iptables", "ip6tables"} {
		for _, chain := range []string{"INPUT", "FORWARD", "DOCKER-USER", "KEELBOX-DOCKER"} {
			s := newSim(t)
			e := applied(t, s, "auto")
			// iptables-nft rejects the whole table or the affected chain.
			s.OnFunc(ipt+" -w 10 -S", func(c system.Cmd) (system.Result, error) {
				if len(c.Args) == 3 || c.Args[3] == chain {
					r := system.Result{ExitCode: 1, Stderr: "table 'filter' is incompatible, use 'nft' tool."}
					return r, &system.ExitError{Cmd: c, Result: r}
				}
				return s.run(c)
			})
			f := verifyDockerGuard(t.Context(), e)
			if chain == "INPUT" {
				if f.Level != engine.LevelOK || !strings.Contains(f.Detail, "IPv4 and IPv6") {
					t.Errorf("%s INPUT affected doctor: %+v", ipt, f)
				}
			} else if f.Level != engine.LevelFail || !strings.Contains(f.Detail, "sudo "+ipt+" -w 10 -S "+chain) {
				t.Errorf("%s %s misdiagnosed: %+v", ipt, chain, f)
			}
			// The service needs just KEELBOX-DOCKER to spot a missing bridge.
			s.Fail("docker -H " + inventory.DockerSocket + " network ls")
			s.AddFile(dockerBridges, "enp9\n", 0600)
			if ipt == "ip6tables" {
				s.OK("iptables -w 10 -S KEELBOX-DOCKER", simDockerGuard+"-A KEELBOX-DOCKER -o enp9 -m conntrack --ctstate NEW -j DROP\n")
			}
			st, err := dockerGuardServiceStep().Check(t.Context(), e)
			if chain == "KEELBOX-DOCKER" {
				if err == nil {
					t.Errorf("%s: service ignored an incompatible guard", ipt)
				}
			} else if err != nil || st.OK || !strings.Contains(st.Detail, ipt+" bridge enp9") {
				t.Errorf("%s %s hid a missing bridge: %+v, %v", ipt, chain, st, err)
			}
		}
	}
}

func TestDockerGuardServiceMissingChain(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	s.Fail("docker -H " + inventory.DockerSocket + " network ls")
	s.AddFile(dockerBridges, "enp9\n", 0600)
	s.OK("iptables -w 10 -S KEELBOX-DOCKER", simDockerGuard+"-A KEELBOX-DOCKER -o enp9 -m conntrack --ctstate NEW -j DROP\n")
	s.Fail("ip6tables -w 10 -S KEELBOX-DOCKER")
	check := dockerGuardServiceStep().Check
	if st, err := check(t.Context(), e); err != nil || st.OK || !strings.Contains(st.Detail, "ip6tables") {
		t.Errorf("missing guard: %+v, %v", st, err)
	}
	const probe = "ip6tables -w 10 -S FORWARD"
	s.Fail(probe)
	if st, err := check(t.Context(), e); err != nil || !st.OK {
		t.Errorf("unavailable IPv6: %+v, %v", st, err)
	}
	for _, r := range []system.Result{{ExitCode: 4}, {ExitCode: 1, Stderr: "table 'filter' is incompatible"}} {
		s.On(probe, r)
		if _, err := check(t.Context(), e); err == nil || !strings.Contains(err.Error(), probe) {
			t.Errorf("misdiagnosed %v: %v", r, err)
		}
	}
}

func TestDockerGuardNewBridge(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	ctx := t.Context()
	const network = "docker -H " + inventory.DockerSocket + " network "
	s.OK(network+"ls", "abc\n")
	s.OK(network+"inspect", "enp9\n")
	s.Calls = nil
	doctorRow(t, engine.Doctor(ctx, e, All()), "runtime", "docker-inbound-guard", engine.LevelFail, "enp9", "sudo systemctl restart "+dockerGuardName)
	if n := strings.Count(strings.Join(s.Commands(), "\n"), network+"ls"); n != 1 {
		t.Errorf("doctor listed networks %d times", n)
	}
	if detail, pending := stepPending(t, ctx, e, "docker-guard-service"); !pending || !strings.Contains(detail, "enp9") || s.Ran("systemctl restart") {
		t.Errorf("expected a read-only plan to guard enp9, got %q", detail)
	}
	s.OnFunc("systemctl restart "+dockerGuardName, func(c system.Cmd) (system.Result, error) {
		for _, ipt := range []string{"iptables", "ip6tables"} {
			s.OK(ipt+" -w 10 -S KEELBOX-DOCKER", strings.Replace(simDockerGuard, "-o docker+", "-o enp9 -m conntrack --ctstate NEW -j DROP\n-A KEELBOX-DOCKER -o docker+", 1))
		}
		return s.run(c)
	})
	if _, err := engine.Apply(ctx, e, All()); err != nil || !s.Ran("systemctl restart "+dockerGuardName) || s.Ran("systemctl restart docker.service") {
		t.Errorf("expected guard restart alone: %v", err)
	}
	s.Calls = nil
	if again, err := engine.Apply(ctx, e, All()); err != nil || len(again.Changes) != 0 || s.Ran("systemctl restart "+dockerGuardName) {
		t.Errorf("second apply: %v %v", again.Changes, err)
	}
	doctorRow(t, engine.Doctor(ctx, e, All()), "runtime", "docker-inbound-guard", engine.LevelOK)
}

func TestDoctorDockerGuardAfterOptOut(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	e.Cfg = testConfig(t, "runtime: {docker: false}\n")
	if _, err := engine.Apply(t.Context(), e, All()); err != nil || !s.units[dockerGuardName] || !s.has(dockerGuardScript) {
		t.Fatalf("existing guard should stay: %v", err)
	}
	s.OK("iptables -w 10 -S FORWARD", "-P FORWARD ACCEPT")
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "runtime", "docker-inbound-guard", engine.LevelFail, "FORWARD")
	delete(s.units, "docker.service")
	s.OK("systemctl show -p LoadState --value docker.service", "loaded\n")
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "runtime", "docker-inbound-guard", engine.LevelFail, "status docker.service")
	s.OK("systemctl show -p LoadState --value docker.service", "not-found\n")
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "runtime", "docker-inbound-guard", engine.LevelWarn,
		"sudo systemctl disable --now "+dockerGuardName+" "+dockerGuardEarly+" && sudo "+dockerGuardScript+" remove && sudo rm -f "+dockerGuardScript)
	s.AddFile(dockerGuardScript, "0.7.0 guard without a remove command", 0755)
	doctorRow(t, engine.Doctor(t.Context(), e, All()), "runtime", "docker-inbound-guard", engine.LevelWarn,
		"keelbox apply testbox", "sudo "+dockerGuardScript+" remove")
	s.Fail("systemctl is-enabled --quiet " + dockerGuardName)
	for _, f := range (Runtime{}).Verify(t.Context(), e) {
		if f.Check == "docker-inbound-guard" {
			t.Errorf("disabled guard checked: %+v", f)
		}
	}
}

func TestDockerGuardOptOutDoesNotWakeDocker(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, "runtime: {docker: false}\n"))
	s.AddFile(dockerGuardScript, "old guard", 0755)
	s.units["enabled:"+dockerGuardName] = true
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	if s.content(dockerGuardScript) != dockerGuardScriptText(e.Cfg) || s.Ran("systemctl restart "+dockerGuardName) {
		t.Error("upgrade should leave the late guard for Docker's next start")
	}
}

func TestDockerGuardUpgradeAfterOptOut(t *testing.T) {
	for _, have := range []string{"neither", "enabled", "script", "both"} {
		s := newSim(t)
		e := simEnv(t, s, testConfig(t, "runtime: {docker: false}\n"))
		s.units["docker.service"] = true
		if have == "enabled" || have == "both" {
			s.units["enabled:"+dockerGuardName] = true
		}
		if have == "script" || have == "both" {
			s.AddFile(dockerGuardScript, "old guard", 0755)
		}
		if _, err := engine.Apply(t.Context(), e, All()); err != nil {
			t.Fatal(err)
		}
		if s.pkgs["docker-ce"] != "" || s.has(dockerDaemon) || s.Ran("systemctl restart docker.service") {
			t.Error("opt-out changed Docker")
		}
		if have == "neither" || have == "script" {
			if s.has(dockerGuardUnit) || s.has(unitDir+dockerGuardEarly) || s.units["enabled:"+dockerGuardName] || s.units["enabled:"+dockerGuardEarly] ||
				s.Ran("systemctl restart "+dockerGuardName) || s.has(dockerGuardScript) != (have == "script") {
				t.Errorf("%s: brought back a guard the owner had switched off", have)
			}
			continue
		}
		if s.content(dockerGuardScript) != dockerGuardScriptText(e.Cfg) || s.content(dockerGuardUnit) != dockerGuardUnitText ||
			!s.units["enabled:"+dockerGuardEarly] || !s.Ran("systemctl restart "+dockerGuardName) {
			t.Errorf("%s: old guard not upgraded", have)
		}
		s.Calls = nil
		if again, err := engine.Apply(t.Context(), e, All()); err != nil || len(again.Changes) != 0 || s.Ran("systemctl restart "+dockerGuardName) {
			t.Errorf("%s: second apply: %v %v", have, again.Changes, err)
		}
	}
}

// On adoption daemon.json can restart an already running Docker. The
// early pass then needs the owner's custom names on that first restart.
func TestDockerGuardBeforeAdoptionRestart(t *testing.T) {
	s := homeServer(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	var discover, enabled bool
	for _, cmd := range s.Commands() {
		switch cmd {
		case "systemctl restart " + dockerGuardName, "systemctl start " + dockerGuardName:
			discover = true
		case "systemctl enable " + dockerGuardEarly:
			enabled = true
		case "systemctl restart docker.service":
			if !discover || !enabled {
				t.Errorf("before restart: discovered=%t, enabled=%t", discover, enabled)
			}
			return
		}
	}
	t.Fatal("expected a restart for daemon.json")
}

func TestDoctorForwardAccept(t *testing.T) {
	for _, ipt := range []string{"iptables", "ip6tables"} {
		for _, tc := range []struct {
			rule  string
			level engine.Level
		}{
			{"-j ACCEPT", engine.LevelFail},
			{`-m comment --comment "router rule" -j ACCEPT`, engine.LevelFail},
			{"-i wg0 -j ACCEPT", engine.LevelWarn},
			{"-m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT", engine.LevelOK},
			{"-i wg0 -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT", engine.LevelOK},
			{"-m state --state RELATED,ESTABLISHED -j ACCEPT", engine.LevelOK},
			{"-m state --state ESTABLISHED,RELATED -j ACCEPT", engine.LevelOK},
			{"-m state --state ESTABLISHED,RELATED,NEW -j ACCEPT", engine.LevelWarn},
			{"-m conntrack ! --ctstate RELATED,ESTABLISHED -j ACCEPT", engine.LevelWarn},
			{`-i wg0 -m comment --comment "allow -m state --state ESTABLISHED,RELATED here" -j ACCEPT`, engine.LevelWarn},
			{"-j ts-forward", engine.LevelOK},
			{"-j owner-log", engine.LevelOK},
			{`-m comment --comment "old -j ACCEPT" -j LOG`, engine.LevelOK},
		} {
			s := newSim(t)
			e := applied(t, s, "auto")
			rule := "-A FORWARD " + tc.rule
			s.OK(ipt+" -w 10 -S FORWARD", "-P FORWARD ACCEPT\n"+rule+"\n-A FORWARD -j DOCKER-USER\n-A FORWARD -j ACCEPT\n")
			s.OK(ipt+" -w 10 -S owner-log", "-A owner-log -j RETURN")
			var want []string
			if tc.level != engine.LevelOK {
				want = []string{ipt, rule, "after DOCKER-USER", "sudo systemctl restart docker.service"}
			}
			doctorRow(t, verifyDocker(t.Context(), e), "runtime", "docker-inbound-guard", tc.level, want...)
		}
	}
	s := newSim(t)
	e := applied(t, s, "auto")
	s.OK("iptables -w 10 -S FORWARD", "-A FORWARD -i wg0 -j ACCEPT\n"+simForward)
	s.OK("ip6tables -w 10 -S FORWARD", "-A FORWARD -j ACCEPT\n"+simForward)
	doctorRow(t, verifyDocker(t.Context(), e), "runtime", "docker-inbound-guard", engine.LevelFail, "ip6tables")
}
