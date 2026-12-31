package system_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/watch"
)

func TestAccountTmuxPanes(t *testing.T) {
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("This test needs tmux.")
	}
	u := system.User{Name: "agent", UID: os.Getuid(), Home: t.TempDir()}
	tmux := func(args ...string) string {
		t.Helper()
		args = append([]string{"-S", filepath.Join(u.Home, "socket"), "-f", "/dev/null"}, args...)
		argv := system.AccountArgv(u, system.As(u.Name, "tmux", args...), bin, false)
		// Start at env -i, after the account switch.
		argv = argv[slices.Index(argv, "-i")-1:]
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = u.Home
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux failed with %v. Got %s.", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	pid := tmux("new-session", "-d", "-s", "café", "-P", "-F", "#{pane_pid}", "sleep 60")
	defer tmux("kill-server")

	x := system.NewFake()
	e := &engine.Env{X: x, Cfg: &config.Config{}}
	e.Cfg.Users.Agent.Name = u.Name
	x.OK("systemctl is-system-running", "stopping")
	x.OK("ps -u agent", pid+" 1 codex")
	x.OnFunc("(as agent) tmux list-panes", func(c system.Cmd) (system.Result, error) {
		return system.Result{Stdout: tmux(c.Args...)}, nil
	})
	msg := watch.NoteAtShutdown(t.Context(), e, time.Now())
	data, _ := x.ReadFile(watch.ResumePath)
	var note watch.Resume
	if json.Unmarshal(data, &note) != nil || len(note.Panes) != 1 || note.Panes[0].Pane != "café:0.0" {
		t.Errorf("The session name did not survive. Got %s and %s.", msg, data)
	}
}
