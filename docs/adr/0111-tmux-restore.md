# 0111: The default tmux server restores its own sessions

Date: 2026-12-22. Status: accepted. Amends ADR 0039, 0075 and 0096.

## Context
The boot unit can stay active after its server dies. Someone attaching can start the next server before the watchdog runs. They can also create a session while the first client's config is loading. A session count tells us neither when the config has finished nor whether to restore. Skipping the restore lets the next save replace a layout with an empty `main`.

We tried `run-shell -b -C` with an attached client. On both tmux 3.4 and 3.6 its command ran before the setting after a slow line in `~/.tmux.conf`. Other sockets read that file too. Resurrect can replace their only pane, killing a command another program started there.

## Decision
Only the default socket gets recovery hooks, keys and a hold. The config compares `socket_path` with `/tmp/tmux-UID/default`, even when `TMUX_TMPDIR` is set. The helper checks again before locking or reading layouts. It supplies Resurrect with `TMUX` and a control client for window selection. We call the pinned scripts directly. Continuum depends on startup timing and other servers, so only its manifest pin remains.

The config sets `@keelbox-decided` and holds saves and conversation replay with `@keelbox-ready 0`. On both versions tmux queues `session-created` behind the whole config, even when a second client creates the session before our `source-file`. The hook removes itself and starts the helper in the background. This also works with `start_on_boot: false`. Apply marks a live server before writing the config, preserving any hold. It checks the mark independently of the file and rolls back a changed file if reload fails.

The helper serialises restores, saves and expiry. A new start waits up to 18 seconds for an old restore. Expiry leaves a busy lock for the next watch run. Resurrect gets 15 seconds. We check every saved pane address and grouped session because the script can succeed after a split fails. Restored sessions skip the welcome. A control client cannot trigger the welcome hook to restart a shell. If `last` is missing, empty or unreadable, we look for the newest readable, non-empty timestamped save. Resurrect has no file argument, so we override its lookup in the restore process alone.

Resurrect can replace a lone pane or delete session `0`. We disable the session deletion and guard replacement. We require both patch points to match exactly once before running the script. After the pre-restore hook and again after splitting, we check the original server, pane and process. A foreground shell can have stopped or background jobs, so we also check its terminal session and children. At startup we allow about five seconds for the shell's profile to finish. After splitting we allow another second for the shell to settle. If it stays busy, we remove only the empty split. tmux checks the foreground command again when it queues the removal. A background job can still start between the last process check and removal.

At startup a pane that tmux opened with its default shell or command counts towards verification even if we leave it alone. Its directory may differ from the saved one. Other skipped panes block verification, including on later retries.

## Consequences
After two minutes the watch run can start a missed restore, creating `main` if the server has no sessions. If the helper died after marking its attempt, we keep the layout instead of starting twice. If neither option was set, the first save protects the layout and doctor warns if the installed config should have set the mark. The unit's stop, the watch run, shutdown and the save key use the same helper.

On failure the helper checks that the same server is still running. It keeps a copy beside `last` before releasing the hold. If copying fails, doctor reports the problem and each watch run retries. We keep the five newest failed layouts by save name, outside Resurrect's clean-up. The sixth displaces the oldest. A retry with `Ctrl-b Ctrl-r` takes the newest copy and removes it only after verification. With no copies it tries the current save. Later starts still use `last`. The notice and doctor count remaining copies. The agent can discard them all with `~/.config/tmux/keelbox-restore drop`.
