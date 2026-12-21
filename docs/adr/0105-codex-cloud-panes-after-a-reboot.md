# 0105: Codex Cloud chats and Claude Code's non-conversation subcommands are not reopened after a reboot

Date: 2026-12-21. Status: accepted. Extends ADR 0102 (Claude Code and Codex changes of December 2026) and the pane recovery of `sessions.recovery`.

## Context
After an orderly reboot keelbox types a command into each tmux pane that ran Claude Code or Codex, to reopen its conversation: `claude --resume ID` or `claude --continue`, and `codex resume --last`. A pane that ran a subcommand that is not a conversation, such as `claude remote-control` or `codex exec`, is left as it was.

Codex 0.174.0 added `codex --cloud` and `codex resume --cloud`, which talk to a Cloud chat rather than a local one. keelbox did not know the flag, so it would reopen such a pane as `codex resume --last`, which opens the directory's latest local conversation: a different one. Codex 0.175.0 removed the `codex cloud` and `codex apply` subcommands, which were already in keelbox's list of panes it leaves alone.

Claude Code's changelogs of the same weeks name two subcommands that are not conversations, `claude respawn` (restarts background sessions) and `claude ultrareview` (a cloud review), which were missing from that list.

## Decision
- **A pane whose Codex runs with `--cloud`** (or `--cloud=VALUE`), with or without `resume`, is left as it was after a reboot.
- **`respawn` and `ultrareview` join the Claude Code subcommands** whose panes are left as they were.
- **`apply` and `cloud` stay in the Codex list** for boxes that still run an older Codex.

## Consequences
- A Cloud chat's pane comes back at a shell after a reboot, and the user reopens the chat with `codex resume --cloud`. keelbox does not try to reopen it, as it cannot tell which Cloud chat the pane had open.
- Covered by the watch tests: panes running `codex --env ID --cloud`, `codex resume --cloud=true`, `claude respawn --all` and `claude ultrareview 42` are not noted.
