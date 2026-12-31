package watch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/events"
	"github.com/keelbox/keelbox/internal/notify"
	"github.com/keelbox/keelbox/internal/system"
)

func TestAgentActivity(t *testing.T) {
	e, x := env(t, "")
	x.AddUser("agent", 1001)
	x.AddFile("/proc/stat", "btime 1794038400\n", 0444)
	now := time.Unix(1794038400+7200, 0).UTC()
	const dir = "/home/agent/projects/shop"
	x.OK("ps -u agent -o pid=,ppid=,comm=", "10 1 bash\n11 10 codex\n12 10 codex\n13 1 claude\n14 10 bash\n")
	x.OK("(as agent) tmux list-panes", "10 @5\n13 /secret\n")
	for pid, name := range map[int]string{11: "codex", 12: "codex", 13: "claude"} {
		cwd, parent := dir+"/subfolder", 10
		if pid == 13 {
			cwd, parent = "/private/outside", 1
		}
		root := fmt.Sprintf("/proc/%d/", pid)
		x.Files[strings.TrimSuffix(root, "/")] = &system.FakeFile{Dir: true, Owner: "agent", Mode: 0555}
		x.OK("(as agent) readlink "+root+"cwd", cwd+"\n")
		x.AddFile(root+"stat", fmt.Sprintf("%d (%s) S %d %s1000 0", pid, name, parent, strings.Repeat("0 ", 17)), 0444)
	}
	x.AddFile("/proc/20/stat", "20 (sh) S 11 "+strings.Repeat("0 ", 17)+"1500", 0444)
	file := "/home/agent/" + events.AgentFile
	for kind, state := range map[string]string{"agent-done": "finished", "agent-needs-input": "waiting", events.WorkingKind: "working", events.IdleKind: "idle", "agent-limit": "unknown"} {
		var stream strings.Builder
		enc := json.NewEncoder(&stream)
		line := events.AgentLine{V: 1, CLI: "codex", Kind: kind, Session: "abcd1234", Project: "shop", Time: now.Add(-time.Minute), Text: "secret"}
		line.Link(20, e.FS("agent").ReadFile)
		if line.PID != 11 || line.StartTicks != 1000 {
			t.Fatal("hook ancestor", line)
		}
		_ = enc.Encode(line)
		line.PID, line.StartTicks = 12, 900 // stale PID
		_ = enc.Encode(line)
		line.PID, line.CLI, line.StartTicks = 13, "claude-code", 1000
		line.Time = now.Add(-2 * time.Hour)
		_ = enc.Encode(line)
		line.Time = now.Add(time.Second)
		_ = enc.Encode(line)
		stream.WriteString(`{"kind":"agent-done"}`) // incomplete
		if err := e.FS("agent").WriteFile(file, []byte(stream.String()), 0600, "agent", ""); err != nil {
			t.Fatal(err)
		}
		rows := Agents(t.Context(), e, now).Rows
		if len(rows) != 3 || rows[0].State != state || rows[0].Project != "shop" || rows[0].Window != "@5" || !rows[0].Started.Equal(time.Unix(1794038410, 0)) || rows[1].State != "unknown" || rows[2].State != "unknown" || rows[2].Project != "" || rows[2].Window != "" {
			t.Fatalf("%s: %+v", state, rows)
		}
		if state != "unknown" && (rows[0].Since == nil || !rows[0].Since.Equal(now.Add(-time.Minute))) {
			t.Fatal("since", rows)
		}
		encoded, _ := json.Marshal(rows)
		if strings.ContainsAny(string(encoded), "/\x1b") || strings.Contains(string(encoded), "secret") || strings.Contains(string(encoded), "outside") {
			t.Fatalf("private data in %s", encoded)
		}
	}
	if _, ok := x.Files[events.CursorPath]; ok {
		t.Fatal("status consumed notifications")
	}
	for _, c := range x.Calls {
		if strings.Contains(c.String(), "args") || strings.Contains(c.String(), "capture-pane") {
			t.Error(c)
		}
	}
}

// Resuming after a permission, compaction and the idle reminder, as the
// hooks write them.
func TestAgentStateSequence(t *testing.T) {
	now := time.Unix(1794038400, 0).UTC()
	hook := func(cli, in string) events.AgentLine {
		l, ok := notify.HookLine(cli, []byte(in), now, false, "/home/agent")
		if !ok {
			return events.AgentLine{}
		}
		l.PID, l.StartTicks = 11, 1000
		return l
	}
	const (
		prompt  = `{"hook_event_name":"UserPromptSubmit"}`
		ask     = `{"hook_event_name":"Notification","notification_type":"permission_prompt"}`
		compact = `{"hook_event_name":"SessionStart","source":"compact"}`
		resume  = `{"hook_event_name":"SessionStart","source":"resume"}`
		idle    = `{"hook_event_name":"Notification","notification_type":"idle_prompt"}`
		stop    = `{"hook_event_name":"Stop"}`
		// Cut short in the tool results, as keelbox event reads a long one.
		batch    = `{"session_id":"s","hook_event_name":"PostToolBatch","tool_calls":[{"tool_name":"Read","tool_response":"aaa`
		subagent = `{"hook_event_name":"PostToolBatch","agent_id":"a1","tool_calls":[]}`
	)
	for _, tc := range []struct {
		name  string
		hooks []string
		state string
		at    int // which hook since names
	}{
		{"compaction keeps working", []string{prompt, compact}, "working", 0},
		{"resume is idle", []string{prompt, resume}, "idle", 1},
		{"asks", []string{prompt, ask}, "waiting", 1},
		{"granted", []string{prompt, ask, batch}, "working", 2},
		{"a subagent's tools answer nothing", []string{prompt, ask, subagent}, "waiting", 1},
		{"no line without a question", []string{prompt, batch}, "working", 0},
		{"reminder after the end", []string{prompt, stop, idle}, "finished", 1},
		{"reminder after an interrupt", []string{prompt, idle}, "finished", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, x := env(t, "")
			x.AddUser("agent", 1001)
			x.AddFile("/proc/stat", "btime 1794038300\n", 0444)
			x.OK("ps -u agent -o pid=,ppid=,comm=", "11 1 claude\n")
			x.AddFile("/proc/11/stat", "11 (claude) S 1 "+strings.Repeat("0 ", 17)+"1000 0", 0444)
			file := filepath.Join(t.TempDir(), "events.jsonl")
			for i, h := range tc.hooks {
				l := hook("claude-code", h)
				l.Time = now.Add(time.Duration(i) * time.Second)
				if l.PID == 0 || l.Reason == notify.ToolsDone && !events.Waiting(file, l, now.Add(time.Minute)) {
					continue
				}
				if err := events.AppendAgent(file, l); err != nil {
					t.Fatal(err)
				}
			}
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.FS("agent").WriteFile("/home/agent/"+events.AgentFile, b, 0600, "agent", ""); err != nil {
				t.Fatal(err)
			}
			rows := Agents(t.Context(), e, now.Add(time.Minute)).Rows
			if len(rows) != 1 || rows[0].State != tc.state || rows[0].Since == nil || !rows[0].Since.Equal(now.Add(time.Duration(tc.at)*time.Second)) {
				t.Fatalf("%+v", rows)
			}
		})
	}
}

func TestAgentsBounded(t *testing.T) {
	e, x := env(t, "")
	x.AddUser("agent", 1001)
	x.AddFile("/proc/stat", "btime 1794038400\n", 0444)
	var ps strings.Builder
	for pid := 100; pid < 125; pid++ {
		fmt.Fprintf(&ps, "%d 1 codex\n", pid)
		x.AddFile(fmt.Sprintf("/proc/%d/stat", pid), fmt.Sprintf("%d (codex) S 1 %s1000 0", pid, strings.Repeat("0 ", 17)), 0444)
	}
	x.OK("ps -u agent -o pid=,ppid=,comm=", ps.String())
	now := time.Unix(1794038400+7200, 0)
	if l := Agents(t.Context(), e, now); len(l.Rows) != agentRows || l.Cut != 25-agentRows {
		t.Fatalf("rows %d, cut %d", len(l.Rows), l.Cut)
	}
	old := agentsTimeout
	defer func() { agentsTimeout = old }()
	agentsTimeout = 50 * time.Millisecond
	x.OnFunc("(as agent) readlink /proc/102/cwd", func(system.Cmd) (system.Result, error) {
		time.Sleep(60 * time.Millisecond)
		return system.Result{}, nil
	})
	if l := Agents(t.Context(), e, now); len(l.Rows) != 2 || l.Cut != 23 {
		t.Fatalf("after the time limit: rows %d, cut %d", len(l.Rows), l.Cut)
	}
}
