package modules

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// Public SSH closes once the laptop has proven it reaches sshd over the
// tailnet (docs/adr/0021-close-public-ssh.md). The proof is the run itself:
// an apply whose SSH session arrived at one of the box's Tailscale
// addresses on tailscale0, as the admin. The box records it, and keelbox
// then refuses SSH on every other address twice: UFW drops the public
// SSH rules, and sshd refuses any login whose local address is not on
// the tailnet or loopback.
const (
	PublicSSHStatusPath = "/var/lib/keelbox/public-ssh.json"
	sshdTailnetOnly     = "/etc/ssh/sshd_config.d/02-keelbox-tailnet-only.conf"
	// sshdVM is there in a VM on the owner's computer, whose start writes it.
	sshdVM = "/etc/ssh/sshd_config.d/50-keelbox-vm.conf"
)

// sshdTailnetOnlyConfig refuses every login unless the connection arrived at
// a tailnet or loopback address. It names the address ranges, not the box's
// own addresses, so a change of Tailscale address cannot lock the box.
const sshdTailnetOnlyConfig = `# Managed by keelbox: public SSH is closed (host.firewall.public_ssh).
# keelbox reached sshd over the tailnet, so logins are refused unless they
# arrive at a tailnet (100.64.0.0/10, fd7a:115c:a1e0::/48) or loopback address.
# Recovery when the tailnet is gone: https://keelbox.dev/docs/guides/public-ssh.
Match LocalAddress *,!100.64.0.0/10,!fd7a:115c:a1e0::/48,!127.0.0.0/8,!::1
	DenyUsers *
`

// sshdTailnetLANConfig is the same for public_ssh: lan, which also lets in
// logins from the LAN's private ranges (config.LANRanges), whatever address
// they arrive at: a port forwarded from the internet keeps the client's
// public address, so it is still refused.
var sshdTailnetLANConfig = `# Managed by keelbox: public SSH is closed to the internet (host.firewall.public_ssh: lan).
# keelbox reached sshd over the tailnet, so logins are refused unless they
# arrive at a tailnet (100.64.0.0/10, fd7a:115c:a1e0::/48) or loopback address,
# or come from the LAN (` + strings.Join(config.LANRanges, ", ") + `).
# Recovery when the tailnet is gone: https://keelbox.dev/docs/guides/public-ssh.
Match LocalAddress *,!100.64.0.0/10,!fd7a:115c:a1e0::/48,!127.0.0.0/8,!::1 Address *,!` + strings.Join(config.LANRanges, ",!") + `
	DenyUsers *
`

func sshdClosedConfig(c *config.Config) string {
	if c.PublicSSHMode() == config.PublicSSHLAN {
		return sshdTailnetLANConfig
	}
	return sshdTailnetOnlyConfig
}

// PublicSSHProof is how keelbox knows the admin reaches sshd over the tailnet.
type PublicSSHProof struct {
	Address string    `json:"address"` // the box's tailnet address the session arrived at
	Client  string    `json:"client"`  // the laptop's address, as sshd saw it
	User    string    `json:"user"`
	Time    time.Time `json:"time"`
}

// PublicSSHStatus is the recorded state, readable by anyone on the box
// (nothing in it is secret); the laptop reads it to set the Hetzner Cloud
// Firewall.
type PublicSSHStatus struct {
	Ports  []int           `json:"ports,omitempty"`
	State  string          `json:"state"` // open, restricted by UFW, or closed
	Reason string          `json:"reason"`
	Proof  *PublicSSHProof `json:"proof,omitempty"`
}

// ReadPublicSSHStatus reads the recorded state.
func ReadPublicSSHStatus(x system.FS) (PublicSSHStatus, bool) {
	data, err := x.ReadFile(PublicSSHStatusPath)
	if err != nil {
		return PublicSSHStatus{}, false
	}
	var st PublicSSHStatus
	if json.Unmarshal(data, &st) != nil {
		return PublicSSHStatus{}, false
	}
	return st, true
}

// sshPlan is what this run does with public SSH.
type sshPlan struct {
	closed, restricted bool
	// deferred is set when the config asks for closed but nothing proves
	// the tailnet: the step waits for proof.
	deferred string
	reason   string
	blocked  string // why UFW rules keep a LAN apply from closing SSH
	proof    *PublicSSHProof
}

func (p sshPlan) state() string {
	if p.closed {
		return "closed"
	}
	if p.restricted {
		return "restricted"
	}
	return "open"
}

// tailnetFacts are the box's Tailscale state and the addresses on tailscale0.
type tailnetFacts struct {
	running bool
	ips     []string // Tailscale's own addresses for the box
	iface   []string // addresses on tailscale0
}

func (t tailnetFacts) isTailnetAddr(a string) bool {
	addr, err := netip.ParseAddr(a)
	if err != nil {
		return false
	}
	a = addr.Unmap().String()
	return contains(t.ips, a) && contains(t.iface, a)
}

// TailnetSelf is the box's own entry in `tailscale status --json`.
type TailnetSelf struct {
	BackendState string
	DNSName      string
	IPs          []string
}

// ReadTailnetSelf asks tailscaled for the box's state and addresses.
func ReadTailnetSelf(ctx context.Context, x system.Executor) TailnetSelf {
	out, _ := system.Output(ctx, x, system.C("tailscale", "status", "--json"))
	return ParseTailnetSelf(out)
}

// ParseTailnetSelf reads `tailscale status --json`.
func ParseTailnetSelf(out string) TailnetSelf {
	var st struct {
		BackendState string
		Self         struct {
			DNSName      string
			TailscaleIPs []string
		}
	}
	if json.Unmarshal([]byte(out), &st) != nil {
		return TailnetSelf{}
	}
	return TailnetSelf{BackendState: st.BackendState, DNSName: strings.TrimSuffix(st.Self.DNSName, "."), IPs: st.Self.TailscaleIPs}
}

func readTailnetFacts(ctx context.Context, e *engine.Env) tailnetFacts {
	self := ReadTailnetSelf(ctx, e.X)
	f := tailnetFacts{running: self.BackendState == "Running", ips: self.IPs}
	out, err := system.Output(ctx, e.X, system.C("ip", "-j", "addr", "show", "dev", "tailscale0"))
	if err != nil {
		return f
	}
	var links []struct {
		AddrInfo []struct {
			Local string `json:"local"`
		} `json:"addr_info"`
	}
	if json.Unmarshal([]byte(out), &links) == nil {
		for _, l := range links {
			for _, a := range l.AddrInfo {
				f.iface = append(f.iface, a.Local)
			}
		}
	}
	return f
}

// parseSSHConnection splits $SSH_CONNECTION into the client and the local
// (server) address.
func parseSSHConnection(s string) (client, server string, ok bool) {
	f := strings.Fields(s)
	if len(f) != 4 {
		return "", "", false
	}
	c, err1 := netip.ParseAddr(f[0])
	sv, err2 := netip.ParseAddr(f[2])
	if err1 != nil || err2 != nil {
		return "", "", false
	}
	return c.Unmap().String(), sv.Unmap().String(), true
}

// planPublicSSH decides, from the config, the tailnet, the recorded proof
// and the session this run came over, whether public SSH is closed.
func planPublicSSH(ctx context.Context, e *engine.Env) sshPlan {
	if inVM(e.X) {
		return sshPlan{reason: "nothing outside that host but the tailnet leads to a VM's sshd"}
	}
	mode := e.Cfg.PublicSSHMode()
	if mode == config.PublicSSHOpen {
		return sshPlan{reason: "host.firewall.public_ssh is open"}
	}
	if !e.Cfg.Tailscale() {
		return sshPlan{reason: "access.tailscale is disabled"}
	}
	rec, _ := ReadPublicSSHStatus(e.X)
	t := readTailnetFacts(ctx, e)
	p := decidePublicSSH(mode, t, rec.Proof, e.SSHConnection, e.Facts.InvokingUser, e.Cfg.Users.Admin.Name, time.Now().UTC())
	if !p.closed && p.deferred == "" {
		p.reason = rec.opening() + " because " + p.reason + ". To close it, " + closeSSH(e, t.running)
	}
	client, server, over := parseSSHConnection(e.SSHConnection)
	if mode != config.PublicSSHLAN || !p.closed || !over || t.isTailnetAddr(server) || !e.Cfg.FirewallEnabled() {
		return p
	}
	// The LAN exception in sshd is not enough. The ordered rules for
	// this peer must admit a new connection even without our public
	// rule. Do not rely on a LAN rule that has yet to be installed.
	port, _ := strconv.Atoi(strings.Fields(e.SSHConnection)[3])
	s, err := readUFW(ctx, e)
	if err == nil && !s.unreadable {
		if allowed, _ := s.admits(e, port, true, false, false); allowed {
			return p
		}
	}
	blocked := fmt.Sprintf("UFW may block %s to %s on %d/tcp after closure. Check sudo ufw show added.", client, server, port)
	return sshPlan{reason: rec.opening() + " because " + blocked, blocked: blocked}
}

func (st PublicSSHStatus) opening() string {
	switch st.State {
	case "closed":
		return "public SSH reopens"
	case "open":
		return "public SSH stays open"
	}
	return "public SSH is open"
}

// decidePublicSSH is planPublicSSH's rule, without the box:
//   - A run whose session arrived at the box's tailnet address, as the
//     admin, proves the tailnet: public SSH closes (auto and closed).
//   - A run that arrived at any other address shows the laptop is not
//     using the tailnet: auto opens public SSH again and forgets the proof;
//     lan retains a valid proof on the LAN, subject to the UFW check
//     above. Closed retains an existing proof.
//   - A run on the box itself keeps an earlier proof while the tailnet is
//     up and the address is still the box's. With the tailnet down, auto
//     opens public SSH (so the box stays reachable) and closed stays closed.
func decidePublicSSH(mode config.PublicSSHMode, t tailnetFacts, rec *PublicSSHProof, sshConn, invoking, admin string, now time.Time) sshPlan {
	recValid := rec != nil && rec.User == admin && t.running && t.isTailnetAddr(rec.Address)
	keep := func(reason string) sshPlan { return sshPlan{closed: true, reason: reason, proof: rec} }
	wait := func(reason string) sshPlan {
		return sshPlan{deferred: reason, reason: reason, proof: rec}
	}
	client, server, over := parseSSHConnection(sshConn)
	if over && t.running && t.isTailnetAddr(server) && invoking == admin {
		return sshPlan{closed: true, reason: fmt.Sprintf("%s reached sshd over the tailnet at %s", admin, server),
			proof: &PublicSSHProof{Address: server, Client: client, User: admin, Time: now}}
	}
	if mode == config.PublicSSHLAN && sshConn != "" && !over {
		return sshPlan{reason: "the SSH connection addresses are unknown"}
	}
	if mode != config.PublicSSHClosed && over && t.running && !t.isTailnetAddr(server) {
		// A forwarded internet connection can arrive at a private
		// address. Both ends must be in the ranges sshd keeps.
		if mode == config.PublicSSHLAN && recValid && lanSource(client) && lanSource(server) {
			return keep("this connection from " + client + " to " + server + " uses the LAN and the tailnet proof still holds")
		}
		return sshPlan{reason: "this run reached sshd from " + client + " at " + server + " outside the proven path"}
	}
	switch {
	case recValid:
		return keep(fmt.Sprintf("%s reached sshd over the tailnet at %s on %s", rec.User, rec.Address, rec.Time.Format("2006-01-02")))
	case mode == config.PublicSSHClosed && rec != nil && rec.User == admin && !t.running:
		return keep("host.firewall.public_ssh is closed; the tailnet is down, so the box is reachable only from its provider's console")
	case mode == config.PublicSSHClosed:
		return wait("host.firewall.public_ssh is closed, but keelbox has not reached sshd over the tailnet yet: run keelbox apply from a machine on the tailnet")
	case !t.running:
		return sshPlan{reason: "the box is not on the tailnet"}
	}
	return sshPlan{reason: "keelbox has not reached sshd over the tailnet yet"}
}

// checkSSHD asks sshd whether it accepts its settings. It refuses to run
// without /run/sshd, which ssh.service makes when it starts: with socket
// activation that waits for the first connection after a boot.
func checkSSHD(ctx context.Context, e *engine.Env) error {
	_ = e.X.MkdirAll("/run/sshd", 0o755, "root", "root")
	_, err := e.X.Run(ctx, system.C("sshd", "-t"))
	return err
}

// reloadSSHD reloads a running sshd. With socket activation and no daemon
// running, the next connection reads the new config by itself.
func reloadSSHD(ctx context.Context, e *engine.Env) error {
	for _, unit := range []string{"ssh.service", "sshd.service"} {
		if system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", unit)) {
			_, err := e.X.Run(ctx, system.C("systemctl", "reload", unit))
			return err
		}
	}
	return nil
}

// sshdTailnetOnlyStep writes the sshd drop-in while public SSH is closed and
// removes it otherwise.
func sshdTailnetOnlyStep() engine.Step {
	present := func(e *engine.Env) engine.Step {
		return engine.FileStep("sshd-tailnet-only", engine.File{
			Path: sshdTailnetOnly, Content: []byte(sshdClosedConfig(e.Cfg)), Mode: 0o644,
			Validate: validateSSHD,
			OnChange: reloadSSHD,
		})
	}
	return engine.Step{
		Name: "sshd-tailnet-only", NeedsAdminSSH: true,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			if planPublicSSH(ctx, e).closed {
				return present(e).Check(ctx, e)
			}
			st, err := e.X.Stat(sshdTailnetOnly)
			if err != nil || !st.Exists {
				return engine.Converged(), err
			}
			return engine.Pending("Remove the sshd address restriction in %s.", sshdTailnetOnly), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			if planPublicSSH(ctx, e).closed {
				if client, server, over := parseSSHConnection(e.SSHConnection); over && e.Cfg.PublicSSHMode() == config.PublicSSHClosed {
					// An earlier proof still holds, but this session would lose
					// its way back in. The LAN keeps access until a tailnet run.
					// Not only the admin's: a deferred step would still let the
					// firewall step remove the LAN rules.
					addr, err := netip.ParseAddr(server)
					if (err != nil || !addr.Unmap().IsLoopback()) && !readTailnetFacts(ctx, e).isTailnetAddr(server) {
						return fmt.Errorf("host.firewall.public_ssh: closed would refuse your own connection from %s. SSH stays as it was. Run keelbox apply %s over Tailscale", client, e.Cfg.Box)
					}
				}
				if err := requireAdmin(e); err != nil {
					return err
				}
				return present(e).Apply(ctx, e)
			}
			if err := e.X.Remove(sshdTailnetOnly); err != nil {
				return err
			}
			return reloadSSHD(ctx, e)
		},
	}
}

// publicSSHStateStep records the decision, with its proof, for doctor, the
// laptop (which sets the Hetzner Cloud Firewall from it) and later runs on
// the box. It defers while the config asks for closed without a proof.
func publicSSHStateStep() engine.Step {
	plan := func(ctx context.Context, e *engine.Env, ports []int) (sshPlan, error) {
		p := planPublicSSH(ctx, e)
		if !p.closed && e.Cfg.FirewallEnabled() {
			s, err := readUFW(ctx, e)
			if err != nil {
				return p, err
			}
			// The firewall step opens ports without an owner policy.
			s.active, s.denyIn = true, true
			kept := slices.DeleteFunc(slices.Clone(ports), func(port int) bool {
				return !slices.Contains(s.ssh, port) && !s.ownerSSH(port)
			})
			_, drop := allowDiff(wantAllow(e, ports...), managedAllows(s.added))
			s.rules = s.remainingRules(drop)
			if note := s.sshRestriction(kept, false); note != "" {
				p.restricted, p.reason = true, note
			}
		}
		return p, nil
	}
	same := func(cur PublicSSHStatus, ok bool, p sshPlan, ports []int) bool {
		if !ok || !slices.Equal(cur.Ports, ports) || cur.State != p.state() || (cur.Proof == nil) != (p.proof == nil) {
			return false
		}
		if p.restricted && cur.Reason != p.reason {
			return false
		}
		return cur.Proof == nil || (cur.Proof.Address == p.proof.Address && cur.Proof.User == p.proof.User)
	}
	return engine.Step{
		Name: "public-ssh-state",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			ports, err := sshPorts(ctx, e)
			if err != nil {
				return engine.Status{}, err
			}
			p, err := plan(ctx, e, ports)
			if err != nil {
				return engine.Status{}, err
			}
			cur, ok := ReadPublicSSHStatus(e.X)
			switch {
			case cur.State == "closed" && !p.closed && !inVM(e.X):
				return engine.Pending("%s", strings.TrimSpace(reopenMessage(ctx, e, reopenSSH, p.state())+" "+p.blocked)), nil
			case !same(cur, ok, p, ports):
				return engine.Pending("record public SSH %s: %s", p.state(), p.reason), nil
			case p.deferred != "":
				return engine.Pending("close public SSH: %s", p.deferred), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			ports, err := sshPorts(ctx, e)
			if err != nil {
				return err
			}
			p, err := plan(ctx, e, ports)
			if err != nil {
				return err
			}
			if cur, ok := ReadPublicSSHStatus(e.X); !same(cur, ok, p, ports) {
				data, err := json.MarshalIndent(PublicSSHStatus{Ports: ports, State: p.state(), Reason: p.reason, Proof: p.proof}, "", "  ")
				if err != nil {
					return err
				}
				if err := e.X.MkdirAll("/var/lib/keelbox", 0o755, "root", "root"); err != nil {
					return err
				}
				if err := e.X.WriteFile(PublicSSHStatusPath, append(data, '\n'), 0o644, "root", "root"); err != nil {
					return err
				}
			}
			if p.deferred != "" {
				return engine.Defer("%s", p.deferred)
			}
			return nil
		},
	}
}

const reopenSSH = "This apply reopens SSH"

// SSHOpenAgain starts the result line the laptop follows, including on resume.
const SSHOpenAgain = "SSH is open again"

// PublicSSHResult compares the recorded outcome with the state before apply.
func PublicSSHResult(ctx context.Context, e *engine.Env, wasClosed bool) string {
	if !wasClosed || inVM(e.X) {
		return ""
	}
	st, _ := ReadPublicSSHStatus(e.X)
	if st.State != "open" && st.State != "restricted" {
		return ""
	}
	return reopenMessage(ctx, e, SSHOpenAgain, st.State)
}

func reopenMessage(ctx context.Context, e *engine.Env, lead, state string) string {
	access := " to the internet."
	if !e.Cfg.FirewallEnabled() {
		access = " to every network your own firewall admits."
	} else if state == "restricted" {
		access = " subject to your UFW rules."
	}
	return lead + access + " To close it again, " + closeSSH(e, TailscaleRunning(ctx, e))
}

func closeSSH(e *engine.Env, running bool) string {
	var steps []string
	if !e.Cfg.Tailscale() {
		steps = append(steps, "set access.tailscale.enabled: true")
	}
	if e.Cfg.PublicSSHMode() == config.PublicSSHOpen {
		steps = append(steps, "set host.firewall.public_ssh: auto")
	}
	if !running && e.Cfg.Access.Tailscale.AuthKeyFile == "" {
		steps = append(steps, "run keelbox login "+e.Cfg.Box+" tailscale")
	}
	steps = append(steps, "run keelbox apply "+e.Cfg.Box+" from a computer on your tailnet.")
	return strings.Join(steps, ", then ")
}

// PublicSSHClosed reports whether the box has closed public SSH, as recorded.
func PublicSSHClosed(e *engine.Env) bool {
	st, ok := ReadPublicSSHStatus(e.X)
	return ok && st.State == "closed"
}

// inVM reports whether the box is a VM on its owner's computer. Outside the
// tailnet, only a port of the host's own loopback leads to its sshd, so there
// is no public SSH to close.
func inVM(x system.FS) bool {
	fi, err := x.Stat(sshdVM)
	return err == nil && fi.Exists
}

// PublicSSHOpen says who reaches sshd while public SSH is open.
func PublicSSHOpen(x system.FS) string {
	if inVM(x) {
		return "open (to the host it runs on)"
	}
	return "open subject to firewall rules"
}

// A private source is within the LAN exception only if the entire
// prefix fits. A destination on a private network can still receive NAT.
func lanSource(src string) bool {
	if ip, err := netip.ParseAddr(src); err == nil {
		return ip.IsPrivate()
	}
	p, err := netip.ParsePrefix(src)
	return err == nil && slices.ContainsFunc(config.LANRanges, func(block string) bool {
		lan := netip.MustParsePrefix(block)
		return p.Bits() >= lan.Bits() && lan.Contains(p.Addr())
	})
}

func (s ufwState) ownerOpen(port int, lan bool) bool {
	for _, r := range s.rules {
		if r.Unknown || !r.TCP(port) || r.Interface == "tailscale0" || s.localOnly(r) || managedInbound(r) || lan && lanSource(r.From) {
			continue
		}
		if r.Action == "allow" || r.Action == "limit" {
			return true
		}
	}
	return false
}

// verifyPublicSSH reports the state, and when closed checks UFW and sshd
// enforce it.
func verifyPublicSSH(ctx context.Context, e *engine.Env) []engine.Finding {
	ports, err := sshPorts(ctx, e)
	if err != nil {
		return []engine.Finding{fail("host", "public-ssh", err.Error()+", then keelbox apply "+e.Cfg.Box)}
	}
	p := planPublicSSH(ctx, e)
	mode := e.Cfg.PublicSSHMode()
	lan := mode == config.PublicSSHLAN
	var s ufwState
	if e.Cfg.FirewallEnabled() {
		s, err = readUFW(ctx, e)
		s.unreadable = s.unreadable || err != nil
	}
	var restriction string
	if s.active && s.denyIn {
		restriction = s.sshRestriction(ports, p.closed && lan)
	}
	if s.unreadable {
		restriction = "Cannot read UFW. Check sudo ufw status verbose, then run keelbox apply " + e.Cfg.Box + "."
	}
	if !p.closed {
		if restriction != "" {
			if s.unreadable || p.deferred != "" {
				return []engine.Finding{fail("host", "public-ssh", strings.TrimSpace(restriction+" "+p.deferred))}
			}
			return []engine.Finding{warn("host", "public-ssh", restriction)}
		}
		if mode == config.PublicSSHOpen || !e.Cfg.Tailscale() || inVM(e.X) {
			return []engine.Finding{ok("host", "public-ssh", PublicSSHOpen(e.X)+": "+p.reason)}
		}
		finding := warn
		if p.deferred != "" {
			finding = fail
		}
		detail := "public SSH is open until the admin connects over the tailnet. From a machine on the tailnet, run keelbox apply " + e.Cfg.Box
		if !TailscaleRunning(ctx, e) {
			detail = "public SSH is open because the box is not on the tailnet. To close it, " + TailnetJoin(e)
			if e.SSHConnection == "" {
				detail += ", then from the tailnet run keelbox apply " + e.Cfg.Box
			}
		}
		return []engine.Finding{finding("host", "public-ssh", detail)}
	}
	closed := "closed: "
	if lan && restriction != "" {
		closed = "closed to the internet. LAN access depends on UFW. "
	} else if lan {
		closed = "closed to the internet, open to the LAN where UFW permits it: "
	}
	out := []engine.Finding{ok("host", "public-ssh", closed+p.reason)}
	if e.Cfg.FirewallEnabled() {
		if s.unreadable {
			out = append(out, fail("host", "public-ssh-firewall", restriction))
		} else if len(s.ssh) > 0 {
			var fixes []string
			for _, port := range s.ssh {
				fixes = append(fixes, fmt.Sprintf("sudo ufw delete allow %d/tcp", port))
			}
			out = append(out, fail("host", "public-ssh-firewall", "The UFW rule marked 'keelbox ssh' still admits "+sshPortList(s.ssh)+" from anywhere. After confirming tailnet access, run "+strings.Join(fixes, " && ")))
		} else if open := slices.DeleteFunc(slices.Clone(ports), func(p int) bool { return !s.ownerOpen(p, lan) }); len(open) > 0 {
			detail := "Your UFW rules still admit traffic on " + sshPortList(open) + " where sshd refuses logins. Check sudo ufw show added."
			for _, port := range open {
				rule := fmt.Sprintf("allow %d/tcp", port)
				if strings.Contains("\n"+s.added+"\n", "\nufw "+rule+"\n") {
					detail += " If 'ufw " + rule + "' was your temporary recovery rule, confirm a tailnet login before running sudo ufw delete " + rule + "."
				}
			}
			out = append(out, warn("host", "public-ssh-firewall", detail+" To allow logins under your rules, set host.firewall.public_ssh: open and run keelbox apply "+e.Cfg.Box))
		} else if lan && restriction != "" {
			out = append(out, warn("host", "public-ssh-firewall", restriction))
		} else {
			out = append(out, ok("host", "public-ssh-firewall", map[bool]string{false: "ufw admits SSH only on tailscale0", true: "ufw admits SSH only on tailscale0 and from the LAN"}[lan]))
		}
	}
	admin := e.Cfg.Users.Admin.Name
	for _, port := range ports {
		public, pubErr := system.SSHDConfig(ctx, e.X, "-C", "user="+admin+",host=keelbox-check,addr=192.0.2.1,laddr=192.0.2.2,lport="+fmt.Sprint(port))
		tailnet, tailErr := system.SSHDConfig(ctx, e.X, "-C", "user="+admin+",host=keelbox-check,addr=100.64.0.1,laddr="+p.proof.Address+",lport="+fmt.Sprint(port))
		fromLAN := ""
		var lanErr error
		if lan {
			fromLAN, lanErr = system.SSHDConfig(ctx, e.X, "-C", "user="+admin+",host=keelbox-check,addr=192.168.1.10,laddr=192.0.2.2,lport="+fmt.Sprint(port))
		}
		switch {
		case pubErr != nil || tailErr != nil || lanErr != nil:
			out = append(out, fail("host", "public-ssh-sshd", fmt.Sprintf("cannot read sshd on %d/tcp. Check sudo sshd -T, then keelbox apply %s", port, e.Cfg.Box)))
		case lan && strings.Contains(fromLAN, "denyusers *"):
			out = append(out, fail("host", "public-ssh-sshd", "sshd refuses private addresses despite host.firewall.public_ssh: lan. To restore access, "+adminApply(e)))
		case strings.Contains(public, "denyusers *") && !strings.Contains(tailnet, "denyusers *"):
			if lan && restriction != "" {
				out = append(out, ok("host", "public-ssh-sshd", "sshd refuses internet logins. LAN access depends on UFW."))
				continue
			}
			out = append(out, ok("host", "public-ssh-sshd", map[bool]string{false: "sshd refuses logins that do not arrive over the tailnet or loopback", true: "sshd refuses logins that do not arrive over the tailnet or loopback, or come from the LAN"}[lan]))
		default:
			out = append(out, fail("host", "public-ssh-sshd", "sshd's effective config does not refuse logins on public addresses. To restore the restriction, "+adminApply(e)))
		}
	}
	return out
}
