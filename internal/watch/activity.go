package watch

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/events"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/system"
)

// Agent is live status only. Keep process details out of the public snapshot.
type Agent struct {
	Program string     `json:"program"`
	Project string     `json:"project"`
	Window  string     `json:"window,omitempty"`
	Started time.Time  `json:"started"`
	State   string     `json:"state"`
	Since   *time.Time `json:"since"`
}

func (a Agent) String() string {
	s := a.Program
	if a.Project != "" {
		s += " in " + a.Project
	}
	if a.Window != "" {
		s += " (tmux " + a.Window + ")"
	}
	s += ", started " + a.Started.Format(time.RFC3339) + ", " + a.State
	if a.Since != nil {
		s += " since " + a.Since.Format(time.RFC3339)
	}
	return s
}

// The live list is bounded: an agent can start any number of processes
// named codex, and each row costs a few commands run as the agent.
const agentRows = 20

var agentsTimeout = 10 * time.Second

// AgentList says how many processes it left out.
type AgentList struct {
	Rows []Agent
	Cut  int
}

// Agents uses process names and ancestry. Neither command requests command
// lines, window titles or pane contents. Window IDs are server-wide.
func Agents(ctx context.Context, e *engine.Env, now time.Time) AgentList {
	list := AgentList{Rows: []Agent{}}
	stop := time.Now().Add(agentsTimeout)
	ctx, cancel := context.WithDeadline(ctx, stop)
	defer cancel()
	u := e.AgentUser()
	boot, ok := bootTime(e.X)
	if !ok || u.UID < 0 {
		return list
	}
	ps, err := bounded(ctx, e.X, system.C("ps", "-u", u.Name, "-o", "pid=,ppid=,comm="))
	if err != nil {
		return list
	}
	parents := map[int]int{}
	var pids []int
	for line := range strings.Lines(ps) {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		parents[pid], _ = strconv.Atoi(f[1])
		if pid > 1 && len(f) == 3 && (f[2] == "claude" || f[2] == "codex") {
			pids = append(pids, pid)
		}
	}
	if len(pids) == 0 {
		return list
	}
	windows := map[int]string{}
	panes, _ := bounded(ctx, e.X, system.As(u.Name, "tmux", "list-panes", "-a", "-F", "#{pane_pid} #{window_id}"))
	for line := range strings.Lines(panes) {
		f := strings.Fields(line)
		if len(f) != 2 || !strings.HasPrefix(f[1], "@") {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		if _, err := strconv.ParseUint(f[1][1:], 10, 32); err == nil {
			windows[pid] = f[1]
		}
	}
	fs := e.FS(u.Name)
	latest := events.Activity(fs, u.Home, e.Cfg.Box, now)
	root := path.Join(u.Home, e.Cfg.ProjectsDir()) + "/"
	for i, pid := range pids {
		if len(list.Rows) == agentRows || !time.Now().Before(stop) {
			list.Cut = len(pids) - i
			break
		}
		dir := fmt.Sprintf("/proc/%d/", pid)
		// readlink never follows the link into a mount that may hang.
		cwd, _ := bounded(ctx, e.X, system.As(u.Name, "readlink", dir+"cwd"))
		stat, _ := fs.ReadFile(dir + "stat")
		name, parent, ticks := events.Process(stat)
		if ctx.Err() != nil {
			list.Cut = len(pids) - i
			break
		}
		if ticks <= 0 || parent != parents[pid] || (name != "claude" && name != "codex") {
			continue
		}
		// Ubuntu reports Linux USER_HZ ticks (100 per second).
		a := Agent{Program: name, Started: boot.Add(time.Duration(ticks) * 10 * time.Millisecond), State: "unknown"}
		if rel, ok := strings.CutPrefix(path.Clean(cwd), root); ok {
			project, _, _ := strings.Cut(rel, "/")
			a.Project = plain.Line(project)
		}
		for p, n := pid, len(parents); p > 1 && n > 0; p, n = parents[p], n-1 {
			if a.Window = windows[p]; a.Window != "" {
				break
			}
		}
		l := latest[pid]
		if l.StartTicks == ticks && strings.TrimSuffix(l.CLI, "-code") == name && !l.Time.Before(a.Started) {
			switch l.Kind {
			case events.WorkingKind:
				a.State = "working"
			case "agent-needs-input":
				a.State = "waiting"
			case "agent-done":
				a.State = "finished"
			case events.IdleKind, "agent-error":
				a.State = "idle"
			}
			if a.State != "unknown" {
				t := l.Time.UTC()
				a.Since = &t
			}
		}
		list.Rows = append(list.Rows, a)
	}
	return list
}
