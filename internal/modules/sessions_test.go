package modules

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

func TestTmuxUnitChangeNeverRestartsTheServer(t *testing.T) {
	s := newSim(t)
	ctx := context.Background()
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	path := "/home/agent/.config/systemd/user/" + tmuxService
	unit := s.content(path)
	if !strings.Contains(unit, "tmux new-session -d -s main") ||
		!strings.Contains(unit, `[ -e /run/keelbox-tmux-saved ] && exit 0; exec /home/agent/.config/tmux/keelbox-restore save quiet`) {
		t.Errorf("tmux unit lacks the start or the stop guard:\n%s", unit)
	}
	// An older keelbox's unit text: the upgrade apply rewrites it and
	// reloads, and never restarts the server the agent's sessions run in.
	s.Files[path].Data = []byte("# old unit\n")
	s.Calls = nil
	res, err := engine.Apply(ctx, e, All())
	if err != nil || len(res.Changes) != 1 || res.Changes[0].Step != "tmux-boot-unit" {
		t.Fatalf("upgrade apply: %v %v", res.Changes, err)
	}
	if !s.Ran("systemctl --user -M agent@ daemon-reload") {
		t.Error("unit files not reloaded")
	}
	for _, c := range s.Commands() {
		if strings.Contains(c, "restart "+tmuxService) || strings.Contains(c, "stop "+tmuxService) || strings.Contains(c, "kill-server") {
			t.Errorf("the tmux server was touched: %s", c)
		}
	}
}

// The agent's user manager started (lingering) before apply wrote
// environment.d, and a tmux server runs with the old PATH: apply reloads
// the manager and gives the running server keelbox's PATH without ending
// it, so a session started with a command finds the agent CLIs before any
// reboot. The file from earlier releases goes.
func TestAgentEnvironmentReachesARunningManagerAndTmux(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	s.userEnv = "PATH=/usr/local/bin:/usr/bin:/bin\n"
	s.tmuxEnv = map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin", "@keelbox-decided": "1"}
	s.Files["/home/agent/.config/environment.d/10-keelbox.conf"] = &system.FakeFile{Data: []byte("PATH=/old\n"), Mode: 0o644, Owner: "agent", Group: "agent"}
	s.Calls = nil
	res, err := engine.Apply(ctx, e, All())
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	for _, c := range res.Changes {
		steps = append(steps, c.Step)
	}
	if got := strings.Join(steps, " "); !strings.Contains(got, "agent-environment-d-old") || !strings.Contains(got, "agent-environment-live") {
		t.Errorf("changes: %s", got)
	}
	if !strings.HasPrefix(envValue(s.userEnv, "PATH"), "/home/agent/.local/share/mise/shims:") {
		t.Errorf("user manager PATH: %q", s.userEnv)
	}
	if p := s.tmuxEnv["PATH"]; !strings.HasPrefix(p, "/home/agent/.local/share/mise/shims:") || !strings.HasPrefix(s.tmuxEnv["DOCKER_HOST"], "unix:///run/user/") || !strings.HasSuffix(s.tmuxEnv["DOCKER_HOST"], "/docker.sock") || s.tmuxEnv["PNPM_HOME"] != "/home/agent/.local/share/pnpm" {
		t.Errorf("tmux env: %v", s.tmuxEnv)
	}
	if _, ok := s.Files["/home/agent/.config/environment.d/10-keelbox.conf"]; ok {
		t.Error("old environment.d file left")
	}
	for _, c := range s.Calls {
		if cmd := c.String(); strings.Contains(cmd, "kill-server") || strings.Contains(cmd, "restart "+tmuxService) {
			t.Errorf("ended the agent's sessions: %s", cmd)
		}
	}
	for _, it := range engine.Plan(ctx, e, All()) {
		if !it.OK {
			t.Errorf("not converged: %+v", it)
		}
	}
}

// tmuxOption is the value of a "set -g NAME" line in a tmux config.
func tmuxOption(conf, name string) string {
	for _, l := range strings.Split(conf, "\n") {
		if v, ok := strings.CutPrefix(l, "set -g "+name+" "); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// placeholderRe finds a {name} statusLine meant to replace; a tmux format
// is #{...}.
var placeholderRe = regexp.MustCompile(`(^|[^#])\{[a-z]+\}`)

// The status line of the agent's sessions says where you are (the box, in
// brass, and keelbox), which windows have news, and how to leave without
// stopping anything; after Ctrl-b it lists the keys, and in copy mode the
// way back. The colours are the brand's, on the bar's own ground. keelbox
// keeps the prefix as tmux has it, and a second apply leaves the file alone.
func TestTmuxStatusLineNamesTheBoxAndHowToLeave(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	conf := s.content("/home/agent/.config/tmux/keelbox.conf")
	left, right := tmuxOption(conf, "status-left"), tmuxOption(conf, "status-right")
	// At rest the box name is a brass chip, then keelbox; after Ctrl-b and
	// while scrolling the chip says so.
	if !strings.HasPrefix(left, "#{?client_prefix,#[bg=#86a9d6]#[fg=#1b2330]#[bold] Ctrl-b #[nobold]") ||
		!strings.Contains(left, ",#{?#{==:#{pane_mode},copy-mode},#[bg=#efc98e]#[fg=#1b2330]#[bold] Scrolling #[nobold]#{?#{e|>=:#{client_width},70},#[bg=#26303f]#[fg=#95a1b5] #{=|16|…:#{l:testbox}} ,}") ||
		!strings.Contains(left, ",#[bg=#e0a458]#[fg=#1b2330]#[bold] #{?#{e|>=:#{client_width},70},#{=|16|…:#{l:testbox}},#{=|12|…:#{l:testbox}}} #[nobold]#[bg=#26303f]#[fg=#95a1b5]#{?#{e|>=:#{client_width},70}, keelbox#{?#{==:#{session_name},main},, · #{?#{e|>=:#{client_width},70},#{=|12|…:#{q/h:session_name}},#{=|8|…:#{q/h:session_name}}}} ,#{?#{||:#{e|<:#{client_width},55},#{==:#{session_name},main}},, #{?#{e|>=:#{client_width},70},#{=|12|…:#{q/h:session_name}},#{=|8|…:#{q/h:session_name}}} }}#[bg=#1b2330] }}") {
		t.Errorf("status-left does not name the box in brass, or Ctrl-b, or scrolling: %s", left)
	}
	if !strings.Contains(left, "#{?#{==:#{session_name},main},,") || !strings.Contains(left, "#{=|12|…:#{q/h:session_name}}") {
		t.Errorf("status-left names session main, or no other session: %s", left)
	}
	// At rest: the key cap, then the whole hint from 100 columns, "leave"
	// under that and nothing under 50. After Ctrl-b: the keys. Scrolling: the way back.
	if !strings.Contains(right, "#[bold] Ctrl-b d #[fg=#95a1b5]#[bg=#1b2330]#[nobold]#{?#{e|>=:#{client_width},100}, leave#, everything keeps running ,#{?#{e|>=:#{client_width},50}, leave ,}}") {
		t.Errorf("status-right lacks the way to leave: %s", right)
	}
	for _, k := range []string{"#[bold]d#[nobold]#[fg=#95a1b5] leave", "#[bold]g#[nobold]#[fg=#95a1b5] status", "#[bold][#[nobold]#[fg=#95a1b5] scroll",
		// Copy mode in tmux's emacs table, keelbox's default, and in vi's.
		"#{?#{==:#{mode-keys},vi},", "#[bold]/#[nobold]#[fg=#95a1b5] search", "#[bold]C-s#[nobold]#[fg=#95a1b5] search", "#[bold]M-w#[nobold]#[fg=#95a1b5] copy"} {
		if !strings.Contains(right, k) {
			t.Errorf("status-right lacks %q: %s", k, right)
		}
	}
	// Scrolling means copy mode, not any mode (the session tree is one).
	if strings.Contains(left+right, "pane_in_mode") || strings.Count(left, "#{?#{==:#{pane_mode},copy-mode},") != 1 || strings.Count(right, "#{?#{==:#{pane_mode},copy-mode},") != 1 {
		t.Errorf("copy mode is not told apart from other modes:\n%s\n%s", left, right)
	}
	// Every #{ is closed in each format, and the states are the top level.
	for _, o := range []string{"status-left", "status-right", "window-status-format", "window-status-current-format", "pane-border-format"} {
		if v := tmuxOption(conf, o); v == "" || strings.Count(v, "#{") != strings.Count(v, "}") {
			t.Errorf("%s is empty or has an unclosed #{: %s", o, v)
		}
	}
	if !strings.HasPrefix(right, "#{?client_prefix,") || !strings.HasSuffix(right, "}}") {
		t.Errorf("status-right is not one conditional per state: %s", right)
	}
	// New output marks the tab without ringing the terminal.
	if tmuxOption(conf, "activity-action") != "none" || !strings.Contains(conf, "\nsetw -g monitor-activity on\n") {
		t.Error("new output in another window rings the terminal, or is not marked")
	}
	// A phone-width terminal keeps its tabs: under 70 columns the left drops
	// "keelbox" (above) and after Ctrl-b the keys are d and g; from 70 they
	// are d, c and g. Under 50, scrolling lists q alone.
	if !strings.Contains(right, " scroll ,#{?#{e|>=:#{client_width},70},") ||
		!strings.Contains(right, " status ,#[fg=#e0a458]#[bold]d#[nobold]#[fg=#95a1b5] leave#[fg=#4a5a73]  #[fg=#e0a458]#[bold]g#[nobold]#[fg=#95a1b5] status }},") {
		t.Errorf("after Ctrl-b, under 70 columns the keys are not d and g alone: %s", right)
	}
	if !strings.Contains(right, "#{?#{e|>=:#{client_width},50},#[fg=#e0a458]#[bold]q#[nobold]#[fg=#95a1b5] back#[fg=#4a5a73]  #[fg=#e0a458]#[bold]C-s#[nobold]#[fg=#95a1b5] search ,#[fg=#e0a458]#[bold]q#[nobold]#[fg=#95a1b5] back }") {
		t.Errorf("under 50 columns, scrolling does not list q alone: %s", right)
	}
	// A tab at a shell prompt shows its directory, ~ at home.
	if !strings.Contains(conf, "\nsetw -g automatic-rename-format '#{?#{m/r:^(ba|z|fi|da|k)?sh$,#{pane_current_command}},#{?#{==:#{pane_current_path},/home/agent},~,#{b:pane_current_path}},#{pane_current_command}}'\n") {
		t.Error("a window at a shell is not named after its directory")
	}
	// A pane's title is the one a program set, or the command when the pane
	// is at a shell or the title is still the host name; both drawn as text.
	if !strings.Contains(tmuxOption(conf, "pane-border-format"), "#{?#{||:#{m/r:^(ba|z|fi|da|k)?sh$,#{pane_current_command}},#{||:#{==:#{pane_title},#{host}},#{==:#{pane_title},#{host_short}}}},#{q/h:pane_current_command},#{q/h:pane_title}}") {
		t.Errorf("pane titles: %s", tmuxOption(conf, "pane-border-format"))
	}
	// Tabs carry news; a split window titles its panes, a single pane does not.
	// Names are drawn as text: a directory called a#[fg=red] does not restyle its tab.
	for _, o := range []string{"window-status-format", "window-status-current-format"} {
		if f := tmuxOption(conf, o); !strings.Contains(f, " #I #{q/h:window_name}") || strings.Contains(f, "#W") {
			t.Errorf("%s draws the window name unescaped: %s", o, f)
		}
	}
	if !strings.Contains(tmuxOption(conf, "window-status-format"), "#{?window_bell_flag,#[fg=#efc98e] ●,#{?window_activity_flag,#[fg=#86a9d6] •,}}") {
		t.Errorf("the tabs do not mark a bell or new output: %s", tmuxOption(conf, "window-status-format"))
	}
	if !strings.Contains(conf, "\nset-hook -g window-layout-changed[71] 'setw -F pane-border-status \"#{?#{==:#{window_panes},1},off,top}\"'\n") {
		t.Error("pane titles do not follow the number of panes")
	}
	if !strings.Contains(conf, "\nbind g display-popup ") || !strings.Contains(conf, "-E \"sh -c 'keelbox status; ") {
		t.Error("Ctrl-b g does not show the box's status")
	}
	// The box name opens every session and window, however narrow the bar.
	if !strings.Contains(conf, "\nbind -Troot MouseDown1StatusLeft choose-tree -Zw\n") {
		t.Error("clicking the box name does not open the session and window list")
	}
	if got := tmuxOption(conf, "status-style"); got != "bg=#1b2330,fg=#95a1b5" {
		t.Errorf("status-style: %s", got)
	}
	for _, l := range strings.Split(conf, "\n") {
		f := strings.Fields(l)
		if len(f) > 2 && strings.HasPrefix(f[0], "set") && (f[1] == "prefix" || f[2] == "prefix") || len(f) > 1 && f[0] == "unbind" && f[1] == "C-b" {
			t.Errorf("the tmux prefix is changed: %s", l)
		}
		if placeholderRe.MatchString(l) {
			t.Errorf("a placeholder was left in the config: %s", l)
		}
	}
	if !s.Ran("(as agent) tmux -L keelbox-check -f /dev/null start-server ; source-file /home/agent/.config/tmux/.keelbox-check.conf") {
		t.Error("the config was not loaded into a throwaway tmux server before it was kept")
	}
	res, err := engine.Apply(ctx, e, All())
	if err != nil || len(res.Changes) != 0 {
		t.Errorf("second apply: %v %v", res.Changes, err)
	}
}

// sessionsBlock is keelbox's "sessions" block in the agent's .bashrc.
func sessionsBlock(t *testing.T, s *sim) string {
	t.Helper()
	rc := s.content("/home/agent/.bashrc")
	begin, end := "# >>> keelbox sessions >>>\n", "# <<< keelbox sessions <<<\n"
	i, j := strings.Index(rc, begin), strings.Index(rc, end)
	if i < 0 || j < i || strings.Count(rc, begin) != 1 {
		t.Fatalf("no single sessions block in .bashrc:\n%s", rc)
	}
	return rc[i+len(begin) : j]
}

// A new session's first pane starts with keelbox's welcome: tmux marks that
// pane, and the agent's interactive shell in it runs keelbox welcome once,
// with what the config says. sessions.welcome: false takes both out again,
// and each state is one apply away and then stable.
func TestSessionWelcomeIsWiredAndTurnsOff(t *testing.T) {
	s := newSim(t)
	// Ubuntu's own .bashrc: nothing after its guard runs in a shell that
	// is not interactive (ssh box command, an agent CLI's commands).
	s.Files["/home/agent/.bashrc"] = &system.FakeFile{Data: []byte("# ~/.bashrc\ncase $- in\n    *i*) ;;\n      *) return;;\nesac\n"), Mode: 0o644, Owner: "agent", Group: "agent"}
	ctx := context.Background()
	on := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(ctx, on, All()); err != nil {
		t.Fatal(err)
	}
	conf, rc := s.content("/home/agent/.config/tmux/keelbox.conf"), s.content("/home/agent/.bashrc")
	for _, want := range []string{
		// The mark: the new session's first pane, and no other.
		`set-hook -g session-created[90] 'set -F @keelbox-welcome "#{?@keelbox-restoring,,#{pane_id}}"'`,
		// The second try, only for a shell that has done nothing.
		"set-hook -g client-attached[90] {", "#{?client_control_mode,0,",
		`#{==:#{@keelbox-welcome},retry#{pane_id}}`, `#{==:#{pane_current_command},bash}`, `#{==:#{history_size},0}`, `#{==:#{cursor_y},0}`,
		`set -F @keelbox-welcome "again#{pane_id}"`,
		"respawn-pane -k",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("tmux config lacks %q", want)
		}
	}
	block := sessionsBlock(t, s)
	for _, want := range []string{
		"tmux list-sessions", // the login hint stays
		`if [ -n "$TMUX" ] && [ -n "$TMUX_PANE" ] && [ -t 1 ]; then`,
		`tmux display-message -p '#{?@keelbox-welcome,#{@keelbox-welcome},-} #{session_created} #{session_name}'`,
		// A mark set long after the session began is dropped, not acted on.
		`if [ "$keelbox_mark" = "$TMUX_PANE" ] && [ $(( ${EPOCHSECONDS:-0} - ${keelbox_welcome%% *} )) -ge 30 ]; then`,
		`elif [ "$keelbox_mark" = "$TMUX_PANE" ] || [ "$keelbox_mark" = "again$TMUX_PANE" ]; then`,
		`if /usr/local/bin/keelbox welcome --box 'testbox' --agent 'agent' --projects 'projects' --session "${keelbox_welcome#* }" 2>/dev/null; then`,
		"tmux set-option -qu @keelbox-welcome",
		`tmux set-option -q @keelbox-welcome "retry$TMUX_PANE"`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("the sessions block lacks %q:\n%s", want, block)
		}
	}
	if strings.Contains(block, "--sudo") {
		t.Errorf("an agent without sudo is announced as having it:\n%s", block)
	}
	if strings.Index(rc, "return;;") > strings.Index(rc, "keelbox welcome") {
		t.Errorf("the welcome runs before the interactive guard:\n%s", rc)
	}
	// What apply loads into a throwaway server to check is the config with
	// these hooks, and apply itself restarts nothing in the agent's tmux.
	for _, c := range s.Commands() {
		if strings.Contains(c, "respawn-pane") || strings.Contains(c, "kill-session") || strings.Contains(c, "restart "+tmuxService) {
			t.Errorf("apply touched the agent's sessions: %s", c)
		}
	}
	if res, err := engine.Apply(ctx, on, All()); err != nil || len(res.Changes) != 0 {
		t.Errorf("second apply: %v %v", res.Changes, err)
	}

	off := simEnv(t, s, testConfig(t, "sessions:\n  welcome: false\n"))
	res, err := engine.Apply(ctx, off, All())
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	for _, c := range res.Changes {
		steps = append(steps, c.Step)
	}
	// The two files that carry the welcome, and the box's copy of the config.
	if got := strings.Join(steps, " "); got != "tmux-config tmux-bashrc config-copy" {
		t.Errorf("turning the welcome off changed: %s", got)
	}
	conf, block = s.content("/home/agent/.config/tmux/keelbox.conf"), sessionsBlock(t, s)
	if strings.Contains(conf, "keelbox-welcome") || strings.Contains(conf, "session-created[90]") || strings.Contains(conf, "client-attached[90]") || strings.Contains(conf, "respawn-pane") {
		t.Errorf("tmux config still marks sessions for the welcome:\n%s", conf)
	}
	if strings.Contains(block, "welcome") || !strings.Contains(block, "tmux list-sessions") {
		t.Errorf("the sessions block with the welcome off:\n%s", block)
	}
	if !strings.Contains(tmuxOption(conf, "status-right"), "Ctrl-b d") {
		t.Error("the status line went with the welcome")
	}
	if res, err := engine.Apply(ctx, off, All()); err != nil || len(res.Changes) != 0 {
		t.Errorf("second apply with the welcome off: %v %v", res.Changes, err)
	}
	if res, err := engine.Apply(ctx, on, All()); err != nil || len(res.Changes) != 3 || !strings.Contains(sessionsBlock(t, s), "keelbox welcome") {
		t.Errorf("turning the welcome on again: %v %v", res.Changes, err)
	}
}

// The shell hands keelbox welcome what only the config knows: the agent's
// name, its projects directory and that it has sudo.
func TestSessionWelcomeCarriesTheConfig(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, "  agent:\n    sudo: true\nsessions:\n  remote_control:\n    enabled: true\n    directory: src/work\n"))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	want := `if /usr/local/bin/keelbox welcome --box 'testbox' --agent 'agent' --projects 'src/work' --sudo --session "${keelbox_welcome#* }" 2>/dev/null; then`
	if block := sessionsBlock(t, s); !strings.Contains(block, want) {
		t.Errorf("the sessions block lacks %q:\n%s", want, block)
	}
	if got := SessionWelcome(WelcomeOptions{Box: "b", Agent: "a", Projects: "it's here"}); !strings.Contains(got, `--projects 'it'\''s here' --session`) {
		t.Errorf("a directory with a quote is not one shell word:\n%s", got)
	}
}

// Without the sessions module there is no tmux config to mark sessions in
// and no block: sessions.tmux: false wins over sessions.welcome.
func TestSessionWelcomeNeedsTmux(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, "sessions:\n  tmux: false\n  recovery: false\n  welcome: true\n"))
	if e.Cfg.SessionWelcome() {
		t.Error("the welcome is on without tmux")
	}
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.content("/home/agent/.bashrc"), "keelbox welcome") {
		t.Error("a welcome was installed without tmux")
	}
}

// A tmux server that is running reads keelbox's config again when apply
// changes it, so the status line and the welcome hooks reach a box that is
// in use; with no server there is nothing to reload, and nothing is run.
func TestTmuxConfigChangeReachesARunningServer(t *testing.T) {
	const conf = "/home/agent/.config/tmux/keelbox.conf"
	reloaded := func(s *sim) bool {
		return s.Ran("(as agent) tmux source-file " + conf)
	}
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	if reloaded(s) {
		t.Error("the config was reloaded with no tmux server running")
	}
	// A server is running and the file is an older keelbox's.
	s.tmuxEnv = map[string]string{}
	s.Files[conf].Data = []byte("# an older config\n")
	s.Calls = nil
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	if !reloaded(s) {
		t.Error("a running tmux server was not told to read the changed config")
	}
	// Nothing changed: nothing is reloaded.
	s.Calls = nil
	if _, err := engine.Apply(ctx, e, All()); err != nil || reloaded(s) {
		t.Errorf("an apply that changed nothing reloaded tmux: %v", err)
	}
}

func TestTmuxReloadFailure(t *testing.T) {
	const conf = "/home/agent/.config/tmux/keelbox.conf"
	const mark = "(as agent) tmux set-option -g @keelbox-decided"
	const reload = "(as agent) tmux source-file " + conf
	ctx := context.Background()
	for step, command := range map[string]string{"tmux-mark": mark, "tmux-config": reload} {
		t.Run(step, func(t *testing.T) {
			s := newSim(t)
			s.tmuxEnv = map[string]string{"@keelbox-ready": "0"}
			s.Fail(command)
			e := simEnv(t, s, testConfig(t, ""))
			if res, _ := engine.Apply(ctx, e, All()); len(res.Failed) == 0 || res.Failed[0].Step != step || s.has(conf) {
				t.Fatalf("failed %s left a converged config: %v", step, res.Failed)
			}
			s.OnFunc(command, s.run)
			s.Calls = nil
			if _, err := engine.Apply(ctx, e, All()); err != nil || !s.Ran(reload) || s.tmuxEnv["@keelbox-decided"] != "1" || s.tmuxEnv["@keelbox-ready"] != "0" {
				t.Fatalf("retry did not reload and preserve the hold: %v", err)
			}
			// A fresh server missed the config. The file already matches.
			s.tmuxEnv = map[string]string{}
			s.OK("(as agent) /home/agent/.config/tmux/keelbox-restore protect", "")
			s.Calls = nil
			if _, err := engine.Apply(ctx, e, All()); err != nil || !s.Ran(mark) || !s.Ran(reload) {
				t.Fatalf("did not repair an unmarked server: %v", err)
			}
		})
	}
}

func TestTmuxRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		unit, helper bool
	}{
		{"unit", "", true, true},
		{"manual start", "sessions:\n  start_on_boot: false\n", false, true},
		{"off", "sessions:\n  recovery: false\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSim(t)
			e := simEnv(t, s, testConfig(t, tc.config))
			if _, err := engine.Apply(context.Background(), e, All()); err != nil {
				t.Fatal(err)
			}
			const dir = "/home/agent/.config/"
			unit := s.content(dir + "systemd/user/" + tmuxService)
			conf := s.content(dir + "tmux/keelbox.conf")
			helper := s.Files[dir+"tmux/keelbox-restore"]
			if (unit != "") != tc.unit || (helper != nil) != tc.helper || strings.Contains(conf, "continuum.tmux") ||
				strings.Contains(conf, "/resurrect.tmux") || strings.Contains(unit, "keelbox-restore save quiet") != (tc.unit && tc.helper) {
				t.Fatalf("wrong recovery settings for %s:\n%s\n%s", tc.name, unit, conf)
			}
			if tc.helper && (helper.Owner != "agent" || helper.Mode != 0o755 || !strings.Contains(string(helper.Data), "timeout -k 1 15") ||
				!strings.Contains(conf, "set-hook -gu session-created[89]") || !strings.Contains(conf, "#{socket_path},/tmp/tmux-#{uid}/default") || !strings.Contains(conf, "keelbox-restore save") || !strings.Contains(conf, "keelbox-restore manual")) {
				t.Error("missing restore helper, save guard or manual retry")
			}
		})
	}
}

func TestTurningOffTmuxBootLeavesTheServerRunning(t *testing.T) {
	s := newSim(t)
	ctx := context.Background()
	if _, err := engine.Apply(ctx, simEnv(t, s, testConfig(t, "")), All()); err != nil {
		t.Fatal(err)
	}
	e := simEnv(t, s, testConfig(t, "sessions:\n  start_on_boot: false\n"))
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	if !s.Ran("systemctl --user -M agent@ disable "+tmuxService) || !s.units["user:"+tmuxService] {
		t.Error("turning off boot should disable the unit and leave the server up")
	}
	if res, err := engine.Apply(ctx, e, All()); err != nil || len(res.Changes) != 0 {
		t.Errorf("second apply: %v %v", res.Changes, err)
	}
}

func TestDoctorNamesKeptLayout(t *testing.T) {
	for _, config := range []string{"", "sessions:\n  start_on_boot: false\n"} {
		s := newSim(t)
		e := simEnv(t, s, testConfig(t, config))
		for _, kept := range []bool{false, true} {
			const check = "(as agent) /home/agent/.config/tmux/keelbox-restore kept"
			if kept {
				s.OK(check, "2")
			} else {
				s.Fail(check)
			}
			warned := false
			for _, f := range (Sessions{}).Verify(context.Background(), e) {
				if f.Check == "tmux-restore" {
					warned = strings.Contains(f.Detail, "2") && strings.Contains(f.Detail, "keelbox attach "+e.Cfg.Box) && strings.Contains(f.Detail, "Ctrl-b Ctrl-r") && strings.Contains(f.Detail, "keelbox-restore drop")
				}
			}
			if warned != kept {
				t.Errorf("kept %v, warned %v", kept, warned)
			}
		}
	}
}

func TestDoctorReportsMissingConfigAndBlockedCopy(t *testing.T) {
	s := newSim(t)
	s.AddUser("agent", 1001)
	e := simEnv(t, s, testConfig(t, ""))
	const path = "/home/agent/.config/tmux/keelbox.conf"
	s.Files[path] = &system.FakeFile{Data: []byte("set -g @continuum-restore on\n"), Owner: "agent", Mode: 0o644}
	s.OK("(as agent) tmux display-message -p #{@keelbox-decided}", ":")
	for _, f := range (Sessions{}).Verify(context.Background(), e) {
		if f.Check == "tmux-loaded" {
			t.Fatal("the pre-upgrade config never set @keelbox-decided")
		}
	}
	s.Files[path].Data = []byte(TmuxConfig(TmuxOptions{Recovery: true}))
	s.OK("(as agent) tmux display-message -p #{@keelbox-decided}", ":1")
	var missing, blocked bool
	for _, f := range (Sessions{}).Verify(context.Background(), e) {
		switch f.Check {
		case "tmux-loaded":
			missing = f.Level == engine.LevelWarn && strings.Contains(f.Detail, "~/.tmux.conf")
		case "tmux-copy":
			blocked = f.Level == engine.LevelFail && strings.Contains(f.Detail, "write access")
		}
	}
	if !missing || !blocked {
		t.Fatalf("missing config warning %v, failed copy finding %v", missing, blocked)
	}
}

func TestLiveEnvironmentKeepsAPersonalDockerHost(t *testing.T) {
	const own = "ssh://build.example"
	for _, yaml := range []string{"", "runtime:\n  docker: false\n"} {
		s := newSim(t)
		e := simEnv(t, s, testConfig(t, yaml))
		if _, err := engine.Apply(t.Context(), e, All()); err != nil {
			t.Fatal(err)
		}
		s.tmuxEnv = map[string]string{"PATH": agentEnvPath(e.AgentUser()), "DOCKER_HOST": own}
		if _, err := engine.Apply(t.Context(), e, All()); err != nil {
			t.Fatal(err)
		}
		if got := s.tmuxEnv["DOCKER_HOST"]; got != own {
			t.Errorf("%q: DOCKER_HOST is %q, want %q", yaml, got, own)
		}
	}
}
