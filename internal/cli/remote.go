package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/ui"
	"github.com/keelbox/keelbox/internal/version"
)

// addr is where keelbox reaches the box's sshd.
type addr struct {
	host string
	port int
}

func (a addr) String() string {
	if a.port == 0 || a.port == 22 {
		return a.host
	}
	return net.JoinHostPort(a.host, strconv.Itoa(a.port))
}

func sshTarget(cfg *config.Config, a addr, o options, stdout, stderr io.Writer) *provider.SSH {
	return sshTargetFor(questionCtx(), cfg, a, o, stdout, stderr)
}

// A shell used for an invitation has a shorter deadline than the command.
func sshTargetFor(ctx context.Context, cfg *config.Config, a addr, o options, stdout, stderr io.Writer) *provider.SSH {
	s := provider.FromConfig(cfg)
	s.Host = a.host
	if a.port != 0 {
		s.Port = a.port
	}
	s.Stdout, s.Stderr = stdout, stderr
	s.Binary = o.binary
	if o.sshUser != "" {
		s.User = o.sshUser
	}
	if r, _ := vmOf(cfg); r != nil && a == loopback(r) {
		s.HostKeyAlias = r.Alias()
	}
	s.AskSudo = o.askSudo
	s.Outside = outsideAddrs(cfg, o)
	if prompt.IsTerminal(os.Stdin) {
		questions := o.promptOutput(stdout, stderr)
		s.ConfirmKeys = func(host string, offered []provider.HostKey) bool {
			return confirmHostKeys(terminalPrompt(ctx, questions, o.style), questions, host, offered)
		}
		s.Vouched = func(host string, keys []provider.HostKey, why string) {
			var fps []string
			for _, k := range keys {
				fps = append(fps, k.Fingerprint())
			}
			sayAsIs(questions, o.style, o.style.Tick(), fmt.Sprintf("Pinned %s's host key %s: %s.", host, strings.Join(fps, ", "), why))
		}
	}
	return s
}

// outsideAddrs is where the box is reached outside the tailnet: the
// configured target.ssh.host and, for a cloud box, the public address its
// provider reports. A run over the tailnet tells the box these as well as
// the address it connected to, so the box refuses the agent's SSH to its
// public address whichever way keelbox came in
// (docs/adr/0069-agent-ssh-to-outside-addresses.md).
func outsideAddrs(cfg *config.Config, o options) []provider.Addr {
	var out []provider.Addr
	for _, h := range []string{cfg.Target.SSH.Host, o.publicIP} {
		if h != "" {
			out = append(out, provider.Addr{Host: h, Port: cfg.Target.SSH.Port})
		}
	}
	return out
}

func remoteExtra(o options) []string {
	var extra []string
	if o.set["allow"] {
		extra = append(extra, "--allow", o.allow)
	}
	if o.set["remove"] {
		extra = append(extra, "--remove", o.remove)
	}
	if o.internetOnly {
		extra = append(extra, "--internet-only")
	}
	if o.open {
		extra = append(extra, "--open")
	}
	if o.networkOpen {
		extra = append(extra, "--"+networkOpenFlag)
	}
	if o.verbose {
		extra = append(extra, "--verbose")
	}
	if o.allowDowngrade {
		extra = append(extra, "--allow-downgrade")
	}
	if o.adopt {
		extra = append(extra, "--adopt")
	} else if o.acceptImpact {
		extra = append(extra, "--accept-impact")
	}
	if o.removeKeys {
		extra = append(extra, "--remove-keys")
	}
	if o.impact {
		extra = append(extra, "--impact")
	}
	if o.json {
		extra = append(extra, "--json")
	}
	if o.list {
		extra = append(extra, "--list")
	}
	if o.overwrite {
		extra = append(extra, "--overwrite")
	}
	if o.target != "" {
		extra = append(extra, "--target", o.target)
	}
	if o.removeUnreadable != "" {
		extra = append(extra, "--remove-unreadable", o.removeUnreadable)
	}
	if o.snapshot != "" {
		extra = append(extra, o.snapshot)
	}
	if o.request != "" {
		extra = append(extra, o.request)
	}
	if o.all {
		extra = append(extra, "--all") // requests and approve; status --all never reaches a box
	}
	if o.sub != "" {
		extra = append(extra, o.sub)
	}
	if o.channel != "" {
		extra = append(extra, "--channel", o.channel)
	}
	for _, f := range [][2]string{{"--show", o.show}, {"--delete", o.del}} {
		if f[1] != "" {
			extra = append(extra, f[0], f[1])
		}
	}
	return extra
}

// A second apply proves that the admin can log in and use sudo. An
// explicit bootstrap login promises this handover. A configured login
// remains usable even when this computer has no key for the admin.
func confirmAdmin(ctx context.Context, cfg *config.Config, a addr, o options, stdout, stderr io.Writer) (code int, deferred bool) {
	configured := o.sshUser == ""
	o.sshUser, o.askSudo = cfg.Users.Admin.Name, false
	var log bytes.Buffer
	out, errOut := stdout, stderr
	style := o.style
	brief := style.Live && !o.verbose
	if brief {
		fmt.Fprint(stdout, o.style.Section("Access"))
		fmt.Fprintf(stdout, "  %s %s\n", o.style.Dim(o.style.Pointer()), o.style.Dim("logging in as "+o.sshUser+" to confirm admin access..."))
		out, errOut = &log, &log
		o.style.Live = false
	} else {
		fmt.Fprintf(stdout, "\nkeelbox: applying again as %s to confirm admin access\n", o.sshUser)
	}
	s := sshTarget(cfg, a, o, out, errOut)
	code, err := applyDetached(ctx, cfg, s, o, out, errOut)
	if err != nil {
		var refused *keyRefused
		if configured && ctx.Err() == nil && sshFailed(err, s) && errors.As(sshProblem(err, s.User, s.Host, s.Port), &refused) {
			fmt.Fprintf(stderr, "keelbox: warning: %s The admin login is not confirmed. Any SSH hardening still pending waits for it. Check ssh %s true, then set target.ssh.user: %s and run keelbox apply %s.\n", refused, sshDest(s), s.User, boxRef(cfg, o.configFile))
			return 0, true
		}
		code = exitCode(sshFailure(ctx, err, cfg, s, o, "apply"), errOut)
	}
	if brief {
		if code != 0 {
			_, _ = stdout.Write(log.Bytes())
		} else {
			fmt.Fprintln(stdout, adminConfirmed(log.String(), cfg.Users.Admin.Name, style))
		}
	}
	return code, false
}

// adminConfirmed sums up the admin's apply from its log.
func adminConfirmed(log, admin string, st ui.Style) string {
	n, locked, notes := 0, "", ""
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, "  change ") {
			n++
			if _, names, ok := strings.Cut(l, " cloud-user-locked: lock cloud default account "); ok {
				locked = "; " + strings.TrimSuffix(names, " (SSH and sudo)") + " locked"
			}
		}
		if strings.HasPrefix(l, "Removed /etc/sudoers.d/") || strings.HasPrefix(l, modules.SSHOpenAgain) {
			notes += "\n  " + l
		}
	}
	return fmt.Sprintf("  %s %s logs in with your key and uses sudo%s (%s)%s", st.Tick(), admin, locked, plural(n, "change", "changes"), notes)
}

// applyBox applies over the tailnet when this machine knows and reaches the
// box there, otherwise over the public address (as the bootstrap account
// first when --ssh-user is given). After an apply over the public address
// it tries to close public SSH (closeOverTailnet). It returns the exit code
// and the address the last apply used.
func applyBox(ctx context.Context, cfg *config.Config, public addr, o options, stdout, stderr io.Writer) (int, addr) {
	a := reach(ctx, cfg, public, stderr)
	var hardened, reopened bool
	o.sshHardened = &hardened
	o.sshReopened = &reopened
	code := runSSH(ctx, "apply", cfg, a, o, stdout, stderr)
	o.networkOpen = false // Any admin or tailnet follow-up is a new apply.
	o.sshHardened = nil
	var deferred bool
	if code == 0 && firstNonEmpty(o.sshUser, cfg.Target.SSH.User) != cfg.Users.Admin.Name {
		code, deferred = confirmAdmin(ctx, cfg, a, o, stdout, stderr)
	}
	if code == 0 && !deferred && cfg.Target.SSH.User != cfg.Users.Admin.Name && cfg.LockCloudUser() {
		fmt.Fprintf(stdout, "keelbox: Later commands use %s. To retire that login, set target.ssh.user: %s and run keelbox apply %s.\n", cfg.Target.SSH.User, cfg.Users.Admin.Name, cfg.Box)
	}
	if code == 0 {
		if cfg.Target.Provider == config.ProviderSSH && uninstalled(cfg) {
			_ = os.Remove(uninstallReceipt(cfg))
		}
		appliedNote{Keelbox: version.Version, At: time.Now().UTC(), SSHHost: a.host, SSHPort: firstPort(a.port)}.save(cfg.Box)
	}
	if code != 0 || deferred && !hardened || a != public {
		return code, a
	}
	// A refused public admin login can still work over the tailnet.
	// Read the address through the login that succeeded.
	if !deferred {
		o.sshUser = cfg.Users.Admin.Name
	}
	return closeOverTailnet(ctx, cfg, public, o, stdout, stderr)
}

func runSSH(ctx context.Context, cmd string, cfg *config.Config, a addr, o options, stdout, stderr io.Writer) int {
	s := sshTarget(cfg, a, o, stdout, stderr)
	switch {
	case cmd == "apply":
		// The apply runs on the box detached from this session; this
		// machine follows it (follow.go).
		code, err := applyDetached(ctx, cfg, s, o, stdout, stderr)
		if err != nil {
			return exitCode(sshFailure(ctx, err, cfg, s, o, cmd), stderr)
		}
		return code
	case cmd == "status" && !o.json && prompt.IsTerminal(os.Stdin) && !o.askSudo:
		// A setup still running is followed first; one this machine left
		// is reported once.
		if err := s.TrustHost(ctx); err != nil {
			return exitCode(sshFailure(ctx, err, cfg, s, o, cmd), stderr)
		}
		if code, done := newFollower(s, cfg, o, stdout, stderr).rejoin(ctx, false); done && code == exitDetached {
			return code
		}
	}
	if o.askSudo {
		// The terminal goes to sudo on the box, then to the run's own
		// output; keelbox here reads none of what passes through.
		if err := s.TrustHost(ctx); err != nil {
			return exitCode(sshFailure(ctx, err, cfg, s, o, cmd), stderr)
		}
		// Said on the terminal itself: stdout may be a buffer (plan --impact).
		fmt.Fprintf(os.Stderr, "keelbox: sudo on %s asks for %s's password (keelbox never sees it)\n", a.host, s.User)
		return exitCode(sshFailure(ctx, s.Run(ctx, cmd, cfg, remoteExtra(o)...), cfg, s, o, cmd), stderr)
	}
	return exitCode(sshFailure(ctx, s.Run(ctx, cmd, cfg, remoteExtra(o)...), cfg, s, o, cmd), stderr)
}

// sshAnswers reports whether anything accepts connections at the box's SSH
// port. Where the user's ssh config reaches the box through a jump host or
// a command, keelbox's own connection would not take that path, so ssh
// looks, along it. Tests replace it.
var sshAnswers = func(ctx context.Context, a addr) error {
	if !provider.RouteTo(ctx, "", a.host, a.port).Direct(a.host, a.port) {
		return provider.SSHReaches(ctx, a.host, a.port)
	}
	return dialable(ctx, a, 5*time.Second)
}

// keyscanFailed reports whether err is TrustHost getting no host key from a
// host keelbox has not pinned: ssh-keyscan's failure, which exits 1 and
// says nothing about why.
func keyscanFailed(err error) bool { return strings.HasPrefix(err.Error(), "ssh-keyscan ") }

// keyscanFailure says why there was no host key to pin, from a look at the
// port: a name that does not resolve, a port that refuses or does not
// answer, or one that answers without offering a key.
func keyscanFailure(ctx context.Context, err error, s *provider.SSH) error {
	if derr := sshAnswers(ctx, addr{s.Host, s.Port}); derr != nil {
		return sshProblem(derr, s.User, s.Host, s.Port)
	}
	return fmt.Errorf("%s answers on port %d but offered no SSH host key to pin (%v). Check SSH runs there: ssh %s true", s.Host, firstPort(s.Port), err, sshDest(s))
}

// sshDest is the destination as ssh takes it on a command line.
func sshDest(s *provider.SSH) string {
	if s.Port != 0 && s.Port != 22 {
		return "-p " + strconv.Itoa(s.Port) + " " + s.User + "@" + s.Host
	}
	return s.User + "@" + s.Host
}

// sshFailed reports whether err is ssh itself failing (no host key, no
// connection, no login, a connection that broke) and not the command it
// ran on the box: ssh exits 255 for its own errors, and keelbox's ssh calls
// name the destination in theirs. ssh-keyscan comes first: its error wraps
// an exit status of 1.
func sshFailed(err error, s *provider.SSH) bool {
	if keyscanFailed(err) {
		return true
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode() == 255
	}
	m := err.Error()
	return strings.HasPrefix(m, "ssh "+s.User+"@"+s.Host+": ") && (strings.Contains(m, "exit status 255") || !strings.Contains(m, "exit status "))
}

// sessionFailure is sshFailure for a session on the user's terminal
// (attach, ssh). ssh printed its own reason there and keelbox read none of
// it, and the session's own shell may itself have ended with 255. So
// keelbox adds words only where it can tell why: no host key to pin, or a
// port that does not answer. Anything else is returned as it is.
func sessionFailure(ctx context.Context, err error, s *provider.SSH) error {
	if err == nil || s == nil || ctx.Err() != nil {
		return err
	}
	var ee *exec.ExitError
	switch {
	case keyscanFailed(err):
		return keyscanFailure(ctx, err, s)
	case errors.As(err, &ee) && ee.ExitCode() == 255:
		if derr := sshAnswers(ctx, addr{s.Host, s.Port}); derr != nil {
			return sshProblem(derr, s.User, s.Host, s.Port)
		}
	}
	return err
}

// sshFailure ends an error from ssh itself with what to do about it, for a
// box that is set up: one that does not answer, an account that no longer
// logs in, a key that is refused. Any other error is returned as it is.
// cmd is the command to name again, "" when its arguments are not known
// here. Where ssh gave no reason, keelbox has only the exit code, and looks
// whether the port answers. The result is one line: callers that show an
// error's last line (destroy's check for work) keep ssh's reason.
func sshFailure(ctx context.Context, err error, cfg *config.Config, s *provider.SSH, o options, cmd string) error {
	if err == nil || s == nil || ctx.Err() != nil {
		return err
	}
	var hk *provider.HostKeyError
	if errors.As(err, &hk) {
		return hostKeyFix(hk, cfg.Box, o.configFile)
	}
	if !sshFailed(err, s) {
		return err
	}
	// Uninstall leaves the UFW rules but forgets the route and pins.
	// A tailnet_host alone still needs a trusted key for the public host.
	connection := func(problem error) error {
		var offline *noAnswer
		if cmd == "apply" && cfg.Target.Provider == config.ProviderSSH && s.Host == cfg.Target.SSH.Host &&
			cfg.Tailscale() && errors.As(problem, &offline) && uninstalled(cfg) {
			return &noAnswer{fmt.Sprintf("%s does not answer on port %d. Uninstall left UFW rules in place. SSH may still be tailnet-only. Run tailscale status, set target.ssh.host to %s's Tailscale address and target.ssh.port to its SSH listener port, then run keelbox apply %s", s.Host, firstPort(s.Port), cfg.Box, boxRef(cfg, o.configFile))}
		}
		return problem
	}
	if keyscanFailed(err) {
		return connection(keyscanFailure(ctx, err, s))
	}
	if s.HostKeyAlias != "" && hostKeyChanged(err.Error()) {
		ref := boxRef(cfg, o.configFile)
		return fmt.Errorf("what answers at %s:%d is not known to be the VM of %s: its SSH host key is not the one keelbox pinned. To pin the key the VM shows on its console: keelbox stop %s, then keelbox start %s", s.Host, s.Port, cfg.Box, ref, ref)
	}
	p := sshProblem(err, s.User, s.Host, s.Port)
	var refused *keyRefused
	if !errors.As(p, &refused) && !errors.Is(p, err) {
		return connection(p) // the host key, the name, a port that refuses or does not answer: it says what to check
	}
	dest := sshDest(s)
	try := "ssh " + dest + " true"
	if s.HostKeyAlias != "" { // plain ssh knows nothing of the VM's name and keys
		try = "keelbox ssh " + boxRef(cfg, o.configFile) + map[bool]string{true: " --admin"}[s.User == cfg.Users.Admin.Name]
	}
	var ee *exec.ExitError
	bare := errors.As(err, &ee) && err.Error() == ee.Error() || strings.HasSuffix(err.Error(), "exit status 255")
	if refused == nil && bare {
		if derr := sshAnswers(ctx, addr{s.Host, s.Port}); derr != nil {
			return connection(sshProblem(derr, s.User, s.Host, s.Port))
		}
	}
	box := boxRef(cfg, o.configFile)
	// Only for an account the user named: keelbox picks one itself for a
	// new cloud server and for keelbox up's look at a machine.
	if u := o.sshUser; o.set["ssh-user"] && u != "" && u == s.User && u != cfg.Target.SSH.User && !o.inUp {
		again, said := "and run it again", ""
		switch cmd {
		case "plan", "apply", "doctor", "status", "rollback", "backup":
			again = "keelbox " + cmd + " " + box
		}
		if refused == nil && !bare {
			said = " (" + err.Error() + ")"
		}
		return fmt.Errorf("%s could not log in to %s%s. If %s is already set up, that is expected: root and the image's account no longer log in there, and keelbox connects as %s. "+
			"Leave out --ssh-user: %s. On a machine that is not set up yet, check your key logs in: ssh %s true", u, s.Host, said, box, cfg.Target.SSH.User, again, dest)
	}
	switch {
	case refused != nil:
		return fmt.Errorf("%s does not accept your SSH key for %s. Check which key logs in: %s", s.Host, s.User, try)
	case bare:
		return fmt.Errorf("ssh %s ended with exit status 255. Check it logs in: %s", dest, try)
	}
	// What ssh said, then what to try, on one line.
	return fmt.Errorf("%s. Check your key logs in: %s", strings.TrimSuffix(err.Error(), "."), try)
}

func exitCode(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 && ee.ExitCode() != 255 {
		return ee.ExitCode() // keelbox on the box already explained itself
	}
	fail(stderr, err)
	return 1
}

func knownHosts(cfg *config.Config) string {
	if cfg.Target.SSH.KnownHosts != "" {
		return config.ExpandHome(cfg.Target.SSH.KnownHosts)
	}
	return provider.DefaultKnownHosts()
}

// printNextSteps points at the user's own steps after a first apply.
func printNextSteps(out io.Writer, cfg *config.Config, ref string) {
	fmt.Fprintf(out, "\nNext:\n")
	fmt.Fprintf(out, "  keelbox login %s     sign in to Tailscale and each agent CLI; keelbox never sees the credentials\n", ref)
	if cfg.Tmux() {
		fmt.Fprintf(out, "  keelbox attach %s    open the agent's tmux session\n", ref)
	}
}

// forLaptop reports whether this run is the box's half of a command a
// laptop started over SSH: --local with the config the laptop staged.
func forLaptop(o options) bool {
	return o.local && o.configFile == provider.RemoteConfig
}

// hostKeyFix ends a refused host key with where to set the key and a
// command that shows the pin works: keelbox status, which changes nothing,
// rather than the command that failed, whose arguments may not be known
// here. As in connectFix, the fingerprint is not filled in from what the
// server offers: comparing it is the user's step. configFile is the config
// the command was given, "" for the box's own in the registry.
func hostKeyFix(hk *provider.HostKeyError, box, configFile string) error {
	path, ref := boxConfigPath(box), box
	if configFile != "" {
		path, ref = configFile, boxRef(&config.Config{Box: box}, configFile)
	}
	why := fmt.Sprintf("%s is not a host keelbox has connected to, and no terminal is attached to confirm its host key. It offers %s.", hk.Host, hk.Fingerprints())
	if hk.Want != "" {
		why = fmt.Sprintf("%s does not offer the host key %s that target.ssh.host_key pins; it offers %s. keelbox did not connect; if the server was reinstalled, that is expected.", hk.Host, hk.Want, hk.Fingerprints())
	}
	return &hostKeyFixed{hk: hk, msg: fmt.Sprintf("%s Read the server's key in %s. In %s, under target.ssh, set host_key: %s to that key. Then check keelbox connects: keelbox status %s",
		why, compareHostKey, tildePath(path), hostKeyPlaceholder, ref)}
}

// hostKeyIn gives a refused host key in err its fix, and returns any other
// error as it is.
func hostKeyIn(err error, box, configFile string) error {
	var hk *provider.HostKeyError
	if errors.As(err, &hk) {
		return hostKeyFix(hk, box, configFile)
	}
	return err
}

// hostKeyFixed is a refused host key with its fix; it unwraps to the
// refusal, so callers that say more about it (connectFix) still find it.
type hostKeyFixed struct {
	hk  *provider.HostKeyError
	msg string
}

func (e *hostKeyFixed) Error() string { return e.msg }
func (e *hostKeyFixed) Unwrap() error { return e.hk }
