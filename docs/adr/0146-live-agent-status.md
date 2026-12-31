# 0146. Live agent processes in status

Date: 2026-12-30. Status: accepted. Extends ADRs 0032 and 0043.

## Decision

Add `agents` to live status schema 1. Clients can ignore the extra field. Keep it out of the readable watch snapshot and the multi-box summary. The plain view prints one line per process.

Select Claude Code and Codex by process name under the agent account. Read the working directory and process details as that account. Return only the first directory below its projects directory. Match ancestors to tmux pane process IDs and return only numeric window IDs. Derive UTC start times from the boot time and kernel start ticks. Never request command lines, window titles or screen contents.

Link hook events to a CLI ancestor by program, process ID and start ticks. A project can have several live sessions and the kernel can reuse a process ID. Neither the project nor a session hash identifies one process. Session start and prompt submission add status evidence to the same bounded file when notification hooks are enabled. They never enter the notification queue.

Read complete lines as the agent without consuming the notification cursor. The latest matching event within an hour supplies the state and its time. Missing, old or ambiguous evidence gives `unknown` with a null time. An agent can write its own events. These states describe what the hooks last reported and confer no authority.

Compaction starts no session, so a `SessionStart` from it is ignored. Claude Code's idle reminder means the turn ended, so it reads as `finished`. No hook says that the owner answered a permission request. For Claude Code, `PostToolBatch` runs once every tool call of a batch has a result, so nothing it asked is still open. `keelbox event` writes a line for it only after a request, and never for a subagent's batch. Codex documents nothing equivalent: `PostToolUse` runs per tool, and one tool can finish while another still waits. `PreModelRequest` is described for logging only, with no word on open approvals. There `waiting` can last until the turn ends.

List at most 20 processes and start no new row after 10 seconds. Count the processes left out in `agents_not_shown`.
