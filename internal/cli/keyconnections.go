package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

type sshLogin struct {
	user, fingerprint, peer string
	when                    uint64
}

// Use the journal's trusted UID and PID fields, never a PID in the
// message or the syslog tag. Only look at this boot. An old entry for
// a reused PID must predate the live monitor (checked below).
func sshLogins(ctx context.Context, x system.Executor) map[int]sshLogin {
	cmd := system.C("journalctl", "-b", "--no-pager", "-o", "json", "--output-fields=MESSAGE,_PID", "-n", "2048", "--grep=^Accepted publickey for ", "_UID=0", "_COMM=sshd", "_COMM=sshd-session")
	cmd.Timeout = 5 * time.Second
	out, err := system.Output(ctx, x, cmd)
	if err != nil {
		return nil
	}
	logins := map[int]sshLogin{}
	for line := range strings.SplitSeq(out, "\n") {
		var row struct {
			PID     string `json:"_PID"`
			Message string `json:"MESSAGE"`
			Time    string `json:"__MONOTONIC_TIMESTAMP"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		pid, _ := strconv.Atoi(row.PID)
		when, _ := strconv.ParseUint(row.Time, 10, 64)
		f := strings.Fields(row.Message)
		// Accepted publickey for admin from IP port N ssh2: ED25519 SHA256:...
		if len(f) != 11 || !strings.HasPrefix(row.Message, "Accepted publickey for ") || !strings.HasPrefix(f[10], "SHA256:") || when <= logins[pid].when {
			continue
		}
		logins[pid] = sshLogin{f[3], f[10], f[5] + " " + f[7], when}
	}
	return logins
}

// A signal to the privileged monitor ends just its SSH connection. Never
// signal a session scope, user slice, shell, or tmux server. FindProcess
// holds a pidfd on Ubuntu while we recheck the process and signal it.
func sshConnections(ctx context.Context, e *engine.Env, remove string, signalled map[int]uint64) (mine string, ended int, unknown bool) {
	ps, err := system.Output(ctx, e.X, system.C("ps", "-eo", "pid=,ppid=,uid=,comm="))
	if err != nil {
		return "", 0, true
	}
	parents := map[int]int{}
	var monitors []int
	for line := range strings.SplitSeq(ps, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		parents[pid], _ = strconv.Atoi(f[1])
		if pid > 1 && f[2] == "0" && (f[3] == "sshd" || f[3] == "sshd-session") {
			monitors = append(monitors, pid)
		}
	}
	here := map[int]bool{}
	for pid := os.Getpid(); pid > 1; pid = parents[pid] {
		if here[pid] || parents[pid] == 0 {
			return "", 0, true
		}
		here[pid] = true
	}
	logins := sshLogins(ctx, e.X)
	unknown = len(logins) == 0
	for _, pid := range monitors {
		p, err := os.FindProcess(pid)
		if err != nil {
			continue
		}
		dir := "/proc/" + strconv.Itoa(pid)
		args, err := e.X.ReadFile(dir + "/cmdline")
		if err != nil {
			unknown = true
		}
		title := strings.Fields(strings.TrimRight(string(args), "\x00 "))
		if len(title) != 3 || title[2] != "[priv]" || (title[1] != e.Cfg.Users.Admin.Name && title[1] != e.Cfg.Users.Agent.Name) {
			_ = p.Release()
			continue
		}
		login := logins[pid]
		stat, _ := e.X.ReadFile(dir + "/stat")
		f := strings.Fields(string(stat))
		var start uint64
		if len(f) > 21 {
			start, _ = strconv.ParseUint(f[21], 10, 64)
		} // Linux clock ticks, 100 Hz
		switch {
		case start == 0 || login.when/10000 < start || login.user != title[1]:
			unknown = true
		case here[pid]:
			mine = login.fingerprint
		case strings.HasPrefix(e.SSHConnection, login.peer+" "):
			unknown = true
		case remove != "" && login.fingerprint == remove && signalled[pid] != start:
			if signalSSHMonitor(p) == nil {
				// The monitor may still be closing on the second pass.
				// A reused PID with a new start time is a new connection.
				signalled[pid] = start
				ended++
			} else {
				unknown = true
			}
		}
		_ = p.Release()
	}
	return mine, ended, unknown
}

var signalSSHMonitor = func(p *os.Process) error { return p.Signal(syscall.SIGTERM) }

func connectionNote(before, after int, unknown bool) string {
	note := fmt.Sprintf("Asked sshd to close %s using that key before checking the agent files and %s afterwards.",
		plural(before, "connection", "connections"), plural(after, "connection", "connections"))
	if unknown {
		note += " Unidentified connections and those sshd could not close may still be open."
	}
	return note
}
