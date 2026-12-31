package events

import (
	"bytes"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/system"
)

// Process reads only the name, parent and start ticks from Linux procfs.
// Field 2 can itself contain spaces and parentheses.
func Process(stat []byte) (name string, parent int, ticks int64) {
	s := string(stat)
	i, j := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if i < 0 || j <= i {
		return
	}
	f := strings.Fields(s[j+1:])
	if len(f) < 20 || f[0] == "Z" {
		return
	}
	parent, _ = strconv.Atoi(f[1])
	ticks, _ = strconv.ParseInt(f[19], 10, 64)
	return s[i+1 : j], parent, ticks
}

// Link a hook to its actual CLI ancestor, allowing for a shell wrapper.
// A session hash or project alone does not identify a process.
func (l *AgentLine) Link(pid int, read func(string) ([]byte, error)) {
	for range 8 {
		if pid <= 1 {
			return
		}
		stat, err := read("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return
		}
		name, parent, ticks := Process(stat)
		if name == "claude" || name == "codex" {
			if name == strings.TrimSuffix(l.CLI, "-code") && ticks > 0 {
				l.PID, l.StartTicks = pid, ticks
			}
			return
		}
		pid = parent
	}
}

const (
	WorkingKind = "agent-working"
	IdleKind    = "agent-idle"
)

// IdlePrompt is the reason of Claude Code's reminder a minute after a turn
// ended. It is worth an alert, but nothing waits on an answer.
const IdlePrompt = "idle_prompt"

// Activity reads the agent's file without advancing the notifications
// cursor. Only complete, recent, process-linked lines can supply a state.
func Activity(f system.FS, home, box string, now time.Time) map[int]AgentLine {
	b, err := system.ReadData(f, home+"/"+AgentFile, agentReadMax)
	if err != nil {
		return map[int]AgentLine{}
	}
	return latestLines(b, box, now)
}

// Waiting reports whether l's process last asked for input, from the
// agent's own file, read as the agent.
func Waiting(file string, l AgentLine, now time.Time) bool {
	b, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	last := latestLines(b, "box", now)[l.PID]
	return last.Kind == "agent-needs-input" && last.StartTicks == l.StartTicks
}

func latestLines(b []byte, box string, now time.Time) map[int]AgentLine {
	latest := map[int]AgentLine{}
	for raw := range bytes.SplitAfterSeq(b, []byte{'\n'}) {
		if len(raw) > agentLineMax || len(raw) < 2 || raw[len(raw)-1] != '\n' || !json.Valid(raw) {
			continue
		}
		var l AgentLine
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if dec.Decode(&l) != nil || l.PID <= 1 || l.StartTicks <= 0 || l.Time.After(now) || !l.Time.After(latest[l.PID].Time) {
			continue
		}
		if l.Kind == WorkingKind || l.Kind == IdleKind {
			if l.V != 1 || !sessionRe.MatchString(l.Session) || (l.CLI != "claude-code" && l.CLI != "codex") || l.Time.Before(now.Add(-agentMaxAge)) {
				continue
			}
		} else if _, err := l.Event(box, now); err != nil {
			continue
		}
		if l.Reason == IdlePrompt {
			if prev := latest[l.PID]; prev.Kind == "agent-done" && prev.StartTicks == l.StartTicks {
				continue // The turn ended then, not a minute later.
			}
			l.Kind = "agent-done"
		}
		latest[l.PID] = l
	}
	return latest
}
