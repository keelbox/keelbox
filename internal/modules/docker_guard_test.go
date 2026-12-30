package modules

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
)

func TestDockerGuardUpgrade(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	s.AddFile(dockerGuardScript, "old guard", 0755)
	s.Calls = nil
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	script := s.content(dockerGuardScript)
	if !s.Ran("systemctl restart "+dockerGuardName) || !strings.Contains(script, "--ctstate DNAT") ||
		strings.Contains(script, "$ipt -F") || strings.Contains(script, "-A KEELBOX-DOCKER -m conntrack --ctstate NEW -j DROP") {
		t.Errorf("Expected an immediate upgrade without a live flush or blanket drop:\n%s", script)
	}
}

func TestDockerGuardScript(t *testing.T) {
	script := dockerGuardScriptText(testConfig(t, "host: {firewall: {allow: [{port: 8001, from: 192.168.1.0/24}, {port: 8002, from: 'fd00::/8'}]}}\n"))
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("docker", `
case "$*" in
  *"network ls"*driver=bridge*) [ "$FAIL" != ls ] || exit 1; echo abc; echo def ;;
  *"network inspect"*com.docker.network.bridge.name*"abc def"*)
    [ "$FAIL" != inspect ] || exit 1
    printf '%s\n' 'kb1_2.3-4' 'abcdefghijklmno' 'bad bridge' 'bad+' 'bad;rule' 'abcdefghijklmnop' ;;
  *) exit 2 ;;
esac`)
	for _, ipt := range []string{"iptables", "ip6tables"} {
		write(ipt, `
case "$*" in
  "-n -L DOCKER-USER") exit 0 ;;
  "-C DOCKER-USER -j KEELBOX-DOCKER") [ "$FAIL" = inspect ] ;;
  *) exit 2 ;;
esac`)
		write(ipt+"-restore", `
[ "$1" = --noflush ] || exit 2
while IFS= read -r line; do printf '%s\n' "$line"; done > "$0.$FAIL"`)
	}
	for _, fail := range []string{"no", "ls", "inspect"} {
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Env = []string{"PATH=" + dir, "FAIL=" + fail}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Docker failure=%s: %v\n%s", fail, err, out)
		}
		for _, ipt := range []string{"iptables", "ip6tables"} {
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
			if fail == "no" {
				want += `-A KEELBOX-DOCKER -o kb1_2.3-4 -m conntrack --ctstate NEW -j DROP
-A KEELBOX-DOCKER -o abcdefghijklmno -m conntrack --ctstate NEW -j DROP
`
			}
			want += "-A KEELBOX-DOCKER -m conntrack --ctstate NEW -m conntrack --ctstate DNAT -j DROP\n"
			if fail != "inspect" { // -C found an existing jump on the rebuild.
				want += "-I DOCKER-USER 1 -j KEELBOX-DOCKER\n"
			}
			want += "COMMIT\n"
			if got := strings.ReplaceAll(string(data), "\n\n", "\n"); got != want {
				t.Errorf("%s, Docker failure=%s:\n%s\nwant:\n%s", ipt, fail, got, want)
			}
		}
	}
}
