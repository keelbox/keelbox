# 0104: Doctor warns when Codex's override file displaces the primer

Date: 2026-12-21. Status: accepted. Builds on the primer module, which links `~/.codex/AGENTS.md` to the primer, and on ADR 0015 (files a user can change are touched as that user).

## Context
keelbox links `~/.codex/AGENTS.md` to the primer, `/etc/keelbox/AGENTS.md`, and doctor warns when a file of the user's own is there instead. Codex's AGENTS.md guide, read 2026-12-21, says that in `~/.codex` Codex reads `AGENTS.override.md` if it exists, otherwise `AGENTS.md`, and uses only the first non-empty file at that level. The agent owns `~/.codex`, so a file there, written by the agent, the user or a tool, takes the primer away from Codex while doctor reports the link as fine.

## Decision
- **Doctor warns** (`primer`, `codex-override`) on a box with Codex when `~/.codex/AGENTS.override.md` exists and is not a link to the primer, holds more than white space, and does not hold the primer's first line (`# BOX: agent primer`). Line endings do not matter. When doctor cannot read it (a link, more than 1 MiB, unreadable), it warns that the file may replace the primer, giving the reason in its own words, not the link's target. The fix: move what it says into a project's `AGENTS.md`, then `rm ~/.codex/AGENTS.override.md` as the agent.
- **Doctor reads the file as data**, through the agent's file access with a size limit, and never follows a link in its place.
- **keelbox does not remove or rewrite the file.** It may be the user's, and keelbox treats it as it treats a user's own `~/.codex/AGENTS.md`: doctor warns and the user decides.

## Consequences
- An override that holds a copy of the primer is accepted even when the copy is older than the box's primer; doctor does not compare versions.
- `CODEX_HOME` set elsewhere would also bypass the link; keelbox does not check the agent's environment.
- Covered by a sim test: no file, a file without the primer, an empty file, one of white space only, a file with the primer in CRLF line endings, a link to the primer, a link elsewhere, and a box without Codex.
