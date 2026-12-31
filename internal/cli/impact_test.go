package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/manifest"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/system"
)

// inUse is a module whose one step is pending and whose impact is what a
// home server would show: a port cut off (gated), a restart (not gated).
type inUse struct{ applied *bool }

func (inUse) Name() string                { return "host" }
func (inUse) Enabled(*config.Config) bool { return true }
func (m inUse) Steps(*engine.Env) []engine.Step {
	return []engine.Step{{Name: "firewall",
		Check: func(context.Context, *engine.Env) (engine.Status, error) { return engine.Pending("ufw: enable"), nil },
		Apply: func(context.Context, *engine.Env) error { *m.applied = true; return nil }}}
}
func (inUse) Verify(context.Context, *engine.Env) []engine.Finding { return nil }
func (inUse) Impact(_ context.Context, e *engine.Env, in engine.Inspection) []engine.ImpactItem {
	items := []engine.ImpactItem{{Group: engine.ImpactRestarts, Subject: "sshd", Detail: "reloads"}}
	if _, ok := e.Cfg.Host.Firewall.Allow, true; ok && len(e.Cfg.Host.Firewall.Allow) == 0 {
		items = append(items, engine.ImpactItem{Group: engine.ImpactCuts, Subject: "445/tcp", Gate: true, Detail: "Samba (smbd) listens on the network now",
			Keep: &config.Allow{Name: "samba", Port: config.Port(445)}}, engine.ImpactItem{Group: engine.ImpactCuts, Subject: "ssh", KeepSSH: "lan", Detail: "closes later"})
	}
	return items
}

func gateEnv(t *testing.T) (*engine.Env, *bool) {
	t.Helper()
	m, err := manifest.ForChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	x := system.NewFake()
	x.AddFile("/etc/hostname", "nas-home\n", 0o644)
	applied := false
	return &engine.Env{X: x, Cfg: &config.Config{Box: "acme"}, M: m}, &applied
}

func TestFirstApplyGate(t *testing.T) {
	e, applied := gateEnv(t)
	mods := []engine.Module{inUse{applied}}
	var errOut bytes.Buffer
	if firstApplyGate(context.Background(), e, mods, &errOut) {
		t.Fatal("first apply with a cut went ahead")
	}
	got := errOut.String()
	for _, want := range []string{
		"keelbox: acme is in use, and this first apply would cut off or replace what it runs. Nothing has changed.",
		"keelbox plan acme --impact",
		"* 445/tcp",
		"- {name: samba, port: 445}",
		"public_ssh: lan",
		"keelbox apply acme --adopt",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("gate output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "sshd") || strings.Contains(got, "closes later") {
		t.Errorf("the gate lists only what it stops for:\n%s", got)
	}
	if *applied {
		t.Error("a step applied")
	}
	if recs, _ := logbook.Read(e.X); len(recs) != 0 {
		t.Errorf("the gate wrote the logbook: %+v", recs)
	}

	e.Adopt = true
	if !firstApplyGate(context.Background(), e, mods, &errOut) {
		t.Error("--adopt did not accept")
	}
	e.Adopt = false
	e.Cfg.Host.Firewall.Allow = []config.Allow{{Name: "samba", Port: config.Port(445)}}
	if !firstApplyGate(context.Background(), e, mods, &errOut) {
		t.Error("kept by config, still stopped")
	}
	e.Cfg.Host.Firewall.Allow = nil
	if err := logbook.Append(e.X, logbook.Record{Time: time.Now(), Release: e.M.Release, Result: "failed", Keelbox: "v9"}); err != nil {
		t.Fatal(err)
	}
	if !firstApplyGate(context.Background(), e, mods, &errOut) {
		t.Error("a box applied before was stopped")
	}
}

func TestPlanImpact(t *testing.T) {
	e, applied := gateEnv(t)
	mods := []engine.Module{inUse{applied}}
	var out bytes.Buffer
	if code := PlanImpact(context.Background(), e, mods, false, &out); code != 0 {
		t.Fatalf("exit %d", code)
	}
	text := out.String()
	for _, want := range []string{"keelbox plan --impact: acme", "nas-home: 0 services listening on the network", "\nCuts off\n* 445/tcp ", "  ssh          closes later",
		"\nRestarts\n  sshd         reloads", "To keep them, add to the config:\n  host:\n    firewall:\n      public_ssh: lan\n      allow:\n        - {name: samba, port: 445}\n",
		"* The first apply stops before changing anything until each is kept in the config or accepted: keelbox apply acme --adopt", "In all, 1 step changes. keelbox plan acme lists every change."} {
		if !strings.Contains(text, want) {
			t.Errorf("report lacks %q:\n%s", want, text)
		}
	}
	out.Reset()
	PlanImpact(context.Background(), e, mods, true, &out)
	var r impactReport
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if r.Impact != 1 || !r.FirstApply || r.Steps != 1 || len(r.gated()) != 1 || r.Keep.Allow[0].Port != config.Port(445) || r.Machine.Hostname != "nas-home" {
		t.Errorf("json %+v", r)
	}
	if *applied {
		t.Error("plan applied a step")
	}
}

// The subject column fits the longest subject, so "docker updates" lines
// up with the rest; 12 is the least.
func TestImpactSubjectColumnFitsTheLongest(t *testing.T) {
	r := impactReport{Box: "lab", Machine: &inventory.Inventory{Hostname: "lab"}, Items: []engine.ImpactItem{
		{Group: engine.ImpactRestarts, Subject: "docker updates", Detail: "each restarts the system daemon"},
		{Group: engine.ImpactRestarts, Subject: "sshd", Detail: "reloads"},
	}}
	var b bytes.Buffer
	printImpact(&b, r, false)
	for _, want := range []string{"\n  docker updates each restarts the system daemon\n", "\n  sshd           reloads\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, b.String())
		}
	}
	b.Reset()
	printImpact(&b, impactReport{Box: "lab", Machine: r.Machine, Items: r.Items[1:]}, false)
	if !strings.Contains(b.String(), "\n  sshd         reloads\n") {
		t.Errorf("short subjects keep 12 columns:\n%s", b.String())
	}
	// 20 columns at most: a longer subject overflows, the rest stay put.
	b.Reset()
	long := engine.ImpactItem{Group: engine.ImpactRestarts, Subject: "a-subject-of-25-columns..", Detail: "long"}
	printImpact(&b, impactReport{Box: "lab", Machine: r.Machine, Items: []engine.ImpactItem{long, r.Items[1]}}, false)
	for _, want := range []string{"\n  a-subject-of-25-columns.. long\n", "\n  sshd                 reloads\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, b.String())
		}
	}
}

func TestImpactCarriesAppliedAllowOnlyForThisBox(t *testing.T) {
	e, _ := gateEnv(t)
	x := e.X.(*system.Fake)
	for _, box := range []string{"acme", "other"} {
		x.AddFile("/etc/keelbox/keelbox.yaml", "# Applied by keelbox; edit the source config and re-apply.\nversion: 1\nbox: "+box+"\nusers: {admin: {ssh_authorized_keys: [ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAdmin]}}\nhost: {firewall: {allow: [{port: 8096}]}}\n", 0600)
		data, err := json.Marshal(collectImpact(t.Context(), e, nil))
		if err != nil || strings.Contains(string(data), `"applied_allow"`) != (box == "acme") {
			t.Errorf("The review must return only this box's applied permissions. Got %s, %v.", data, err)
		}
	}
}

func TestRoutingConsentAfterFirstApply(t *testing.T) {
	r := impactReport{Box: "lab", Machine: &inventory.Inventory{}, Items: []engine.ImpactItem{
		{Group: engine.ImpactCuts, Subject: "routing", Gate: true, Detail: "UFW can block lxdbr0."},
	}}
	var out bytes.Buffer
	printImpact(&out, r, false)
	if len(r.gated()) != 1 || !strings.Contains(out.String(), "* routing") || !strings.Contains(out.String(), "keelbox apply lab --adopt") {
		t.Fatalf("missing review: %s", out.String())
	}
}

func TestLANDefaultWithSingleClientBan(t *testing.T) {
	e, _ := gateEnv(t)
	inv := &inventory.Inventory{
		UFW: inventory.UFW{Inbound: inventory.InboundRules(t.Context(), e.X, "ufw deny from 203.0.113.9")},
		Listeners: []inventory.Listener{
			{Port: 8123, Proto: "tcp", Service: "home-assistant"},
			{Port: 8095, Proto: "tcp", Name: "app"},
		},
	}
	items := modules.Host{}.Impact(t.Context(), e, engine.Inspection{Inv: inv})
	a := &answers{impact: &impactReport{Machine: inv, Items: items}}
	choices := lanCandidates(a)
	if got := lanDefault(choices); got != "all" {
		t.Errorf("The suggested LAN selection was %q.", got)
	}
	var out bytes.Buffer
	w := wizard{p: prompt.New(strings.NewReader("\n\n"), &out, true), out: &out}
	picked, err := w.askLANChoices(a, choices)
	if err != nil || lanAnswer(picked) != "home-assistant,8095/tcp" {
		t.Fatalf("Enter kept %q (%v).\n%s", lanAnswer(picked), err, out.String())
	}
}

func TestRestrictedLANChoice(t *testing.T) {
	const detail = "Only connections from 192.168.1.5 keep access."
	a := &answers{impact: &impactReport{Items: []engine.ImpactItem{{
		Group: engine.ImpactCuts, Subject: "5432/tcp", Keep: &config.Allow{Port: config.Port(5432)},
		Restricted: true, Detail: detail,
	}}}}
	a.blocked = lanCandidates(a)
	if len(a.blocked) != 1 || a.blocked[0].Restriction != detail {
		t.Fatalf("missing restriction in LAN question: %+v", a.blocked)
	}
	if got := strings.Join(new(wizard).machineChanges(a), "\n"); !strings.Contains(got, detail) || strings.Contains(got, "Blocked from the network: 5432/tcp") {
		t.Fatalf("missing restriction in summary: %s", got)
	}
	w := wizard{box: "lab", p: prompt.New(strings.NewReader(""), nil, false)}
	if err := w.askLANPorts(a); err == nil || !strings.Contains(err.Error(), "keelbox up lab --lan-ports none") {
		t.Fatalf("unexpected unattended suggestion: %v", err)
	}
	mixed := []lanChoice{
		{Key: "samba", Service: "samba", Restriction: detail},
		a.blocked[0],
		{Key: "5432/udp", Ports: []string{"5432/udp"}, l: listener{Port: 5432, Proto: "udp"}},
	}
	for _, tc := range []struct {
		choices     []lanChoice
		input, want string
	}{
		{a.blocked, "\n", "none"},
		{a.blocked, "5432\n", "5432/tcp"},
		{mixed, "\n\n", "5432/udp"},
		{mixed, "y\nall\n", "samba,5432/tcp,5432/udp"},
	} {
		var out bytes.Buffer
		w := wizard{p: prompt.New(strings.NewReader(tc.input), &out, true), out: &out}
		got, err := w.askLANChoices(a, tc.choices)
		if err != nil || lanAnswer(got) != tc.want || !strings.Contains(out.String(), "Press Enter to open only unrestricted") {
			t.Errorf("answer %q kept %q, want %q: %v\n%s", tc.input, lanAnswer(got), tc.want, err, out.String())
		}
	}
}
