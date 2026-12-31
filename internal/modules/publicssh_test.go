package modules

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
)

const (
	overTailnet = "100.80.1.2 50000 100.101.102.103 22"
	overPublic  = "203.0.113.5 50000 192.0.2.10 22"
)

func TestDecidePublicSSH(t *testing.T) {
	up := tailnetFacts{running: true, ips: []string{"100.101.102.103"}, iface: []string{"100.101.102.103"}}
	down := tailnetFacts{}
	moved := tailnetFacts{running: true, ips: []string{"100.99.0.1"}, iface: []string{"100.99.0.1"}}
	notOnIface := tailnetFacts{running: true, ips: []string{"100.101.102.103"}, iface: nil}
	rec := &PublicSSHProof{Address: "100.101.102.103", User: "admin", Time: time.Unix(0, 0)}
	now := time.Now()
	for _, tc := range []struct {
		name     string
		mode     config.PublicSSHMode
		t        tailnetFacts
		rec      *PublicSSHProof
		conn     string
		invoking string
		closed   bool
		deferred bool
	}{
		{"fresh box, run on the box", config.PublicSSHAuto, down, nil, "", "", false, false},
		{"on the tailnet, apply over the public address", config.PublicSSHAuto, up, nil, overPublic, "admin", false, false},
		{"apply over the tailnet as the admin", config.PublicSSHAuto, up, nil, overTailnet, "admin", true, false},
		{"apply over the tailnet as the image's user", config.PublicSSHAuto, up, nil, overTailnet, "ubuntu", false, false},
		{"tailnet address not on tailscale0", config.PublicSSHAuto, notOnIface, nil, overTailnet, "admin", false, false},
		{"proven, run on the box", config.PublicSSHAuto, up, rec, "", "", true, false},
		{"proven, apply over the public address again", config.PublicSSHAuto, up, rec, overPublic, "admin", false, false},
		{"proven, tailnet down", config.PublicSSHAuto, down, rec, "", "", false, false},
		{"proven, tailnet address changed", config.PublicSSHAuto, moved, rec, "", "", false, false},
		{"closed without proof waits", config.PublicSSHClosed, up, nil, overPublic, "admin", false, true},
		{"closed, proven over the tailnet", config.PublicSSHClosed, up, nil, overTailnet, "admin", true, false},
		{"closed keeps a proof while the tailnet is down", config.PublicSSHClosed, down, rec, "", "", true, false},
		{"closed keeps a proof on a public connection", config.PublicSSHClosed, up, rec, overPublic, "admin", true, false},
		{"closed keeps a proof over loopback", config.PublicSSHClosed, up, rec, "127.0.0.1 50000 127.0.0.1 22", "admin", true, false},
		{"closed, address changed, waits", config.PublicSSHClosed, moved, rec, "", "", false, true},
	} {
		p := decidePublicSSH(tc.mode, tc.t, tc.rec, tc.conn, tc.invoking, "admin", now)
		if p.closed != tc.closed || (p.deferred != "") != tc.deferred {
			t.Errorf("%s: closed=%v deferred=%q, want closed=%v deferred=%v (%s)", tc.name, p.closed, p.deferred, tc.closed, tc.deferred, p.reason)
		}
		if p.closed && p.proof == nil {
			t.Errorf("%s: closed without a proof", tc.name)
		}
	}
}

func applyVia(t *testing.T, e *engine.Env, conn, invoking string) engine.Applied {
	t.Helper()
	e.SSHConnection, e.Facts.InvokingUser = conn, invoking
	res, err := engine.Apply(context.Background(), e, All())
	if err != nil {
		t.Fatalf("apply via %q: %v", conn, err)
	}
	return res
}

func publicSSHFinding(e *engine.Env, check string) engine.Finding {
	for _, f := range engine.Doctor(context.Background(), e, All()) {
		if f.Module == "host" && f.Check == check {
			return f
		}
	}
	return engine.Finding{Detail: "missing"}
}

func (s *sim) publicSSHClosed(t *testing.T) bool {
	t.Helper()
	ufwClosed, sshdClosed := !s.ufw["ssh"], s.has(sshdTailnetOnly)
	if ufwClosed != sshdClosed {
		t.Fatalf("ufw closed=%v but sshd closed=%v", ufwClosed, sshdClosed)
	}
	st, _ := ReadPublicSSHStatus(s)
	if (st.State == "closed") != ufwClosed {
		t.Fatalf("recorded %q, ufw closed=%v", st.State, ufwClosed)
	}
	return ufwClosed
}

func TestPublicSSHClosesOnlyAfterATailnetApply(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	applyVia(t, e, overPublic, "ubuntu")
	if s.publicSSHClosed(t) {
		t.Fatal("closed on a box that is not on the tailnet")
	}
	if f := publicSSHFinding(e, "public-ssh"); f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "not on the tailnet") {
		t.Errorf("doctor before the tailnet: %+v", f)
	}

	s.tailscale = "Running"
	applyVia(t, e, overPublic, "admin")
	if s.publicSSHClosed(t) {
		t.Fatal("closed by an apply that came over the public address")
	}

	res := applyVia(t, e, overTailnet, "admin")
	if !s.publicSSHClosed(t) {
		t.Fatal("not closed by an apply over the tailnet as the admin")
	}
	if !strings.Contains(s.content(sshdTailnetOnly), "Match LocalAddress *,!100.64.0.0/10,!fd7a:115c:a1e0::/48,!127.0.0.0/8,!::1\n\tDenyUsers *") {
		t.Errorf("sshd drop-in:\n%s", s.content(sshdTailnetOnly))
	}
	st, _ := ReadPublicSSHStatus(s)
	if st.Proof == nil || st.Proof.Address != "100.101.102.103" || st.Proof.User != "admin" || st.Proof.Client != "100.80.1.2" {
		t.Errorf("proof: %+v", st.Proof)
	}
	var changed []string
	for _, c := range res.Changes {
		changed = append(changed, c.Step)
	}
	if strings.Join(changed, ",") != "sshd-tailnet-only,firewall,public-ssh-state" {
		t.Errorf("closing changed %v", changed)
	}
	for _, conn := range []string{overTailnet, ""} {
		if again := applyVia(t, e, conn, "admin"); len(again.Changes) != 0 || len(again.Deferred) != 0 {
			t.Errorf("apply via %q after closing changed %v", conn, again.Changes)
		}
	}
	e.SSHConnection = ""
	for check, want := range map[string]string{"public-ssh": "closed: admin reached sshd over the tailnet", "public-ssh-firewall": "only on tailscale0", "public-ssh-sshd": "refuses"} {
		if f := publicSSHFinding(e, check); f.Level != engine.LevelOK || !strings.Contains(f.Detail, want) {
			t.Errorf("doctor %s: %+v", check, f)
		}
	}

	// An apply that reaches the box publicly again (the box was reopened
	// from its console, say) opens public SSH and forgets the proof.
	delete(s.Files, sshdTailnetOnly)
	applyVia(t, e, overPublic, "admin")
	if s.publicSSHClosed(t) {
		t.Fatal("still closed after an apply over the public address")
	}
	if st, _ := ReadPublicSSHStatus(s); st.Proof != nil {
		t.Errorf("proof kept: %+v", st.Proof)
	}

	// Closed again, then the tailnet goes down: a run on the box opens it.
	applyVia(t, e, overTailnet, "admin")
	s.tailscale = "Stopped"
	applyVia(t, e, "", "")
	if s.publicSSHClosed(t) {
		t.Fatal("still closed with the tailnet down")
	}
}

func TestPublicSSHStateAfterTightening(t *testing.T) {
	s := newSim(t)
	s.OK("ufw status verbose", "Status: active\nDefault: allow (incoming), allow (outgoing)\n")
	s.ufwAdded = []string{"ufw deny 22/tcp"}
	e := simEnv(t, s, testConfig(t, ""))
	e.SSHConnection = ""
	st, err := publicSSHStateStep().Check(t.Context(), e)
	if err != nil || !strings.Contains(st.Detail, "record public SSH restricted") {
		t.Fatalf("The plan should record the restriction after apply. Got %+v and %v.", st, err)
	}
}

func TestPublicSSHReopening(t *testing.T) {
	const (
		lan      = "192.168.1.1 49999 192.168.1.2 22"
		internet = " to the internet. To close it again, "
		ufw      = " subject to your UFW rules. To close it again, "
		apply    = "run keelbox apply testbox from a computer on your tailnet."
		auto     = "set host.firewall.public_ssh: auto, then "
		enable   = "set access.tailscale.enabled: true, then "
		login    = "run keelbox login testbox tailscale, then "
	)
	for _, tc := range []struct {
		name, from, to, conn, change, want string
	}{
		{"LAN to auto", "lan", "auto", lan, "", internet + apply},
		{"closed to auto", "closed", "auto", overPublic, "console", internet + apply},
		{"LAN to open", "lan", "open", overTailnet, "", internet + auto + apply},
		{"closed to open", "closed", "open", overTailnet, "", internet + auto + apply},
		{"public client forwarded to LAN", "lan", "lan", "203.0.113.5 49999 192.168.1.2 22", "console", internet + apply},
		{"LAN to public address", "lan", "lan", "192.168.1.1 49999 203.0.113.5 22", "", internet + apply},
		{"tailnet address changed", "auto", "auto", "", "moved", internet + apply},
		{"tailnet stopped", "lan", "lan", "", "stopped", internet + login + apply},
		{"proof lapsed in closed mode", "closed", "closed", "", "moved", internet + apply},
		{"Tailscale disabled", "lan", "lan", lan, "disabled", internet + enable + apply},
		{"owner restricts SSH", "lan", "auto", lan, "restricted", ufw + apply},
		{"owner manages UFW", "closed", "open", overTailnet, "unmanaged", " to every network your own firewall admits. To close it again, " + auto + apply},
		{"UFW blocks the LAN", "lan", "lan", lan, "blocked", internet + apply},
		{"private addresses keep proof", "lan", "lan", lan, "", ""},
		{"tailnet apply", "lan", "auto", overTailnet, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSim(t)
			s.tailscale = "Running"
			e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: "+tc.from+"}}\n"))
			applyVia(t, e, overTailnet, "admin")
			wasClosed := PublicSSHClosed(e)
			if !wasClosed {
				t.Fatal("The first apply did not close public SSH.")
			}
			e.Cfg.Host.Firewall.PublicSSH = config.PublicSSHMode(tc.to)
			e.SSHConnection = tc.conn
			switch tc.change {
			case "console":
				// The owner has let the public client in from the console.
				delete(s.Files, sshdTailnetOnly)
				s.ufw["ssh"] = true
			case "moved":
				s.tsIface = []string{"100.99.0.1"}
			case "stopped":
				s.tailscale = "Stopped"
			case "disabled":
				e.Cfg.Access.Tailscale.Enabled = new(false)
			case "restricted":
				s.ufwAdded = append(s.ufwAdded, "ufw allow from 192.168.1.0/24 to any port 22 proto tcp")
			case "unmanaged":
				e.Cfg.Host.Firewall.Enabled = new(false)
			case "blocked":
				s.ufwAdded = slices.DeleteFunc(s.ufwAdded, func(r string) bool { return strings.Contains(r, "ssh-lan") })
			}
			ctx := t.Context()
			plan, items := engine.Impact(ctx, e, All(), inventory.Collect(ctx, s, tc.conn))
			detail, _ := (engine.Inspection{Plan: plan}).Pending("host", "public-ssh-state")
			if tc.want == "" {
				if strings.Contains(detail, "reopens") || slices.ContainsFunc(items, func(it engine.ImpactItem) bool { return it.Group == engine.ImpactOpens }) {
					t.Errorf("Spurious warning for %q: %+v", detail, items)
				}
				return
			}
			want := "This apply reopens SSH" + tc.want
			if tc.change == "blocked" {
				want += " UFW may block 192.168.1.1 to 192.168.1.2 on 22/tcp after closure. Check sudo ufw show added."
			}
			if detail != want || len(items) == 0 || items[0].Detail != want || items[0].Group != engine.ImpactOpens || items[0].Gate {
				t.Fatalf("Expected %q first, without consent. Plan %q, impact %+v.", want, detail, items)
			}
			if !PublicSSHClosed(e) {
				t.Fatal("The review changed the recorded state.")
			}
			res := applyVia(t, e, tc.conn, "admin")
			if got := PublicSSHResult(ctx, e, wasClosed); got != "SSH is open again"+tc.want {
				t.Errorf("Unexpected result %q. Changes %+v.", got, res.Changes)
			}
			st, _ := ReadPublicSSHStatus(s)
			if strings.Contains(st.Reason, "stays open") || (st.State == "restricted") != (tc.change == "restricted") {
				t.Errorf("Unexpected public SSH record %+v.", st)
			}
		})
	}
}

func TestPublicSSHStaysOpen(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	s.AddFile(PublicSSHStatusPath, `{"state":"open"}`, 0644) // Legacy record without ports.
	e := simEnv(t, s, testConfig(t, ""))
	const reason = "public SSH stays open because this run reached sshd from 203.0.113.5 at 192.0.2.10 outside the proven path. To close it, run keelbox apply testbox from a computer on your tailnet."
	wasClosed := PublicSSHClosed(e)
	if st, err := publicSSHStateStep().Check(t.Context(), e); err != nil || st.Detail != "record public SSH open: "+reason {
		t.Fatalf("Plan: %+v, %v", st, err)
	}
	applyVia(t, e, overPublic, "admin")
	if st, _ := ReadPublicSSHStatus(s); st.Reason != reason || PublicSSHResult(t.Context(), e, wasClosed) != "" {
		t.Errorf("An open box should stay open. Got %+v.", st)
	}
}

func TestPublicSSHNeedsTheAdminOverTheTailnet(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, ""))
	applyVia(t, e, overTailnet, "ubuntu")
	if s.publicSSHClosed(t) {
		t.Fatal("closed by the image's account")
	}
	s.tsIface = []string{"10.0.0.9"} // the address is Tailscale's, but not on tailscale0
	applyVia(t, e, overTailnet, "admin")
	if s.publicSSHClosed(t) {
		t.Fatal("closed though the address is not on tailscale0")
	}
}

func TestPublicSSHAddressChangeOpensIt(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, ""))
	applyVia(t, e, overTailnet, "admin")
	if !s.publicSSHClosed(t) {
		t.Fatal("not closed")
	}
	s.tsIface = []string{"100.99.0.1"}
	applyVia(t, e, "", "")
	if s.publicSSHClosed(t) {
		t.Fatal("still closed after the box's tailnet address changed")
	}
}

func TestPublicSSHClosedModeWaitsForProof(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, "host:\n  firewall:\n    public_ssh: closed\n"))
	res := applyVia(t, e, overPublic, "admin")
	if s.publicSSHClosed(t) {
		t.Fatal("closed without a proof")
	}
	if len(res.Deferred) != 1 || res.Deferred[0].Step != "public-ssh-state" {
		t.Errorf("deferred: %+v", res.Deferred)
	}
	if f := publicSSHFinding(e, "public-ssh"); f.Level != engine.LevelFail {
		t.Errorf("doctor without proof in closed mode: %+v", f)
	}
	applyVia(t, e, overTailnet, "admin")
	if !s.publicSSHClosed(t) {
		t.Fatal("not closed after the proof")
	}
	s.tailscale = "Stopped"
	applyVia(t, e, "", "")
	if !s.publicSSHClosed(t) {
		t.Fatal("closed mode reopened while the tailnet is down")
	}
}

func TestPublicSSHOpenModeNeverCloses(t *testing.T) {
	for _, v := range []string{"open", "true"} {
		s := newSim(t)
		s.tailscale = "Running"
		e := simEnv(t, s, testConfig(t, "host:\n  firewall:\n    public_ssh: "+v+"\n"))
		applyVia(t, e, overTailnet, "admin")
		if s.publicSSHClosed(t) {
			t.Fatalf("public_ssh: %s closed public SSH", v)
		}
		if f := publicSSHFinding(e, "public-ssh"); f.Level != engine.LevelOK || !strings.HasPrefix(f.Detail, "open subject to firewall rules") {
			t.Errorf("doctor with public_ssh: %s: %+v", v, f)
		}
	}
}

// In a VM on a local host there is no public SSH: nothing to close, to warn of, or
// to undo when the host comes back over its own port.
func TestPublicSSHInAVM(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	if err := s.WriteFile(sshdVM, nil, 0o644, "root", "root"); err != nil {
		t.Fatal(err)
	}
	e := simEnv(t, s, testConfig(t, "host:\n  firewall:\n    public_ssh: lan\n"))
	primer := RenderPrimer(e)
	if !strings.Contains(primer, "testbox.keelbox") || !strings.Contains(primer, "keelbox ssh-config") || strings.Contains(primer, "then SSH only there") {
		t.Error("the VM primer must give the host's SSH route")
	}
	if !strings.Contains(primer, "keelbox pool awake testbox") || !strings.Contains(primer, "Timers and cron jobs") {
		t.Error("the VM primer must explain unattended work")
	}
	for _, from := range []string{overTailnet, "192.168.5.2 50000 192.168.5.15 22", "192.168.105.2 50000 192.168.105.15 22"} {
		applyVia(t, e, from, "admin")
		if s.publicSSHClosed(t) {
			t.Fatalf("closed by an apply over %q", from)
		}
		if f := publicSSHFinding(e, "public-ssh"); f.Level != engine.LevelOK || !strings.HasPrefix(f.Detail, "open (to the host it runs on)") {
			t.Errorf("doctor: %+v", f)
		}
	}
}

func TestPublicSSHPlanChangesNothing(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, ""))
	applyVia(t, e, overPublic, "admin")
	e.SSHConnection = overTailnet
	before := s.Paths()
	for _, it := range engine.Plan(context.Background(), e, All()) {
		if it.Module == "host" && it.Step == "public-ssh-state" && it.OK {
			t.Error("plan over the tailnet shows nothing to close")
		}
	}
	if after := s.Paths(); strings.Join(after, ",") != strings.Join(before, ",") || s.publicSSHClosed(t) {
		t.Error("plan changed the box")
	}
}

// public_ssh: lan closes SSH to the internet on the same proof as auto, and
// keeps it open from the LAN: a UFW rule per private range and an sshd
// Match that lets LAN clients in.
func TestPublicSSHLANKeepsTheLAN(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, "host:\n  firewall:\n    public_ssh: lan\n"))
	applyVia(t, e, overPublic, "admin")
	if s.publicSSHClosed(t) {
		t.Fatal("closed without a tailnet proof")
	}
	applyVia(t, e, overTailnet, "admin")
	if !s.publicSSHClosed(t) {
		t.Fatal("not closed by an apply over the tailnet")
	}
	drop := s.content(sshdTailnetOnly)
	if !strings.Contains(drop, "Match LocalAddress *,!100.64.0.0/10,!fd7a:115c:a1e0::/48,!127.0.0.0/8,!::1 Address *,!10.0.0.0/8,!172.16.0.0/12,!192.168.0.0/16,!fc00::/7\n\tDenyUsers *") {
		t.Errorf("sshd drop-in:\n%s", drop)
	}
	state, _ := readUFW(context.Background(), e)
	have := managedAllows(state.added)
	var lan []string
	for _, r := range have {
		if r.label == "ssh-lan" && r.port == config.Port(22) {
			lan = append(lan, r.src)
		}
	}
	if strings.Join(lan, " ") != "10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 fc00::/7" {
		t.Errorf("LAN SSH rules %v (all %+v)", lan, have)
	}
	if again := applyVia(t, e, overTailnet, "admin"); len(again.Changes) != 0 {
		t.Errorf("second apply changed %v", again.Changes)
	}
	e.SSHConnection = ""
	for check, want := range map[string]string{"public-ssh": "closed to the internet, open to the LAN", "public-ssh-firewall": "and from the LAN", "public-ssh-sshd": "or come from the LAN"} {
		if f := publicSSHFinding(e, check); f.Level != engine.LevelOK || !strings.Contains(f.Detail, want) {
			t.Errorf("doctor %s: %+v", check, f)
		}
	}
}

func TestDoctorSSHUpgradeAndRecovery(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, ""))
	applyVia(t, e, overTailnet, "admin")
	s.AddFile(PublicSSHStatusPath, strings.Replace(s.content(PublicSSHStatusPath), "\"ports\": [\n    22\n  ],", "", 1), 0644)
	if st, _ := ReadPublicSSHStatus(s); st.Proof == nil || len(st.Ports) != 0 {
		t.Fatalf("expected legacy record: %+v", st)
	}
	s.ufwAdded = []string{"ufw allow 80,443/tcp", "ufw deny from 198.51.100.7", "ufw allow out 22/tcp"}
	for _, check := range []string{"ssh-listening", "public-ssh-firewall"} {
		if f := publicSSHFinding(e, check); f.Level != engine.LevelOK {
			t.Errorf("%s: %+v", check, f)
		}
	}
	s.ufw["ssh"] = true
	if f := publicSSHFinding(e, "public-ssh-firewall"); f.Level != engine.LevelFail || !strings.Contains(f.Detail, "keelbox ssh") || !strings.Contains(f.Detail, "sudo ufw delete allow 22/tcp") {
		t.Errorf("recovery: %+v", f)
	}
	s.ufw["ssh"] = false
	s.ufwAdded = append(s.ufwAdded, "ufw allow 22/tcp")
	if f := publicSSHFinding(e, "public-ssh-firewall"); f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "sudo ufw delete allow 22/tcp") {
		t.Errorf("owner SSH: %+v", f)
	}
}

func TestLocalTailnetDoctor(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, ""))
	applyVia(t, e, overTailnet, "admin")
	e.SSHConnection = ""
	delete(s.Files, sshdTailnetOnly)
	for _, check := range []string{"sshd-tailnet-only", "public-ssh-sshd"} {
		f := publicSSHFinding(e, check)
		if !strings.Contains(f.Detail, "another computer") || !strings.Contains(f.Detail, "keelbox apply testbox") {
			t.Errorf("%s: %s", check, f.Detail)
		}
	}
}

func TestOwnerSSHDoctor(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
	s.ufw["enable"] = true
	s.ufwAdded = []string{"ufw allow from 192.168.1.0/24", "ufw allow from fd00::1 to any port 22 proto tcp"}
	applyVia(t, e, overTailnet, "admin")
	if f := publicSSHFinding(e, "public-ssh-firewall"); f.Level != engine.LevelOK {
		t.Errorf("LAN access was intentional. Got %+v.", f)
	}
	s.ufwAdded = append(s.ufwAdded, "ufw limit 22/tcp", "ufw allow from 203.0.113.5")
	f := publicSSHFinding(e, "public-ssh-firewall")
	if f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "public_ssh: open") || !strings.Contains(f.Detail, "sshd") || !strings.Contains(f.Detail, "22/tcp") {
		t.Errorf("Expected the effect and the setting. Got %+v.", f)
	}
	e.Cfg = testConfig(t, "host: {firewall: {public_ssh: open}}\n")
	applyVia(t, e, overTailnet, "admin")
	if f := publicSSHFinding(e, "public-ssh-firewall"); f.Level == engine.LevelWarn {
		t.Error(f)
	}
}

func TestPublicSSHLANReturn(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
	applyVia(t, e, overTailnet, "admin")
	before, _ := ReadPublicSSHStatus(s)
	for _, conn := range []string{
		"10.0.0.1 49999 10.0.0.5 22", "172.31.1.2 49999 172.16.1.3 22",
		"192.168.1.1 49999 192.168.1.2 22", "fd12::2 49999 fc01::1 22",
	} {
		e.SSHConnection = conn
		if p := planPublicSSH(t.Context(), e); !p.closed || p.proof == nil || *p.proof != *before.Proof {
			t.Errorf("The LAN login %q should keep the existing proof. Got %+v.", conn, p)
		}
		applyVia(t, e, conn, "admin")
		if !s.publicSSHClosed(t) {
			t.Fatalf("The LAN login %q reopened public SSH.", conn)
		}
	}
	for _, conn := range []string{
		"203.0.113.5 49999 10.0.0.5 22", "10.0.0.1 49999 203.0.113.5 22",
		"fe80::2 49999 fe80::1 22", "169.254.0.1 49999 169.254.0.2 22",
		"10.0.0.1 49999 10.0.0.5 2222", "bad 49999 10.0.0.5 22",
	} {
		e.SSHConnection = conn
		if p := planPublicSSH(t.Context(), e); p.closed || p.reason == "" {
			t.Errorf("Cannot prove the connection %q survives closure. Got %+v.", conn, p)
		}
	}
	const lan = "192.168.1.1 49999 192.168.1.2 22"
	e.SSHConnection = lan
	s.ufwAdded = append([]string{"ufw deny from 192.168.1.1"}, s.ufwAdded...)
	if p := planPublicSSH(t.Context(), e); p.closed || !strings.Contains(p.reason, "UFW") {
		t.Errorf("An earlier deny must prevent closure and explain why. Got %+v.", p)
	}
	s.ufwAdded = s.ufwAdded[1:]
	applyVia(t, e, lan, "admin")
	if !s.publicSSHClosed(t) || s.Ran("ufw allow 22/tcp") {
		t.Fatal("The LAN apply reopened public SSH.")
	}
}

func TestPublicSSHLANCannotRelyOnFuturePermission(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
	applyVia(t, e, overTailnet, "admin")
	// A temporary public rule is the only way this computer gets in.
	// Firewall-allow can add the LAN exception later in the same run.
	s.ufw["ssh"], s.ufwAdded = true, nil
	applyVia(t, e, "192.168.1.1 49999 192.168.1.2 22", "admin")
	st, _ := ReadPublicSSHStatus(s)
	if s.publicSSHClosed(t) || st.Proof != nil || !strings.Contains(st.Reason, "UFW") {
		t.Errorf("The public rule was needed during apply. Got %+v.", st)
	}
}

// The proof from the tailnet still holds, but closing SSH here would
// refuse the session making the change.
func TestPublicSSHClosedFromTheLAN(t *testing.T) {
	const lan = "192.168.1.1 49999 192.168.1.2 22"
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
	applyVia(t, e, overTailnet, "admin")
	before := s.content(sshdTailnetOnly)

	closed := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: closed}}\n"))
	closed.Adopt = true // Accept that the LAN loses SSH.
	for _, user := range []string{"admin", "ubuntu"} {
		closed.SSHConnection, closed.Facts.InvokingUser = lan, user
		_, err := engine.Apply(t.Context(), closed, All())
		if err == nil || !strings.Contains(err.Error(), "over Tailscale") || strings.Contains(err.Error(), "DenyUsers") {
			t.Fatalf("%s: expected apply to ask for a run over the tailnet: %v", user, err)
		}
		if s.content(sshdTailnetOnly) != before {
			t.Errorf("%s: a refused change was written", user)
		}
		state, _ := readUFW(t.Context(), closed)
		if !slices.ContainsFunc(managedAllows(state.added), func(r allowRule) bool { return r.label == "ssh-lan" }) {
			t.Errorf("%s: the LAN lost SSH in UFW", user)
		}
	}

	applyVia(t, closed, overTailnet, "admin")
	if strings.Contains(s.content(sshdTailnetOnly), "192.168.0.0/16") {
		t.Error("the LAN exception stayed after a tailnet apply")
	}
	if again := applyVia(t, closed, overTailnet, "admin"); len(again.Changes) != 0 {
		t.Errorf("second apply changed %v", again.Changes)
	}
}
