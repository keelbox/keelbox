package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/modules"
)

// Reaching the box over the tailnet, and closing public SSH once that works
// (docs/adr/0021-close-public-ssh.md). The laptop remembers the tailnet
// address it reached the box at, next to its known_hosts, and connects
// there first; target.ssh.tailnet_host overrides it.

// boxRecord is what this laptop knows about reaching a box over the tailnet.
type boxRecord struct {
	TailnetHost string    `json:"tailnet_host" yaml:"tailnet_host"`
	TailnetPort int       `json:"tailnet_port" yaml:"tailnet_port"`
	TailnetName string    `json:"tailnet_name,omitempty" yaml:"tailnet_name,omitempty"`
	Reached     time.Time `json:"reached" yaml:"reached"`
}

func recordPath(cfg *config.Config) string {
	return filepath.Join(filepath.Dir(knownHosts(cfg)), "boxes", cfg.Box+".json")
}

func loadRecord(cfg *config.Config) (boxRecord, bool) {
	data, err := os.ReadFile(recordPath(cfg))
	if err != nil {
		return boxRecord{}, false
	}
	var r boxRecord
	if json.Unmarshal(data, &r) != nil || r.TailnetHost == "" {
		return boxRecord{}, false
	}
	return r, true
}

func saveRecord(cfg *config.Config, r boxRecord) error {
	p := recordPath(cfg)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return durable.WriteFile(p, append(data, '\n'), 0o600)
}

func forgetRecord(cfg *config.Config) { _ = os.Remove(recordPath(cfg)) }

// tailnetAddr is where to try the box over the tailnet: the configured
// target.ssh.tailnet_host, or the address this laptop last reached it at.
// A VM on this computer is always reached at its own port.
func tailnetAddr(cfg *config.Config) (addr, bool) {
	if r, _ := vmOf(cfg); r != nil {
		return addr{}, false
	}
	if h, p := cfg.TailnetHostPort(); h != "" {
		return addr{h, p}, true
	}
	if r, ok := loadRecord(cfg); ok {
		port := r.TailnetPort
		if port == 0 {
			port = cfg.Target.SSH.Port
		}
		return addr{r.TailnetHost, port}, true
	}
	return addr{}, false
}

func knownHostsName(a addr) string {
	if a.port == 0 || a.port == 22 {
		return a.host
	}
	return "[" + a.host + "]:" + strconv.Itoa(a.port)
}

// dialable reports whether something accepts TCP connections at a.
func dialable(ctx context.Context, a addr, timeout time.Duration) error {
	d := net.Dialer{Timeout: timeout}
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(a.host, strconv.Itoa(a.port)))
	if err != nil {
		return err
	}
	return c.Close()
}

// reach picks the address for this run: the tailnet address when one is
// known, its host keys are pinned (copied from the public address, so
// nothing new is trusted) and it accepts a connection; otherwise the public
// address.
func reach(ctx context.Context, cfg *config.Config, public addr, stderr io.Writer) addr {
	if !cfg.Tailscale() {
		return public
	}
	t, ok := tailnetAddr(cfg)
	if !ok || t == public {
		return public
	}
	s := sshTarget(cfg, t, options{}, io.Discard, io.Discard)
	if public.host != "" {
		_ = s.CopyPinsFrom(pinnedAs(cfg, public))
	}
	if !s.IsKnown() && public.host != "" {
		return public // never ask the user to trust a key for the tailnet name
	}
	err := dialable(ctx, t, 8*time.Second)
	if err == nil {
		s.Connected(ctx)
		return t
	}
	if public.host == "" {
		return t
	}
	notef(stderr, "no answer over the tailnet at %s (%v); trying the public address %s", t, err, public)
	return public
}

// pickTailnetIP is the address to reach a box at on the tailnet: its first
// IPv4 Tailscale address, else its first one.
func pickTailnetIP(ips []string) string {
	for _, ip := range ips {
		if a, err := netip.ParseAddr(ip); err == nil && a.Is4() {
			return ip
		}
	}
	if len(ips) > 0 {
		return ips[0]
	}
	return ""
}

// closeOverTailnet runs after an apply that reached the box over its public
// address. If the box is on the tailnet and this machine reaches its sshd
// there as the admin, it applies again over the tailnet: that apply is the
// proof the box needs to close public SSH. Otherwise it says why it could
// not do that. A failure to reach the tailnet is not an error.
func closeOverTailnet(ctx context.Context, cfg *config.Config, public addr, o options, stdout, stderr io.Writer) (int, addr) {
	vm := cfg.Target.Provider == config.ProviderVM
	if !cfg.Tailscale() || !vm && cfg.PublicSSHMode() == config.PublicSSHOpen {
		return 0, public
	}
	// Reached over the tailnet already (target.ssh.host is the tailnet
	// name, say): that apply was the proof.
	port := cfg.Target.SSH.Port
	var state string
	if !vm {
		if st, err := boxPublicSSH(ctx, cfg, public); err == nil {
			state = st.State
			if st.State == "closed" {
				return 0, public
			}
			// A router may translate the public port. Use a local listener on the tailnet.
			if len(st.Ports) > 0 && !slices.Contains(st.Ports, port) {
				port = st.Ports[0]
			}
		}
	}
	open := func(why string) (int, addr) {
		// A reopening was already reported by the apply itself.
		if o.sshReopened != nil && !*o.sshReopened {
			switch {
			case !cfg.FirewallEnabled():
				why = "SSH is open to every network your own firewall admits. " + why
			case state == "restricted":
				why = "SSH is open subject to your UFW rules. " + why
			case state == "open":
				why = "public SSH stays open. " + why
			}
		}
		say(stdout, o.style, o.style.Bang(), why)
		return 0, public
	}
	admin := o
	admin.sshUser, admin.askSudo = cfg.Users.Admin.Name, false
	pub := sshTarget(cfg, public, o, io.Discard, io.Discard)
	out, err := pub.Output(ctx, "tailscale status --json 2>/dev/null || true")
	self := modules.ParseTailnetSelf(out)
	if vm {
		// Nothing outside the host leads to a VM's sshd: there is nothing to
		// close, and only the tailnet is news.
		if rec := selfRecord(self, cfg.Target.SSH.Port); rec != nil {
			if err := saveRecord(cfg, *rec); err != nil {
				notef(stderr, "could not record the VM's tailnet address. Try keelbox login %s tailscale", cfg.Box)
			}
		} else if err == nil && self.BackendState != "Running" && !o.inUp {
			say(stdout, o.style, o.style.Bang(), fmt.Sprintf("%s is not on your tailnet yet, so only this computer reaches it: keelbox login %s tailscale", cfg.Box, cfg.Box))
		}
		return 0, public
	}
	if err != nil {
		return open(fmt.Sprintf("Could not read the box's tailnet state (%v). Check tailscale status on the box, then run keelbox apply %s.", err, cfg.Box))
	}
	if self.BackendState != "Running" {
		if o.upLast {
			return 0, public // the Tailscale sign-in was skipped; Ready says so
		}
		next := fmt.Sprintf(" Run keelbox login %s tailscale, then keelbox apply %s from a computer on your tailnet.", cfg.Box, cfg.Box)
		if o.inUp {
			next = " Sign in to Tailscale on both computers to let keelbox up close public SSH."
		}
		return open("The box is not on the tailnet yet." + next)
	}
	t, ok := addr{}, false
	if h, p := cfg.TailnetHostPort(); h != "" {
		t, ok = addr{h, p}, true
	} else if ip := pickTailnetIP(self.IPs); ip != "" {
		t, ok = addr{ip, port}, true
	}
	if !ok {
		return open("The box reports no tailnet address. Check tailscale status on the box, then run keelbox apply " + cfg.Box + ".")
	}
	ts := sshTarget(cfg, t, admin, stdout, stderr)
	if err := ts.CopyPinsFrom(pinnedAs(cfg, public)); err != nil {
		fail(stderr, err)
		return 1, public
	}
	// Right after joining, the tailnet path can take a few seconds.
	var derr error
	for i := 0; i < 4; i++ {
		if derr = dialable(ctx, t, 5*time.Second); derr == nil {
			break
		}
		select {
		case <-ctx.Done():
			return 1, public
		case <-time.After(time.Second):
		}
	}
	if derr == nil {
		ts.Connected(ctx)
		derr = ts.WaitReachable(ctx, 30*time.Second)
	}
	if derr != nil {
		return open(fmt.Sprintf("The box is on the tailnet at %s, but this machine cannot reach its sshd there (%v).\n"+
			"  Join this machine to the same tailnet or set target.ssh.tailnet_host, then run keelbox apply %s.", t, derr, cfg.Box))
	}
	if err := saveRecord(cfg, boxRecord{TailnetHost: t.host, TailnetPort: t.port, TailnetName: self.DNSName, Reached: time.Now().UTC()}); err != nil {
		notef(stderr, "warning: could not record the tailnet address: %v", err)
	}
	fmt.Fprintln(stdout)
	say(stdout, o.style, o.style.Tick(), fmt.Sprintf("reached sshd over the tailnet at %s; applying over the tailnet, which closes public SSH", t))
	return runSSH(ctx, "apply", cfg, t, admin, stdout, stderr), t
}

// boxPublicSSH reads the box's recorded public SSH state over a.
func boxPublicSSH(ctx context.Context, cfg *config.Config, a addr) (modules.PublicSSHStatus, error) {
	out, err := sshTarget(cfg, a, options{}, io.Discard, io.Discard).Output(ctx, "cat "+modules.PublicSSHStatusPath+" 2>/dev/null || true")
	if err != nil {
		return modules.PublicSSHStatus{}, err
	}
	var st modules.PublicSSHStatus
	if strings.TrimSpace(out) == "" {
		return modules.PublicSSHStatus{State: "open"}, nil
	}
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		return modules.PublicSSHStatus{}, fmt.Errorf("read %s: %w", modules.PublicSSHStatusPath, err)
	}
	if st.State != "open" && st.State != "restricted" && st.State != "closed" {
		return modules.PublicSSHStatus{}, fmt.Errorf("unknown public SSH state. Run keelbox apply %s", cfg.Box)
	}
	for _, port := range st.Ports {
		if port < 1 || port > 65535 {
			return modules.PublicSSHStatus{}, fmt.Errorf("invalid SSH port recorded. Check sudo sshd -T and run keelbox apply %s", cfg.Box)
		}
	}
	return st, nil
}
