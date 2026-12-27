package watch

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/runlock"
	"github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
)

const (
	vmMark   = "/run/keelbox-vm"
	idlePath = Dir + "/vm-idle"
)

func ValidIdleMinutes(n int) bool { return n >= 2 && n <= 1440 }

// SetVMIdle runs over the pinned admin connection. Only the VM's boot
// script writes the instance mark. A copied box config cannot opt in.
func SetVMIdle(id, minutes string) error {
	x := &system.Real{}
	mark, err := x.ReadFile(vmMark)
	n, parseErr := strconv.Atoi(minutes)
	if err != nil || len(id) != 12 || strings.TrimSpace(string(mark)) != id || parseErr != nil || (n != 0 && !ValidIdleMinutes(n)) {
		return errors.New("this VM needs its own instance mark and a valid idle interval")
	}
	l, err := runlock.Apply(runlock.DayTwoPath, 30*time.Second)
	if err != nil {
		return err
	}
	defer l.Unlock()
	if n == 0 {
		return x.Remove(idlePath)
	}
	if !system.Succeeds(context.Background(), x, system.C("systemctl", "is-active", "--quiet", Timer)) {
		return errors.New("the watch timer is off")
	}
	// A fresh token starts the interval over even when the duration is unchanged.
	data := fmt.Sprintf("%s %d %d\n", id, n, time.Now().UnixNano())
	return x.WriteFile(idlePath, []byte(data), 0600, "root", "root")
}

type idleSample struct {
	Policy string    `json:"policy"`
	Boot   string    `json:"boot"`
	Since  time.Time `json:"since"`
	Last   time.Time `json:"last"`
}

// Count only consecutive observations on the same boot. A missed run,
// suspend, clock change or new setting must not count as evidence of idle.
func (s *State) idleDue(policy, boot string, now time.Time, quiet bool) bool {
	fields := strings.Fields(policy)
	if !quiet || len(fields) != 3 || boot == "" {
		s.Idle = nil
		return false
	}
	n, err := strconv.Atoi(fields[1])
	if err != nil || !ValidIdleMinutes(n) {
		s.Idle = nil
		return false
	}
	prev := s.Idle
	if prev == nil || prev.Policy != policy || prev.Boot != boot || !now.After(prev.Last) || now.Sub(prev.Last) > 3*time.Minute || prev.Since.IsZero() || prev.Since.After(prev.Last) {
		s.Idle = &idleSample{Policy: policy, Boot: boot, Since: now, Last: now}
		return false
	}
	prev.Last = now
	return now.Sub(prev.Since) >= time.Duration(n)*time.Minute
}

func idlePolicy(x system.Executor) string {
	b, err := x.ReadFile(idlePath)
	if err != nil {
		return ""
	}
	mark, err := x.ReadFile(vmMark)
	f := strings.Fields(string(b))
	if err != nil || len(f) != 3 || len(f[0]) != 12 || f[0] != strings.TrimSpace(string(mark)) {
		return ""
	}
	return string(b)
}

// Sleeping processes can be waiting on a model or a network request.
// Only accept the normal shell, session and user manager processes.
// An unknown process or failed observation keeps the VM running.
func idleVM(ctx context.Context, e *engine.Env, obs Observed, usage *snapshot.AgentUsage, now time.Time) bool {
	if usage == nil || usage.CPUs < 1 || obs.TmuxUnsure || (e.Cfg.Tmux() && !obs.TmuxUp) {
		return false
	}
	if Busy(ctx, e, usage.CPUPercent, now) != "" {
		return false
	}
	if e.Cfg.BackupEnabled() {
		state, err := bounded(ctx, e.X, system.C("systemctl", "show", "-p", "ActiveState", "--value", backup.Unit))
		if err != nil || state != "inactive" {
			return false
		}
	}
	// Even a quiet container may be serving a project. Query each daemon
	// as its owner, without opening the system socket to the agent.
	if e.Cfg.Docker() {
		socket := fmt.Sprintf("unix:///run/user/%d/docker.sock", e.AgentUser().UID)
		for _, docker := range []system.Cmd{
			system.C("docker", "--host", "unix:///var/run/docker.sock", "ps", "-q"),
			system.As(e.AgentUser().Name, "docker", "--host", socket, "ps", "-q"),
		} {
			if out, err := bounded(ctx, e.X, docker); err != nil || out != "" {
				return false
			}
		}
	}
	panes := map[string]bool{}
	if obs.TmuxUp {
		out, err := bounded(ctx, e.X, system.As(e.AgentUser().Name, "tmux", "list-clients"))
		if err != nil || out != "" {
			return false
		}
		out, err = bounded(ctx, e.X, system.As(e.AgentUser().Name, "tmux", "list-panes", "-a", "-F", "#{pane_pid} #{window_activity}"))
		if err != nil || out == "" {
			return false
		}
		for line := range strings.Lines(out) {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				return false
			}
			active, err := strconv.ParseInt(fields[1], 10, 64)
			if err != nil || active <= 0 || now.Sub(time.Unix(active, 0)) < recently {
				return false
			}
			panes[fields[0]] = true
		}
	}
	sessions, err := bounded(ctx, e.X, system.C("loginctl", "list-sessions", "--no-legend"))
	if err != nil {
		return false
	}
	for line := range strings.Lines(sessions) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		class, err := bounded(ctx, e.X, system.C("loginctl", "show-session", fields[0], "-p", "Class", "--value"))
		if err != nil || class != "manager" && class != "background" {
			return false
		}
	}
	procs, err := bounded(ctx, e.X, system.C("ps", "-u", e.Cfg.Users.Admin.Name+","+e.AgentUser().Name, "-o", "pid=,comm="))
	if err != nil || procs == "" {
		return false
	}
	for line := range strings.Lines(procs) {
		pid, name, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			return false
		}
		switch strings.TrimSpace(name) {
		case "systemd", "(sd-pam)", "dbus-daemon", "dbus-broker", "dbus-broker-lau", "tmux: server":
		case "bash", "zsh", "fish", "sh":
			if !panes[pid] {
				return false
			}
		case "rootlesskit", "slirp4netns", "dockerd", "containerd", "rootlesskit-dock":
			if !e.Cfg.Docker() {
				return false
			}
		default:
			return false
		}
	}
	return ctx.Err() == nil
}
