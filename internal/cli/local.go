package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/agentcli"
	"github.com/keelbox/keelbox/internal/agentlimits"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/doctorrun"
	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/installs"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/manifest"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/notify"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/projects"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/runlock"
	"github.com/keelbox/keelbox/internal/runs"
	"github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/version"
	"github.com/keelbox/keelbox/internal/watch"
)

var lockPath = runlock.Path

// exitInterrupted is the exit code of an apply stopped by Ctrl-C (128 +
// SIGINT, as a shell reports it).
const exitInterrupted = 130

// NewEnv builds the run environment for this machine: facts, platform check
// and the channel's manifest.
func NewEnv(ctx context.Context, x system.Executor, cfg *config.Config, log io.Writer) (*engine.Env, error) {
	m, err := manifest.ForChannel(cfg.Channel)
	if err != nil {
		return nil, err
	}
	facts, err := engine.GatherFacts(ctx, x)
	if err != nil {
		return nil, err
	}
	if err := engine.CheckPlatform(facts, m); err != nil {
		return nil, err
	}
	return &engine.Env{X: x, Cfg: cfg, M: m, Facts: facts, Log: log, AptStale: true}, nil
}

func runLocal(ctx context.Context, cmd string, cfg *config.Config, o options, stdout, stderr io.Writer) int {
	if id := os.Getenv(envRun); id != "" && cmd == "apply" && os.Geteuid() == 0 {
		return detachedRun(ctx, id, cfg, o, stdout, stderr)
	}
	if os.Geteuid() != 0 {
		failf(stderr, "%s changes or inspects system state; run it with sudo: sudo \"$(command -v keelbox)\" %s\n", cmd, cmd)
		return 1
	}
	if cmd == "rollback" {
		return rollback(ctx, cfg, o, stdout, stderr)
	}
	resolved, err := cfg.Resolve()
	if err != nil {
		fail(stderr, err)
		return 2
	}
	resolved.UseLocalTarget()
	x := &system.Real{}
	if o.verbose && (cmd != "plan" && cmd != "network" || !o.json) {
		x.Log = stdout
	}
	env, err := NewEnv(ctx, x, resolved, nil)
	if err != nil {
		fail(stderr, err)
		return 1
	}
	// /proc/self/exe opens the binary that is running, whatever happens to
	// the path it was started from, which may be in a user's home.
	env.Self = "/proc/self/exe"
	env.Facts.InvokingUser = os.Getenv("SUDO_USER")
	env.SSHConnection = os.Getenv("KEELBOX_SSH_CONNECTION")
	if (cmd == "plan" || cmd == "apply") && env.SSHConnection == "" && env.Cfg.FirewallEnabled() {
		setSSHSession(ctx, env)
	}
	// Set by the remote script: where the laptop reaches this box's sshd.
	env.SSHAddrs = os.Getenv(provider.EnvSSHAddrs)
	env.Adopt = o.adopt
	env.AcceptImpact = o.acceptImpact
	return runLocalCommand(ctx, cmd, env, o, stdout, stderr)
}

// From loopback or the machine's own address, an SSH session came through
// another session or a tunnel, which hides where the person is.
func ownSSHAddress(client, server netip.Addr) bool {
	client, server = client.Unmap().WithZone(""), server.Unmap().WithZone("")
	return client.IsLoopback() || client == server
}

// sudo can strip SSH_CONNECTION, and a detached terminal can keep it
// long after logout. A loopback address identifies only the last hop.
func setSSHSession(ctx context.Context, e *engine.Env) {
	conn := os.Getenv("SSH_CONNECTION")
	e.LocalSSHConnection, e.SSHClientUnknown, e.LocalTailscaleSSH = "", true, false
	e.InheritedSSHPort, e.InheritedSSHIPv6 = 0, false
	if conn != "" {
		f := strings.Fields(conn)
		if len(f) != 4 {
			return
		}
		e.InheritedSSHPort, _ = strconv.Atoi(f[3])
		client, err := netip.ParseAddr(f[0])
		server, serverErr := netip.ParseAddr(f[2])
		if err != nil || serverErr != nil {
			return
		}
		e.InheritedSSHIPv6 = client.Unmap().Is6() && !client.IsLoopback()
		if ownSSHAddress(client, server) {
			return
		}
	}
	out, err := system.Output(ctx, e.X, system.C("ps", "-eo", "pid=,ppid=,uid=,comm="))
	if err != nil {
		return
	}
	type process struct {
		parent, uid int
		name        string
	}
	processes := map[int]process{}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		parent, parentErr := strconv.Atoi(f[1])
		uid, uidErr := strconv.Atoi(f[2])
		if err == nil && parentErr == nil && parent >= 0 && uidErr == nil && uid >= 0 {
			processes[pid] = process{parent, uid, strings.Join(f[3:], " ")}
		}
	}
	pid := os.Getpid()
	for pid > 1 {
		p, ok := processes[pid]
		if !ok {
			return
		}
		delete(processes, pid)
		switch p.name {
		case "sshd", "sshd-session", "sshd-auth", "tailscaled", "dropbear":
			if p.uid == 0 {
				e.LocalSSHConnection, e.SSHClientUnknown = conn, conn == ""
				e.LocalTailscaleSSH = p.name == "tailscaled"
				return
			}
		case "tmux: server", "screen", "SCREEN", "mosh-server", "zellij", "dtach", "abduco",
			"node", "MainThread", "node-MainThread":
			// A different client can attach even while the original login lives.
			return
		case "login", "lxd-agent", "incus-agent", "qemu-ga":
			// A web terminal or Tailscale SSH can start login too.
			if p.uid == 0 && p.parent == 1 {
				e.SSHClientUnknown = conn != ""
				return
			}
		}
		pid = p.parent
	}
	// The container host can start a command with parent 0. Orphans
	// inside the container or on the host can reach PID 1 instead.
	if conn == "" && pid == 0 {
		e.SSHClientUnknown = false
	}
}

func runLocalCommand(ctx context.Context, cmd string, env *engine.Env, o options, stdout, stderr io.Writer) int {
	// A hand-written or resumed SSH setup can bypass up's initial probe.
	if cmd == "apply" {
		kernel, _ := env.X.ReadFile(kernelRelease)
		interop, _ := env.X.Stat(wslInterop)
		if wslKernel(string(kernel)) || interop.Exists {
			fail(stderr, machineFacts{WSL: true}.supported(env.Cfg.Box))
			return 1
		}
	}
	if err := prepareBoxSettings(cmd, env); err != nil {
		fail(stderr, err)
		return 1
	}
	switch cmd {
	case "network":
		return networkHere(ctx, env, o, stdout, stderr)
	case "reboot":
		return rebootHere(ctx, env, stdout, stderr)
	case "plan":
		if o.impact {
			return PlanImpact(ctx, env, modules.All(), o.json, stdout)
		}
		return Plan(ctx, env, modules.All(), o, stdout)
	case "apply":
		env.OpenNetwork = o.networkOpen
		// Before anything changes, here or in a detached run: a container
		// setting only its host can change stops part of the box. It stays
		// ahead of lock() and startRun, so the refusal reaches the laptop
		// at once and nothing, not even the lock file, is written.
		if err := modules.CheckOutbound(ctx, env); err != nil {
			fail(stderr, err)
			return 1
		}
		if err := modules.CheckContainer(ctx, env); err != nil {
			fail(stderr, err)
			return 1
		}
		if err := modules.CheckAccounts(ctx, env); err != nil {
			fail(stderr, err)
			return 2
		}
		if err := modules.CheckApplyAccess(ctx, env); err != nil {
			// On the first local apply, firstApplyGate shows all changes
			// that need consent together. Hard refusals still stop here.
			_, consent := errors.AsType[*modules.AccessConsent](err)
			if !consent || env.SSHConnection != "" || !neverApplied(env) {
				fail(stderr, err)
				return 1
			}
		}
		if !keysGate(env, o.removeKeys, stderr) {
			return 1
		}
		if os.Getenv(envDetach) == "1" {
			return startRun(ctx, env, o, stdout, stderr)
		}
		unlock, err := lock()
		if err != nil {
			fail(stderr, err)
			return 1
		}
		defer unlock()
		// An edit may have enabled the limit while this apply waited.
		if err := modules.CheckOutbound(ctx, env); err != nil {
			fail(stderr, err)
			return 1
		}
		if err := modules.CheckAccounts(ctx, env); err != nil {
			fail(stderr, err)
			return 2
		}
		from, err := releaseGuard(env, o.allowDowngrade)
		if err != nil {
			fail(stderr, err)
			return 1
		}
		if code := githubGate(ctx, env, stderr); code != 0 {
			return code
		}
		if !firstApplyGate(ctx, env, modules.All(), stderr) {
			return 1
		}
		if err := modules.WaitForUpgrades(ctx, env); err != nil {
			fail(stderr, err)
			return 1
		}
		return applyKeepingKeys(env, o.removeKeys, stderr, func() int {
			out, errOut, done := applyView(env.Cfg, o, stdout, stderr)
			defer done()
			env.Log = out
			return Apply(ctx, env, modules.All(), from, out, errOut)
		})
	case "doctor":
		return Doctor(ctx, env, modules.All(), o.verbose, stdout)
	case "status":
		if o.json {
			return StatusJSON(ctx, env, stdout)
		}
		return Status(ctx, env, stdout)
	case "notify":
		return notifyTest(ctx, env, o, stdout, stderr)
	case "previews-sync":
		return previewsSync(ctx, env, stderr)
	case "reports":
		return Reports(env, o, stdout, stderr)
	case watch.Command, modules.EventsCommand:
		return dayTwo(ctx, cmd, env, stdout, stderr)
	case watch.NoteCommand:
		return noteConversations(ctx, env, stdout)
	case doctorrun.Command:
		return doctorRun(ctx, env, modules.All(), stdout, stderr)
	case "backup", "restore":
		return runBackup(ctx, cmd, env, o, stdout, stderr)
	case installs.Command:
		return installRun(ctx, env, stdout, stderr)
	case "requests":
		return Requests(env, o, stdout, stderr)
	case "approve":
		return approveRequests(ctx, env, o, installs.Options{Lock: installsLock}, stdout, stderr)
	case "deny":
		return denyRequest(env, o, installs.Options{Lock: installsLock}, stdout, stderr)
	}
	return 2
}

// lock takes the apply lock. Day-two runs hold it shared for a few
// seconds, so apply waits for them; another apply holds it for minutes.
func lock() (func(), error) {
	l, err := runlock.Apply(lockPath, 30*time.Second)
	if errors.Is(err, runlock.ErrBusy) {
		return nil, fmt.Errorf("another keelbox apply is running (%s is locked)", lockPath)
	}
	if err != nil {
		return nil, err
	}
	return l.Unlock, nil
}

// rollback re-applies the box with the keelbox it ran before the last
// upgrade. That binary installs itself again, keeping the newer one as the
// previous, so a second rollback undoes the first. The laptop's keelbox
// moves the box forward again on its next apply.
func rollback(ctx context.Context, cfg *config.Config, o options, stdout, stderr io.Writer) int {
	box := cfg.Box
	if _, err := os.Stat(modules.PreviousBinary); err != nil {
		failf(stderr, "nothing to roll back to: %s does not exist (it is kept when an apply replaces keelbox)\n", modules.PreviousBinary)
		return 1
	}
	// Under the apply lock, as an apply would be, and before anything
	// changes: the config the older keelbox applies keeps the SSH keys
	// applies put on the box (ADR 0097). The lock is let go before the
	// older keelbox's apply takes it.
	unlock, err := lock()
	if err != nil {
		fail(stderr, fmt.Errorf("%w. Wait for it to finish, then: keelbox rollback %s", err, box))
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(provider.RemoteBinary), 0o700); err != nil {
		unlock()
		failf(stderr, "rollback: %v. Nothing has changed. Check the disk has room (df -h /var/lib), then: keelbox rollback %s\n", err, box)
		return 1
	}
	path, ok := rollbackConfig(ctx, &system.Real{}, cfg, o.removeKeys, stderr)
	unlock()
	if !ok {
		return 1
	}
	// Run the previous keelbox from the stage, not from where it is kept:
	// apply then swaps the two, keeping the current binary as the previous
	// one, so a second rollback undoes the first.
	prev, err := os.ReadFile(modules.PreviousBinary)
	if err != nil {
		failf(stderr, "rollback: %v. The keelbox kept for a rollback cannot be read; move the box forward instead: keelbox apply %s\n", err, box)
		return 1
	}
	if err := replaceExecutable(provider.RemoteBinary, prev); err != nil {
		failf(stderr, "rollback: %v. Check the disk has room (df -h /var/lib), then: keelbox rollback %s\n", err, box)
		return 1
	}
	args := []string{"apply", "--local", "--allow-downgrade", path}
	if o.verbose {
		args = append(args, "--verbose")
	}
	started := time.Now()
	cmd := exec.CommandContext(ctx, provider.RemoteBinary, args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		failf(stderr, "rollback: the older keelbox's apply failed (%v); its output is above. To move the box forward again instead: keelbox apply %s\n", err, box)
		return 1
	}
	rollbackSummary(&system.Real{}, box, started, stdout)
	return 0
}

func rollbackSummary(x system.Executor, box string, started time.Time, stdout io.Writer) {
	// An apply can succeed even if it cannot write its logbook entry.
	applied, err := logbook.LastApplied(x)
	if err == nil && applied != nil && !applied.Time.Before(started) && applied.Keelbox != "" {
		fmt.Fprintf(stdout, "%s now runs keelbox %s.\n", box, plain.Line(applied.Keelbox))
	} else {
		fmt.Fprintf(stdout, "Rollback finished. Check the installed version with keelbox ssh %s -- keelbox version\n", box)
	}
	fmt.Fprintln(stdout, "Rollback leaves agent CLIs, projects, containers, volumes and sign-ins as they are.")
}

// replaceExecutable puts data at path by writing a sibling file and renaming
// it over path, flushed to the disk first. Writing path in place fails with
// "text file busy" while it is running, which it is when rollback is
// started from a laptop: the uploaded keelbox runs from the stage it then
// replaces.
func replaceExecutable(path string, data []byte) error {
	return durable.WriteFile(path, data, 0o755)
}

// releaseGuard refuses to apply a release older than the box's last
// converged apply, so an out-of-date laptop never silently downgrades the
// pinned tools, unless the user asks for it. It returns the box's current
// release when this apply would move it, for the logbook.
func releaseGuard(e *engine.Env, allowDowngrade bool) (string, error) {
	last, err := logbook.LastApplied(e.X)
	if err != nil {
		return "", fmt.Errorf("read the logbook: %w", err)
	}
	if last == nil || last.Release == e.M.Release {
		return "", nil
	}
	if manifest.CompareReleases(e.M.Release, last.Release) < 0 && !allowDowngrade {
		return "", fmt.Errorf("the box is on release %s (applied %s by keelbox %s); this keelbox carries the older release %s. Upgrade keelbox, or pass --allow-downgrade to move the box back",
			last.Release, last.Time.Format("2006-01-02"), last.Keelbox, e.M.Release)
	}
	return last.Release, nil
}

func header(e *engine.Env, verb string) string {
	return fmt.Sprintf("keelbox %s: %s (release %s, Ubuntu %s %s)\n", verb, e.Cfg.Box, e.M.Release, e.Facts.OSVersion, e.Facts.Arch)
}

// Plan prints what apply would change. Exit 0 either way; 1 if a check errored.
func Plan(ctx context.Context, e *engine.Env, mods []engine.Module, o options, out io.Writer) int {
	if o.json {
		return planJSON(e, engine.Plan(ctx, e, mods), out)
	}
	fmt.Fprint(out, header(e, "plan"))
	items := engine.Plan(ctx, e, mods)
	changes, errs := 0, 0
	for _, it := range items {
		switch {
		case it.Err != nil:
			errs++
		case !it.OK:
			changes++
		}
	}
	total := fmt.Sprintf("Plan: %d to change, %d unchanged", changes, len(items)-changes-errs)
	if errs > 0 {
		total += ", " + plural(errs, "check error", "check errors")
	} else if changes == 0 {
		total = fmt.Sprintf("No changes. The box matches the config (%d unchanged)", len(items))
	}
	fmt.Fprintln(out, total+".")
	if changes == 0 && errs == 0 && !o.verbose {
		return 0
	}
	mod := ""
	for _, it := range items {
		if it.OK && !o.verbose {
			continue
		}
		if it.Module != mod {
			mod = it.Module
			fmt.Fprintf(out, "\n%s\n", mod)
		}
		switch {
		case it.Err != nil:
			fmt.Fprintf(out, "  !  %-30s check failed: %s\n", it.Step, plain.Text(it.Err.Error()))
		case it.OK:
			fmt.Fprintf(out, "  =  %s\n", it.Step)
			if it.Detail != "" {
				fmt.Fprintf(out, "     %s\n", it.Detail)
			}
		default:
			fmt.Fprintf(out, "  +  %-30s %s\n", it.Step, it.Detail)
		}
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, total+".")
	if errs > 0 {
		return 1
	}
	return 0
}

func planJSON(e *engine.Env, items []engine.PlanItem, out io.Writer) int {
	type step struct {
		engine.Change
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	steps := make([]step, len(items))
	code := 0
	for i, it := range items {
		steps[i] = step{Change: it.Change, OK: it.OK}
		if it.Err != nil {
			steps[i].Error = plain.Text(it.Err.Error())
			code = 1
		}
	}
	if err := json.NewEncoder(out).Encode(struct {
		Box     string `json:"box"`
		Release string `json:"release"`
		Steps   []step `json:"steps"`
	}{e.Cfg.Box, e.M.Release, steps}); err != nil {
		return 1
	}
	return code
}

// Apply converges the box and records the run in the logbook.
// fromRelease, when set, is the release the box is moving from.
func Apply(ctx context.Context, e *engine.Env, mods []engine.Module, fromRelease string, out, errOut io.Writer) int {
	fmt.Fprint(out, header(e, "apply"))
	if fromRelease != "" {
		fmt.Fprintf(out, "Moving the box from release %s to %s.\n", fromRelease, e.M.Release)
	}
	// The limits are set early in the run. Were the box resized during it,
	// recording the size at the end would hide that from the watch run.
	host := snapshot.ReadHost(ctx, e.X)
	sshWasClosed := modules.PublicSSHClosed(e)
	res, err := engine.Apply(ctx, e, mods)
	var warnings []string
	if err == nil {
		for _, m := range mods {
			if m.Name() != "host" {
				continue
			}
			for _, f := range modules.AfterApplyChecks(ctx, e) {
				if f.Level == engine.LevelFail && f.Module != "host" {
					err = errors.Join(err, errors.New(plain.Line(f.Detail)))
				} else if f.Level != engine.LevelOK {
					warnings = append(warnings, plain.Line(f.Detail))
				}
			}
		}
	}
	if err == nil {
		if sizeErr := watch.RecordSize(ctx, e, host); sizeErr != nil {
			err = fmt.Errorf("record the box's size: %w. Run keelbox apply %s", sizeErr, e.Cfg.Box)
		}
	}
	rec := logbook.Record{
		Time: time.Now().UTC(), Box: e.Cfg.Box, Keelbox: version.Version, Release: e.M.Release,
		FromRelease: fromRelease, ConfigHash: e.Cfg.Hash(), Result: "ok", Checked: res.Checked, Changes: res.Changes,
		Deferred: res.Deferred, Failed: res.Failed, Seconds: res.Duration.Seconds(),
	}
	interrupted := errors.Is(err, engine.ErrInterrupted)
	switch {
	case interrupted:
		rec.Result, rec.Error = "interrupted", err.Error()
	case err != nil:
		rec.Result, rec.Error = "failed", err.Error()
	case len(res.Failed) > 0:
		rec.Result = "partial"
	}
	if lerr := logbook.Append(e.X, rec); lerr != nil {
		fmt.Fprintln(errOut, "keelbox: warning: could not write the logbook:", lerr)
	}
	fmt.Fprintln(out)
	if msg := modules.PublicSSHResult(ctx, e, sshWasClosed); msg != "" {
		fmt.Fprintln(out, msg)
	}
	if interrupted {
		// The word "stopped" is what ui.Progress settles the module on.
		fmt.Fprintf(errOut, "keelbox: apply stopped %s, after %s. Every step before it is in place; the next apply carries on from there.\n",
			strings.TrimPrefix(err.Error(), engine.ErrInterrupted.Error()+" "), plural(len(res.Changes), "change", "changes"))
		return exitInterrupted
	}
	if err != nil {
		fmt.Fprintf(errOut, "keelbox: apply failed after %s: %s\n", plural(len(res.Changes), "change", "changes"), plain.Text(err.Error()))
		return 1
	}
	for _, d := range res.Deferred {
		fmt.Fprintf(out, "Deferred %s/%s: %s.\n", d.Module, d.Step, d.Detail)
	}
	for _, f := range res.Failed {
		fmt.Fprintf(errOut, "keelbox: %s/%s failed: %s\n", f.Module, f.Step, strings.TrimPrefix(f.Detail, f.Module+"/"+f.Step+": "))
	}
	took := res.Duration.Round(time.Second)
	switch {
	case len(res.Changes) == 0 && len(res.Failed) == 0 && len(res.Deferred) == 0 && len(warnings) == 0:
		fmt.Fprintf(out, "No changes. The box matches the config (%d checks, %s).\n", res.Checked, took)
	case len(res.Changes) == 0:
		fmt.Fprintf(out, "No changes applied (%d checks, %s).\n", res.Checked, took)
	default:
		fmt.Fprintf(out, "Applied %s in %s. Recorded in %s.\n", plural(len(res.Changes), "change", "changes"), took, logbook.Path)
	}
	for _, c := range res.Changes {
		if c.Module == "host" && c.Step == modules.BootstrapSudoersStep {
			// Said in so many words: the owner's own sudo changes.
			fmt.Fprintf(out, "Removed %s; sudo asks for the password again.\n", strings.TrimPrefix(c.Detail, "remove "))
		}
	}
	applyPackagesNote(ctx, e, out)
	for _, w := range warnings {
		fmt.Fprintln(errOut, "keelbox: warning:", w)
	}
	if len(res.Failed) > 0 {
		fmt.Fprintf(errOut, "keelbox: %s failed; the rest of the box is applied. Fix and re-run keelbox apply.\n", plural(len(res.Failed), "step", "steps"))
		return 1
	}
	return 0
}

// Doctor prints verify findings and drift. Exit 1 on any failure.
func Doctor(ctx context.Context, e *engine.Env, mods []engine.Module, verbose bool, out io.Writer) int {
	fmt.Fprint(out, header(e, "doctor"))
	fs := engine.Doctor(ctx, e, mods)
	counts := map[engine.Level]int{}
	mod := ""
	for _, f := range fs {
		counts[f.Level]++
		if f.Module != mod {
			mod = f.Module
			fmt.Fprintf(out, "\n%s\n", mod)
		}
		check, detail := doctorText(f, verbose)
		fmt.Fprintf(out, "  %-4s  %-24s %s\n", f.Level, check, detail)
	}
	fmt.Fprintf(out, "\n%d ok, %s, %s.\n", counts[engine.LevelOK], plural(counts[engine.LevelWarn], "warning", "warnings"), plural(counts[engine.LevelFail], "failure", "failures"))
	if engine.Failed(fs) {
		return 1
	}
	return 0
}

// doctorText leaves the check IDs and full findings intact for scheduled
// reports, notifications and JSON.
func doctorText(f engine.Finding, verbose bool) (string, string) {
	id := f.Module + "/" + f.Check
	check := strings.TrimPrefix(doctorrun.CheckName(id), f.Module+"/")
	detail := plain.Line(f.Detail)
	switch id {
	case "agents/codex":
		detail = agentVersion(f.Check, detail)
	case "host/agent-net":
		if !verbose && f.Level == engine.LevelOK {
			detail = "network rules match the config"
		}
	case "host/io-weight":
		if !verbose && f.Level == engine.LevelOK {
			detail = "disk scheduling checked"
		}
	}
	return check, detail
}

// statusTimeout bounds each command status runs as the agent.
const statusTimeout = 20 * time.Second

// Status prints a short summary.
func Status(ctx context.Context, e *engine.Env, out io.Writer) int {
	// Rows carry the agent's session names and its CLIs' output.
	row := func(k, v string) { fmt.Fprintf(out, "%-10s %s\n", k, plain.Line(v)) }
	row("box", fmt.Sprintf("%s (Ubuntu %s %s)", e.Cfg.Box, e.Facts.OSVersion, e.Facts.Arch))
	recs, _ := logbook.Read(e.X)
	row("keelbox", boxVersion(logbook.BoxVersion(recs)))
	var lastApply time.Time
	if l := logbook.Last(recs, logbook.KindApply); l != nil {
		lastApply = l.Time
		row("applied", fmt.Sprintf("%s, %s, %s", l.Time.Format("2006-01-02 15:04 MST"), l.Result, plural(len(l.Changes), "change", "changes")))
	} else {
		row("applied", "never")
	}
	if s, ok := runs.Unfinished(ctx, e.X, lastApply); ok {
		d := s.Describe(time.Now())
		if !s.Running {
			d += "; carry on: keelbox apply " + e.Cfg.Box
		}
		row("setup", d)
	}
	if up, err := system.Output(ctx, e.X, system.C("uptime", "-p")); err == nil {
		row("uptime", up)
	}
	if df, err := system.Output(ctx, e.X, system.C("df", "--output=pcent", "/")); err == nil {
		row("disk", strings.TrimSpace(lastLine(df))+" of / used")
	}
	if free, err := system.Output(ctx, e.X, system.C("free", "-m")); err == nil {
		row("memory", memUsed(free))
	}
	if u := modules.AgentUsageSummary(ctx, e); u != "" {
		row("agent", u)
	}
	if snap, found, _ := snapshot.Read(e.X); found {
		if h := snap.Host; h != nil {
			v := fmt.Sprintf("%s, %s memory", plural(h.CPUs, "CPU", "CPUs"), agentlimits.Size(h.Memory))
			if why := modules.SmallHost(h.CPUs, h.Memory); why != "" {
				v += "; small: " + why
			}
			row("size", v)
		}
		if snap.Updates != nil {
			v := updatesCell(snap.Updates)
			if snap.Updates.RebootRequired != nil {
				v += " (reboot needed since " + snap.Updates.RebootRequired.Local().Format("2006-01-02 15:04") + ": " + rebootNote(e.Cfg) + ")"
			}
			row("updates", v)
		}
	}
	if e.Cfg.Tailscale() {
		st := "not connected; " + modules.TailnetJoin(e)
		if modules.TailscaleRunning(ctx, e) {
			st = "connected"
		}
		row("tailnet", st)
		ssh := modules.PublicSSHOpen(e.X)
		rec, _ := modules.ReadPublicSSHStatus(e.X)
		switch {
		case rec.State == "restricted":
			ssh = "restricted by UFW"
		case rec.State == "closed" && e.Cfg.PublicSSHMode() == config.PublicSSHLAN:
			ssh = "closed to the internet. LAN access depends on your firewall."
		case rec.State == "closed":
			ssh = "closed: tailnet only"
		}
		row("ssh", ssh)
	}
	if e.Cfg.PreviewsEnabled() {
		row("previews", modules.PreviewsSummary(e))
	}
	if e.Cfg.BackupEnabled() {
		row("backup", modules.BackupSummary(e))
	}
	row("doctor", doctorrun.Summary(e.X, e.Cfg.DoctorSchedule(), e.Cfg.Box, lastApply, time.Now()))
	if s := notify.Summary(e.Cfg, e.X); s != "" {
		row("notify", s)
	}
	if e.Cfg.Tmux() {
		agent := e.Cfg.Users.Agent.Name
		c := system.As(agent, "tmux", "list-sessions", "-F", "#S (#{session_windows} #{?#{==:#{session_windows},1},window,windows})")
		c.Timeout = statusTimeout
		s, err := system.Output(ctx, e.X, c)
		if err != nil || s == "" {
			s = "none"
		}
		row("sessions", strings.ReplaceAll(s, "\n", ", "))
	}
	if e.Cfg.RemoteControl() {
		row("remote", "Claude Code Remote Control "+modules.RemoteControlSummary(ctx, e))
	}
	var agents []string
	for _, a := range e.Cfg.Agents {
		spec, _ := agentcli.Lookup(a)
		c := system.As(e.Cfg.Users.Agent.Name, e.AgentTool(spec.Bin), "--version")
		c.Timeout = statusTimeout
		v, err := system.Output(ctx, e.X, c)
		if err != nil {
			v = "missing"
		}
		agents = append(agents, a+" "+agentVersion(a, firstLine(v)))
	}
	if len(agents) > 0 {
		row("agents", strings.Join(agents, ", "))
	}
	processes := watch.Agents(ctx, e, time.Now())
	for _, process := range processes.Rows {
		row("process", process.String())
	}
	if processes.Cut > 0 {
		row("process", fmt.Sprintf("%d more not shown", processes.Cut))
	}
	projectRows(out, e.Cfg.Box, projects.Probe(ctx, e.X, e.Cfg))
	installRows(ctx, e, out)
	for _, r := range watch.StatusRows(e.X, e.Cfg.Watchdog()) {
		row(r[0], r[1])
	}
	return 0
}

func boxVersion(version, release string) string {
	if version == "" {
		return "no installed version recorded"
	}
	if release == "" {
		return version + ", no applied release recorded"
	}
	return version + ", release " + release
}

func agentVersion(name, line string) string {
	if name == config.AgentCodex {
		line = strings.TrimPrefix(line, "codex-cli ")
	}
	return strings.TrimPrefix(line, name+" ")
}

// projectRows prints the agent's projects: a summary row, then a line for
// each under the value column. The names are the agent's; they were made
// plain where they were read and are again here.
func projectRows(out io.Writer, box string, p *snapshot.Projects) {
	summary := p.Summary()
	if p == nil {
		summary = "unknown. Check the projects directory with keelbox ssh " + box
	}
	fmt.Fprintf(out, "%-10s %s\n", "projects", plain.Line(summary))
	for _, l := range p.Rows() {
		fmt.Fprintf(out, "%-10s %s\n", "", plain.Line(l))
	}
	fmt.Fprintf(out, "%-10s %s\n", "", workLimits)
}

// StatusJSON prints the box's status snapshot, collected now, as one line
// of JSON: what keelbox destroy reads before it deletes a server.
func StatusJSON(ctx context.Context, e *engine.Env, out io.Writer) int {
	s := watch.Collect(ctx, e, time.Now().UTC())
	s.Network = modules.NetworkStatus(ctx, e)
	s.Network.RefreshError = modules.LastNetworkError(e)
	s.Schema = snapshot.Schema
	agents := watch.Agents(ctx, e, s.Written)
	b, err := json.Marshal(struct {
		snapshot.Status
		Agents []watch.Agent `json:"agents"`
		Cut    int           `json:"agents_not_shown"`
	}{s, agents.Rows, agents.Cut})
	if err != nil {
		fmt.Fprintln(out, "keelbox:", err)
		return 1
	}
	fmt.Fprintln(out, string(b))
	return 0
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return l[len(l)-1]
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}

func memUsed(free string) string {
	for _, l := range strings.Split(free, "\n") {
		f := strings.Fields(l)
		if len(f) >= 7 && f[0] == "Mem:" {
			return fmt.Sprintf("%s MB used of %s MB, %s MB available", f[2], f[1], f[6])
		}
	}
	return "unknown"
}

// prepareBoxSettings checks apply before starting even a detached run.
// Leave omitted settings unresolved until apply holds the lock.
func prepareBoxSettings(cmd string, e *engine.Env) error {
	if cmd == "apply" {
		preview := *e.Cfg
		preview.Notify.Channels = slices.Clone(preview.Notify.Channels)
		return applyBoxSettings(&engine.Env{X: e.X, Cfg: &preview})
	}
	return resolveBoxSettings(e.X, e.Cfg, cmd)
}

func applyBoxSettings(e *engine.Env) error {
	if err := modules.CheckOnBoxSecrets(e); err != nil {
		return err
	}
	return resolveBoxSettings(e.X, e.Cfg, "apply")
}

// Only root's applied config supplies omitted paths and free text. Check
// destinations for commands that install or use the secrets.
func resolveBoxSettings(x system.Executor, c *config.Config, cmd string) error {
	backups := cmd == "backup" || cmd == "restore"
	check := backups || cmd == "notify" || cmd == "apply"
	var reused []provider.BoxSecret
	for _, f := range provider.BoxSecrets(c) {
		if !f.OnBox() {
			continue
		}
		if !check {
			*f.Path = f.Installed
			continue
		}
		reused = append(reused, f)
	}
	if !c.KeepOnBox && len(reused) == 0 {
		return nil
	}
	raw, err := x.ReadFile(modules.ConfigPath)
	old, parseErr := config.Parse(raw, modules.ConfigPath)
	if err != nil || parseErr != nil || old.Box != c.Box || old.KeepOnBox {
		return fmt.Errorf("reusing settings or secrets needs the applied config for %s at %s. On the first computer run keelbox apply %s", c.Box, modules.ConfigPath, c.Box)
	}
	if len(reused) > 0 {
		if err := checkDestinations(c, old, reused); err != nil {
			return err
		}
		for _, f := range reused {
			*f.Path = f.Installed
		}
	}
	if !c.KeepOnBox {
		return nil
	}
	if c.BackupEnabled() {
		if backups {
			// An imported retention policy takes effect only after apply.
			c.Backup.Keep = old.Backup.Keep
		}
		if c.Backup.Paths == nil {
			c.Backup.Paths = old.Backup.Paths
		}
		if c.Backup.Exclude == nil {
			c.Backup.Exclude = old.Backup.Exclude
		}
	}
	if c.RemoteControl() && c.Sessions.RemoteControl.Directory == "" {
		c.Sessions.RemoteControl.Directory = old.Sessions.RemoteControl.Directory
	}
	if c.Primer.Notes == "" {
		c.Primer.Notes = old.Primer.Notes
	}
	c.KeepOnBox = false
	if err := c.Validate(); err != nil {
		return fmt.Errorf("%w. Check the installed settings with keelbox doctor %s", err, c.Box)
	}
	return nil
}

// A removed channel or optional secret must not pick up a leftover file.
func checkDestinations(c, old *config.Config, reused []provider.BoxSecret) error {
	channels := make(map[string]*config.Channel)
	for _, f := range provider.BoxSecrets(old) {
		if f.Channel != nil {
			channels[f.Installed] = f.Channel
		}
	}
	for _, f := range reused {
		where := "backup.repository"
		if ch := f.Channel; ch != nil {
			where = "notify channel " + ch.Name
			was := channels[f.Installed]
			if was != nil && was.Type == ch.Type && was.NtfyServer() == ch.NtfyServer() && was.ChatID == ch.ChatID {
				continue
			}
		} else if c.Backup.Repository == old.Backup.Repository {
			continue
		}
		return fmt.Errorf("%s differs from the applied settings for %s. If settings changed on another computer, run keelbox export %[3]s fresh.keelbox there. Bring the file here, then run keelbox forget %[3]s and keelbox import fresh.keelbox", where, f.Field, c.Box)
	}
	return nil
}
