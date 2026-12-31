package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/manifest"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/ui"
)

func TestNetworkEdits(t *testing.T) {
	isolate(t)
	path := register(t, config.StarterFor("work", "ssh"))
	edit := func(args ...string) *config.Config {
		t.Helper()
		o, _, err := parse("network", args, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		before, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		next := *before
		if err := changeNetwork(&next, o); err != nil {
			t.Fatal(err)
		}
		if err := saveNetwork(path, before, &next); err != nil {
			t.Fatal(err)
		}
		c, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	edit("--internet-only")
	edit("--allow", "192.168.1.2:443", "--why", "Git: internal #1")
	edit("--allow", "[fd00::1]:80")
	edit("--allow", "10.4.0.0/24")
	cfg := edit("--allow", "[fd00:0::1]:80", "--why", "New reason")
	a := cfg.Host.Firewall.OutboundAllow
	if cfg.Host.Firewall.Outbound != config.InternetOnly || len(a) != 3 || a[1].Why != "New reason" || a[0].Why != "Git: internal #1" {
		t.Fatalf("edit: %+v", a)
	}
	edit("--remove", "[fd00::1]:80")
	cfg = edit("--open")
	if cfg.Host.Firewall.Outbound != config.OutboundOpen || len(cfg.Host.Firewall.OutboundAllow) != 2 {
		t.Fatal(cfg.Host.Firewall)
	}
	data, _ := os.ReadFile(path)
	if !bytes.Contains(data, []byte("# UFW keeps")) {
		t.Fatal("lost the other comments")
	}
	for _, args := range [][]string{{"--allow", "::/0"}, {"--remove", "invalid"}, {"--allow", "10.1.1.1:0"}, {"--allow", "foo"}, {"--open", "--internet-only"}, {"--why", "alone"}, {"--allow", "10.1.1.1", "--why", "bad\ntext"}} {
		if code, _, _ := run(append([]string{"network", "work"}, args...)...); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
		if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
			t.Errorf("%v changed file", args)
		}
	}
	edit("--remove", "192.168.1.2:443")
	edit("--remove", "10.4.0.0/24")
	data, _ = os.ReadFile(path)
	checkOldFirewall(t, data)
	for _, comment := range []string{"# UFW keeps", "after an admin apply over Tailscale", "# link_local_accounts:"} {
		if !bytes.Contains(data, []byte(comment)) {
			t.Errorf("lost an unrelated firewall comment containing %q", comment)
		}
	}
}

// The older decoder rejects even an explicit default or empty list.
func checkOldFirewall(t *testing.T, data []byte) {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	_, host := yamlPair(doc.Content[0], "host")
	_, firewall := yamlPair(host, "firewall")
	for _, key := range []string{"outbound", "outbound_allow"} {
		if k, _ := yamlPair(firewall, key); k != nil {
			t.Errorf("older keelbox would reject host.firewall.%s", key)
		}
	}
}

func TestRollbackNetworkSettings(t *testing.T) {
	isolate(t)
	const check = modules.PreviousBinary + " " + modules.HasCommand + " network"
	const exceptions = "    outbound_allow: [{to: 10.0.0.5, why: PRIVATE}, {to: 'fd00::2', port: 53, why: dns}]\n"
	for _, tc := range []struct {
		name, settings string
		want           []string
	}{
		{"limited", "    outbound: internet-only\n", []string{"host.firewall.outbound", "keelbox network acme --open"}},
		{"both", "    outbound: internet-only\n" + exceptions, []string{"host.firewall.outbound", "host.firewall.outbound_allow", "keelbox network acme --open", "keelbox network acme --remove 10.0.0.5", "keelbox network acme --remove '[fd00::2]:53'"}},
		{"inactive exceptions", exceptions, []string{"host.firewall.outbound_allow", "keelbox network acme --remove 10.0.0.5", "keelbox network acme --remove '[fd00::2]:53'"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stderrAs(t, ui.Style{Live: true, Width: 60})
			x := system.NewFake()
			lastApplied(t, x, laptopA)
			x.Files[modules.ConfigPath].Data = append(x.Files[modules.ConfigPath].Data, "host:\n  firewall:\n"+tc.settings...)
			recorded(t, x, laptopA, laptopB)
			record := x.Files[KeysRecord]
			x.Fail(check)
			cfg, err := config.Parse(x.Files[modules.ConfigPath].Data, modules.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			// The applied mode decides compatibility even if the laptop differs.
			cfg.Host.Firewall.Outbound = config.OutboundOpen
			var out bytes.Buffer
			for _, removeKeys := range []bool{false, true} {
				out.Reset()
				if _, ok := rollbackConfig(t.Context(), x, cfg, removeKeys, &out); ok || x.Files[KeysRecord] != record || x.Files[RollbackConfig] != nil || !x.Ran(check) {
					t.Fatalf("rollback proceeded before checking compatibility: %s", out.String())
				}
				got := out.String()
				for _, want := range tc.want {
					if strings.HasPrefix(want, "keelbox network ") {
						want += "\n"
					}
					if !strings.Contains(got, want) {
						t.Errorf("missing %q in %s", want, got)
					}
				}
				if strings.Contains(got, "PRIVATE") || strings.Contains(got, "keelbox apply") || !strings.HasSuffix(got, "keelbox rollback acme\n") {
					t.Errorf("rollback message: %s", got)
				}
			}
			x.OK(check, "")
			if _, ok := rollbackConfig(t.Context(), x, cfg, false, &out); !ok {
				t.Fatalf("compatible rollback refused: %s", out.String())
			}
		})
	}
}

func TestRollbackAgents(t *testing.T) {
	isolate(t)
	const check = modules.PreviousBinary + " " + modules.HasCommand + " network"
	for _, tc := range []struct{ agents, edit string }{
		{"codex, antigravity", "agents: [codex]"},
		{"opencode", "agents: []"},
		{"opencode, claude-code, antigravity, codex", "agents: [claude-code, codex]"},
	} {
		t.Run(tc.agents, func(t *testing.T) {
			x := system.NewFake()
			lastApplied(t, x, laptopA)
			recorded(t, x, laptopA, laptopB)
			record := x.Files[KeysRecord]
			x.Files[modules.ConfigPath].Data = append(x.Files[modules.ConfigPath].Data, "agents: ["+tc.agents+"]\n"...)
			cfg := &config.Config{Box: "acme", Agents: []string{config.AgentCodex}}
			x.Fail(check)
			var out bytes.Buffer
			for _, remove := range []bool{false, true} {
				out.Reset()
				if _, ok := rollbackConfig(t.Context(), x, cfg, remove, &out); ok || x.Files[KeysRecord] != record || x.Files[RollbackConfig] != nil {
					t.Fatalf("changed keys before checking agents: %s", out.String())
				}
				got := out.String()
				if !strings.Contains(got, tc.edit) || !strings.Contains(got, "keelbox apply acme") || !strings.HasSuffix(got, "keelbox rollback acme\n") || strings.Contains(got, "--open") {
					t.Errorf("missing edit or retry: %s", got)
				}
				for _, id := range []string{config.AgentAntigravity, config.AgentOpenCode} {
					if strings.Contains(got, id) != strings.Contains(tc.agents, id) {
						t.Errorf("wrong incompatible agents: %s", got)
					}
				}
			}
			x.OK(check, "")
			if _, ok := rollbackConfig(t.Context(), x, cfg, false, &out); !ok {
				t.Fatalf("compatible rollback refused: %s", out.String())
			}
		})
	}
}

func TestRollbackNetworkUsesAppliedKeys(t *testing.T) {
	isolate(t)
	x := system.NewFake()
	lastApplied(t, x, laptopA)
	cfg := &config.Config{Box: "acme", Agents: []string{config.AgentOpenCode}}
	cfg.Host.Firewall.Outbound = config.InternetOnly
	const check = modules.PreviousBinary + " " + modules.HasCommand + " network"
	x.Fail(check)
	var out bytes.Buffer
	if _, ok := rollbackConfig(t.Context(), x, cfg, false, &out); !ok || x.Ran(check) {
		t.Fatalf("an unapplied edit prevented rollback: %s", out.String())
	}
	x.Files[modules.ConfigPath].Data = append(x.Files[modules.ConfigPath].Data, "host: {firewall: {outbound: open, outbound_allow: []}}\n"...)
	if _, ok := rollbackConfig(t.Context(), x, cfg, false, &out); ok || !strings.Contains(out.String(), "keelbox network acme --open") {
		t.Fatalf("explicit defaults reached the older binary: %s", out.String())
	}
}

func TestNetworkReport(t *testing.T) {
	isolate(t)
	path := register(t, config.StarterFor("work", "ssh"))
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	x := system.NewFake()
	cfg.Host.Firewall.Outbound = config.InternetOnly
	cfg.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.0.0.1", Why: "office"}}
	data, _ := cfg.Marshal()
	x.AddFile(modules.ConfigPath, string(data), 0600)
	x.OK("nft list", `table inet keelbox_agent {
	chain outbound {
		ip daddr 10.0.0.1 counter return comment "host.firewall.outbound_allow"
	}
	chain output {
		type filter hook output priority filter; policy accept;
		meta skuid != 0 counter jump outbound
	}
}`)
	x.AddFile("/etc/passwd", "agent:x:1001:1001::/home/agent:/bin/bash\n", 0644)
	x.OK("journalctl", "1790000010.121 box kernel: kb-refused IN= OUT=eth0 DST=fd00::1 PROTO=TCP DPT=443 UID=1001\n")
	var out bytes.Buffer
	if code := networkHere(t.Context(), &engine.Env{Cfg: cfg, X: x}, options{json: true}, &out, &out); code != 0 {
		t.Fatal(out.String())
	}
	if _, err := x.ReadFile(logbook.Path); !os.IsNotExist(err) {
		t.Fatal("read-only network command wrote to the logbook")
	}
	var r networkReport
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Outbound != config.InternetOnly || len(r.Allow) != 1 || len(r.Refused) != 1 || r.Refused[0].Account != "agent" || r.Refused[0].Allow != "keelbox network work --allow '[fd00::1]:443'" {
		t.Fatalf("report: %s", out.String())
	}
}

func TestNetworkLocalEdit(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("tests the handover to sudo")
	}
	isolate(t)
	path := register(t, config.StarterFor("work", "ssh"))
	old := sudoRun
	t.Cleanup(func() { sudoRun = old })
	var sent string
	sudoRun = func(_ context.Context, args []string, out, _ io.Writer) int {
		sent = strings.Join(args, " ")
		_, _ = io.WriteString(out, "Connection note.\n")
		r := networkReport{Box: "work", networkSettings: networkSettings{Outbound: config.OutboundOpen}}
		if strings.Contains(sent, "--allow") {
			r.Allow = []config.OutboundAllow{{To: "10.1.2.3", Port: new(config.Port(443)), Why: "Local git"}}
		}
		if err := json.NewEncoder(out).Encode(r); err != nil {
			t.Fatal(err)
		}
		return 0
	}
	code, out, errs := run("network", "work", "--local", "--allow", "10.1.2.3:443", "--why", "Local git", "--json")
	if code != 0 || !json.Valid([]byte(out)) || !strings.Contains(errs, "Connection note.") || !strings.Contains(sent, "network "+path) || !strings.Contains(sent, "--allow=10.1.2.3:443") || strings.Contains(sent, "--open") || strings.Contains(sent, "Local git") {
		t.Fatalf("exit %d, sent %s, out %s, err %s", code, sent, out, errs)
	}
	cfg, err := config.Load(path)
	if err != nil || cfg.Target.Provider != config.ProviderSSH || len(cfg.Host.Firewall.OutboundAllow) != 1 || cfg.Host.Firewall.OutboundAllow[0].Why != "Local git" {
		t.Fatalf("local config: %v %v", cfg, err)
	}
	if code, _, errs := run("network", "work", "--local", "--remove", "10.1.2.3:443"); code != 0 {
		t.Fatal(code, errs)
	}
	// Repeating --open must also remove explicit defaults from an older edit.
	const defaults = "version: 1\nbox: work\nusers:\n  admin:\n    ssh_authorized_keys: [" + laptopA + "]\nhost: {firewall: {outbound: open, outbound_allow: []}}\n"
	if err := os.WriteFile(path, []byte(defaults), 0600); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := run("network", "work", "--local", "--open"); code != 0 {
		t.Fatal(code, errs)
	}
	data, _ := os.ReadFile(path)
	checkOldFirewall(t, data)
}

func TestNetworkOnBoxEdit(t *testing.T) {
	isolate(t)
	cfg, err := config.Load(register(t, config.StarterFor("work", "local")))
	if err != nil {
		t.Fatal(err)
	}
	x := system.NewFake()
	x.AddUser(cfg.Users.Agent.Name, 1001)
	cfg.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.1.1.2", Why: "PRIVATE"}}
	data, _ := cfg.Marshal()
	x.AddFile(modules.ConfigPath, string(data), 0600)
	ctx := t.Context()
	m, err := manifest.ForChannel(cfg.Channel)
	if err != nil {
		t.Fatal(err)
	}
	e := &engine.Env{Cfg: cfg, X: x, M: m}
	for _, result := range []string{"ok", "failed"} {
		if err := logbook.Append(x, logbook.Record{Time: time.Now(), Box: cfg.Box, Release: m.Release, Result: result}); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Host.Hostname = "pending"
	cfg.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.1.1.3", Why: "pending"}}
	cfg.Host.Firewall.Outbound = config.InternetOnly
	var out bytes.Buffer
	check := modules.BinaryPath + " " + modules.HasCommand + " network"
	x.Fail(check)
	if code := networkOnBox(ctx, e, options{internetOnly: true, json: true}, &out, &out); code != networkNeedsApply || x.Ran("nft") {
		t.Fatalf("old binary: exit %d, %s", code, out.String())
	}
	x.OK(check, "")
	x.OK("ip -j address show", `[{"ifname":"eth0","addr_info":[{"local":"10.1.1.1","prefixlen":24}]}]`)
	x.OK("ip -j -4 route show", "[]")
	x.OK("ip -j -6 route show", "[]")
	x.OK("systemctl", "")
	x.OK("docker -H "+inventory.DockerSocket+" network ls", "abc\n")
	x.OK("docker -H "+inventory.DockerSocket+" network inspect", "lxdbr7\n")
	x.OK("sshd -T", "port 22\n")
	x.OK("systemctl show", "ActiveState=active\nListen=22 (Stream)\n")
	x.OK("nft", "")
	x.OnFunc("nft list", func(system.Cmd) (system.Result, error) {
		b, err := x.ReadFile("/etc/keelbox/agent-net.nft")
		return system.Result{Stdout: string(b)}, err
	})
	x.OK("journalctl", "")
	var warnings bytes.Buffer
	x.AddUser("_apt", 42)
	x.Fail("(as _apt) /usr/bin/getent")
	if code := networkOnBox(ctx, e, options{internetOnly: true, json: true}, &out, &warnings); code != 1 || !strings.Contains(warnings.String(), "DNS") || strings.Contains(warnings.String(), "keelbox apply work") || !strings.HasSuffix(warnings.String(), "keelbox network work --internet-only\n") || x.Ran("nft -f") {
		t.Errorf("unfinished baseline: exit %d, %s", code, warnings.String())
	}
	out.Reset()
	warnings.Reset()
	// Completed failures on both sides keep the edit and warn on stderr.
	x.On("(as _apt) /usr/bin/getent", system.Result{ExitCode: 2})
	if code := networkOnBox(ctx, e, options{internetOnly: true, json: true}, &out, &warnings); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out.String(), warnings.String())
	}
	if !strings.Contains(warnings.String(), "DNS failed before and after") || !strings.Contains(warnings.String(), "keelbox doctor work") {
		t.Errorf("missing DNS warning on stderr: %s", warnings.String())
	}
	recs, err := logbook.Read(x)
	if err != nil || len(recs) != 4 || recs[2].Kind != "network" || recs[2].Result != "failed" || recs[3].Kind != "network" || recs[3].Result != "ok" || recs[3].Release != m.Release || len(recs[3].Changes) == 0 {
		t.Fatalf("network records: %+v %v", recs, err)
	}
	if data, _ := x.ReadFile(logbook.Path); bytes.Contains(data, []byte("PRIVATE")) {
		t.Error("logged an exception reason")
	}
	findings := (modules.Logbook{}).Verify(ctx, e)
	last := findings[len(findings)-1]
	if last.Check != "last-apply" || last.Level != engine.LevelFail || !strings.Contains(last.Detail, "keelbox apply work") {
		t.Errorf("network edit hid the failed apply: %+v", last)
	}
	var r networkReport
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Previous == nil || r.Previous.Outbound != config.OutboundOpen || r.Outbound != config.InternetOnly || !x.Ran("nft -f") {
		t.Fatal(out.String())
	}
	got, _ := x.ReadFile(modules.ConfigPath)
	if bytes.Contains(got, []byte("pending")) || !bytes.Contains(got, []byte("outbound: internet-only")) {
		t.Fatal("applied unrelated edits or lost the network change")
	}
	if rules, _ := x.ReadFile("/etc/keelbox/agent-net.nft"); !bytes.Contains(rules, []byte(`iifname "lxdbr7" counter goto outbound`)) {
		t.Fatal("network edit missed a custom system Docker bridge")
	}
	// The box still has the applied limit but the live table is gone.
	// Repair it without importing stale exceptions from this computer.
	delete(x.Files, "/etc/keelbox/agent-net.nft")
	e.Cfg = cfg
	out.Reset()
	if code := networkOnBox(ctx, e, options{internetOnly: true, json: true}, &out, &warnings); code != 0 {
		t.Fatalf("repair: exit %d: %s", code, warnings.String())
	}
	var repaired networkReport
	if err := json.Unmarshal(out.Bytes(), &repaired); err != nil || repaired.Drift || repaired.Outbound != config.InternetOnly || len(repaired.Allow) != 1 || repaired.Allow[0].Why != "PRIVATE" {
		t.Fatalf("repair: %s", out.String())
	}
	// Run both halves of the command, including the laptop's error handling.
	if os.Geteuid() != 0 {
		old, password := sudoRun, sudoNeedsPassword
		t.Cleanup(func() { sudoRun, sudoNeedsPassword = old, password })
		sudoNeedsPassword = func() bool { return false }
		x.OK("(as _apt) /usr/bin/getent ahosts archive.ubuntu.com.", "192.0.2.8")
		x.AddFile("/etc/resolv.conf", "nameserver 127.0.0.2\n", 0644)
		x.AddFile("/etc/dnsmasq.conf", "server=10.2.3.4\n", 0644)
		sudoRun = func(ctx context.Context, _ []string, out, stderr io.Writer) int {
			return networkOnBox(ctx, e, options{internetOnly: true, json: true}, out, stderr)
		}
		// Force a reload while keeping the live exceptions.
		x.OK("ip -j address show", `[{"ifname":"eth0","addr_info":[{"local":"192.0.2.1","prefixlen":24}]}]`)
		e.Cfg.Host.Firewall.OutboundAllow = nil
		e.Log = nil
		stderrAs(t, ui.Style{Live: true, Width: 72})
		code, report, msg := run("network", "work", "--local", "--internet-only", "--json")
		if code != 1 || report != "" || strings.Contains(msg, "keelbox apply") || strings.Count(msg, "DNS stopped working") != 1 || !strings.Contains(msg, "keelbox network work --allow 10.2.3.4:53") || !strings.HasSuffix(msg, "keelbox network work --internet-only\n") {
			t.Errorf("recovery: exit %d, stdout %q, stderr %s", code, report, msg)
		}
	}
	e.Cfg.Host.Firewall.Outbound = config.OutboundOpen
	e.Cfg.Host.Firewall.OutboundAllow = nil
	if code := networkOnBox(ctx, e, options{open: true, json: true}, io.Discard, &warnings); code != 0 {
		t.Fatalf("open: %s", warnings.String())
	}
	got, _ = x.ReadFile(modules.ConfigPath)
	if !bytes.Contains(got, []byte("PRIVATE")) || bytes.Contains(got, []byte("internet-only")) {
		t.Fatal("opening the network must keep the box's own exception")
	}
	remove := options{remove: "10.1.1.2", set: map[string]bool{"remove": true}, json: true}
	e.Cfg = cfg
	warnings.Reset()
	if code := networkOnBox(ctx, e, remove, io.Discard, &warnings); code != 1 || !strings.Contains(warnings.String(), "--internet-only") {
		t.Fatalf("The older limited config should stop removal. Got %s.", warnings.String())
	}
	cfg.Host.Firewall.Outbound = config.OutboundOpen
	if code := networkOnBox(ctx, e, remove, io.Discard, &warnings); code != 0 {
		t.Fatalf("remove: %s", warnings.String())
	}
	got, _ = x.ReadFile(modules.ConfigPath)
	checkOldFirewall(t, got)
	warnings.Reset()
	if code := networkOnBox(ctx, e, remove, io.Discard, &warnings); code != 1 || !strings.Contains(warnings.String(), "no exception for 10.1.1.2") {
		t.Fatalf("the box should reject the second removal: %s", warnings.String())
	}
	// Repeating --open should also clean up a copy with explicit defaults.
	x.AddFile(modules.ConfigPath, "version: 1\nbox: work\nusers:\n  admin:\n    ssh_authorized_keys: ["+laptopA+"]\nhost: {firewall: {outbound: open, outbound_allow: []}}\n", 0600)
	if code := networkOnBox(ctx, e, options{open: true, json: true}, io.Discard, &warnings); code != 0 {
		t.Fatalf("repeat open: %s", warnings.String())
	}
	got, _ = x.ReadFile(modules.ConfigPath)
	checkOldFirewall(t, got)
}

func TestAgentNetworkReadOnly(t *testing.T) {
	onBoxAs(t, "agent")
	st := snapshot.Status{Schema: 1, Written: time.Now(), Box: "devbox", Agent: "agent", Network: &snapshot.Network{Outbound: config.InternetOnly, Refused: []snapshot.Refusal{{Destination: "10.0.0.1", Port: 80, Account: "agent", Count: 2, Last: time.Now()}}}}
	b, _ := json.Marshal(st)
	if err := os.WriteFile(snapshotPath, b, 0644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run("network"); code != 0 || !strings.Contains(out, "keelbox network devbox --allow 10.0.0.1:80") {
		t.Fatal(code, out, errOut)
	}
	if code, out, _ := run("network", "--json"); code != 0 || !json.Valid([]byte(out)) {
		t.Fatal(code, out)
	}
	if code, _, errs := run("network", "devbox", "--open"); code != 2 || !strings.Contains(errs, "read-only") {
		t.Fatal(code, errs)
	}
}

func TestUpNetworkQuestion(t *testing.T) {
	for _, c := range []struct {
		input, mode string
	}{
		{"\n", config.InternetOnly}, {"1\n", config.InternetOnly}, {"2\n", config.OutboundOpen},
	} {
		var out bytes.Buffer
		w := wizard{out: &out, p: prompt.New(strings.NewReader(c.input), &out, true)}
		var a answers
		if err := w.askOutbound(&a); err != nil || a.starter.Outbound != c.mode || strings.Count(out.String(), "The internet and the local network") != 1 || !strings.Contains(out.String(), "system Docker containers on bridge networks") {
			t.Errorf("%v: %s %v %s", c, a.starter.Outbound, err, out.String())
		}
	}
}

func TestUpConfiguredOutbound(t *testing.T) {
	modes := []string{config.InternetOnly, config.OutboundOpen}
	for _, saved := range modes {
		t.Run(saved, func(t *testing.T) {
			isolate(t)
			s := config.StarterFor("work", "ssh")
			s.Outbound = saved
			register(t, s)
			for _, mode := range modes {
				r := &fakeRunner{}
				code, out := upWith(t, r, nil, "up", "work", "--outbound", mode, "--yes")
				if mode == saved {
					if code == 2 || len(r.calls) == 0 {
						t.Errorf("did not resume: exit %d, %v %s", code, r.calls, out)
					}
				} else if code != 2 || !strings.Contains(out, "keelbox network work --"+mode) || len(r.calls)+len(r.looks) != 0 {
					t.Errorf("exit %d, %v %v %s", code, r.calls, r.looks, out)
				}
			}
		})
	}
}

func TestNetworkInterrupted(t *testing.T) {
	isolate(t)
	cfg, err := config.Load(register(t, config.StarterFor("work", "local")))
	if err != nil {
		t.Fatal(err)
	}
	x := system.NewFake()
	x.AddUser("agent", 1001)
	b, _ := cfg.Marshal()
	x.AddFile(modules.ConfigPath, string(b), 0600)
	x.OK("journalctl", "")
	x.OK("ip -j address show", `[{"ifname":"eth0","addr_info":[{"local":"203.0.113.7","prefixlen":8}]}]`)
	x.OK("ip -j -4 route show", "[]")
	x.OK("ip -j -6 route show", "[]")
	x.OK("nft list", `table inet keelbox_agent {
	chain outbound {
		ip daddr 10.0.0.8 tcp dport 80 counter return comment "host.firewall.outbound_allow"
		ip daddr 10.0.0.8 udp dport 80 counter return comment "host.firewall.outbound_allow"
		ip daddr 10.0.0.0/8 counter jump refused
	}
	chain output {
		type filter hook output priority filter; policy accept;
		meta skuid != 0 counter jump outbound
	}
}`)
	var out bytes.Buffer
	e := &engine.Env{Cfg: cfg, X: x}
	if code := networkOnBox(t.Context(), e, options{}, &out, &out); code != 0 {
		t.Fatal(out.String())
	}
	for _, want := range []string{"internet-only", "10.0.0.8:80", "differs", "open", "203.0.0.0/8", "keelbox network work --internet-only"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s in %s", want, out.String())
		}
	}
	cfg.Host.Firewall.Outbound = config.InternetOnly
	b, _ = cfg.Marshal()
	x.AddFile(modules.ConfigPath, string(b), 0600)
	e.Cfg.Host.Firewall.Outbound = config.OutboundOpen
	x.Fail("nft list")
	out.Reset()
	if code := networkOnBox(t.Context(), e, options{}, &out, &out); code != 0 || !strings.Contains(out.String(), "keelbox network work --internet-only") || strings.Contains(out.String(), "keelbox apply") {
		t.Error(out.String())
	}
	out.Reset()
	if code := networkOnBox(t.Context(), e, options{json: true}, &out, &out); code != 0 || !strings.Contains(out.String(), `"outbound":"unknown"`) {
		t.Error(out.String())
	}
}

func TestAgentNetworkDrift(t *testing.T) {
	onBoxAs(t, "agent")
	if err := os.WriteFile(snapshotPath, []byte(`{"status":1,"box":"devbox","network":{"outbound":"internet-only","configured":"open","drift":true,"refresh_error":"Network refresh failed."}}`), 0644); err != nil {
		t.Fatal(err)
	}
	code, out, _ := run("network")
	if code != 0 || !strings.Contains(out, "differs") || !strings.Contains(out, "refresh failed") || !strings.Contains(out, "keelbox network devbox --internet-only") || strings.Contains(out, "keelbox apply") {
		t.Fatal(code, out)
	}
}

func TestNetworkRefreshInStatus(t *testing.T) {
	isolate(t)
	cfg, err := config.Load(register(t, config.StarterFor("work", "local")))
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.ForChannel(cfg.Channel)
	if err != nil {
		t.Fatal(err)
	}
	x := system.NewFake()
	if err := snapshot.Write(x, snapshot.Status{Box: "work", Network: &snapshot.Network{RefreshError: "Network refresh failed."}}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	e := &engine.Env{X: x, Cfg: cfg, M: m}
	if code := StatusJSON(t.Context(), e, &out); code != 0 || !strings.Contains(out.String(), "refresh_error") {
		t.Fatal("status lost the watch error", out.String())
	}
}

func TestNetworkNoMulticastException(t *testing.T) {
	var out bytes.Buffer
	networkReport{Box: "work"}.print(&out, false, []snapshot.Refusal{{Destination: "224.0.0.251", Port: 5353}, {Destination: "ff02::fb", Port: 5353}, {Destination: "255.255.255.255", Port: 67}})
	if strings.Contains(out.String(), "--allow") {
		t.Error("suggested ineffective multicast exception", out.String())
	}
}

const liveLimited = `table inet keelbox_agent {
	chain destinations {
		ip daddr 10.0.0.8 tcp dport 80 counter return comment "host.firewall.outbound_allow"
	}
	chain output {
		type filter hook output priority filter; policy accept;
		meta skuid != 0 counter jump outbound
	}
}`

func TestApplyFromOlderComputer(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		x := system.NewFake()
		lastApplied(t, x, laptopA)
		x.OK("nft list table inet keelbox_agent", liveLimited)
		data := x.Files[modules.ConfigPath].Data
		if explicit {
			data = append(data, "host: {firewall: {outbound: open}}\n"...)
		}
		c, err := config.Parse(data, "acme.yaml")
		if err != nil {
			t.Fatal(err)
		}
		// Re-read the staged YAML as the detached apply does.
		shipped, err := c.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		c, err = config.Parse(shipped, "stage.yaml")
		if err != nil {
			t.Fatal(err)
		}
		e := &engine.Env{X: x, Cfg: c, Adopt: true, AcceptImpact: true}
		var msg bytes.Buffer
		code := runLocalCommand(t.Context(), "apply", e, options{removeKeys: true}, io.Discard, &msg)
		if code != 1 || x.Files[KeysRecord] != nil || !strings.Contains(msg.String(), "keelbox network acme --internet-only") || !strings.Contains(msg.String(), "keelbox network acme --open") {
			t.Errorf("explicit %t: exit %d, %s", explicit, code, msg.String())
		}
	}
}

func TestApplyCannotReadExistingNetworkTable(t *testing.T) {
	x := system.NewFake()
	x.Fail("nft list table inet keelbox_agent")
	x.OK("nft list tables", "table inet keelbox_agent\n")
	c := &config.Config{Box: "acme"}
	c.ApplyDefaults()
	e := &engine.Env{X: x, Cfg: c}
	if err := modules.CheckOutbound(t.Context(), e); err == nil {
		t.Fatal("an unreadable table could contain an active limit")
	}
	x.OK("nft list tables", "")
	if err := modules.CheckOutbound(t.Context(), e); err != nil {
		t.Fatal("a fresh install has no table", err)
	}
}

func TestRollbackDevTools(t *testing.T) {
	for _, extra := range []string{"", "host: {firewall: {outbound: internet-only}}\n"} {
		x := system.NewFake()
		lastApplied(t, x, laptopA)
		x.Files[modules.ConfigPath].Data = append(x.Files[modules.ConfigPath].Data, "runtime: {dev_tools: false}\n"+extra...)
		cfg, err := config.Parse(x.Files[modules.ConfigPath].Data, modules.ConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Runtime.DevTools = nil
		x.Fail(modules.PreviousBinary + " " + modules.HasCommand + " network")
		var out bytes.Buffer
		if _, ok := rollbackConfig(t.Context(), x, cfg, false, &out); ok || x.Files[KeysRecord] != nil || !strings.Contains(out.String(), "runtime.dev_tools") || !strings.Contains(out.String(), "keelbox apply acme") || !strings.Contains(out.String(), "keelbox rollback acme") || (extra == "") == strings.Contains(out.String(), "--open") {
			t.Errorf("rollback: %s", out.String())
		}
	}
}

func TestNetworkExceptionFromOlderComputer(t *testing.T) {
	isolate(t)
	path := register(t, config.StarterFor("work", "ssh"))
	old := sudoRun
	t.Cleanup(func() { sudoRun = old })
	sudoRun = func(_ context.Context, args []string, out, stderr io.Writer) int {
		sent := strings.Join(args, " ")
		if strings.Contains(sent, "--open") || strings.Contains(sent, "New reason") {
			t.Errorf("sent %s", sent)
		}
		r := networkReport{Box: "work", networkSettings: networkSettings{Outbound: config.InternetOnly, Allow: []config.OutboundAllow{{To: "10.0.0.8", Why: "Existing"}}}}
		if strings.Contains(sent, "--allow") || strings.Contains(sent, "--internet-only") {
			r.Allow = append(r.Allow, config.OutboundAllow{To: "10.0.0.9", Why: "New reason"})
		}
		if err := json.NewEncoder(out).Encode(r); err != nil {
			t.Fatal(err)
		}
		return 0
	}
	code, _, msg := run("network", "work", "--local", "--allow", "10.0.0.9", "--why", "New reason", "--json")
	c, err := config.Load(path)
	if err != nil || code != 0 || c.Host.Firewall.Outbound != config.InternetOnly || len(c.Host.Firewall.OutboundAllow) != 2 || c.Host.Firewall.OutboundAllow[0].Why != "Existing" || c.Host.Firewall.OutboundAllow[1].Why != "New reason" {
		t.Fatalf("exit %d: %s %v %+v", code, msg, err, c.Host.Firewall)
	}
}

func TestMergeExceptionWithLiveLimit(t *testing.T) {
	for _, withSavedLimit := range []bool{false, true} {
		x := system.NewFake()
		lastApplied(t, x, laptopA)
		x.OK("nft list table inet keelbox_agent", liveLimited)
		raw := x.Files[modules.ConfigPath].Data
		stale, err := config.Parse(raw, "old.yaml")
		if err != nil {
			t.Fatal(err)
		}
		o, _, err := parse("network", []string{"--allow", "10.1.1.1:443", "--why", "Local git"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if err := changeNetwork(stale, o); err != nil {
			t.Fatal(err)
		}
		delete(o.set, "why")
		o.why = ""
		if args := strings.Join(remoteExtra(o), " "); args != "--allow 10.1.1.1:443" {
			t.Fatal(args)
		}
		if withSavedLimit {
			raw = append(raw, "host: {firewall: {outbound: internet-only, outbound_allow: [{to: 10.0.0.8, port: 80, why: Original}]}}\n"...)
		}
		current, err := config.Parse(raw, modules.ConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := mergeNetworkEdit(t.Context(), &engine.Env{X: x, Cfg: stale}, current, o); err != nil {
			t.Fatal(err)
		}
		f := current.Host.Firewall
		if f.Outbound != config.InternetOnly || len(f.OutboundAllow) != 2 || f.OutboundAllow[0].Target() != "10.0.0.8:80" || withSavedLimit && f.OutboundAllow[0].Why != "Original" || f.OutboundAllow[1].Why != "Local git" {
			t.Fatal(f)
		}
	}
}

func TestNetworkCloudQuestion(t *testing.T) {
	isolate(t)
	register(t, config.StarterFor("work", "hetzner"))
	old := openCloud
	t.Cleanup(func() { openCloud = old })
	openCloud = func(_ context.Context, _ *config.Config, _ options, _ *prompt.Prompter, out io.Writer) (cloud, error) {
		_, _ = io.WriteString(out, "Cloud sign-in question")
		return nil, io.EOF
	}
	code, out, msg := run("network", "work", "--internet-only")
	if code == 0 || out != "" || !strings.Contains(msg, "Cloud sign-in question") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, msg)
	}
}

func TestNetworkRemoveFromOlderComputer(t *testing.T) {
	isolate(t)
	path := register(t, config.StarterFor("work", "ssh"))
	old := sudoRun
	t.Cleanup(func() { sudoRun = old })
	var sent string
	sudoRun = func(_ context.Context, args []string, out, stderr io.Writer) int {
		sent = strings.Join(args, " ")
		_, _ = io.WriteString(out, `{"box":"work","outbound":"internet-only","outbound_allow":[{"to":"10.0.0.9","why":"Keep"}]}`)
		return 0
	}
	code, _, msg := run("network", "work", "--local", "--remove", "10.0.0.8:80")
	c, err := config.Load(path)
	if err != nil || code != 0 || !strings.Contains(sent, "--remove=10.0.0.8:80") || c.Host.Firewall.Outbound != config.InternetOnly || len(c.Host.Firewall.OutboundAllow) != 1 || c.Host.Firewall.OutboundAllow[0].Why != "Keep" {
		t.Fatalf("exit %d, sent %q: %s %v", code, sent, msg, err)
	}
}

func TestNetworkModeKeepsBoxExceptions(t *testing.T) {
	isolate(t)
	path := register(t, config.StarterFor("work", "ssh"))
	old := sudoRun
	t.Cleanup(func() { sudoRun = old })
	x := system.NewFake()
	current, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	current.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.0.0.8", Why: "Keep"}}
	sudoRun = func(ctx context.Context, args []string, out, stderr io.Writer) int {
		sent, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		o := options{open: strings.Contains(strings.Join(args, " "), "--open")}
		o.internetOnly = !o.open
		if err := mergeNetworkEdit(ctx, &engine.Env{X: x, Cfg: sent}, current, o); err != nil {
			t.Fatal(err)
		}
		r := networkReport{Box: "work", networkSettings: settingsOf(current.Host.Firewall)}
		return r.print(out, true, nil)
	}
	for _, mode := range []string{config.InternetOnly, config.OutboundOpen} {
		register(t, config.StarterFor("work", "ssh"))
		code, _, msg := run("network", "work", "--local", "--"+mode)
		c, err := config.Load(path)
		if err != nil || code != 0 {
			t.Fatalf("exit %d: %s %v", code, msg, err)
		}
		for _, cfg := range []*config.Config{current, c} {
			f := cfg.Host.Firewall
			if f.Outbound != mode || len(f.OutboundAllow) != 1 || f.OutboundAllow[0].Why != "Keep" {
				t.Errorf("mode %s: %+v", mode, f)
			}
		}
	}
}

func TestRollbackBrokenCopyRepair(t *testing.T) {
	x := system.NewFake()
	x.AddFile(modules.ConfigPath, "version: [", 0600)
	x.AddFile(removedKeysPath, "- "+laptopB+"\n", 0600)
	var msg bytes.Buffer
	if _, ok := rollbackConfig(t.Context(), x, detachConfig(t), true, &msg); ok ||
		!strings.Contains(msg.String(), "keelbox ssh acme --admin") ||
		!strings.Contains(msg.String(), "sudo mv "+modules.ConfigPath+" "+modules.ConfigPath+".bad") ||
		!strings.HasSuffix(msg.String(), "keelbox apply acme\n") {
		t.Fatalf("Expected the same repair as apply. Got %s.", msg.String())
	}
}

func TestNetworkRemoveUnknownOnOldBox(t *testing.T) {
	isolate(t)
	path := register(t, config.StarterFor("acme", "local"))
	before, _ := os.ReadFile(path)
	old := sudoRun
	t.Cleanup(func() { sudoRun = old })
	sudoRun = func(_ context.Context, args []string, out, stderr io.Writer) int {
		if !strings.Contains(strings.Join(args, " "), "--remove=10.1.2.3:443") {
			t.Fatalf("Unexpected command after exit 73. Got %v.", args)
		}
		return networkNeedsApply
	}
	code, _, msg := run("network", "acme", "--remove", "10.1.2.3:443")
	after, err := os.ReadFile(path)
	if code == 0 || err != nil || !bytes.Equal(before, after) || !strings.Contains(msg, "no exception for 10.1.2.3:443") {
		t.Fatalf("Expected a refusal without an apply. Got exit %d and %s.", code, msg)
	}
}

func TestNetworkModeReplacesStarterComment(t *testing.T) {
	isolate(t)
	path := register(t, config.StarterFor("acme", "ssh"))
	before, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	next := *before
	next.Host.Firewall.Outbound = config.InternetOnly
	next.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.1.2.3", Why: "Git"}}
	if err := saveNetwork(path, before, &next); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("# outbound: open")) || !bytes.Contains(b, []byte("except root.\n    outbound: internet-only\n    # outbound_allow:")) ||
		!bytes.Contains(b, []byte("# link_local_accounts:")) {
		t.Fatal("The active mode should replace the starter comment in place.")
	}
}

// Use the real arguments for the local child but keep the whole box in memory.
func networkChild(t *testing.T, f func(string, *config.Config, options, io.Writer, io.Writer) int) {
	t.Helper()
	old, password := sudoRun, sudoNeedsPassword
	t.Cleanup(func() { sudoRun, sudoNeedsPassword = old, password })
	sudoNeedsPassword = func() bool { return false }
	sudoRun = func(_ context.Context, args []string, out, stderr io.Writer) int {
		i := slices.Index(args, envChild+"=1") + 2
		cmd := args[i]
		t.Setenv(envChild, "1")
		o, pos, err := parse(cmd, args[i+1:], stderr)
		t.Setenv(envChild, "")
		if err != nil || len(pos) != 1 {
			t.Fatalf("Cannot parse %v. Got %v.", args, err)
		}
		c, err := config.Load(pos[0])
		if err != nil {
			t.Fatal(err)
		}
		return f(cmd, c, o, out, stderr)
	}
}

func TestNetworkOpenFallback(t *testing.T) {
	for _, state := range []string{"missing", "0.7.0"} {
		t.Run(state, func(t *testing.T) {
			isolate(t)
			old := lockPath
			lockPath = t.TempDir() + "/apply.lock"
			t.Cleanup(func() { lockPath = old })
			s := config.StarterFor("acme", "local")
			s.Keys, s.Outbound = []string{laptopA}, config.InternetOnly
			path := register(t, s)
			e, x := localFirewallEnv(t)
			if state == "0.7.0" {
				lastApplied(t, x, laptopA)
				x.Fail(modules.BinaryPath + " " + modules.HasCommand + " network")
			}
			x.OK("nft list table inet keelbox_agent", liveLimited)
			// Stop at the release guard, just after the second outbound check.
			if err := logbook.Append(x, logbook.Record{Box: "acme", Release: "2099.1.1", Result: "ok"}); err != nil {
				t.Fatal(err)
			}
			var fallback options
			networkChild(t, func(cmd string, c *config.Config, o options, out, stderr io.Writer) int {
				e.Cfg = c
				if cmd == "network" {
					if !o.open {
						t.Fatal("The follow-up report should only run after a successful apply.")
					}
					return networkOnBox(t.Context(), e, o, out, stderr)
				}
				fallback = o
				return runLocalCommand(t.Context(), cmd, e, o, out, stderr)
			})
			code, _, msg := run("network", "acme", "--open")
			if code != 1 || !strings.Contains(msg, "2099.1.1") || strings.Contains(msg, "network acme --open") {
				t.Errorf("The fallback did not reach the release check. Got exit %d and %s.", code, msg)
			}
			// Replay the same request through SSH and the detached unit.
			extra := remoteExtra(fallback)
			t.Setenv(envDetach, "1")
			remote, _, err := parse("apply", append(extra, "--local", provider.RemoteConfig), io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			remote.configFile = provider.RemoteConfig
			data, err := e.Cfg.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			x.AddFile(provider.RemoteConfig, string(data), 0600)
			x.OK("systemd-run ", "")
			id, err := startUnit(t.Context(), x, e.Cfg, "/k", remote, os.Getenv)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(envDetach, "")
			t.Setenv(envRun, id)
			args := x.Calls[len(x.Calls)-1].Args
			unit, _, err := parse("apply", args[slices.Index(args, "apply")+1:], io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(envRun, "")
			e.Cfg, err = config.Parse(x.Files[runConfig(id)].Data, runConfig(id))
			if err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			runLocalCommand(t.Context(), "apply", e, unit, &log, &log)
			if !strings.Contains(log.String(), "2099.1.1") {
				t.Errorf("The detached apply lost consent. Got %s.", log.String())
			}
			// The same config on its own never authorises a later apply.
			if code, _, msg := run("apply", path); code != 1 || !strings.Contains(msg, "network acme --open") {
				t.Errorf("Consent reached another apply. Got exit %d and %s.", code, msg)
			}
			if _, _, err := parse("apply", []string{"--network-open"}, io.Discard); err == nil {
				t.Error("An ordinary apply accepted internal consent.")
			}
			if _, err := config.Parse(append(data, "network_open: true\n"...), path); err == nil {
				t.Error("YAML accepted consent.")
			}
		})
	}
}

const liveOpen = `table inet keelbox_agent {
	chain output {
		type filter hook output priority filter; policy accept;
	}
}`

func TestNetworkPendingLimitStopsException(t *testing.T) {
	for _, op := range []string{"--allow", "--remove"} {
		t.Run(op, func(t *testing.T) {
			isolate(t)
			s := config.StarterFor("acme", "local")
			s.Outbound = config.InternetOnly
			path := register(t, s)
			before, _ := os.ReadFile(path)
			if op == "--remove" {
				before = bytes.Replace(before, []byte("# outbound_allow:"), []byte("outbound_allow: [{to: 10.1.2.3, port: 443, why: Git}]"), 1)
				if err := os.WriteFile(path, before, 0600); err != nil {
					t.Fatal(err)
				}
			}
			e, x := localFirewallEnv(t)
			lastApplied(t, x, laptopA)
			x.OK(modules.BinaryPath+" "+modules.HasCommand+" network", "")
			x.OK("nft list", liveOpen)
			networkChild(t, func(cmd string, c *config.Config, o options, out, stderr io.Writer) int {
				if b, _ := os.ReadFile(path); !bytes.Equal(b, before) {
					t.Error("The source changed before checking the box.")
				}
				e.Cfg = c
				return networkOnBox(t.Context(), e, o, out, stderr)
			})
			args := []string{op, "10.1.2.3:443"}
			if op == "--allow" {
				args = append(args, "--why", "Owner's Git")
			}
			code, _, msg := run(append([]string{"network", "acme"}, args...)...)
			after, err := os.ReadFile(path)
			if code == 0 || err != nil || !bytes.Equal(before, after) || x.Files[logbook.Path] != nil || x.Ran("nft -f") ||
				!strings.Contains(msg, "keelbox network acme --internet-only") || !strings.Contains(msg, "keelbox network acme "+shellWords(args)) {
				t.Errorf("Expected both commands and no changes. Got exit %d and %s.", code, msg)
			}
		})
	}
}

func TestNetworkModeMergesConfirmedExceptions(t *testing.T) {
	for _, mode := range []string{config.InternetOnly, config.OutboundOpen} {
		t.Run(mode, func(t *testing.T) { testNetworkModeMerge(t, mode) })
	}
}

func testNetworkModeMerge(t *testing.T, mode string) {
	isolate(t)
	s := config.StarterFor("acme", "local")
	if mode == config.OutboundOpen {
		s.Outbound = config.InternetOnly
	}
	path := register(t, s)
	b, _ := os.ReadFile(path)
	b = bytes.Replace(b, []byte("# outbound_allow:"), []byte("outbound_allow: [{to: 10.0.0.8, port: 80, why: Git}, {to: 'fd00::1', port: 443, why: Old}]"), 1)
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	e, x := localFirewallEnv(t)
	x.OK("nft list", strings.Replace(liveLimited, "chain destinations {", "chain destinations {\n"+`ip daddr 10.0.0.9 counter return comment "host.firewall.outbound_allow"`, 1))
	current := detachConfig(t)
	current.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.0.0.9", Why: "Box"}, {To: "10.0.0.6", Why: "Removed"}}
	networkChild(t, func(cmd string, c *config.Config, o options, out, stderr io.Writer) int {
		e.Cfg = c
		prev := settingsOf(current.Host.Firewall)
		if err := mergeNetworkEdit(t.Context(), e, current, o); err != nil {
			t.Fatal(err)
		}
		return networkReport{Box: "acme", Previous: &prev, networkSettings: settingsOf(current.Host.Firewall)}.print(out, true, nil)
	})
	code, out, msg := run("network", "acme", "--"+mode, "--json")
	got, err := config.Load(path)
	if code != 0 || err != nil || !json.Valid([]byte(out)) || !strings.Contains(msg, "keelbox network acme --allow '[fd00::1]:443' --why Old") ||
		!strings.Contains(msg, "keelbox network acme --allow 10.0.0.6 --why Removed") || strings.Count(msg, "--allow") != 2 {
		t.Errorf("An ambiguous exception needs a recovery command. Got exit %d, %v, %s and %s.", code, err, msg, out)
	}
	for _, c := range []*config.Config{got, current} {
		f := c.Host.Firewall
		if f.Outbound != mode || len(f.OutboundAllow) != 2 || f.OutboundAllow[0].Why != "Box" || f.OutboundAllow[1].Why != "Git" {
			t.Errorf("The box and YAML should keep both confirmed exceptions. Got %+v.", f)
		}
	}
}

func TestNetworkEditsReportOmittedExceptions(t *testing.T) {
	for _, args := range [][]string{{"--open"}, {"--allow", "10.0.0.4"}, {"--remove", "10.0.0.3"}} {
		t.Run(args[0], func(t *testing.T) {
			isolate(t)
			s := config.StarterFor("acme", "local")
			s.Outbound = config.InternetOnly
			path := register(t, s)
			b, _ := os.ReadFile(path)
			b = bytes.Replace(b, []byte("# outbound_allow:"), []byte("outbound_allow: [{to: 10.0.0.1, why: Owner's Git}, {to: 10.0.0.3, why: DB}]"), 1)
			if err := os.WriteFile(path, b, 0600); err != nil {
				t.Fatal(err)
			}
			networkChild(t, func(cmd string, c *config.Config, o options, out, stderr io.Writer) int {
				r := networkReport{Box: "acme", networkSettings: settingsOf(c.Host.Firewall)}
				r.Allow = r.Allow[1:] // Another computer removed 10.0.0.1.
				return r.print(out, true, nil)
			})
			code, out, msg := run(append([]string{"network", "acme"}, args...)...)
			const restore = "keelbox network acme --allow 10.0.0.1 --why 'Owner'\\''s Git'"
			if code != 0 || !strings.Contains(msg, restore) || strings.Contains(msg, "--allow 10.0.0.3") {
				t.Fatalf("Expected one quoted recovery command. Got exit %d, %s and %s.", code, out, msg)
			}
			c, err := config.Load(path)
			if err != nil || hasException(c.Host.Firewall.OutboundAllow, "10.0.0.1") {
				t.Fatalf("The source still grants access or cannot be read. Got %v.", err)
			}
		})
	}
}

func TestNetworkOpenReplyCannotEraseLimit(t *testing.T) {
	isolate(t)
	s := config.StarterFor("acme", "local")
	s.Outbound = config.InternetOnly
	path := register(t, s)
	before, _ := os.ReadFile(path)
	networkChild(t, func(cmd string, c *config.Config, o options, out, stderr io.Writer) int {
		return networkReport{Box: "acme", networkSettings: networkSettings{Outbound: config.OutboundOpen}}.print(out, true, nil)
	})
	for _, args := range [][]string{{"--internet-only"}, {"--allow", "10.1.2.3:443"}} {
		code, _, msg := run(append([]string{"network", "acme"}, args...)...)
		after, err := os.ReadFile(path)
		if code == 0 || err != nil || !bytes.Equal(before, after) || !strings.Contains(msg, "keelbox network acme --internet-only") {
			t.Fatalf("An open reply should leave the limit alone. Got exit %d and %s.", code, msg)
		}
	}
}

func TestNetworkLockRetry(t *testing.T) {
	isolate(t)
	stderrAs(t, ui.Style{Live: true, Width: 55})
	old := lockPath
	lockPath = t.TempDir() // opening a directory as the lock fails immediately
	t.Cleanup(func() { lockPath = old })
	s := config.StarterFor("acme", "local")
	s.Outbound = config.InternetOnly
	register(t, s)
	networkChild(t, func(cmd string, c *config.Config, o options, out, stderr io.Writer) int {
		if o.why != "" {
			t.Fatal("The reason must travel only in the staged YAML.")
		}
		return networkHere(t.Context(), &engine.Env{Cfg: c, X: system.NewFake()}, o, out, stderr)
	})
	for _, args := range [][]string{
		{"--open"}, {"--internet-only"}, {"--remove", "[fd00::1]:443"},
		{"--allow", "[fd00::1]:443", "--why", "Owner's private git server for this project"},
	} {
		code, _, msg := run(append([]string{"network", "acme"}, args...)...)
		if code != 1 || strings.Contains(msg, "keelbox apply acme") || !strings.HasSuffix(msg, "keelbox network acme "+shellWords(args)+"\n") {
			t.Errorf("Expected the original edit. Got exit %d and %s.", code, msg)
		}
	}
}

func TestNetworkEditKeepsLocalReason(t *testing.T) {
	for _, args := range [][]string{{"--open"}, {"--internet-only"}, {"--allow", "10.0.0.7"}, {"--remove", "10.0.0.7"}} {
		t.Run(args[0], func(t *testing.T) {
			isolate(t)
			s := config.StarterFor("acme", "local")
			s.Outbound = config.InternetOnly
			path := register(t, s)
			c, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			next := *c
			next.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.0.0.8", Port: new(config.Port(80)), Why: "Pending"}}
			if err := saveNetwork(path, c, &next); err != nil {
				t.Fatal(err)
			}
			x := system.NewFake()
			x.OK("nft list", strings.Replace(liveLimited, "chain destinations {", "chain destinations {\n"+`ip daddr 10.0.0.7 counter return comment "host.firewall.outbound_allow"`, 1))
			c.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.0.0.8", Port: new(config.Port(80)), Why: "Box's reason"}}
			networkChild(t, func(cmd string, sent *config.Config, o options, out, stderr io.Writer) int {
				prev := settingsOf(c.Host.Firewall)
				if err := mergeNetworkEdit(t.Context(), &engine.Env{X: x, Cfg: sent}, c, o); err != nil {
					t.Fatal(err)
				}
				return networkReport{Box: "acme", Previous: &prev, networkSettings: settingsOf(c.Host.Firewall)}.print(out, true, nil)
			})
			code, out, msg := run(append([]string{"network", "acme", "--json"}, args...)...)
			got, err := config.Load(path)
			const restore = "keelbox network acme --allow 10.0.0.8:80 --why 'Box'\\''s reason'"
			if code != 0 || err != nil || !json.Valid([]byte(out)) || strings.Count(msg, restore) != 1 {
				t.Errorf("Expected one recovery command on stderr. Got exit %d, %v, %s, %s.", code, err, msg, out)
			}
			for _, cfg := range []*config.Config{c, got} {
				if !slices.ContainsFunc(cfg.Host.Firewall.OutboundAllow, func(a config.OutboundAllow) bool { return a.Target() == "10.0.0.8:80" && a.Why == "Pending" }) {
					t.Errorf("Lost the pending reason: %+v", cfg.Host.Firewall)
				}
			}
		})
	}
}

func TestNetworkRemoveOnlyInYAML(t *testing.T) {
	for _, mode := range []string{config.InternetOnly, config.OutboundOpen} {
		t.Run(mode, func(t *testing.T) { testNetworkRemoveOnlyInYAML(t, mode) })
	}
}

func testNetworkRemoveOnlyInYAML(t *testing.T, mode string) {
	isolate(t)
	s := config.StarterFor("acme", "local")
	s.Outbound = mode
	path := register(t, s)
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	next := *c
	next.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "fd00::2", Port: new(config.Port(53)), Why: "DNS"}}
	if err := saveNetwork(path, c, &next); err != nil {
		t.Fatal(err)
	}
	e, x := localFirewallEnv(t)
	data, _ := c.Marshal()
	x.AddFile(modules.ConfigPath, string(data), 0600)
	x.OK(modules.BinaryPath+" "+modules.HasCommand+" network", "")
	if mode == config.InternetOnly {
		x.OK("nft list", liveLimited)
	} else {
		x.OK("nft list", liveOpen)
	}
	networkChild(t, func(cmd string, sent *config.Config, o options, out, stderr io.Writer) int {
		e.Cfg = sent
		return networkOnBox(t.Context(), e, o, out, stderr)
	})
	remove := func() (int, string, string) { return run("network", "acme", "--remove", "[fd00:0::2]:53", "--json") }
	code, out, msg := remove()
	got, err := config.Load(path)
	if code != 0 || err != nil || !json.Valid([]byte(out)) || got.Host.Firewall.Outbound != mode || hasException(got.Host.Firewall.OutboundAllow, "[fd00::2]:53") ||
		!strings.Contains(msg, "did not have") || !strings.Contains(msg, "[fd00::2]:53") || x.Ran("nft -f") || x.Files[logbook.Path] != nil {
		t.Errorf("Expected a local removal only. Got exit %d, %v, %s and %s.", code, err, out, msg)
	}
	if code, _, msg := remove(); code == 0 || !strings.Contains(msg, "no exception") {
		t.Errorf("Unknown target: exit %d, %s", code, msg)
	}
}

func TestNetworkRepairKeepsLiveOnlyTarget(t *testing.T) {
	for _, mode := range []string{config.InternetOnly, config.OutboundOpen} {
		t.Run(mode, func(t *testing.T) { testNetworkLiveOnlyTarget(t, mode) })
	}
}

func testNetworkLiveOnlyTarget(t *testing.T, mode string) {
	x := system.NewFake()
	x.OK("nft list", liveLimited)
	current, sent := detachConfig(t), detachConfig(t)
	current.Host.Firewall.Outbound = config.InternetOnly
	current.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.0.0.8", Why: "A wider rule removed on the box"}}
	sent.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.0.0.5", Why: "Local only"}}
	o := options{internetOnly: mode == config.InternetOnly, open: mode == config.OutboundOpen}
	if err := mergeNetworkEdit(t.Context(), &engine.Env{X: x, Cfg: sent}, current, o); err != nil {
		t.Fatal(err)
	}
	if a := current.Host.Firewall.OutboundAllow; current.Host.Firewall.Outbound != mode || len(a) != 1 || a[0].Target() != "10.0.0.8:80" || a[0].Why == "" {
		t.Fatalf("Expected just the live port. Got %+v.", a)
	}
}

func TestNetworkOpenRejoinedApply(t *testing.T) {
	for _, when := range []string{"state", "launch"} {
		t.Run(when, func(t *testing.T) {
			cfg := setUpBox(t)
			path := register(t, config.Starter{Box: cfg.Box, Provider: viaSSH, SSHHost: cfg.Target.SSH.Host, Keys: []string{labKey}, Outbound: config.InternetOnly})
			stub := stubSSH(t)
			stub.write("scp", "#!/bin/sh\nexit 0\n", 0700)
			stub.write("ssh", upSSHStub, 0700)
			t.Setenv("KB_REJOIN", when)
			args := []string{"network", "lab", "--open"}
			if when == "launch" {
				args = append(args, "--json")
			}
			code, out, msg := run(args...)
			c, err := config.Load(path)
			if code != 1 || err != nil || c.Host.Firewall.Outbound != config.InternetOnly || !strings.Contains(msg, "following it") || !strings.Contains(msg, "keelbox network lab --open") {
				t.Errorf("Expected the limit and a retry. Got exit %d, %v, %s and %s.", code, err, out, msg)
			}
		})
	}
}

func TestNetworkRemoveAfterPartialWrite(t *testing.T) {
	x := system.NewFake()
	x.OK("nft list", liveLimited) // The table changed, but the config copy failed.
	current, sent := detachConfig(t), detachConfig(t)
	current.Host.Firewall.Outbound = config.InternetOnly
	current.Host.Firewall.OutboundAllow = []config.OutboundAllow{{To: "10.0.0.5", Why: "Old"}}
	o := options{remove: "10.0.0.5", set: map[string]bool{"remove": true}}
	if err := mergeNetworkEdit(t.Context(), &engine.Env{X: x, Cfg: sent}, current, o); err != nil {
		t.Fatal(err)
	}
	if a := current.Host.Firewall.OutboundAllow; len(a) != 1 || a[0].Target() != "10.0.0.8:80" {
		t.Fatalf("Retry should finish the removal and keep the live port. Got %+v.", a)
	}
}
