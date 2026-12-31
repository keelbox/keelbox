package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/runlock"
	"github.com/keelbox/keelbox/internal/system"
)

type uninstallRequest struct {
	Box                             string
	DryRun, RemoveAgent, RemoveHome bool
}

type uninstallMessage struct {
	Plan, Agent string
	Check, Done bool
	Remaining   []string
	Error       string // why the box's side stopped, with its own fix
}

// boxError is a cause the box's side reported.
type boxError string

func (e boxError) Error() string { return string(e) }

// retry is the command that runs the same request again.
func (q uninstallRequest) retry(ref, sshUser string) string {
	c := "keelbox uninstall " + ref
	switch {
	case q.RemoveHome:
		c += " --remove-home"
	case q.RemoveAgent:
		c += " --remove-agent"
	}
	c += sshUserFlag(sshUser)
	if q.DryRun {
		c += " --dry-run"
	}
	return c
}

func sshUserFlag(name string) string {
	if name == "" {
		return ""
	}
	return " --ssh-user " + name
}

const uninstallGuide = docsURL + "/guides/removing-a-box#keep-the-machine-undo-keelbox"

// How long uninstall waits for day-two runs or an apply to finish.
var uninstallLockWait = 10 * time.Second

// How long the box waits for one answer. The laptop tries a login for 25
// seconds at most.
var uninstallAnswerWait = time.Minute

func alreadyUninstalled(out io.Writer, box string) int {
	fmt.Fprintf(out, "keelbox is already uninstalled from %s. This computer recorded a completed uninstall.\n", box)
	return 0
}

func cmdUninstall(ctx context.Context, cfg *config.Config, o options, p *prompt.Prompter, out, stderr io.Writer) int {
	ref := boxRef(cfg, o.configFile)
	if cfg.Target.Provider != config.ProviderSSH && cfg.Target.Provider != config.ProviderLocal {
		failf(stderr, "Uninstall needs an SSH or local box. To delete the machine and its disk, run keelbox destroy %s", ref)
		return 2
	}
	q := uninstallRequest{cfg.Box, o.dryRun, o.removeAgent || o.removeHome, o.removeHome}
	data, _ := json.Marshal(q)
	local, err := planLaptopRemoval(cfg, o.configFile)
	if err != nil {
		failf(stderr, "%v. Check the local files with keelbox ssh-config --list", err)
		return 1
	}
	if o.configFile == boxConfigPath(cfg.Box)+".uninstalling" {
		fmt.Fprint(out, plain.Text(local.summary))
		if o.dryRun {
			return 0
		}
		if !o.yes {
			if !p.Interactive() {
				failf(stderr, "Finishing on this computer needs confirmation. %s", orOwner("Run keelbox uninstall "+cfg.Box+" --yes", "keelbox uninstall "+cfg.Box))
				return 2
			}
			if ok, err := p.Confirm("Finish removing "+cfg.Box+" on this computer?", false); err != nil || !ok {
				fmt.Fprintln(out, nothingChanged)
				return exitDeclined
			}
		}
		return finishLaptop(local, cfg.Box, stderr)
	}
	var remote *provider.SSH
	if cfg.Target.Provider == config.ProviderSSH {
		login := cfg.Target.SSH.User
		if o.sshUser != "" {
			login = o.sshUser
		}
		if !regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,30}$`).MatchString(login) || login == cfg.Users.Agent.Name {
			failf(stderr, "Use a separate sudo account. Run keelbox uninstall %s --ssh-user %s", ref, cfg.Users.Admin.Name)
			return 2
		}
		a := publicAddr(cfg, "")
		if t, ok := tailnetAddr(cfg); ok && cfg.Tailscale() && sshTarget(cfg, t, o, out, stderr).IsKnown() && dialable(ctx, t, 8*time.Second) == nil {
			a = t
		}
		remote = sshTarget(cfg, a, o, out, stderr).As(login)
		if uninstalled(cfg) && !remote.IsKnown() {
			return alreadyUninstalled(out, cfg.Box)
		}
	}
	code := 0
	var remaining []string
	again := q.retry(ref, o.sshUser)
	run := func(cmd *exec.Cmd) error {
		cmd.Stderr = stderr
		in, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		reply, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		// Ctrl-C ends the exchange. The box's side then stops at its next
		// check and puts back the access files it was changing.
		cmd.Cancel = func() error { _ = reply.Close(); return nil }
		if err := cmd.Start(); err != nil {
			return err
		}
		remaining, code, err = uninstallDialog(ctx, q, again, o.yes, p, out, local.summary, remote, in, reply)
		_ = reply.Close()
		ended := cmd.Wait()
		if err == nil && errors.Is(ended, context.Canceled) {
			ended = nil // Ctrl-C came after the box's side had finished
		}
		if err != nil {
			return err
		}
		return ended
	}
	if remote != nil {
		err = remote.RunUninstall(ctx, string(data), run)
	} else {
		var self string
		self, err = os.Executable()
		if err == nil {
			cmd := exec.CommandContext(ctx, self, "__uninstall", string(data))
			if os.Geteuid() != 0 {
				args := []string{self, "__uninstall", string(data)}
				if !p.Interactive() {
					args = append([]string{"-n"}, args...)
				}
				cmd = exec.CommandContext(ctx, "sudo", args...)
			}
			err = run(cmd)
		}
	}
	if code != 0 {
		return code
	}
	var cause boxError
	if errors.As(err, &cause) {
		failf(stderr, "%s. Then run %s", plain.Line(string(cause)), again)
		return 1
	}
	if err != nil {
		if remote == nil {
			failf(stderr, "%v. Check sudo -i on a second console, then run %s", err, again)
		} else {
			failf(stderr, "%v. Check sudo and the login with keelbox ssh %s --admin. Retry with %s", err, ref, again)
		}
		return 1
	}
	if q.DryRun {
		return 0
	}
	if len(remaining) > 0 {
		failf(stderr, "keelbox is still partly on %s:\n  %s\nIts config on this computer stays. Check each file, delete it if you no longer need it, then run %s", cfg.Box, strings.Join(plain.Lines(remaining), "\n  "), again)
		return 1
	}
	if code := finishLaptop(local, cfg.Box, stderr); code != 0 {
		return code
	}
	fmt.Fprintf(out, "Finished uninstall on %s. Packages, shared settings, records and credentials stay on it. To go through them, see %s\n", cfg.Box, uninstallGuide)
	return 0
}

func finishLaptop(l *laptopRemoval, box string, stderr io.Writer) int {
	if err := l.finish(); err != nil {
		failf(stderr, "Removal on the box finished. %v. Check local file permissions and retry with keelbox uninstall %s", err, box)
		return 1
	}
	return 0
}

// Only structured replies cross this pipe. The two confirmations are
// answered on the laptop's terminal, never by a remote shell.
func uninstallDialog(ctx context.Context, q uninstallRequest, again string, yes bool, p *prompt.Prompter, out io.Writer, local string, remote *provider.SSH, in io.Reader, reply io.Writer) (remaining []string, code int, err error) {
	dec, enc := json.NewDecoder(in), json.NewEncoder(reply)
	var m uninstallMessage
	if err := dec.Decode(&m); err != nil || m.Plan == "" && m.Error == "" {
		return nil, 0, errors.New("could not read the removal plan")
	}
	if m.Error != "" {
		return nil, 0, boxError(m.Error)
	}
	if _, err := fmt.Fprint(out, plain.Text(m.Plan+local)); err != nil {
		return nil, 0, err
	}
	if q.DryRun {
		return nil, 0, nil
	}
	if !p.Interactive() && (!yes || q.RemoveAgent) {
		if q.RemoveAgent {
			fmt.Fprintf(out, "Removing the account needs its name typed on a terminal. %s\n", orOwner("Run "+again, again))
		} else {
			fmt.Fprintf(out, "uninstall needs confirmation. %s\n", orOwner("Without a terminal, run "+again+" --yes", again))
		}
		return nil, 2, nil
	}
	if !yes {
		ok, err := p.Confirm("Remove keelbox from "+q.Box+"?", false)
		if err != nil || !ok {
			fmt.Fprintln(out, nothingChanged)
			return nil, exitDeclined, nil
		}
	}
	answer := "confirm"
	if q.RemoveAgent {
		action := "delete this account"
		if q.RemoveHome {
			action += " and everything in its home"
		}
		name, err := p.AskTyped("Type " + m.Agent + " to " + action)
		if err != nil || name != m.Agent || name == "" {
			fmt.Fprintln(out, nothingChanged)
			return nil, exitDeclined, nil
		}
		answer = name
	}
	setInterruptNote("stopping at the next check, and putting back any SSH settings it is changing. A deletion that has begun carries on to its end")
	defer setInterruptNote(stepNote)
	// If an answer cannot be sent, the box's side still says how it ended.
	_ = enc.Encode(answer)
	for {
		var next uninstallMessage
		if dec.Decode(&next) != nil {
			if remote == nil {
				return nil, 0, errors.New("keelbox's own sudo process ended without an answer")
			}
			return nil, 0, errors.New("the connection ended before the box had finished. The box puts back any SSH settings it was changing")
		}
		if next.Error != "" {
			return nil, 0, boxError(next.Error)
		}
		if next.Done {
			return next.Remaining, 0, nil
		}
		if !next.Check {
			return nil, 0, errors.New("unexpected reply during uninstall")
		}
		ok := ctx.Err() == nil // a local box looks for the second login itself
		if ok && remote != nil {
			probe, cancel := context.WithTimeout(ctx, 25*time.Second)
			ok = remote.ProveLogin(probe)
			cancel()
		}
		if ctx.Err() == nil {
			_ = enc.Encode(ok)
		}
	}
}

func serveUninstall(request string, in io.Reader, out, stderr io.Writer) int {
	// A dropped SSH pipe or Ctrl-C must reach finishAccess as an error so it
	// can put the previous access files back before this process exits. The
	// commands it runs inherit this: Ctrl-C reaches the whole process group.
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE, syscall.SIGINT, syscall.SIGTERM)
	var q uninstallRequest
	err := errors.New("invalid uninstall request. Check it with keelbox help uninstall")
	if json.Unmarshal([]byte(request), &q) == nil && boxNameRe.MatchString(q.Box) {
		err = uninstallBox(context.Background(), &system.Real{}, lockPath, q, os.Getenv("KEELBOX_SSH_CONNECTION"), os.Getenv("SUDO_USER"), in, out, stderr)
	}
	if err == nil {
		return 0
	}
	// The computer that asked prints the cause, with the command to go on.
	if json.NewEncoder(out).Encode(uninstallMessage{Error: err.Error()}) != nil {
		failf(stderr, "%v", err)
	}
	return 1
}

func uninstallBox(ctx context.Context, x system.Executor, lock string, q uninstallRequest, connection, login string, in io.Reader, out, stderr io.Writer) error {
	if !q.DryRun {
		l, err := runlock.Apply(lock, uninstallLockWait)
		if err != nil {
			return fmt.Errorf("another keelbox run holds the lock (%w). Wait until it ends", err)
		}
		defer l.Unlock()
	}
	raw, err := x.ReadFile(modules.ConfigPath)
	if err != nil {
		return err
	}
	cfg, err := config.Parse(raw, modules.ConfigPath)
	if err != nil {
		return fmt.Errorf("this keelbox cannot read the config it applied (%w). To write it again, run keelbox apply for this box", err)
	}
	if cfg.Box != q.Box {
		key := "target.ssh.host"
		if connection == "" {
			key = "box"
		}
		return fmt.Errorf("this machine is the box %s, not %s. If you meant %s, uninstall that one. Otherwise correct %s in the config", cfg.Box, q.Box, cfg.Box, key)
	}
	e, err := NewEnv(ctx, x, cfg, stderr)
	if err != nil {
		return err
	}
	e.Self = "/proc/self/exe"
	e.SSHConnection = connection
	if connection == "" {
		login = cfg.Users.Admin.Name
	}
	plan, err := modules.PlanRemoval(ctx, e, modules.UninstallOptions{Login: login, RemoveAgent: q.RemoveAgent, RemoveHome: q.RemoveHome})
	if err != nil {
		return err
	}
	dec, enc := json.NewDecoder(in), json.NewEncoder(out)
	if err := enc.Encode(uninstallMessage{Plan: plan.String(), Agent: cfg.Users.Agent.Name}); err != nil || q.DryRun {
		return err
	}
	var answer string
	want := "confirm"
	if q.RemoveAgent {
		want = cfg.Users.Agent.Name
	}
	if dec.Decode(&answer) != nil || answer != want {
		return nil
	}
	prove := func() error {
		var ok bool
		answer := make(chan error, 1)
		go func() {
			answer <- errors.Join(enc.Encode(uninstallMessage{Check: true}), dec.Decode(&ok))
		}()
		// Where the network drops everything, neither call ends for a quarter
		// of an hour.
		lost := false
		select {
		case err := <-answer:
			lost = err != nil
		case <-time.After(uninstallAnswerWait):
			lost = true
		}
		if lost {
			return errors.New("keelbox was stopped before the end, or lost its connection. Check that you can still log in")
		}
		if connection == "" {
			return consoleLogin(ctx, e)
		}
		if !ok {
			return fmt.Errorf("a fresh SSH login as %s with sudo failed. Check it from a second terminal, or name another sudo account with --ssh-user", login)
		}
		return nil
	}
	if err := plan.Run(ctx, e, prove); err != nil {
		return err
	}
	return enc.Encode(uninstallMessage{Done: true, Remaining: plan.Remaining})
}

// On a local box require another logged-in console with administrative
// access. Neither an agent session nor a disconnected SSH counts.
func consoleLogin(ctx context.Context, e *engine.Env) error {
	list, _ := system.Output(ctx, e.X, system.C("loginctl", "list-sessions", "--no-legend"))
	self, _ := system.Output(ctx, e.X, system.C("loginctl", "show-session", "self", "-p", "Id", "--value"))
	for line := range strings.Lines(list) {
		f := strings.Fields(line)
		if self == "" || len(f) < 3 || f[0] == self || f[2] == e.AgentUser().Name {
			continue
		}
		out, err := system.Output(ctx, e.X, system.C("loginctl", "show-session", f[0], "-p", "Remote", "-p", "Type", "-p", "State", "-p", "Name"))
		props := engine.ParseEnvFile(out)
		if err != nil || props["Remote"] != "no" || props["Type"] != "tty" || props["Name"] != f[2] || (props["State"] != "active" && props["State"] != "online") {
			continue
		}
		if f[2] == "root" || system.Succeeds(ctx, e.X, system.C("sudo", "-n", "-l", "-U", f[2], "/bin/sh")) {
			return nil
		}
	}
	return fmt.Errorf("no second console login with sudo. For key-only logins, manage the box over SSH from another computer. Run keelbox init %[1]s.yaml --box %[1]s --provider ssh, set target.ssh.host, and set target.ssh.user and users.admin.name to %[2]s, in %[1]s.yaml. Run keelbox ssh %[1]s.yaml --admin once to check the host key, then run keelbox uninstall %[1]s.yaml. Otherwise sign in on another console, check sudo -i and keep it open", e.Cfg.Box, e.Cfg.Users.Admin.Name)
}
