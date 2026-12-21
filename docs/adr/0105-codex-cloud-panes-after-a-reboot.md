# 0105: Codex Cloud chats and Claude Code's non-conversation subcommands are not reopened after a reboot

Date: 2026-12-21. Status: accepted. Extends ADR 0102 (Claude Code and Codex changes of December 2026) and the pane recovery of `sessions.recovery`.

## Context
After an orderly reboot keelbox types a command into each tmux pane that ran Claude Code or Codex, to reopen its conversation: `claude --resume ID` or `claude --continue`, and `codex resume --last`. A pane that ran a subcommand that is not a conversation, such as `claude remote-control` or `codex exec`, is left as it was. keelbox tells the two apart by the first word after the CLI's name that is not a flag, matched against a list of subcommands per CLI.

Codex 0.174.0 added `codex --cloud` and `codex resume --cloud`, which talk to a Cloud chat rather than a local one. keelbox did not know the flag, so it would reopen such a pane as `codex resume --last`, which opens the directory's latest local conversation: a different one. Codex 0.175.0 removed the `codex cloud` and `codex apply` subcommands, which were already in keelbox's list.

Both lists had also fallen behind the CLIs. The `--help` of Claude Code 2.1.353 and Codex 0.179.0 lists subcommands keelbox did not know, among them `claude respawn`, `claude ultrareview`, `claude gateway`, `claude logs` and `claude stop`, and `codex queue`, `codex archive` and `codex exec-server`. `claude attach` opens a background session in the pane; the session keeps running without the pane, so typing `claude --continue` there would start a second conversation.

## Decision
- **A pane whose Codex runs with `--cloud`**, with or without `resume`, is left as it was after a reboot. The scan for the flag stops at `--`, after which every word is the prompt.
- **The subcommand lists follow each CLI's `--help`** for Claude Code 2.1.353 and Codex 0.179.0, aliases included, with `claude attach` counted as one: its pane is left as it was.
- **`apply` and `cloud` stay in the Codex list** for boxes that still run an older Codex.

## Consequences
- A Cloud chat's pane comes back at a shell after a reboot, and the user reopens the chat with `codex resume --cloud`. keelbox does not try to reopen it, as it cannot tell which Cloud chat the pane had open.
- The lists are as complete as the two CLIs' `--help` at those versions. A subcommand added later, or one the help hides, is reopened as a conversation until it is added.
- keelbox reads the command line from `ps`, where a prompt's words and the flags look alike. Before `--`, a prompt with the word `--cloud` in it leaves the pane alone: the check errs towards leaving a pane as it was. A flag keelbox does not know that takes a value, placed before a subcommand, makes the value look like the first word and hides the subcommand; keelbox then types its resume command into that pane. The pane is shown and nothing in it is lost, but the command it gets is the wrong one.
- Covered by the watch tests: panes running `codex --cloud`, `codex --env ID --cloud`, `codex resume --cloud ID`, `claude respawn --all`, `claude ultrareview 42`, `claude gateway --config x` and `claude attach ID` are not noted, and one running `codex -- PROMPT` with `--cloud` in the prompt is.
