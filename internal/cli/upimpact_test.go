package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
)

// inUseReport is plan --impact on a home server: a password login and a
// container without a restart policy (both gated), a port up asks about
// (gated, answered by the LAN-ports question), and Docker kept.
func inUseReport() *impactReport {
	return &impactReport{Impact: 1, FirstApply: true, Machine: &inventory.Inventory{Hostname: "lab", Listeners: []inventory.Listener{{Port: 8096, Proto: "tcp", Process: "python3", Name: "python", Label: "a Python app"}}}, Items: []engine.ImpactItem{
		{Group: engine.ImpactCuts, Module: "host", Subject: "8096/tcp", Gate: true, Detail: "a Python app listens on the network now", Keep: &config.Allow{Name: "python", Port: config.Port(8096)}},
		{Group: engine.ImpactCuts, Module: "host", Subject: "sam", Gate: true, Detail: "logs in over SSH with a password now; keelbox allows keys only"},
		{Group: engine.ImpactRestarts, Module: "runtime", Subject: "docker", Gate: true, Detail: "the system daemon restarts: scratch has no restart policy and stays stopped",
			Hint: "sudo docker update --restart unless-stopped scratch brings it back"},
		{Group: engine.ImpactRestarts, Module: "host", Subject: "sshd", Detail: "reloads with keys only"},
		{Group: engine.ImpactKeeps, Module: "runtime", Subject: "docker", Detail: "the system Docker daemon and its 2 containers stay"},
	}}
}

const listeningProbe = ubuntuProbe + "listen=tcp LISTEN 0 5 0.0.0.0:8096 0.0.0.0:* users:((\"python3\",pid=2,fd=3))\n"

func TestUpInUseNeedsAdoptWithoutATerminal(t *testing.T) {
	home := isolate(t)
	key := laptopKey(t, home)
	r := &fakeRunner{report: inUseReport(), probe: listeningProbe}
	code, out := upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--lan-ports", "none", "--ssh-key", key, "--yes")
	if code != 2 || !strings.Contains(out, "what the first apply would cut off or replace there (sam, docker)") || !strings.Contains(out, "keelbox up lab --provider ssh --host 10.0.0.5 --ssh-user ubuntu --adopt --agents none --lan-ports none --outbound open --ssh-key "+key+" --tailscale=false --yes") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if len(r.calls) != 0 {
		t.Errorf("changed something: %v", r.calls)
	}
	for _, want := range []string{"In use there now:", "  Cuts off:\n  *  sam         logs in", "  *  docker      the system daemon restarts: scratch has no restart policy and stays stopped (sudo docker update --restart unless-stopped scratch brings it back)",
		"  Keeps:\n     docker      the system Docker daemon and its 2 containers stay"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "8096/tcp   a Python app") || strings.Contains(out, "sshd       reloads") {
		t.Errorf("repeats what the summary says:\n%s", out)
	}

	r = &fakeRunner{report: inUseReport(), probe: listeningProbe}
	code, out = upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--lan-ports", "none", "--ssh-key", key, "--adopt", "--yes")
	if code != exitNeedsYou || !strings.HasPrefix(strings.Join(r.calls, "; "), "apply lab as ubuntu --adopt") {
		t.Fatalf("exit %d calls %v\n%s", code, r.calls, out)
	}
	if _, st := loadBox(t, "lab"); !st.Adopt {
		t.Error("the consent is not kept for a resumed first apply")
	}
}

func TestUpInUseAnsweredPortsNeedNoAdopt(t *testing.T) {
	home := isolate(t)
	key := laptopKey(t, home)
	rep := inUseReport()
	rep.Items = rep.Items[:1] // only the port up asks about
	r := &fakeRunner{report: rep, probe: listeningProbe}
	code, out := upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--lan-ports", "none", "--ssh-key", key, "--yes")
	if code != exitNeedsYou || !strings.HasPrefix(strings.Join(r.calls, "; "), "apply lab as ubuntu --accept-impact") {
		t.Fatalf("exit %d calls %v\n%s", code, r.calls, out)
	}
}

func TestUpInUseAsksOnATerminal(t *testing.T) {
	home := isolate(t)
	key := laptopKey(t, home)
	args := []string{"up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--lan-ports", "none", "--ssh-key", key, "--gh=false", "--skip-sign-in"}
	r := &fakeRunner{report: inUseReport(), probe: listeningProbe}
	code, out := upWith(t, r, script("", "n"), args...) // limit the agent, go ahead
	if code != 0 || !strings.Contains(out, "Go ahead, accepting the 2 items marked *? [y/N]") || strings.Contains(out, "Go ahead? [Y/n]") || strings.Contains(out, "Accept the items") ||
		!strings.Contains(out, "nothing changed. Your answers are kept") || len(r.calls) != 0 {
		t.Fatalf("exit %d calls %v\n%s", code, r.calls, out)
	}
	// One yes accepts and goes ahead.
	r = &fakeRunner{report: inUseReport(), probe: listeningProbe}
	code, out = upWith(t, r, script("y"), args...) // the kept answers are used for lab: only the go-ahead
	if code != 0 || !strings.HasPrefix(strings.Join(r.calls, "; "), "apply lab as ubuntu --accept-impact") || strings.Count(out, "Go ahead") != 1 {
		t.Fatalf("exit %d calls %v\n%s", code, r.calls, out)
	}
}

func TestUpWithoutImpactStops(t *testing.T) {
	home := isolate(t)
	key := laptopKey(t, home)
	r := &fakeRunner{impactErr: errString("ssh: connection reset")}
	code, out := upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--ssh-key", key, "--yes")
	if code == 0 || !strings.Contains(out, "could not list what is in use there (ssh: connection reset)") || len(r.calls) != 0 {
		t.Fatalf("exit %d calls %v\n%s", code, r.calls, out)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestUpAsksOnlyAboutPortsTheFirewallWouldCut(t *testing.T) {
	home := isolate(t)
	key := laptopKey(t, home)
	// UFW is on already: 8096 is blocked today, and stays so.
	r := &fakeRunner{report: &impactReport{Impact: 1, FirstApply: true, Machine: &inventory.Inventory{}, Items: []engine.ImpactItem{
		{Group: engine.ImpactKeeps, Module: "host", Subject: "ufw", Detail: "UFW is on already: its 2 rules stay"}}}, probe: listeningProbe}
	code, out := upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--ssh-key", key, "--yes")
	if code != exitNeedsYou || strings.Contains(out, "--lan-ports") || strings.Contains(out, "8096") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if cfg, _ := loadBox(t, "lab"); len(cfg.Host.Firewall.Allow) != 0 {
		t.Errorf("opened a port UFW blocks today: %+v", cfg.Host.Firewall.Allow)
	}
}

// On a machine that runs other services, up limits the agent to 75% unless
// told otherwise; --limits sets another share or none.
func TestUpLimitsTheAgentWhereOtherServicesRun(t *testing.T) {
	for flag, want := range map[string]int{"": 75, "60%": 60, "none": 0} {
		home := isolate(t)
		key := laptopKey(t, home)
		rep := inUseReport()
		rep.Items = rep.Items[:1]
		args := []string{"up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--lan-ports", "none", "--ssh-key", key, "--yes"}
		if flag != "" {
			args = append(args, "--limits", flag)
		}
		code, out := upWith(t, &fakeRunner{report: rep, probe: listeningProbe}, nil, args...)
		if code != exitNeedsYou {
			t.Fatalf("%s: exit %d\n%s", flag, code, out)
		}
		cfg, _ := loadBox(t, "lab")
		l, ok := cfg.AgentLimits()
		// none is written as memory: none, since without the key the agent
		// has the default memory ceiling.
		if ok != (want > 0) || l.CPUPercent != want || l.MemoryPercent != want {
			t.Errorf("--limits %q: %+v %v", flag, l, ok)
		}
	}
	home := isolate(t)
	key := laptopKey(t, home)
	if code, out := upWith(t, &fakeRunner{probe: listeningProbe}, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-key", key, "--yes", "--lan-ports", "none", "--limits", "200%"); code == 0 || !strings.Contains(out, "--limits \"200%\": use a share from 10% to 95%") {
		t.Errorf("bad share: %d\n%s", code, out)
	}
}

// No at the go-ahead keeps every answer, the LAN ports included: the next
// run asks only the go-ahead.
func TestUpDeclinedKeepsTheLANAnswer(t *testing.T) {
	home := isolate(t)
	key := laptopKey(t, home)
	rep := inUseReport()
	rep.Items = rep.Items[:1]
	args := []string{"up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--ssh-key", key, "--gh=false", "--skip-sign-in"}
	r := &fakeRunner{report: rep, probe: listeningProbe}
	code, out := upWith(t, r, script("8096", "", "n"), args...) // LAN ports, limit, go ahead
	if code != 0 || !strings.Contains(out, "Ports to keep open on the LAN") || len(r.calls) != 0 {
		t.Fatalf("exit %d calls %v\n%s", code, r.calls, out)
	}
	r = &fakeRunner{report: rep, probe: listeningProbe}
	code, out = upWith(t, r, script("y"), args...)
	if code != 0 || strings.Contains(out, "Ports to keep open on the LAN") || !strings.Contains(out, "using the answers you gave for lab before") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if cfg, _ := loadBox(t, "lab"); len(cfg.Host.Firewall.Allow) != 1 || cfg.Host.Firewall.Allow[0].Port != config.Port(8096) {
		t.Errorf("allow %+v", cfg.Host.Firewall.Allow)
	}
}

// A port kept open to the LAN inside the preview range is left out of it,
// and the summary says so before the go-ahead.
func TestUpSummarySaysPreviewsSkipALANPort(t *testing.T) {
	home := isolate(t)
	key := laptopKey(t, home)
	rep := &impactReport{Impact: 1, FirstApply: true, Machine: &inventory.Inventory{Hostname: "lab"}, Items: []engine.ImpactItem{
		{Group: engine.ImpactCuts, Module: "host", Subject: "8450/tcp", Gate: true, Detail: "a Python app listens on the network now", Keep: &config.Allow{Name: "python", Port: config.Port(8450)}},
	}}
	probe := ubuntuProbe + "listen=tcp LISTEN 0 5 0.0.0.0:8450 0.0.0.0:* users:((\"python3\",pid=2,fd=3))\n"
	r := &fakeRunner{report: rep, probe: probe}
	code, out := upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--lan-ports", "8450",
		"--ssh-key", key, "--gh=false", "--skip-sign-in", "--limits", "none", "--adopt", "--yes")
	if code != 0 || !strings.Contains(out, "previews    on the tailnet; skip 8450, kept open to the LAN by host.firewall.allow (python)") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

// --yes on a terminal takes the proposed limit instead of asking, as the
// docs' keelbox up --provider local ... --yes does.
func TestUpYesTakesTheProposedLimit(t *testing.T) {
	home := isolate(t)
	key := laptopKey(t, home)
	r := &fakeRunner{report: &impactReport{Impact: 1, FirstApply: true, Machine: &inventory.Inventory{Hostname: "lab"}}, probe: listeningProbe}
	code, out := upWith(t, r, script(""), "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false",
		"--lan-ports", "none", "--ssh-key", key, "--gh=false", "--skip-sign-in", "--yes")
	if code != 0 || strings.Contains(out, "Limit the agent to") || !strings.Contains(out, "the agent gets at most 75% of CPU and memory") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

// A subject longer than the card's 10 columns widens the column for every
// line, so "docker updates" lines up with the rest.
func TestUpInUseCardFitsALongSubject(t *testing.T) {
	home := isolate(t)
	key := laptopKey(t, home)
	rep := inUseReport()
	rep.Items = append(rep.Items, engine.ImpactItem{Group: engine.ImpactRestarts, Module: "runtime", Subject: "docker updates", Detail: "each restarts the system daemon"})
	r := &fakeRunner{report: rep, probe: listeningProbe}
	_, out := upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--lan-ports", "none", "--ssh-key", key, "--yes")
	for _, want := range []string{"     docker updates  each restarts the system daemon", "  *  sam             logs in", "  *  docker          the system daemon restarts"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestExistingReviewPlan(t *testing.T) {
	home := isolate(t)
	r := &fakeRunner{report: inUseReport(), probe: listeningProbe}
	code, out := upWith(t, r, script("", "plan", "n"), "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--lan-ports", "none", "--ssh-key", laptopKey(t, home), "--gh=false", "--skip-sign-in")
	if code != 0 || !strings.Contains(out, "keelbox plan lab") || !strings.Contains(out, "show every change") || !strings.Contains(out, "admin-sudoers") || !strings.Contains(out, "nothing changed") || len(r.calls) != 0 {
		t.Fatalf("review %d: %s", code, out)
	}
}

func TestExistingSSHProviderPort(t *testing.T) {
	home := isolate(t)
	r := &fakeRunner{}
	_, out := upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5:2222", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--ssh-key", laptopKey(t, home), "--yes")
	cfg, _ := loadBox(t, "lab")
	if cfg.Target.SSH.Host != "10.0.0.5" || cfg.Target.SSH.Port != 2222 {
		t.Errorf("target %v: %s", cfg.Target.SSH, out)
	}
}

func TestExistingBlockedReview(t *testing.T) {
	home := isolate(t)
	rep := &impactReport{Impact: 1, Machine: &inventory.Inventory{SSHD: inventory.SSHD{Ports: []int{2022, 2222}}}, Items: []engine.ImpactItem{
		{Group: engine.ImpactCuts, Subject: "SSH sign-in", Gate: true, Detail: "second factor (AuthenticationMethods publickey,keyboard-interactive:pam)"},
		{Group: engine.ImpactCuts, Subject: "access check", Detail: "apply stops before changes. Check sudo sshd -T"},
	}}
	r := &fakeRunner{report: rep}
	code, out := upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5:2222", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--ssh-key", laptopKey(t, home), "--adopt", "--yes")
	if code == 0 || len(r.calls) > 0 || strings.Contains(out, "Go ahead") || !strings.Contains(out, "2022/tcp, 2222/tcp") || !strings.Contains(out, "*  SSH sign-in") || !strings.Contains(out, "keyboard-interactive:pam") {
		t.Fatalf("exit %d calls %v\n%s", code, r.calls, out)
	}
}

type accountRunner struct {
	fakeRunner
	retired, approved bool
}

func (r *accountRunner) apply(ctx context.Context, c *config.Config, o options, out, stderr io.Writer) int {
	r.approved = c.Users.Admin.ReuseExisting == "SHA256:"+strings.Repeat("a", 43) && c.Users.Agent.ReuseExisting == "SHA256:"+strings.Repeat("b", 43)
	return r.fakeRunner.apply(ctx, c, o, out, stderr)
}

func (r *accountRunner) impact(ctx context.Context, c *config.Config, o options) (impactReport, error) {
	if r.retired && o.sshUser == "root" {
		return impactReport{}, errors.New("root login disabled")
	}
	rep, err := r.fakeRunner.impact(ctx, c, o)
	for _, a := range []string{c.Users.Admin.Name, c.Users.Agent.Name} {
		if a == "admin" || a == "agent" {
			token := "SHA256:" + strings.Repeat(a[:1], 43)
			if a == "agent" {
				token = "SHA256:" + strings.Repeat("b", 43)
			}
			rep.Items = append(rep.Items, engine.ImpactItem{Group: engine.ImpactChanges, Account: a, Subject: a, Gate: true, Reuse: token, Detail: "Existing " + a + " login, SHA256:old-key", Hint: "users." + a + ".reuse_existing: " + token + " or users." + a + ".name: kb-" + a})
		}
	}
	return rep, err
}

func TestUpExistingAccountReview(t *testing.T) {
	for _, tc := range []struct {
		name         string
		input        *string
		admin, agent string
	}{
		{"script", nil, "", ""},
		{"accept both", script("y", "y"), "admin", "agent"},
		{"rename admin", script("n", "owner", "y"), "owner", "agent"},
		{"rename agent", script("y", "n", "builder"), "admin", "builder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolate(t)
			key := laptopKey(t, home)
			r := &accountRunner{}
			args := []string{"up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--ssh-key", key, "--agents", "none", "--tailscale=false", "--gh=false", "--skip-sign-in", "--yes", "--adopt"}
			code, out := upWith(t, r, tc.input, args...)
			if tc.input == nil {
				if code != 2 || !strings.Contains(out, "users.admin.reuse_existing:") || !strings.Contains(out, "users.agent.name: kb-agent") || !strings.Contains(out, "SHA256:old-key") || len(r.calls) != 0 || isRegistered("lab") {
					t.Fatalf("%d %v\n%s", code, r.calls, out)
				}
				return
			}
			if code != 0 || strings.Count(out, "Reuse ") != 2 || strings.Count(out, "account with this access? [y/N]") != 2 {
				t.Fatalf("%d\n%s", code, out)
			}
			cfg, _ := loadBox(t, "lab")
			if cfg.Users.Admin.Name != tc.admin || cfg.Target.SSH.User != tc.admin || cfg.Users.Agent.Name != tc.agent || (cfg.Users.Admin.ReuseExisting != "") != (tc.admin == "admin") || (cfg.Users.Agent.ReuseExisting != "") != (tc.agent == "agent") {
				t.Fatalf("%+v\n%s", cfg.Users, out)
			}
		})
	}
}

func TestUpResumesAccountReview(t *testing.T) {
	partWay(t, isolate(t))
	r := &accountRunner{}
	code, out := upWith(t, r, nil, "up", "lab", "--yes", "--adopt")
	if code != 2 || len(r.calls) > 0 || !strings.Contains(out, "keelbox up lab") || !strings.Contains(out, "users.admin.reuse_existing") {
		t.Errorf("unattended resume: %d %v\n%s", code, r.calls, out)
	}
	r = &accountRunner{retired: true}
	r.signed = true
	code, out = upWith(t, r, script("y", "y"), "up", "lab", "--yes")
	if code != 0 || strings.Count(out, "Reuse ") != 2 || !r.approved || len(r.calls) == 0 || r.calls[0] != "apply lab as admin" {
		t.Errorf("terminal resume: %d %v\n%s", code, r.calls, out)
	}
}

func TestUpPackageReplacementNeedsAdopt(t *testing.T) {
	key := laptopKey(t, isolate(t))
	report := inUseReport()
	report.Items = []engine.ImpactItem{{Group: engine.ImpactReplaces, Subject: "docker", Gate: true, NeedsAdopt: true, Detail: "docker.io would be removed"}}
	r := &fakeRunner{report: report}
	code, out := upWith(t, r, script("y"), "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--ssh-key", key, "--yes")
	if code != 2 || !strings.Contains(out, "keelbox up lab --provider ssh --adopt") || strings.Contains(out, "no terminal") || len(r.calls) > 0 {
		t.Fatalf("exit %d: %v\n%s", code, r.calls, out)
	}
	r = &fakeRunner{report: report}
	code, out = upWithChoices(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5:2222", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--ssh-key", key, "--outbound", "internet-only", "--yes")
	if code != 2 || !strings.Contains(out, "keelbox up lab --provider ssh --host 10.0.0.5:2222 --ssh-user ubuntu --adopt --agents none --outbound internet-only") || len(r.calls) > 0 {
		t.Fatalf("unattended replacement: exit %d: %v\n%s", code, r.calls, out)
	}
}

func TestReviewNewSSHServer(t *testing.T) {
	a := &answers{via: viaLocal, impact: &impactReport{Machine: &inventory.Inventory{SSHD: inventory.SSHD{NewServer: true, Ports: []int{22}}}}}
	out := strings.Join((&wizard{}).machineChanges(a), " ")
	if !strings.Contains(out, "OpenSSH Server") || !strings.Contains(out, "keys only") || strings.Contains(out, "After admin") {
		t.Error(out)
	}
}

func TestReviewRestrictedSSH(t *testing.T) {
	a := &answers{via: viaSSH, impact: &impactReport{Machine: &inventory.Inventory{
		SSHD: inventory.SSHD{Ports: []int{2222}},
		UFW:  inventory.UFW{Active: true, DefaultIn: "deny"},
	}}}
	a.starter.Box = "lab"
	out := strings.Join((&wizard{}).machineChanges(a), " ")
	for _, want := range []string{"tailscale0", "sudo ufw prepend allow from ADDRESS to any port 2222 proto tcp", "host.firewall.public_ssh: open", "keelbox apply lab"} {
		if !strings.Contains(out, want) {
			t.Errorf("Review omitted %q. Got %s", want, out)
		}
	}
}

func TestUpSecondComputerAllow(t *testing.T) {
	for _, saved := range []bool{true, false} {
		home := isolate(t)
		key := laptopKey(t, home)
		rep := &impactReport{Impact: 1, Box: "lab", Machine: &inventory.Inventory{}}
		// Exercise the same JSON boundary as a remote plan.
		body := `{"items":[{"module":"host","group":"cuts","subject":"8096/tcp","gate":true,"removes_allow":true,"detail":"The LAN loses access to 8096/tcp.","keep":{"Name":"media","Port":8096}}]`
		if saved {
			body += `,"applied_allow":[{"Name":"media","Port":8096},{"Port":"9000-9002","Proto":"udp","From":"192.168.1.0/24"},{"Service":"unifi"}]`
		}
		if err := json.Unmarshal([]byte(body+"}"), rep); err != nil {
			t.Fatal(err)
		}
		r := &fakeRunner{report: rep, probe: listeningProbe}
		code, out := upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "admin", "--agents", "none", "--tailscale=false", "--ssh-key", key, "--yes")
		if !saved {
			if code != 2 || len(r.calls) != 0 || !strings.Contains(out, "Cuts off:") || !strings.Contains(out, "The LAN loses access to 8096/tcp") || !strings.Contains(out, "{name: media, port: 8096}") || !strings.Contains(out, "--adopt") {
				t.Errorf("A missing saved config must leave the cut for review. Got exit %d, calls %v and %s.", code, r.calls, out)
			}
			continue
		}
		if code != exitNeedsYou || strings.Contains(out, "loses access") {
			t.Fatalf("The laptop should start with the box's permissions. Got exit %d and %s.", code, out)
		}
		cfg, _ := loadBox(t, "lab")
		want := []config.Allow{{Name: "media", Port: config.Port(8096)}, {Port: config.Ports(9000, 9002), Proto: "udp", From: "192.168.1.0/24"}, {Service: "unifi"}}
		if !slices.Equal(cfg.Host.Firewall.Allow, want) {
			t.Errorf("The laptop saved %v. Expected %v.", cfg.Host.Firewall.Allow, want)
		}
	}
}

func TestUpReviewUFWSSHOnConfiguredBox(t *testing.T) {
	home := isolate(t)
	rep := &impactReport{Impact: 1, Machine: &inventory.Inventory{}, Items: []engine.ImpactItem{
		{Group: engine.ImpactCuts, Module: "host", Subject: "SSH access", Gate: true, Detail: "UFW would block SSH from other networks."},
	}}
	r := &fakeRunner{report: rep}
	code, out := upWith(t, r, nil, "up", "lab", "--provider", "ssh", "--host", "10.0.0.5", "--ssh-user", "ubuntu", "--agents", "none", "--tailscale=false", "--ssh-key", laptopKey(t, home), "--yes")
	if code != 2 || len(r.calls) != 0 || !strings.Contains(out, "*  SSH access") || !strings.Contains(out, "--adopt") {
		t.Fatalf("Review must stop without acceptance. Got exit %d, calls %v and %s.", code, r.calls, out)
	}
}
