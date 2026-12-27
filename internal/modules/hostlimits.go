package modules

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/agentlimits"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	statussnap "github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/watch"
)

// users.agent.limits (docs/adr/0048-agent-limits.md, 0052): a drop-in for
// the agent's user-UID.slice, which holds every process of the account
// (its SSH sessions, and its user manager with tmux, Remote Control and
// rootless Docker), caps its CPU and memory together. The memory slow-down
// mark (MemoryHigh) is on the slices the agent's user manager runs its
// services in, not on the whole account: past it the kernel holds back
// every allocation below it, and on the account it held back the user
// manager itself, so systemctl --user hung. A drop-in for
// user.slice lowers the weight of logins against system services, so a
// media server transcoding keeps most of the CPU while an agent builds.
// The agent's tmux and Remote Control services keep running when the
// kernel stops one of their processes at the memory ceiling. Without
// limits, keelbox removes its drop-ins and leaves the slices as systemd
// has them.

const (
	agentSliceDropIn = "/etc/systemd/system/user-%d.slice.d/50-keelbox-limits.conf"
	// managerDropIn points the agent's user manager, and no one else's, at
	// AgentUserConfig for unit files and drop-ins.
	managerDropIn = "/etc/systemd/system/user@%d.service.d/50-keelbox-limits.conf"
	// AgentUserConfig is a root-owned XDG config directory only the agent's
	// user manager reads: its systemd/user holds the slow-down drop-ins.
	AgentUserConfig = "/etc/keelbox/agent-user"
	loginsDropIn    = "/etc/systemd/system/user.slice.d/50-keelbox-limits.conf"
	oomDropInName   = "50-keelbox-oom.conf"
)

// agentOOMDropIns are the agent's user units that keep running when the
// kernel's OOM killer stops one of their processes: systemd's default for a
// service is to stop it, which for tmux would end every session.
var agentOOMDropIns = []string{"/etc/systemd/user/" + tmuxService + ".d/" + oomDropInName, "/etc/systemd/user/" + RemoteControlUnit + ".d/" + oomDropInName}

const oomConfig = `# Managed by keelbox (users.agent.limits): when the kernel stops one of
# this service's processes at the agent's memory ceiling, the others (every
# other tmux session) keep running.
[Service]
OOMPolicy=continue
`

// agentWorkSlices are the user manager's slices the agent's work runs in:
// services (tmux, Remote Control, rootless Docker) in app.slice, rootless
// Docker's containers in user.slice, and background.slice. session.slice
// (the user's D-Bus) and init.scope (the manager itself) are left out.
var agentWorkSlices = []string{"app.slice", "background.slice", "user.slice"}

func workSliceDropIn(slice string) string {
	return AgentUserConfig + "/systemd/user/" + slice + ".d/50-keelbox-limits.conf"
}

const managerConfig = `# Managed by keelbox (users.agent.limits): this user manager, the agent's,
# also reads unit drop-ins from /etc/keelbox/agent-user/systemd/user, where
# keelbox puts the memory slow-down mark on the slices its services run in.
[Service]
Environment=XDG_CONFIG_DIRS=/etc/keelbox/agent-user:/etc/xdg
`

// highBytes is the page-aligned slow-down mark, or -1 when we need
// the box's RAM to calculate it and could not read it.
func highBytes(l config.Limits, ram int64) int64 {
	if l.MemoryBytes > 0 {
		return l.MemoryHighBytes() &^ 4095
	}
	if ram > 0 && l.MemoryPercent > 0 {
		return ram / 100 * int64(l.MemoryHighPercent()) &^ 4095
	}
	return -1
}

func memoryHigh(l config.Limits, mem memInfo) string {
	if n := highBytes(l, mem.RAM); n >= 0 {
		return strconv.FormatInt(n, 10)
	}
	return strconv.Itoa(l.MemoryHighPercent()) + "%"
}

func workSliceConfig(high string) string {
	return "# Managed by keelbox (users.agent.limits): past this the kernel reclaims the\n" +
		"# memory of the agent's services and holds back their allocations, so they\n" +
		"# slow down before the ceiling on user-UID.slice stops one.\n[Slice]\nMemoryHigh=" + high + "\n"
}

func cpuQuota(l config.Limits, cpus int) int {
	if l.CPUPercent >= 100 {
		return 0
	}
	return l.CPUPercent * cpus
}

// agentSliceConfig is the agent slice's drop-in for cpus CPUs.
// The swap the agent may use is its share of RAM applied to the swap
// there is, so it cannot fill the swap other services fall back on.
func agentSliceConfig(l config.Limits, cpus int, mem memInfo, container bool) string {
	var b strings.Builder
	b.WriteString(`# Managed by keelbox (users.agent.limits): what the agent's processes use
# together, its SSH sessions, tmux, Remote Control and rootless Docker.
[Slice]
`)
	if quota := cpuQuota(l, cpus); quota > 0 {
		fmt.Fprintf(&b, "# %d%% of %d CPUs; systemd counts one CPU as 100%%.\nCPUQuota=%d%%\n", l.CPUPercent, cpus, quota)
	}
	fmt.Fprintf(&b, "CPUWeight=%d\nIOWeight=%d\n", l.CPUWeight, l.IOWeight)
	// The slow-down mark is on the user manager's slices (workSliceConfig).
	switch {
	case l.MemoryPercent > 0 && !container:
		fmt.Fprintf(&b, "# The kernel stops the largest process at the ceiling.\nMemoryMax=%d%%\n", l.MemoryPercent)
	case l.MemoryMax(mem.RAM) >= 0:
		// In a container systemd can resolve a percentage against host RAM.
		fmt.Fprintf(&b, "# The kernel stops the largest process at the ceiling.\nMemoryMax=%d\n", l.MemoryMax(mem.RAM))
	}
	if sw := agentSwap(l, mem); sw >= 0 {
		fmt.Fprintf(&b, "# The same share of the %s of swap.\nMemorySwapMax=%d\n", agentlimits.Size(mem.Swap), sw)
	}
	return b.String()
}

// memInfo is RAM and swap, from /proc/meminfo.
type memInfo struct {
	RAM, Swap int64
	recorded  bool // RAM is still within the recorded size
}

func limitMemInfo(e *engine.Env) memInfo {
	data, _ := e.X.ReadFile("/proc/meminfo")
	var m memInfo
	for _, l := range strings.Split(string(data), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		n, _ := strconv.ParseInt(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			m.RAM = n << 10
		case "SwapTotal:":
			m.Swap = n << 10
		}
	}
	st, _ := watch.ReadState(e.X)
	m.RAM = st.LimitRAM(m.RAM)
	m.recorded = st.Size != nil && st.Size.RAM == m.RAM
	return m
}

// agentSwap is MemorySwapMax, or -1 for none: no memory limit, or no swap.
func agentSwap(l config.Limits, m memInfo) int64 {
	switch {
	case m.Swap <= 0:
		return -1
	case l.MemoryPercent > 0:
		return m.Swap / 100 * int64(l.MemoryPercent)
	case l.MemoryBytes > 0 && m.RAM > 0:
		if l.MemoryBytes >= m.RAM {
			return m.Swap
		}
		return int64(float64(m.Swap) * float64(l.MemoryBytes) / float64(m.RAM))
	}
	return -1
}

func loginsConfig(l config.Limits) string {
	return fmt.Sprintf(`# Managed by keelbox (users.agent.limits): logins, the agent's included,
# yield to system services (weight 100) when both want the CPU or disk.
[Slice]
CPUWeight=%d
IOWeight=%d
`, l.CPUWeight, l.IOWeight)
}

func daemonReload(ctx context.Context, e *engine.Env) error {
	_, err := e.X.Run(ctx, system.C("systemctl", "daemon-reload"))
	return err
}

// agentDaemonReload makes the agent's user manager read the OOM drop-ins;
// no unit restarts.
func agentDaemonReload(ctx context.Context, e *engine.Env) error {
	u, err := e.X.LookupUser(e.Cfg.Users.Agent.Name)
	if err != nil || !system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", fmt.Sprintf("user@%d.service", u.UID))) {
		return nil // read when the user manager starts
	}
	_, err = e.X.Run(ctx, userctl(u.Name, "daemon-reload"))
	return err
}

func cpuCount(ctx context.Context, e *engine.Env) (int, error) {
	out, err := system.Output(ctx, e.X, system.C("nproc"))
	if err != nil {
		return 0, fmt.Errorf("count the CPUs (nproc): %w", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || n < 1 {
		return 0, fmt.Errorf("nproc printed %q", out)
	}
	return n, nil
}

func agentLimitsSteps(c *config.Config) []engine.Step {
	l, on := c.AgentLimits()
	steps := []engine.Step{agentSliceStep(false), agentManagerStep()}
	if !on {
		steps = append(steps, keelboxFileAbsentStep("logins-weight", loginsDropIn, daemonReload))
		for i, p := range agentOOMDropIns {
			steps = append(steps, keelboxFileAbsentStep(fmt.Sprintf("agent-oom-policy-%d", i+1), p, agentDaemonReload))
		}
	} else {
		steps = append(steps, engine.FileStep("logins-weight", engine.File{Path: loginsDropIn, Content: []byte(loginsConfig(l)), Mode: 0o644, OnChange: daemonReload}))
		for i, p := range agentOOMDropIns {
			steps = append(steps, engine.FileStep(fmt.Sprintf("agent-oom-policy-%d", i+1), engine.File{Path: p, Content: []byte(oomConfig), Mode: 0o644, OnChange: agentDaemonReload}))
		}
	}
	return append(steps, workSliceSteps()...)
}

// limitsMemory reports whether the config caps the agent's memory.
func limitsMemory(c *config.Config) (config.Limits, bool) {
	l, on := c.AgentLimits()
	return l, on && (l.MemoryPercent > 0 || l.MemoryBytes > 0)
}

// limitsSlowDown reports whether the agent's services have a slow-down
// mark below the ceiling: with a ceiling the config sets, not the default.
func limitsSlowDown(c *config.Config) (config.Limits, bool) {
	l, on := limitsMemory(c)
	return l, on && l.SlowDown
}

// agentManagerStep writes or removes the agent's user manager drop-in,
// whose path holds the agent's UID. The manager reads it when it starts
// (at boot, with lingering); until then agentMemoryHighStep sets the mark
// on the running one.
func agentManagerStep() engine.Step {
	file := func(e *engine.Env) (engine.Step, bool) {
		u, err := e.X.LookupUser(e.Cfg.Users.Agent.Name)
		if err != nil {
			return engine.Step{}, false
		}
		path := fmt.Sprintf(managerDropIn, u.UID)
		if _, on := limitsSlowDown(e.Cfg); !on {
			return keelboxFileAbsentStep("agent-manager", path, daemonReload), true
		}
		return engine.FileStep("agent-manager", engine.File{Path: path, Content: []byte(managerConfig), Mode: 0o644, OnChange: daemonReload}), true
	}
	return engine.Step{
		Name: "agent-manager",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			s, ok := file(e)
			if !ok {
				if _, on := limitsSlowDown(e.Cfg); on {
					return engine.Pending("point %s's user manager at %s once the account exists", e.Cfg.Users.Agent.Name, AgentUserConfig), nil
				}
				return engine.Converged(), nil
			}
			return s.Check(ctx, e)
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			if s, ok := file(e); ok {
				return s.Apply(ctx, e)
			}
			return nil
		},
	}
}

// workSliceSteps write the slow-down mark for the user manager's work
// slices, or remove it, then make the running manager use it.
func workSliceSteps() []engine.Step {
	var steps []engine.Step
	for _, slice := range agentWorkSlices {
		path := workSliceDropIn(slice)
		steps = append(steps, engine.Step{
			Name: "agent-memory-high-" + strings.TrimSuffix(slice, ".slice"),
			Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
				return workSliceFile(e, path).Check(ctx, e)
			},
			Apply: func(ctx context.Context, e *engine.Env) error {
				return workSliceFile(e, path).Apply(ctx, e)
			},
		})
	}
	return append(steps, agentMemoryHighStep())
}

func workSliceFile(e *engine.Env, path string) engine.Step {
	l, on := limitsSlowDown(e.Cfg)
	if !on {
		return keelboxFileAbsentStep("", path, agentDaemonReload)
	}
	return engine.FileStep("", engine.File{Path: path, Content: []byte(workSliceConfig(memoryHigh(l, limitMemInfo(e)))), Mode: 0o644, OnChange: agentDaemonReload})
}

// agentMemoryHighStep makes the running user manager's work slices carry
// the mark. A manager that started before agentManagerStep's drop-in does
// not read AgentUserConfig until it starts again, which would end every
// session; set-property --runtime gives its slices the mark now, until it
// next starts and reads the drop-ins itself. Without a memory limit, a mark
// keelbox set that way is lifted.
func agentMemoryHighStep() engine.Step {
	want := func(e *engine.Env) string {
		if l, on := limitsSlowDown(e.Cfg); on {
			return memoryHigh(l, limitMemInfo(e))
		}
		return "infinity"
	}
	// stale lists the slices whose mark is not want.
	stale := func(ctx context.Context, e *engine.Env, u system.User) []string {
		var out []string
		w := want(e)
		for _, slice := range agentWorkSlices {
			if w == "infinity" {
				// Lift only what keelbox set at runtime; a mark of the
				// agent's own stays.
				data, err := e.FS(u.Name).ReadFile(fmt.Sprintf("/run/user/%d/systemd/user.control/%s.d/50-MemoryHigh.conf", u.UID, slice))
				if err == nil && !strings.Contains(string(data), "MemoryHigh=infinity") {
					out = append(out, slice)
				}
				continue
			}
			got, err := system.Output(ctx, e.X, userctl(u.Name, "show", "--value", "-p", "MemoryHigh", slice))
			if err == nil && strings.TrimSpace(got) != w {
				out = append(out, slice)
			}
		}
		return out
	}
	running := func(ctx context.Context, e *engine.Env) (system.User, bool) {
		u, err := e.X.LookupUser(e.Cfg.Users.Agent.Name)
		if err != nil || !system.Succeeds(ctx, e.X, system.C("systemctl", "is-active", "--quiet", fmt.Sprintf("user@%d.service", u.UID))) {
			return system.User{}, false
		}
		return u, true
	}
	return engine.Step{
		Name: "agent-memory-high",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			u, ok := running(ctx, e)
			if !ok {
				return engine.Converged(), nil // read when the user manager starts
			}
			if s := stale(ctx, e, u); len(s) > 0 {
				if want(e) == "infinity" {
					return engine.Pending("lift the memory slow-down mark on %s's %s", u.Name, strings.Join(s, ", ")), nil
				}
				return engine.Pending("set the memory slow-down mark on %s's %s", u.Name, strings.Join(s, ", ")), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			u, ok := running(ctx, e)
			if !ok {
				return nil
			}
			if _, err := e.X.Run(ctx, userctl(u.Name, "daemon-reload")); err != nil {
				return err
			}
			for _, slice := range stale(ctx, e, u) {
				if _, err := e.X.Run(ctx, userctl(u.Name, "set-property", "--runtime", slice, "MemoryHigh="+want(e))); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// The UID exists only once the account does. Decide at each check
// whether to change the drop-in or just reload a stale live limit.
func agentSliceStep(resize bool) engine.Step {
	const name = "agent-limits"
	reloaded := false
	reload := func(ctx context.Context, e *engine.Env) error {
		if err := daemonReload(ctx, e); err != nil {
			return engine.Defer("systemd reload failed (%v). Run keelbox apply %s", err, e.Cfg.Box)
		}
		reloaded = true
		return nil
	}
	check := func(ctx context.Context, e *engine.Env) (engine.Status, func(context.Context, *engine.Env) error, error) {
		l, on := e.Cfg.AgentLimits()
		u, err := e.X.LookupUser(e.Cfg.Users.Agent.Name)
		if err != nil {
			if on {
				return engine.Pending("limit %s's processes once the account exists", e.Cfg.Users.Agent.Name), nil, nil
			}
			return engine.Converged(), nil, nil
		}
		path := fmt.Sprintf(agentSliceDropIn, u.UID)
		if !on {
			drop := keelboxFileAbsentStep(name, path, daemonReload)
			st, err := drop.Check(ctx, e)
			return st, drop.Apply, err
		}
		cpus, err := cpuCount(ctx, e)
		if err != nil {
			return engine.Status{}, nil, err
		}
		mem := limitMemInfo(e)
		container := false
		if l.MemoryPercent > 0 {
			kind := containerType(ctx, e)
			container = kind != "" && kind != "none"
			if container && mem.RAM == 0 {
				return engine.Status{}, nil, engine.Defer("cannot calculate the container's memory ceiling. Check MemTotal in /proc/meminfo and run keelbox apply %s", e.Cfg.Box)
			}
		}
		content := agentSliceConfig(l, cpus, mem, container)
		drop := engine.FileStep(name, engine.File{Path: path, Content: []byte(content), Mode: 0o644, OnChange: reload})
		if st, err := drop.Check(ctx, e); err != nil || !st.OK {
			return st, drop.Apply, err
		}
		// systemd resolves MemoryMax percentages when it loads the unit.
		c, found, err := agentlimits.ReadSlice(ctx, e.X, u.UID)
		if err != nil && resize && !reloaded {
			return engine.Pending("reload %s after resize (live limits unavailable)", agentlimits.Slice(u.UID)), reload, nil
		}
		if !found {
			return engine.Converged(), nil, nil
		}
		bad, _ := sliceDrift(ctx, e, u.UID, cpus, mem, c, nil)
		if len(bad) == 0 {
			return engine.Converged(), nil, nil
		}
		// Apply records a deferral and continues. Watch receives the error
		// from ApplyStep and retries. The file check above stays mandatory.
		if reloaded {
			return engine.Status{}, nil, engine.Defer("warning, %s still differs after reload (%s). Run keelbox doctor %s", agentlimits.Slice(u.UID), strings.Join(bad, ", "), e.Cfg.Box)
		}
		return engine.Pending("reload %s (%s)", agentlimits.Slice(u.UID), strings.Join(bad, ", ")), reload, nil
	}
	return engine.Step{
		Name: name,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			st, _, err := check(ctx, e)
			return st, err
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			st, change, err := check(ctx, e)
			if err != nil || st.OK || change == nil {
				return err
			}
			return change(ctx, e)
		},
	}
}

// systemd resolves shares slightly differently and the kernel rounds to
// pages. Never confuse an unlimited value (-1) with a small limit.
func sameLimit(got, want int64) bool {
	const page = 64 << 10
	return got == want || got >= 0 && want >= 0 && got-want < page && want-got < page
}

// A reload can have resolved the percentage anywhere within the
// recorded size. While the size is changing allow half that margin.
func sameCeiling(l config.Limits, mem memInfo, got int64) bool {
	want := l.MemoryMax(mem.RAM)
	if l.MemoryPercent > 0 && got >= 0 && mem.RAM > 0 {
		margin := l.MemoryMax(watch.RAMThreshold(mem.RAM))
		if !mem.recorded {
			margin /= 2
		}
		return got-want < margin && want-got < margin
	}
	return sameLimit(got, want)
}

// Only percentages vary with RAM. Byte limits, including a container's
// MemoryMax, only vary by page rounding.
func matchesWrittenLimit(value string, got int64, mem memInfo) bool {
	if pct, ok := strings.CutSuffix(value, "%"); ok {
		n, err := strconv.Atoi(pct)
		return err == nil && sameCeiling(config.Limits{MemoryPercent: n}, mem, got)
	}
	n, err := strconv.ParseInt(value, 10, 64)
	return err == nil && sameLimit(got, n)
}

// Use MiB if rounding to tenths of a GB would hide the difference.
func limitDifference(name string, got, want int64) string {
	if got < 0 {
		return "no " + name + ", want " + agentlimits.Size(want)
	}
	if agentlimits.Size(got) == agentlimits.Size(want) {
		return fmt.Sprintf("%s %d MiB, want %d MiB", name, got>>20, want>>20)
	}
	return name + " " + agentlimits.Size(got) + ", want " + agentlimits.Size(want)
}

func sliceSettings(e *engine.Env, path string) map[string]string {
	b, _ := e.X.ReadFile(path)
	settings := make(map[string]string)
	slice := false
	for line := range strings.SplitSeq(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			slice = line == "[Slice]"
		} else if k, v, ok := strings.Cut(line, "="); slice && ok {
			settings[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return settings
}

// DropInPaths includes inherited and runtime files in systemd's load order.
// The last [Slice] assignment wins separately for each property.
func sliceOwners(ctx context.Context, e *engine.Env, uid int) map[string]string {
	out, _ := system.Output(ctx, e.X, system.C("systemctl", "show", "--value", "-p", "DropInPaths", agentlimits.Slice(uid)))
	files := make(map[string]string)
	for _, path := range strings.Fields(out) {
		for k := range sliceSettings(e, path) {
			files[k] = path
		}
	}
	return files
}

// sliceDrift compares the live controls. A file that still has its old
// value in force is file drift, already reported by the file check.
func sliceDrift(ctx context.Context, e *engine.Env, uid, cpus int, mem memInfo, c agentlimits.Counters, doctor *watch.State) (bad, warnings []string) {
	l, _ := e.Cfg.AgentLimits()
	ours := fmt.Sprintf(agentSliceDropIn, uid)
	written := sliceSettings(e, ours)
	var owners map[string]string
	pending := false
	if doctor != nil && doctor.Size != nil && cpus > 0 && mem.RAM > 0 {
		_, stale := lastWatchRun(doctor.Heartbeat)
		pending = !stale && !doctor.Size.Matches(cpus, mem.RAM)
	}
	var resizing []string
	add := func(prop, detail string, old, inForce bool) {
		if written[prop] == "" || inForce && !old {
			return
		}
		if owners == nil {
			owners = sliceOwners(ctx, e, uid)
		}
		if path := owners[prop]; path != "" && path != ours {
			warnings = append(warnings, path+" sets "+prop+" ("+detail+")")
		} else if old {
			resizing = append(resizing, detail)
		} else {
			bad = append(bad, detail)
		}
	}
	if quota := cpuQuota(l, cpus); c.HasCPUQuota && cpus > 0 && c.QuotaPercent != quota {
		add("CPUQuota", fmt.Sprintf("CPU quota %d%%, want %d%%", c.QuotaPercent, quota),
			pending && c.QuotaPercent == cpuQuota(l, doctor.Size.CPUs), written["CPUQuota"] == fmt.Sprintf("%d%%", c.QuotaPercent))
	}
	if c.HasMemoryMax {
		switch {
		case l.MemoryPercent > 0 && mem.RAM == 0:
			if c.MemoryMax < 0 {
				add("MemoryMax", "no memory ceiling", false, false)
			}
		case !sameLimit(c.MemoryMax, l.MemoryMax(mem.RAM)):
			old := pending && !sameCeiling(l, mem, c.MemoryMax) && sameCeiling(l, memInfo{RAM: doctor.Size.RAM, recorded: true}, c.MemoryMax)
			add("MemoryMax", limitDifference("memory ceiling", c.MemoryMax, l.MemoryMax(mem.RAM)), old,
				matchesWrittenLimit(written["MemoryMax"], c.MemoryMax, mem))
		}
	}
	if want := agentSwap(l, mem); c.HasMemorySwapMax && mem.RAM > 0 && want >= 0 && !sameLimit(c.MemorySwapMax, want) {
		inForce := matchesWrittenLimit(written["MemorySwapMax"], c.MemorySwapMax, mem)
		add("MemorySwapMax", limitDifference("swap ceiling", c.MemorySwapMax, want), pending && inForce, inForce)
	}
	if doctor == nil {
		return bad, warnings
	}
	if c.CPUWeight > 0 && c.CPUWeight != l.CPUWeight {
		add("CPUWeight", fmt.Sprintf("CPU weight %d, want %d", c.CPUWeight, l.CPUWeight), false, written["CPUWeight"] == strconv.Itoa(c.CPUWeight))
	}
	if l.SlowDown && c.AppSlice {
		mark := sliceSettings(e, workSliceDropIn("app.slice"))["MemoryHigh"]
		if mark != "" && c.MemoryHigh < 0 {
			bad = append(bad, "no memory slow-down mark on the agent's services (app.slice)")
		} else if want := highBytes(l, mem.RAM); mark != "" && want >= 0 && !sameLimit(c.MemoryHigh, want) {
			detail := limitDifference("slow-down mark", c.MemoryHigh, want)
			if pending && sameLimit(c.MemoryHigh, highBytes(l, doctor.Size.RAM)) {
				resizing = append(resizing, detail)
			} else if !matchesWrittenLimit(mark, c.MemoryHigh, mem) {
				bad = append(bad, detail)
			}
		}
	}
	if len(resizing) != 0 {
		why := "The watch run needs two matching size readings before it updates the limits."
		switch {
		case doctor.SizeHeld:
			why = "The watch run is waiting for memory use to fall. Lowering the ceiling now could stop the agent's work."
		case doctor.SizeFailed:
			why = "The watch run will retry the resize. Check journalctl -u " + watch.Service
		}
		warnings = append(warnings, strings.Join(resizing, ", ")+". "+why)
	}
	return bad, warnings
}

// verifyAgentLimits is doctor's view: the limits in force on the slice now,
// and how often they held the agent back since it was made.
func verifyAgentLimits(ctx context.Context, e *engine.Env) []engine.Finding {
	l, on := e.Cfg.AgentLimits()
	u, err := e.X.LookupUser(e.Cfg.Users.Agent.Name)
	if !on || err != nil {
		return nil
	}
	mem := limitMemInfo(e)
	var out []engine.Finding
	c, found, err := agentlimits.ReadAs(ctx, e.X, e.FS(u.Name), u.UID)
	if err != nil {
		return append(out, warn("host", "agent-limits", "could not read the live limits. Check systemctl show "+agentlimits.Slice(u.UID)))
	}
	if !found {
		return append(out, warn("host", "agent-limits", "no "+agentlimits.Slice(u.UID)+" now (nothing runs as "+u.Name+"); its limits apply when something does"))
	}
	if mem.RAM > 0 && l.MemoryBytes >= mem.RAM && sameLimit(c.MemoryMax, l.MemoryBytes) {
		out = append(out, warn("host", "agent-memory", watch.FixedCeilingWarning(e.Cfg.Box, c.MemoryMax, mem.RAM)))
	}
	cpus, _ := cpuCount(ctx, e)
	st, _ := watch.ReadState(e.X)
	bad, warnings := sliceDrift(ctx, e, u.UID, cpus, mem, c, &st)
	missing := !c.HasMemoryMax && sliceSettings(e, fmt.Sprintf(agentSliceDropIn, u.UID))["MemoryMax"] != ""
	if missing {
		out = append(out, fail("host", "agent-limits", agentlimits.Slice(u.UID)+" has no memory ceiling. Check the kernel's memory controller."))
	}
	if len(bad) > 0 {
		out = append(out, fail("host", "agent-limits", agentlimits.Slice(u.UID)+" is not limited as configured ("+strings.Join(bad, ", ")+"). Run keelbox apply "+e.Cfg.Box))
	}
	if len(warnings) > 0 {
		out = append(out, warn("host", "agent-limits", strings.Join(warnings, ". ")))
	}
	if !missing && len(bad) == 0 && len(warnings) == 0 {
		out = append(out, ok("host", "agent-limits", describeLimits(c, cpus)))
	}
	if c.Systemd {
		return out
	}
	return append(out, throttling(e, u.UID, c))
}

// describeLimits is the limits in force, in words.
func describeLimits(c agentlimits.Counters, cpus int) string {
	cpu := "CPU quota unavailable"
	if c.HasCPUQuota && c.QuotaPercent == 0 {
		cpu = "no CPU cap"
	} else if c.QuotaPercent > 0 && cpus > 0 {
		cpu = fmt.Sprintf("CPU %d%% of %d (%d%% of all)", c.QuotaPercent, cpus, c.QuotaPercent/cpus)
	}
	mem := "no memory ceiling"
	switch {
	case c.MemoryMax >= 0 && c.MemoryHigh >= 0:
		mem = "memory slows at " + agentlimits.Size(c.MemoryHigh) + ", ceiling " + agentlimits.Size(c.MemoryMax)
	case c.MemoryMax >= 0:
		mem = "memory ceiling " + agentlimits.Size(c.MemoryMax)
	}
	if c.CPUWeight == 0 {
		return cpu + "; " + mem
	}
	return fmt.Sprintf("%s; %s; weight %d against system services' 100", cpu, mem, c.CPUWeight)
}

// throttling says how the limits held the agent back since the slice was
// made (with lingering, the last boot), and when last, from the watch run.
func throttling(e *engine.Env, uid int, c agentlimits.Counters) engine.Finding {
	var last *statussnap.AgentUsage
	if s, found, _ := statussnap.Read(e.X); found {
		last = s.AgentUsage
	}
	when := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return ", last " + t.Local().Format("2006-01-02 15:04")
	}
	var parts []string
	if c.Periods > 0 {
		pct := float64(c.Throttled) / float64(c.Periods) * 100
		d := fmt.Sprintf("CPU held back in %.1f%% of periods (%s)", pct, time.Duration(float64(c.ThrottledUsec)*float64(time.Microsecond)).Round(time.Second))
		if last != nil {
			d += when(last.LastThrottled)
		}
		parts = append(parts, d)
	}
	if c.MemoryHigh >= 0 || c.HighEvents > 0 {
		mem := fmt.Sprintf("memory over its slow-down mark %d times", c.HighEvents)
		if last != nil {
			mem += when(last.LastHigh)
		}
		parts = append(parts, mem)
	}
	if len(parts) == 0 {
		parts = append(parts, "nothing held back")
	}
	if c.OOMKills > 0 {
		// A warning for a day after the last one, so that it clears by
		// itself; after that the count stays in the line.
		if at := lastOOM(last); at == nil || time.Since(*at) < oomWarnFor {
			return warn("host", "agent-throttling", fmt.Sprintf("since %s was made, the kernel stopped %d of the agent's processes because memory ran out%s; %s. Run less at once or raise users.agent.limits.memory; see what was stopped: journalctl -k -g 'Killed process'",
				agentlimits.Slice(uid), c.OOMKills, when(lastOOM(last)), strings.Join(parts, "; ")))
		}
		return ok("host", "agent-throttling", fmt.Sprintf("since %s was made: %s; the kernel stopped %d of its processes because memory ran out%s",
			agentlimits.Slice(uid), strings.Join(parts, "; "), c.OOMKills, when(lastOOM(last))))
	}
	return ok("host", "agent-throttling", "since "+agentlimits.Slice(uid)+" was made: "+strings.Join(parts, "; ")+"; no process stopped")
}

// oomWarnFor is how long doctor warns after the kernel last stopped a
// process of the agent's for memory.
const oomWarnFor = 24 * time.Hour

func lastOOM(u *statussnap.AgentUsage) *time.Time {
	if u == nil {
		return nil
	}
	return u.LastOOMKill
}

// verifyIOWeight names the disks' IO schedulers, for io_weight: only bfq
// honours it.
func verifyIOWeight(ctx context.Context, e *engine.Env) []engine.Finding {
	if _, on := e.Cfg.AgentLimits(); !on {
		return nil
	}
	out, err := system.Output(ctx, e.X, system.C("lsblk", "-dno", "NAME,SCHED"))
	if err != nil {
		return nil
	}
	var bfq, other []string
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) != 2 || strings.HasPrefix(f[0], "loop") {
			continue
		}
		if f[1] == "bfq" {
			bfq = append(bfq, f[0])
		} else {
			other = append(other, f[0]+" ("+f[1]+")")
		}
	}
	switch {
	case len(other) == 0 && len(bfq) > 0:
		return []engine.Finding{ok("host", "io-weight", "IO weight in effect: "+strings.Join(bfq, ", ")+" use bfq")}
	case len(other) > 0:
		return []engine.Finding{ok("host", "io-weight", "IO weight has no effect on "+strings.Join(other, ", ")+": only the bfq scheduler honours it; CPU and memory limits hold regardless")}
	}
	return nil
}

// limitsImpact is what users.agent.limits changes on a machine in use.
// Nothing is cut off, so it never gates the first apply.
func limitsImpact(ctx context.Context, e *engine.Env, in engine.Inspection) []engine.ImpactItem {
	l, on := e.Cfg.AgentLimits()
	_, slice := in.Pending("host", "agent-limits")
	_, logins := in.Pending("host", "logins-weight")
	if !slice && !logins {
		return nil
	}
	if !on {
		return []engine.ImpactItem{{Group: engine.ImpactChanges, Subject: "limits", Detail: "keelbox removes its limits on the agent's processes and the lower weight of logins"}}
	}
	var caps []string
	if l.CPUPercent > 0 && l.CPUPercent < 100 {
		caps = append(caps, fmt.Sprintf("%d%% of the CPUs", l.CPUPercent))
	}
	switch {
	case l.MemoryPercent > 0 && !l.SlowDown:
		caps = append(caps, fmt.Sprintf("%d%% of memory", l.MemoryPercent))
	case l.MemoryPercent > 0:
		caps = append(caps, fmt.Sprintf("%d%% of memory (slowing down from %d%%)", l.MemoryPercent, l.MemoryHighPercent()))
	case l.MemoryBytes > 0:
		caps = append(caps, agentlimits.Size(l.MemoryBytes)+" of memory (slowing down from "+agentlimits.Size(l.MemoryHighBytes())+")")
	}
	d := "the agent's processes together"
	if len(caps) > 0 {
		d += " get at most " + strings.Join(caps, " and ") + ";"
	} else {
		d += " have no cap;"
	}
	d += fmt.Sprintf(" logins, the agent's included, yield to system services when both are busy (CPU weight %d, IO weight %d, against 100)", l.CPUWeight, l.IOWeight)
	return []engine.ImpactItem{{Group: engine.ImpactChanges, Subject: "limits", Detail: d, Hint: "users.agent.limits: {memory: none} leaves the agent unlimited"}}
}

// AgentUsageSummary is keelbox status's line for the agent: what it uses
// now against its limits.
func AgentUsageSummary(ctx context.Context, e *engine.Env) string {
	u, err := e.X.LookupUser(e.Cfg.Users.Agent.Name)
	if err != nil {
		return ""
	}
	c, found, _ := agentlimits.ReadAs(ctx, e.X, e.FS(u.Name), u.UID)
	if !found || c.Memory < 0 {
		return ""
	}
	cpu, lastKill := "", ""
	if s, found, _ := statussnap.Read(e.X); found && s.AgentUsage != nil && s.AgentUsage.LastOOMKill != nil {
		lastKill = ", last " + s.AgentUsage.LastOOMKill.Local().Format("2006-01-02 15:04")
	}
	if s, found, _ := statussnap.Read(e.X); found && s.AgentUsage != nil && !s.Stale(time.Now()) {
		cpu = fmt.Sprintf("CPU %.0f%% over the last two minutes", s.AgentUsage.CPUPercent)
		if q, n := s.AgentUsage.CPUQuota, s.AgentUsage.CPUs; q > 0 && n > 0 {
			cpu += fmt.Sprintf(" (cap %d%%)", q/n)
		}
		cpu += ", "
	}
	mem := "memory " + agentlimits.Size(c.Memory)
	switch {
	case c.MemoryMax >= 0 && c.MemoryHigh >= 0:
		mem += " of " + agentlimits.Size(c.MemoryMax) + " (slows at " + agentlimits.Size(c.MemoryHigh) + ")"
	case c.MemoryMax >= 0:
		mem += " of " + agentlimits.Size(c.MemoryMax)
	}
	s := cpu + mem
	if c.OOMKills > 0 {
		s += fmt.Sprintf("; the kernel stopped %d of its processes because memory ran out%s", c.OOMKills, lastKill)
	}
	return s
}
