package modules

import (
	"context"
	_ "embed"
	"fmt"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/ui"
	"github.com/keelbox/keelbox/internal/watch"
)

// Sessions makes interactive work survive disconnects and reboots: a
// managed tmux config, Resurrect at a pinned commit, user
// lingering, and (optionally) a user service that starts the tmux server at
// boot. The default server restores its own sessions.
//
// No tmux auto-attach is added to shell startup files: it breaks scp, rsync,
// editors' remote SSH and `ssh box command`. Attach explicitly:
// ssh -t agent@box tmux new -A -s main
type Sessions struct{}

func (Sessions) Name() string                  { return "sessions" }
func (Sessions) Enabled(c *config.Config) bool { return c.Tmux() }

const tmuxService = watch.TmuxUnit

// WelcomeCommand is the keelbox command that prints the welcome a new
// session starts with.
const WelcomeCommand = "welcome"

// SessionHint is a .bashrc block, after Ubuntu's interactive guard, that
// lists the agent's tmux sessions on an interactive SSH login outside tmux:
// the first thing a phone user needs. It never attaches by itself.
const SessionHint = `# On an interactive SSH login outside tmux, list the running sessions.
if [ -n "$SSH_TTY" ] && [ -z "$TMUX" ] && command -v tmux >/dev/null; then
  keelbox_sessions=$(tmux list-sessions -F '#S' 2>/dev/null | tr '\n' ' ')
  if [ -n "$keelbox_sessions" ]; then
    echo "tmux sessions: $keelbox_sessions  (attach: tmux new -A -s main)"
  fi
  unset keelbox_sessions
fi`

// welcomeMark is the tmux session option that carries a new session's
// welcome from tmux to the shell. Its value is the first pane's id while
// that pane's shell has still to print the welcome, "retry" and the id when
// the shell could not, and "again" and the id when tmux has started the
// shell a second time for it.
const welcomeMark = "@keelbox-welcome"

// welcomeMarkAge is how old, in seconds, a new session's mark may be for
// its first shell to act on it. tmux runs hooks late while its config is
// still loading, so marks can arrive after shells have started. A late
// mark is not for whatever shell starts in that pane next.
const welcomeMarkAge = 30

// tmuxWelcome marks a new session's first pane, so the shell in it, and no
// other, prints the welcome (SessionWelcome). On a box's first apply the
// tmux server starts session main before keelbox and the agent CLIs are
// installed, so that shell cannot print it and leaves "retry": the first
// attach then starts the shell again, only while it is bash at a first
// prompt that has printed nothing else (cursor on the first row, no
// history): no command has run in it.
const tmuxWelcome = `
# The welcome (sessions.welcome in the box's config). tmux marks a new
# session's first pane; the shell in it prints keelbox's welcome once and
# clears the mark (the "sessions" block in ~/.bashrc). A shell that could
# not print it leaves "retry": when someone attaches and that shell is
# still at its first prompt, with nothing else on its screen, tmux starts it
# again so it can. Add hooks of your own with "set-hook -ga"; "set-hook -g"
# replaces these.
set-hook -g session-created[90] 'set -F ` + welcomeMark + ` "#{?@keelbox-restoring,,#{pane_id}}"'
set-hook -g client-attached[90] {
    # A restore attaches a control client to select windows.
    if -F "#{?client_control_mode,0,#{&&:#{==:#{` + welcomeMark + `},retry#{pane_id}},#{&&:#{==:#{pane_current_command},bash},#{&&:#{==:#{history_size},0},#{==:#{cursor_y},0}}}}}" {
        set -F ` + welcomeMark + ` "again#{pane_id}"
        respawn-pane -k
    }
}
`

// WelcomeOptions are what the welcome says that only the config knows.
type WelcomeOptions struct {
	Box, Agent string
	Projects   string // the agent's projects directory, in its home
	Sudo       bool   // users.agent.sudo
}

// SessionWelcome is the part of the .bashrc block that prints keelbox's
// welcome: in an interactive shell (the block sits after Ubuntu's
// interactive guard) on a terminal, inside tmux, in the one pane tmux
// marked when it created the session, while the mark is fresh. It costs
// every other shell in tmux one tmux call. A shell that cannot print it (no
// keelbox yet, or one that does not know the command) says so in the mark
// and prints nothing.
func SessionWelcome(o WelcomeOptions) string {
	cmd := BinaryPath + " " + WelcomeCommand + " --box " + shellQuote(o.Box) + " --agent " + shellQuote(o.Agent) + " --projects " + shellQuote(o.Projects)
	if o.Sudo {
		cmd += " --sudo"
	}
	return strings.NewReplacer("{mark}", welcomeMark, "{age}", fmt.Sprint(welcomeMarkAge), "{welcome}", cmd).Replace(`# In a new tmux session's first pane, print keelbox's welcome once
# (sessions.welcome in the box's config turns it off). tmux marks that pane
# when it creates the session; a mark over {age} seconds old was set too
# late for the session's first shell and is dropped.
if [ -n "$TMUX" ] && [ -n "$TMUX_PANE" ] && [ -t 1 ]; then
  keelbox_welcome=$(tmux display-message -p '#{?{mark},#{{mark}},-} #{session_created} #{session_name}' 2>/dev/null)
  keelbox_mark=${keelbox_welcome%% *}
  keelbox_welcome=${keelbox_welcome#* }
  if [ "$keelbox_mark" = "$TMUX_PANE" ] && [ $(( ${EPOCHSECONDS:-0} - ${keelbox_welcome%% *} )) -ge {age} ]; then
    tmux set-option -qu {mark} 2>/dev/null
  elif [ "$keelbox_mark" = "$TMUX_PANE" ] || [ "$keelbox_mark" = "again$TMUX_PANE" ]; then
    if {welcome} --session "${keelbox_welcome#* }" 2>/dev/null; then
      tmux set-option -qu {mark} 2>/dev/null
    else
      tmux set-option -q {mark} "retry$TMUX_PANE" 2>/dev/null
    fi
  fi
  unset keelbox_welcome keelbox_mark
fi`)
}

// shellQuote quotes s as one word for sh.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// TmuxOptions shape the managed tmux configuration.
type TmuxOptions struct {
	Box, Home string
	Recovery  bool // load tmux-resurrect
	// CSIu selects CSI u for extended keys; the option exists from tmux 3.5
	// (Ubuntu 26.04), and 3.4 (Ubuntu 24.04) rejects it.
	CSIu bool
	// Welcome marks a new session's first pane for the welcome.
	Welcome bool
}

// TmuxConfig renders the managed tmux configuration.
func TmuxConfig(o TmuxOptions) string {
	box, home := o.Box, o.Home
	var b strings.Builder
	fmt.Fprintf(&b, `# Managed by keelbox: regenerated on every apply.
# Personal overrides go in ~/.tmux.conf after the source-file line: what is
# set there replaces what is set here.

set -g mouse on
set -g history-limit 50000
set -g default-terminal "tmux-256color"
set -ga terminal-overrides ",*256col*:Tc"
set -as terminal-features ",xterm*:clipboard:extkeys"
set -g escape-time 10
set -g focus-events on
set -g extended-keys on
set -g set-clipboard on

# Refresh connection variables on reattach. SSH_AUTH_SOCK is deliberately
# absent: agents running in these sessions must never inherit a human's
# forwarded SSH agent.
set -g update-environment "SSH_CONNECTION SSH_CLIENT SSH_TTY DISPLAY"
set-environment -gu SSH_AUTH_SOCK

set -g base-index 1
setw -g pane-base-index 1
set -g renumber-windows on
set -g set-titles on
set -g set-titles-string "%[1]s:#S:#I:#W"
setw -g automatic-rename on
# A window at a shell prompt is named after its directory (~ for home); a
# window running a program keeps the program's name.
setw -g automatic-rename-format '#{?#{m/r:^(ba|z|fi|da|k)?sh$,#{pane_current_command}},#{?#{==:#{pane_current_path},%[2]s},~,#{b:pane_current_path}},#{pane_current_command}}'

%[3]s
# Click a tab to select it; the + opens a new window. New windows and splits
# inherit the active pane's directory. Clicking the box name on the left opens
# every session and window full screen, as Ctrl-b w does: the status line
# shows only this session's windows, and on a narrow screen not all of them.
bind -Troot MouseDown1StatusLeft choose-tree -Zw
bind -Troot MouseDown1Status if -F '#{==:#{mouse_status_range},window}' {
    select-window
} {
    if -F '#{==:#{mouse_status_range},new}' {
        new-window -c "#{pane_current_path}"
    }
}
bind c new-window -c "#{pane_current_path}"
bind '"' split-window -v -c "#{pane_current_path}"
bind %% split-window -h -c "#{pane_current_path}"
bind r source-file "%[2]s/.tmux.conf" \; display-message "tmux config reloaded"
`, box, home, statusLine(box))
	if o.CSIu {
		b.WriteString("set -g extended-keys-format csi-u\n")
	}
	if o.Welcome {
		b.WriteString(tmuxWelcome)
	}
	if o.Recovery {
		fmt.Fprintf(&b, `
# A named socket may belong to another program with its own main.
%%if #{==:#{socket_path},/tmp/tmux-#{uid}/default}
# tmux queues session-created behind the entire config, even for a
# session created by a second client during startup. Arm the hook once.
if -F "#{==:#{@keelbox-decided},}" {
    set -g @keelbox-decided 1
    set -g @keelbox-ready 0
    set-hook -g session-created[89] {
        set-hook -gu session-created[89]
        run-shell -b "%[1]s/.config/tmux/keelbox-restore start"
    }
}
set-hook -g client-attached[89] 'run-shell -b "%[1]s/.config/tmux/keelbox-restore notice"'

# Call the scripts directly. Loading resurrect.tmux would also bind
# unguarded keys from @resurrect-save and @resurrect-restore.
set -g @continuum-restore off
set -g @continuum-save-interval 0
bind C-r run-shell "%[1]s/.config/tmux/keelbox-restore manual"
bind C-s run-shell "%[1]s/.config/tmux/keelbox-restore save"
%%endif
`, home)
	}
	return b.String()
}

// LeaveKeys and LeaveHint are the status line's right side: how to leave a
// session, and that leaving stops nothing.
const (
	LeaveKeys = "Ctrl-b d"
	LeaveHint = "leave, everything keeps running"
)

// statusLine is the look of the agent's sessions (docs/adr/0098): the box
// name and "keelbox" on the left (and the session, when it is not main),
// each window as a tab with a dot when it has news, and how to leave on the
// right. After Ctrl-b the right side lists the keys and the left says
// Ctrl-b; in copy mode, the left says Scrolling and the right gives the
// way back, in the key table mode-keys picks (emacs unless set). Widths:
// under 70 columns, as on a phone, the left drops "keelbox" (and the box
// name while scrolling) and Ctrl-b lists d and g only, so the tabs still
// fit; the + that opens a window, the whole hint and the longer lists of
// keys are drawn from 100 columns, and the hint is "leave" below that;
// under 50, at rest, the left is the box name and the right the key alone,
// and scrolling shows only q. A session other than main is named from 55
// columns. Long box and session names are cut to 16 and 12 characters and
// an ellipsis, 12 and 8 under 70 columns, so the tabs keep room. With
// no client there is no width, so tmux draws the narrow form. A window
// split in panes titles each one. Ctrl-b g shows the box's status in a
// popup. Commas in text inside #{?...} are written "#,"; commas inside a
// nested #{...} need nothing.
func statusLine(box string) string {
	c := ui.NightStatusBar()
	key := func(k, what string) string { return "#[fg={name}]#[bold]" + k + "#[nobold]#[fg={text}] " + what }
	keys := func(pairs ...string) string {
		var parts []string
		for i := 0; i+1 < len(pairs); i += 2 {
			parts = append(parts, key(pairs[i], pairs[i+1]))
		}
		return strings.Join(parts, "#[fg={rule}]  ") + " "
	}
	wide := func(w, n string) string { return "#{?#{e|>=:#{client_width},100}," + w + "," + n + "}" }
	// Names are cut to fit, shorter under 70 columns, so long ones leave
	// room for the tabs and the key; a session name is drawn as text.
	fit := func(long, short int, name string) string {
		return fmt.Sprintf("#{?#{e|>=:#{client_width},70},#{=|%d|…:%s},#{=|%d|…:%s}}", long, name, short, name)
	}
	boxFit := fit(16, 12, "#{l:{box}}")
	sessionFit := fit(12, 8, "#{q/h:session_name}")
	left := "#{?client_prefix," +
		"#[bg={here}]#[fg={ground}]#[bold] Ctrl-b #[nobold]#[bg={ground}] ," +
		"#{?#{==:#{pane_mode},copy-mode}," +
		"#[bg={bell}]#[fg={ground}]#[bold] Scrolling #[nobold]#{?#{e|>=:#{client_width},70},#[bg={tab}]#[fg={text}] #{=|16|…:#{l:{box}}} ,}#[bg={ground}] ," +
		"#[bg={name}]#[fg={ground}]#[bold] " + boxFit + " #[nobold]#[bg={tab}]#[fg={text}]#{?#{e|>=:#{client_width},70}, keelbox#{?#{==:#{session_name},main},, · " + sessionFit + "} ,#{?#{||:#{e|<:#{client_width},55},#{==:#{session_name},main}},, " + sessionFit + " }}#[bg={ground}] }}"
	rest := "#{?#{e|>=:#{client_width},100},#[range=user|new]#[fg={here}]#[bg={tab}]#[bold] + #[norange]#[bg={ground}]#[nobold] ,}" +
		"#[fg={ground}]#[bg={text}]#[bold] {keys} #[fg={text}]#[bg={ground}]#[nobold]#{?#{e|>=:#{client_width},100}, {hint} ,#{?#{e|>=:#{client_width},50}, {short} ,}}"
	right := "#{?client_prefix," +
		wide(keys("d", "leave", "c", "new", "%", "split", "z", "zoom", "w", "all", "g", "status", "[", "scroll"),
			"#{?#{e|>=:#{client_width},70},"+keys("d", "leave", "c", "new", "g", "status")+","+keys("d", "leave", "g", "status")+"}") + "," +
		"#{?#{==:#{pane_mode},copy-mode}," +
		"#{?#{==:#{mode-keys},vi}," +
		wide(keys("q", "back", "/", "search", "Space", "select", "Enter", "copy"), "#{?#{e|>=:#{client_width},50},"+keys("q", "back", "/", "search")+","+keys("q", "back")+"}") + "," +
		wide(keys("q", "back", "C-s", "search", "C-Space", "select", "M-w", "copy"), "#{?#{e|>=:#{client_width},50},"+keys("q", "back", "C-s", "search")+","+keys("q", "back")+"}") + "}," +
		rest + "}}"
	conf := `# The status line says where you are, which other windows have news and
# how to leave; after Ctrl-b it lists the keys, and while scrolling, the way
# back. The colours are keelbox's (Night Chart) on the bar's own dark
# ground; a terminal with 256 colours gets the nearest of them. To change
# it, set status-left or status-right in ~/.tmux.conf after the source-file
# line; "set -g status off" there hides the line.
set -g status-position bottom
set -g status-style "bg={ground},fg={text}"
set -g status-left "` + left + `"
set -g status-left-length 60
set -g status-right "` + right + `"
set -g status-right-length 100
# Each window is a tab: the one you are in filled, the others with a blue
# dot for new output and a buff dot for a bell, which an agent CLI rings
# when it finishes or asks (guides/sessions.md says how to turn that on).
# New output marks the tab only; a bell also reaches your terminal.
setw -g monitor-activity on
set -g activity-action none
setw -g monitor-bell on
set -g visual-activity off
set -g visual-bell off
setw -g window-status-activity-style none
setw -g window-status-bell-style none
set -g window-status-separator " "
set -g window-status-format "#[fg={text}]#[bg={tab}] #I #{q/h:window_name}#{?window_zoomed_flag, ⤢,}#{?window_bell_flag,#[fg={bell}] ●,#{?window_activity_flag,#[fg={here}] •,}} #[default]"
set -g window-status-current-format "#[fg={ground}]#[bg={here}]#[bold] #I #{q/h:window_name}#{?window_zoomed_flag, ⤢,} #[default]"
# A window split in panes titles each one: the title a program set, else
# the command running there. A single pane keeps every row. Add hooks of
# your own with "set-hook -ga"; "set-hook -g" replaces this one, and
# set-hook -gu 'window-layout-changed[71]' removes it.
set -g pane-border-lines heavy
set -g pane-border-style "fg={rule}"
set -g pane-active-border-style "fg={name}"
set -g pane-border-format "#{?pane_active,#[fg={name}]#[bold],#[fg={rule}]} #{pane_index} #{?#{||:#{m/r:^(ba|z|fi|da|k)?sh$,#{pane_current_command}},#{||:#{==:#{pane_title},#{host}},#{==:#{pane_title},#{host_short}}}},#{q/h:pane_current_command},#{q/h:pane_title}} "
setw -g pane-border-status off
set-hook -g window-layout-changed[71] 'setw -F pane-border-status "#{?#{==:#{window_panes},1},off,top}"'
set -g message-style "fg={ground},bg={name},bold"
setw -g mode-style "fg={ground},bg={here},bold"
# Ctrl-b g: the box's status over the agent, until any key.
set -g popup-border-lines rounded
set -g popup-border-style "fg={name}"
bind g display-popup -w 90% -h 90% -T "#[fg={name}]#[bold] {box} #[nobold]#[fg={text}]keelbox status " -E "sh -c 'keelbox status; echo; printf \"  Any key closes this.\"; stty raw -echo; head -c1 >/dev/null; stty sane'"
`
	return strings.NewReplacer(
		"{box}", box, "{ground}", c.Ground, "{name}", c.Name, "{text}", c.Text, "{here}", c.Here, "{rule}", c.Rule,
		"{tab}", c.Tab, "{bell}", c.Bell,
		"{keys}", LeaveKeys, "{hint}", strings.ReplaceAll(LeaveHint, ",", "#,"), "{short}", strings.SplitN(LeaveHint, ",", 2)[0],
	).Replace(conf)
}

// PaneOOMFile sets the default of every user manager on the box for what
// happens to a unit when the kernel's OOM killer stops one of its
// processes. tmux starts each pane in a scope of its own
// (tmux-spawn-*.scope), and systemd's default for a scope is to stop it:
// one test runner stopped for memory would take the agent CLI that started
// it, and everything else in the pane, with it. With continue the process
// the kernel chose is the only one that ends.
const PaneOOMFile = "/etc/systemd/user.conf.d/50-keelbox-oom.conf"

const paneOOMConfig = `# Managed by keelbox. When the kernel stops a process because memory ran
# out, the rest of its unit keeps running: tmux starts each pane as a unit,
# and systemd's default would end everything else in the pane too.
[Manager]
DefaultOOMPolicy=continue
`

//go:embed tmux-restore.sh
var tmuxRestore []byte

func tmuxUnit(home string, recovery bool) string {
	start := "/bin/sh -c 'tmux has-session 2>/dev/null || tmux new-session -d -s main || tmux has-session'"
	stop := ""
	if recovery {
		// Save only while a server runs: a save without one would replace
		// the last save with an empty one, and the restore would bring
		// back nothing. The watchdog restarts this unit after the server
		// is gone (docs/adr/0039-session-watchdog.md). At a shutdown
		// where keelbox-conversations.service has saved while every pane
		// ran, this save is skipped: it would miss panes systemd has
		// stopped, and could replace that save (docs/adr/0096).
		stop = fmt.Sprintf(`ExecStop=-/bin/sh -c '[ -e %s ] && exit 0; exec %s/.config/tmux/keelbox-restore save quiet'
`, watch.ShutdownSavedPath, home)
	}
	return fmt.Sprintf(`# Managed by keelbox. Starts the tmux server at boot.
[Unit]
Description=keelbox tmux server

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=%s
Restart=on-failure
RestartSec=3
%sExecStop=-/usr/bin/tmux kill-server

[Install]
WantedBy=default.target
`, start, stop)
}

func (s Sessions) Steps(e *engine.Env) []engine.Step {
	u := e.AgentUser()
	conf := u.Home + "/.config/tmux/keelbox.conf"
	recovery := e.Cfg.TmuxRecovery()
	// The host module has installed tmux by now; Steps has no context of its own.
	opts := TmuxOptions{Box: e.Cfg.Box, Home: u.Home, Recovery: recovery, CSIu: tmuxAtLeast(context.Background(), e, 3, 5), Welcome: e.Cfg.SessionWelcome()}
	// One block in ~/.bashrc: the login hint, and the welcome unless it is
	// turned off, so turning it off takes the lines out again.
	shell := SessionHint
	if opts.Welcome {
		shell += "\n\n" + SessionWelcome(WelcomeOptions{Box: e.Cfg.Box, Agent: u.Name, Projects: e.Cfg.ProjectsDir(), Sudo: e.Cfg.AgentSudo()})
	}
	managed := TmuxConfig(opts)
	base := opts
	base.Recovery = false
	var steps []engine.Step
	if recovery {
		steps = append(steps,
			pluginStep(u.Name, "tmux-resurrect", "https://github.com/tmux-plugins/tmux-resurrect.git", u.Home+"/.tmux/plugins/tmux-resurrect", e.M.Tmux.Resurrect),
			engine.FileStep("tmux-restore", engine.File{
				Path: u.Home + "/.config/tmux/keelbox-restore", Content: tmuxRestore, Mode: 0o755, Owner: u.Name,
			}),
			markTmux(u, conf, managed),
		)
	}
	steps = append(steps,
		// The running manager reads it at a reload, which restarts nothing,
		// and the panes that are open take the new default with it.
		engine.FileStep("pane-oom-policy", engine.File{Path: PaneOOMFile, Content: []byte(paneOOMConfig), Mode: 0o644, OnChange: agentDaemonReload}),
		engine.FileStep("tmux-config", engine.File{
			Path: conf, Content: []byte(managed), Mode: 0o644, Owner: u.Name,
			// Roll the file back on a failed reload so apply retries it.
			Validate: validateTmux(u, TmuxConfig(base), conf),
		}),
		engine.LineStep("tmux-source", u.Home+"/.tmux.conf", "source-file -q "+conf, 0o644, u.Name),
		engine.BlockStep("tmux-bashrc", engine.Block{Path: u.Home + "/.bashrc", ID: "sessions", Content: shell, Mode: 0o644, Owner: u.Name}),
	)
	if e.Cfg.TmuxStartOnBoot() {
		steps = append(steps,
			// A change only reloads the unit: restarting it would end every
			// session the agent has open. The new text applies at the next
			// start (boot, or the watchdog after the server is gone).
			engine.FileStep("tmux-boot-unit", engine.File{
				Path: u.Home + "/.config/systemd/user/" + tmuxService, Content: []byte(tmuxUnit(u.Home, recovery)), Mode: 0o644, Owner: u.Name,
				OnChange: func(ctx context.Context, e *engine.Env) error { return reloadUserManager(ctx, e, u) },
			}),
			userUnitStep("tmux-boot-enabled", u, tmuxService),
		)
	} else {
		// An earlier apply may have enabled the unit. Leave its server
		// running, but keep it out of the next boot.
		link := u.Home + "/.config/systemd/user/default.target.wants/" + tmuxService
		steps = append(steps, engine.Step{
			Name: "tmux-boot-disabled", User: u.Name,
			Check: func(_ context.Context, e *engine.Env) (engine.Status, error) {
				if st, err := e.FS(u.Name).Stat(link); err != nil || st.IsSymlink {
					return engine.Pending("disable %s for %s", tmuxService, u.Name), err
				}
				return engine.Converged(), nil
			},
			Apply: func(ctx context.Context, e *engine.Env) error {
				_, err := e.X.Run(ctx, userctl(u.Name, "disable", tmuxService))
				return err
			},
		})
	}
	return steps
}

// Decide before writing the file. An upgrade must not restore over live
// work. If this config is already installed but never loaded, protect the
// old layout first and reload even when the file step has nothing to do.
func markTmux(u system.User, conf, managed string) engine.Step {
	return engine.Step{
		Name: "tmux-mark", User: u.Name,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			mark, err := system.Output(ctx, e.X, system.As(u.Name, "tmux", "show-options", "-gqv", "@keelbox-decided"))
			if err == nil && mark == "" {
				return engine.Pending("mark the running tmux server"), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			prev, _ := e.FS(u.Name).ReadFile(conf)
			if strings.Contains(string(prev), "@keelbox-decided") {
				if _, err := e.X.Run(ctx, system.As(u.Name, u.Home+"/.config/tmux/keelbox-restore", "protect")); err != nil {
					return err
				}
			}
			_, err := e.X.Run(ctx, system.As(u.Name, "tmux", "set-option", "-g", "@keelbox-decided", "1"))
			if err == nil && string(prev) == managed {
				if _, err = e.X.Run(ctx, system.As(u.Name, "tmux", "source-file", conf)); err != nil {
					_, _ = e.X.Run(ctx, system.As(u.Name, "tmux", "set-option", "-gu", "@keelbox-decided"))
				}
			}
			return err
		},
	}
}

// validateTmux loads the config (without recovery, so the test cannot
// restore real sessions) into a throwaway server on its own socket.
// source-file exits non-zero on any line tmux rejects, which a plain
// new-session -f does not.
func validateTmux(u system.User, base, conf string) func(context.Context, *engine.Env) error {
	return func(ctx context.Context, e *engine.Env) error {
		tmp := u.Home + "/.config/tmux/.keelbox-check.conf"
		if err := e.FS(u.Name).WriteFile(tmp, []byte(base), 0o600, u.Name, ""); err != nil {
			return err
		}
		defer func() { _ = e.FS(u.Name).Remove(tmp) }()
		sock := "keelbox-check"
		_, err := e.X.Run(ctx, system.As(u.Name, "tmux", "-L", sock, "-f", "/dev/null", "start-server", ";", "source-file", tmp))
		_, _ = e.X.Run(ctx, system.As(u.Name, "tmux", "-L", sock, "kill-server"))
		if err != nil {
			return fmt.Errorf("tmux rejected the generated config: %w", err)
		}
		if system.Succeeds(ctx, e.X, system.As(u.Name, "tmux", "list-sessions")) {
			_, err = e.X.Run(ctx, system.As(u.Name, "tmux", "source-file", conf))
		}
		return err
	}
}

// tmuxAtLeast reports whether the installed tmux is at least major.minor.
// tmux -V prints "tmux 3.4" or "tmux 3.5a"; an unreadable version is false,
// which only leaves out options newer tmux understands.
func tmuxAtLeast(ctx context.Context, e *engine.Env, major, minor int) bool {
	out, err := system.Output(ctx, e.X, system.C("tmux", "-V"))
	if err != nil {
		return false
	}
	var maj, min int
	if _, err := fmt.Sscanf(strings.TrimPrefix(out, "tmux "), "%d.%d", &maj, &min); err != nil {
		return false
	}
	return maj > major || (maj == major && min >= minor)
}

func pluginStep(user, name, repo, dir, commit string) engine.Step {
	return engine.Step{
		Name: name,
		User: user,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			head, err := system.Output(ctx, e.X, system.As(e.Cfg.Users.Agent.Name, "git", "-C", dir, "rev-parse", "HEAD"))
			if err != nil {
				return engine.Pending("clone %s at %s", name, commit[:7]), nil
			}
			if head != commit {
				return engine.Pending("move %s to %s", name, commit[:7]), nil
			}
			return engine.Converged(), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			user := e.Cfg.Users.Agent.Name
			if st, _ := e.FS(user).Stat(dir + "/.git"); !st.Exists {
				if st, _ := e.FS(user).Stat(dir); st.Exists {
					return fmt.Errorf("%s exists but is not a git checkout; move it aside", dir)
				}
				if _, err := e.X.Run(ctx, system.As(user, "git", "clone", "--quiet", repo, dir)); err != nil {
					return err
				}
			} else if _, err := e.X.Run(ctx, system.As(user, "git", "-C", dir, "fetch", "--quiet", "origin")); err != nil {
				return err
			}
			_, err := e.X.Run(ctx, system.As(user, "git", "-C", dir, "-c", "advice.detachedHead=false", "checkout", "--quiet", commit))
			return err
		},
	}
}

func (Sessions) Verify(ctx context.Context, e *engine.Env) []engine.Finding {
	var out []engine.Finding
	u := e.AgentUser()
	if v, err := system.Output(ctx, e.X, system.C("tmux", "-V")); err != nil {
		out = append(out, fail("sessions", "tmux", "tmux is missing, so run keelbox apply "+e.Cfg.Box))
	} else {
		out = append(out, ok("sessions", "tmux", v))
	}
	conf := u.Home + "/.config/tmux/keelbox.conf"
	if st, _ := e.FS(u.Name).Stat(conf); st.Exists {
		out = append(out, ok("sessions", "tmux-config", "managed config present"))
	} else {
		out = append(out, fail("sessions", "tmux-config", "the managed tmux config is missing, so run keelbox apply "+e.Cfg.Box))
	}
	if e.Cfg.TmuxStartOnBoot() {
		if system.Succeeds(ctx, e.X, userctl(u.Name, "is-active", "--quiet", tmuxService)) {
			out = append(out, ok("sessions", "tmux-server", tmuxService+" active"))
		} else {
			out = append(out, fail("sessions", "tmux-server", tmuxService+" is inactive for "+u.Name+", so run keelbox apply "+e.Cfg.Box))
		}
	}
	if e.Cfg.TmuxRecovery() {
		state, err := system.Output(ctx, e.X, system.As(u.Name, "tmux", "display-message", "-p", "#{@keelbox-decided}:#{@keelbox-copy-failed}"))
		if err == nil && strings.HasPrefix(state, ":") {
			installed, _ := e.FS(u.Name).ReadFile(conf)
			if strings.Contains(string(installed), "set -g @keelbox-decided 1") {
				out = append(out, warn("sessions", "tmux-loaded", "The running server has not loaded keelbox's tmux config. Fix ~/.tmux.conf as "+u.Name+" and run keelbox apply "+e.Cfg.Box+"."))
			}
		}
		if err == nil && strings.HasSuffix(state, ":1") {
			out = append(out, fail("sessions", "tmux-copy", "Saves paused because the layout copy failed. Free space and give "+u.Name+" read, search and write access to the Resurrect directory, then retry with "+adminCommand(e, "sudo systemctl start keelbox-watch.service")))
		}
		count, err := system.Output(ctx, e.X, system.As(u.Name, u.Home+"/.config/tmux/keelbox-restore", "kept"))
		if n, parseErr := strconv.Atoi(count); err == nil && parseErr == nil && n > 0 {
			out = append(out, warn("sessions", "tmux-restore", fmt.Sprintf("keelbox kept %s that could not be restored. Run keelbox attach %s and press Ctrl-b Ctrl-r to retry the newest. To discard all copies, run keelbox ssh %s, then ~/.config/tmux/keelbox-restore drop", plural(n, "layout", "layouts"), e.Cfg.Box, e.Cfg.Box)))
		}
	}
	return out
}
