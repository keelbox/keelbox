# 0098: The status line shows the keys, the mode and which windows have news

Date: 2026-11-28. Status: accepted. Extends the status line of ADR 0075 (session welcome).

## Context
The agent's tmux status line named the box and said how to leave. It did not say what the other keys were, that a mouse wheel had put the pane in copy mode, or which window an agent had printed in or rung the bell from. tmux's own window flags (`*`, `-`) were drawn and read as noise. zellij was considered as an alternative to tmux and not taken: tmux carries keelbox's sessions, the watchdog, the save and restore after a reboot and the agent's environment, and a second multiplexer would double each. What zellij does better is show the keys for the mode you are in, name the mode, frame and title panes, and float a pane over the others. tmux 3.4 (Ubuntu 24.04) can do each of these.

## Decision
- **Windows are tabs.** The one you are in is filled in blue; the others are on a raised ground, with a blue dot for new output (`monitor-activity`) and a buff dot for a bell. tmux's flags are not drawn; a zoomed window shows ⤢.
- **The keys show after Ctrl-b.** While tmux waits for the key after the prefix, the left chip says Ctrl-b and the right side lists d, c, %, z, w, g and [ with a word each, three of them under 100 columns. At rest the right side is as before, with `Ctrl-b d` drawn as a key.
- **Copy mode is named.** The left chip says Scrolling and the right side gives q to go back, / to search, Space and Enter to select and copy.
- **A split window titles its panes.** A `window-layout-changed` hook, at its own index, turns the pane border status on when a window has more than one pane and off at one, so a single pane gives up no row. The border lines are heavy, the active pane's in brass.
- **Ctrl-b g shows the box's status in a popup.** It runs the agent's `keelbox status` in `display-popup` and closes on any key. `g` is unbound in tmux.
- **The agent CLIs' bell stays their own setting.** Claude Code and Codex can ring the terminal bell; both settings are preferences in the agent's own files, not policy, so keelbox documents them in the sessions guide and does not write them.

## Consequences
- The status line is longer to read in its source. The unit test checks each state and that the formats are balanced; the e2e check reads the drawn line and the hook and binding on a box.
- A hook of the user's on `window-layout-changed` set with `set-hook -g` replaces keelbox's; the guide says to use `set-hook -ga`.
- A server that was running before an apply gets the new look at the next source of the config, as before; pane titles appear in an existing split at its next layout change.
- The popup shows what `keelbox status` shows as the agent, from the box's snapshot. It is help for a person, like the rest of the status line, not a check.
