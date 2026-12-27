package watch

import (
	"context"
	"errors"
	"fmt"
	"os"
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

// VMIdleStatus shows the last completed check. Querying live activity over
// SSH would always count the query itself as an active login.
func VMIdleStatus(x system.Executor, id string) (string, error) {
	mark, err := x.ReadFile(vmMark)
	if err != nil || len(id) != 12 || strings.TrimSpace(string(mark)) != id {
		return "", errors.New("VM identity does not match")
	}
	if _, err := x.ReadFile(idlePath); errors.Is(err, os.ErrNotExist) {
		return "Idle shutdown is off.", nil
	} else if err != nil {
		return "", err
	}
	policy := idlePolicy(x)
	f := strings.Fields(policy)
	if len(f) != 3 {
		return "", errors.New("invalid idle setting")
	}
	n, err := strconv.Atoi(f[1])
	if err != nil || !ValidIdleMinutes(n) {
		return "", errors.New("invalid idle interval")
	}
	prefix := fmt.Sprintf("Idle shutdown after %d minutes. ", n)
	st, _ := ReadState(x)
	last := st.Idle
	if last == nil || last.Policy != policy || last.Boot != bootID(x) {
		return prefix + "Waiting for the first watch check.", nil
	}
	result := last.Busy
	if result == "" {
		result = fmt.Sprintf("quiet for %d minutes", int(last.Last.Sub(last.Since).Minutes()))
	}
	return prefix + "Last check at " + last.Last.UTC().Format("15:04:05 UTC") + ", " + result + ".", nil
}

type idleSample struct {
	Busy   string    `json:"busy,omitempty"`
	Policy string    `json:"policy"`
	Boot   string    `json:"boot"`
	Since  time.Time `json:"since"`
	Last   time.Time `json:"last"`
}

// Count only consecutive observations on the same boot. A missed run,
// suspend, clock change or new setting must not count as evidence of idle.
func (s *State) idleDue(policy, boot string, now time.Time, busy string) bool {
	fields := strings.Fields(policy)
	if len(fields) != 3 || boot == "" {
		s.Idle = nil
		return false
	}
	n, err := strconv.Atoi(fields[1])
	if err != nil || !ValidIdleMinutes(n) {
		s.Idle = nil
		return false
	}
	if busy != "" {
		s.Idle = &idleSample{Policy: policy, Boot: boot, Last: now, Busy: busy}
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
func vmActivity(ctx context.Context, e *engine.Env, obs Observed, usage *snapshot.AgentUsage, since, now time.Time) string {
	if usage == nil || usage.CPUs < 1 || obs.TmuxUnsure || (e.Cfg.Tmux() && !obs.TmuxUp) {
		return "activity data unavailable"
	}
	if reason := agentActivity(ctx, e, usage.CPUPercent, now); reason != "" {
		return reason
	}
	if e.Cfg.BackupEnabled() {
		state, err := bounded(ctx, e.X, system.C("systemctl", "show", "-p", "ActiveState", "--value", backup.Unit))
		if err != nil || state != "inactive" {
			return "backup active or unavailable"
		}
	}
	// Even a quiet container may be serving a project. Query each daemon
	// as its owner, without opening the system socket to the agent.
	agent := e.AgentUser()
	for _, daemon := range []struct{ user, socket string }{
		{"", "/run/docker.sock"},
		{agent.Name, fmt.Sprintf("/run/user/%d/docker.sock", agent.UID)},
	} {
		// Disabling Docker management leaves existing daemons running.
		// Skip only a socket known to be absent on an unmanaged VM.
		if !e.Cfg.Docker() {
			var fs system.FS = e.X
			if daemon.user != "" {
				fs = e.X.UserFS(daemon.user)
			}
			info, err := fs.Stat(daemon.socket)
			if err != nil {
				return "Docker status unavailable"
			}
			if !info.Exists {
				continue
			}
		}
		docker := system.As(daemon.user, "docker", "--host", "unix://"+daemon.socket, "ps", "-q")
		out, err := bounded(ctx, e.X, docker)
		if err != nil {
			return "Docker status unavailable"
		}
		if out != "" {
			return "a container is running"
		}
	}
	panes := map[string]bool{}
	if obs.TmuxUp {
		out, err := bounded(ctx, e.X, system.As(e.AgentUser().Name, "tmux", "list-clients"))
		if err != nil || out != "" {
			return "tmux attached or unavailable"
		}
		out, err = bounded(ctx, e.X, system.As(e.AgentUser().Name, "tmux", "list-panes", "-a", "-F", "#{pane_pid} #{window_activity}"))
		if err != nil || out == "" {
			return "tmux panes unavailable"
		}
		for line := range strings.Lines(out) {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				return "unknown pane activity"
			}
			active, err := strconv.ParseInt(fields[1], 10, 64)
			if err != nil || active <= 0 || active > now.Unix() || active >= since.Unix() {
				return "recent tmux output"
			}
			panes[fields[0]] = true
		}
	}
	sessions, err := bounded(ctx, e.X, system.C("loginctl", "list-sessions", "--no-legend"))
	if err != nil {
		return "login information unavailable"
	}
	for line := range strings.Lines(sessions) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		class, err := bounded(ctx, e.X, system.C("loginctl", "show-session", fields[0], "-p", "Class", "--value"))
		if err != nil || class != "manager" && class != "background" {
			return "a login is open or its state is unknown"
		}
	}
	procs, err := bounded(ctx, e.X, system.C("ps", "-u", e.Cfg.Users.Admin.Name+","+e.AgentUser().Name, "-o", "pid=,comm="))
	if err != nil || procs == "" {
		return "process list unavailable"
	}
	for line := range strings.Lines(procs) {
		pid, name, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			return "unknown process"
		}
		switch strings.TrimSpace(name) {
		case "systemd", "(sd-pam)", "dbus-daemon", "dbus-broker", "dbus-broker-lau", "tmux: server":
		case "bash", "zsh", "fish", "sh":
			if !panes[pid] {
				return "a shell is working outside a tmux prompt"
			}
		case "exe":
			// RootlessKit re-execs itself through /proc/self/exe.
			// The name alone could be any user program.
			n, err := strconv.Atoi(pid)
			if err != nil || n <= 0 || !e.Cfg.Docker() {
				return "an unknown process is running"
			}
			exe, err := bounded(ctx, e.X, system.C("readlink", fmt.Sprintf("/proc/%d/exe", n)))
			if err != nil || exe != "/usr/bin/rootlesskit" {
				return "an unknown process is running"
			}
		case "rootlesskit", "slirp4netns", "dockerd", "containerd":
			if !e.Cfg.Docker() {
				return "a container service is running"
			}
		case "claude", "codex":
			return "an agent is running"
		default:
			return "a user process is running"
		}
	}
	if ctx.Err() != nil {
		return "activity check interrupted"
	}
	return ""
}
