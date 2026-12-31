package modules

import (
	"context"
	"fmt"
	"time"

	"github.com/keelbox/keelbox/internal/agentlimits"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/events"
	"github.com/keelbox/keelbox/internal/reports"
	snap "github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/watch"
)

// Watch installs keelbox's day-two units (ADR 0030): the watch run, every
// two minutes, the events service, which reads the agent's events file
// as the agent whenever it changes (ADR 0032), and the boot marker that
// tells a power loss or crash from a reboot (ADR 0040), and the unit that
// notes the agent's conversations at shutdown (ADR 0096). The watch run
// also updates the limits and primer after a resize (ADR 0115).
type Watch struct{}

func (Watch) Name() string                { return "watch" }
func (Watch) Enabled(*config.Config) bool { return true }

// The events units.
const (
	EventsCommand = "events-sync"
	eventsService = "keelbox-events.service"
	eventsPath    = "keelbox-events.path"
)

var watchService = rootService{
	Unit: watch.Service, Header: ". The watch run: heartbeat, status snapshot, queued events.",
	Description: "keelbox watch run", Command: watch.Command, DayTwo: true, Timeout: "1min",
}

const (
	watchBootSec     = 90
	watchAccuracySec = 15
	// Allow another 15 seconds for the service to start and write its heartbeat.
	firstWatchRun = (watchBootSec + watchAccuracySec + 15) * time.Second
)

var watchTimer = rootTimer{
	Unit: watch.Timer, Header: ". Starts the watch run every two minutes.", Description: "keelbox watch schedule",
	Service: watch.Service, Timer: []string{fmt.Sprintf("OnBootSec=%ds", watchBootSec), "OnUnitActiveSec=2min", fmt.Sprintf("AccuracySec=%ds", watchAccuracySec)},
}

var eventsSyncService = rootService{
	Unit: eventsService, Header: ". Reads the agent's events file, as the agent, into the event queue.",
	Description: "keelbox events: read the agent's events", Command: EventsCommand, DayTwo: true, Timeout: "1min",
}

func eventsPathUnit(agentHome string) rootPath {
	return rootPath{
		Unit: eventsPath, Header: ". Starts the events service when the agent's events file changes.",
		Description: "keelbox events: watch the agent's events file", Service: eventsService,
		Modified: agentHome + "/" + events.AgentFile,
	}
}

// bootUnit marks clean shutdowns. With the default dependencies systemd
// stops it at every orderly shutdown or reboot, before /var/lib is
// unmounted; its stop touches the marker its next start looks for.
var bootUnit = fmt.Sprintf(`# Managed by keelbox. Marks each clean shutdown, so the next boot can tell a
# power loss, crash or hard reset from a reboot.
[Unit]
Description=keelbox boot and clean-shutdown marker
RequiresMountsFor=%[1]s

[Service]
Type=oneshot
RemainAfterExit=yes
ExecCondition=%[2]s %[3]s %[4]s
ExecStart=%[2]s %[4]s
ExecStop=/usr/bin/touch %[5]s
TimeoutSec=30

[Install]
WantedBy=multi-user.target
`, watch.PowerDir, BinaryPath, HasCommand, watch.BootCommand, watch.CleanMarker)

// The conversations unit (ADR 0096). It does nothing at start; its stop,
// at every orderly shutdown or reboot, notes the tmux panes where Claude
// Code or Codex runs, so the first watch runs after the boot open their
// conversations again. The drop-in orders every user manager before it, so
// systemd stops it, and the note is taken, while the agent's tmux server
// still runs. A keelbox too old to know the command fails the stop, which
// is ignored.
const (
	ConversationsUnit = "keelbox-conversations.service"
	conversationsDrop = "user@.service.d/50-keelbox-conversations.conf"
)

var conversationsUnit = fmt.Sprintf(`# Managed by keelbox. At every orderly shutdown or reboot, notes the tmux
# panes running a recognised agent CLI, so the next boot opens their
# conversations again.
[Unit]
Description=keelbox: note the agent's conversations at shutdown
RequiresMountsFor=%[1]s
# A watch run still going stops first, so its save cannot land on this one.
Before=%[6]s

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/rm -f %[5]s
ExecStop=-%[2]s %[3]s --local %[4]s
TimeoutStopSec=30

[Install]
WantedBy=multi-user.target
`, watch.Dir, BinaryPath, watch.NoteCommand, ConfigPath, watch.ShutdownSavedPath, watch.Service)

var conversationsOrder = `# Managed by keelbox. Stops each user manager after
# ` + ConversationsUnit + `, so at shutdown it notes the agent's
# conversations while their tmux server still runs.
[Unit]
Before=` + ConversationsUnit + `
`

// Only reports and notification hooks write the agent's events file.
// The root queue also serves doctor and watch on boxes without either.
func agentEvents(c *config.Config) bool {
	return c.ReportsEnabled() || len(c.Notify.Channels) > 0
}

func (Watch) Steps(e *engine.Env) []engine.Step {
	steps := []engine.Step{
		engine.DirStep("watch-dir", watch.Dir, 0o755, "root", "root"),
		engine.DirStep("power-dir", watch.PowerDir, 0o755, "root", "root"),
		unitFileStep("boot-unit-file", watch.BootUnit, bootUnit, false),
		engine.ServiceStep("boot-unit", watch.BootUnit),
		engine.DirStep("events-dir", events.Dir, 0o700, "root", "root"),
		engine.DirStep("events-queue-dir", events.QueueDir, 0o700, "root", "root"),
		serviceStep("watch-service-unit", watchService),
	}
	if e.Cfg.TmuxRecovery() {
		steps = append(steps,
			unitFileStep("conversations-order", conversationsDrop, conversationsOrder, false),
			unitFileStep("conversations-unit-file", ConversationsUnit, conversationsUnit, false),
			engine.ServiceStep("conversations-unit", ConversationsUnit),
		)
	}
	if e.Cfg.ReportsEnabled() {
		steps = append(steps, engine.DirStep("reports-dir", reports.Dir, 0o700, "root", "root"))
	}
	steps = append(steps, timerSteps("watch-timer", watchTimer)...)
	if agentEvents(e.Cfg) {
		agent := e.AgentUser()
		steps = append(steps,
			engine.DirStep("agent-events-dir", agent.Home+"/"+events.AgentDir, 0o700, agent.Name, agent.Name),
			serviceStep("events-service-unit", eventsSyncService),
		)
		steps = append(steps, pathSteps("events-path", eventsPathUnit(agent.Home))...)
	}
	return steps
}

// Only a missed run fails. Until then a resize can still be pending.
func lastWatchRun(ctx context.Context, x system.Executor, st watch.State) engine.Finding {
	age := time.Since(st.Heartbeat).Round(time.Second)
	switch {
	case st.Heartbeat.IsZero():
		return warn("watch", "last-run", "no automatic check yet. It starts within two minutes of apply")
	case age <= watch.StaleAfter:
		return ok("watch", "last-run", fmt.Sprintf("%s ago", age))
	case watch.BeforeFirstRun(ctx, x, st.Heartbeat, st.BootID, firstWatchRun):
		return warn("watch", "last-run", "the last automatic check was before this boot. The first run is due within two minutes of boot")
	default:
		return fail("watch", "last-run", fmt.Sprintf("last automatic check %s ago, over %s: journalctl -u %s", age, watch.StaleAfter, watch.Service))
	}
}

func (Watch) Verify(ctx context.Context, e *engine.Env) []engine.Finding {
	const mod = "watch"
	var out []engine.Finding
	units := [][2]string{{"timer", watch.Timer}, {"boot-marker", watch.BootUnit}}
	if agentEvents(e.Cfg) {
		units = append(units, [2]string{"events-path", eventsPath})
	}
	if e.Cfg.TmuxRecovery() {
		units = append(units, [2]string{"conversations", ConversationsUnit})
	}
	for _, u := range units {
		if system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", u[1])) {
			out = append(out, ok(mod, u[0], u[1]+" active"))
		} else {
			out = append(out, fail(mod, u[0], u[1]+" is inactive, so run keelbox apply "+e.Cfg.Box))
		}
	}
	st, _ := watch.ReadState(e.X)
	last := lastWatchRun(ctx, e.X, st)
	if last.Level != engine.LevelOK {
		last.Detail += ". To run it now, use " + adminCommand(e, "sudo systemctl start "+watch.Service)
	}
	out = append(out, last)
	if q, err := events.Pending(e.X); err == nil {
		out = append(out, ok(mod, "event-queue", fmt.Sprintf("%d queued", len(q))))
	}
	return out
}

// WatchMaintenance restricts the watch run to these two repairs.
var WatchMaintenance = &watch.Maintenance{Resize: Resize, Network: watchNetwork}

// Resize follows changes in the box's memory (ADR 0115).
// Keep the deadline through each check, change and re-check, including
// the primer links and blocks in the agent's home (ADR 0133).
func Resize(ctx context.Context, e *engine.Env, host *snap.Host) (held bool, err error) {
	mem := forLimits(e, system.Memory{RAM: host.Memory})
	if holdCeiling(ctx, e, mem) {
		return true, nil
	}
	steps := []engine.Step{agentSliceStep(true)}
	if l, on := limitsSlowDown(e.Cfg); on {
		steps = append(steps, workSliceSteps(memoryHigh(l, mem))...)
	}
	for _, step := range steps {
		if _, err := engine.ApplyStep(ctx, e, "host", step); err != nil {
			return false, err
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	if e.Cfg.PrimerEnabled() {
		if err := refreshPrimer(ctx, e, renderPrimer(e, host)); err != nil {
			return false, fmt.Errorf("%w. Run keelbox apply %s", err, e.Cfg.Box)
		}
	}
	return false, nil
}

// Leave a tenth of the new ceiling free for allocations while systemd
// reloads. A reload by something else can still lower it at any time.
func holdCeiling(ctx context.Context, e *engine.Env, mem memInfo) bool {
	l, _ := e.Cfg.AgentLimits()
	ceiling := l.MemoryMax(mem.RAM)
	if ceiling < 0 {
		return false
	}
	u := e.AgentUser()
	c, found, _ := agentlimits.ReadSlice(ctx, e.X, u.UID)
	if !found || !c.HasMemoryMax {
		return false
	}
	if c.MemoryMax >= 0 && (c.MemoryMax <= ceiling || sameCeiling(l, mem, c.MemoryMax)) {
		return false
	}
	if path := sliceOwners(ctx, e, u.UID)["MemoryMax"]; path != "" && path != fmt.Sprintf(agentSliceDropIn, u.UID) {
		return false
	}
	var reader agentlimits.Reader = e.X
	if c.Systemd {
		reader = e.FS(u.Name)
	}
	return c.Memory < 0 || agentlimits.WorkingSet(reader, u.UID, c.Memory) > ceiling-ceiling/10
}
