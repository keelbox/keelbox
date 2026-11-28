# 0098: The status line shows the keys, the mode and which windows have news

Date: 2026-11-28. Status: accepted. Extends the status line of ADR 0075 (session welcome).

## Context
The agent's tmux status line named the box and said how to leave. It did not say what the other keys were, that a mouse wheel had put the pane in copy mode, or which window an agent had printed in or rung the bell from. tmux's own window flags (`*`, `-`) were drawn and read as noise. zellij was considered as an alternative to tmux and not taken: tmux carries keelbox's sessions, the watchdog, the save and restore after a reboot and the agent's environment, and a second multiplexer would double each. What zellij does better is show the keys for the mode you are in, name the mode, frame and title panes, and float a pane over the others. tmux 3.4 (Ubuntu 24.04) can do each of these.

## Decision
- **Windows are tabs.** The one you are in is filled in blue; the others are on a raised ground, with a blue dot for new output (`monitor-activity`, with `activity-action none` so new output does not ring your terminal) and a buff dot for a bell, which still reaches the terminal. tmux's flags are not drawn; a zoomed window shows ⤢. A window at a shell prompt is named after its directory (`~` at home) rather than `bash`; one running a program keeps the program's name, as before, except a script run by a shell, which shows the directory as `bash` did. Window names and pane titles are drawn as text (`q/h`), so a directory named with tmux style codes cannot restyle the bar.
- **The keys show after Ctrl-b.** While tmux waits for the key after the prefix, the left chip says Ctrl-b and the right side lists d, c, %, z, w, g and [ with a word each: d, c and g under 100 columns, d and g under 60. At rest the right side is as before, with `Ctrl-b d` drawn as a key, and its hint shortens to "leave" under 100 columns. Under 70 columns, as on a phone, the left side is the box name alone, so the tabs and the key still fit.
- **Copy mode is named.** The left chip says Scrolling and the right side gives the way back, search, select and copy, in the key table `mode-keys` picks: emacs (q, C-s, C-Space, M-w) unless vi is set, since keelbox leaves `mode-keys` as tmux chooses it. Other modes, such as the session tree, are not called Scrolling.
- **A split window titles its panes.** A `window-layout-changed` hook at index 71 turns the pane border status on when a window has more than one pane and off at one, so a single pane gives up no row. The title is what a program set, or the command running when the pane is at a shell or the title is still the host name; tmux keeps a title after the program that set it exits, and this stops a pane claiming an agent that has quit. The border lines are heavy, the active pane's in brass.
- **Ctrl-b g shows the box's status in a popup.** It runs the agent's `keelbox status` in `display-popup` and closes on any key. `g` is unbound in tmux.
- **The agent CLIs' bell stays their own setting.** Claude Code and Codex can ring the terminal bell; both settings are preferences in the agent's own files, not policy, so keelbox documents them in the sessions guide and does not write them.

## Consequences
- The status line is longer to read in its source. The unit test checks each state and that the formats are balanced; the e2e check reads the drawn line and the hook and binding on a box.
- A hook of the user's on `window-layout-changed` set with `set-hook -g` replaces keelbox's; the guide says to use `set-hook -ga`, and how to remove keelbox's. The hook sets the option per window, so a global `pane-border-status` of the user's does not hold while it is there.
- An agent CLI that redraws while it works keeps its tab's blue dot lit; the dot then reads as busy, and the bell as done.
- A server that was running before an apply gets the new look at the next source of the config, as before; pane titles appear in an existing split at its next layout change.
- The popup shows what `keelbox status` shows as the agent, from the box's snapshot. It is help for a person, like the rest of the status line, not a check.
- A window made with no client attached, as every window tmux-continuum restores after a reboot, gets the blue dot from its first prompt, so the first attach after a reboot shows news on every tab.
- The popup cannot scroll: on a short terminal, a long `keelbox status` loses its top lines. `keelbox status` in a window shows all of it.
