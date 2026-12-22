# 0111: Each tmux server restores its own sessions

Date: 2026-12-22. Status: accepted. Amends ADR 0039, 0075 and 0096.

## Context
The boot unit can stay active after its server dies. Someone attaching can start the next server before the watchdog runs. They can also create a session while the first client's config is loading. A session count tells us neither when the config has finished nor whether to restore. Skipping the restore lets the next save replace a layout with an empty `main`.

We tried `run-shell -b -C` with an attached client. On both tmux 3.4 and 3.6 its command ran before the setting after a slow line in `~/.tmux.conf`.

## Decision
With recovery enabled, the managed config holds saves and conversation replay and installs a one-off `session-created` hook. On tmux 3.4 and 3.6 the server queues that notification behind the whole config, even when a second client creates the session before our `source-file`. The hook removes itself before starting the helper in the background. Apply marks a live server as decided before reloading, preserving a hold already in force. The unit only starts tmux and handles its stop.

Every start uses the same helper, including with `start_on_boot: false`. The watch run saves even detached sessions. We no longer load Continuum, whose restore depends on startup time and other servers. Its manifest pin remains. We call the pinned Resurrect scripts directly so its key options cannot install a second set of bindings.

The helper sets `TMUX` to the server's socket and supplies a control client for window selection. It allows 15 seconds for Resurrect and checks every saved pane address and grouped session, since the script can succeed after a split fails. Sessions created during the restore skip the welcome.

## Consequences
Only an explicit zero in `@keelbox-ready` holds saves, including at shutdown. On failure, timeout or an unreadable layout, the helper keeps a copy beside `last` before releasing the hold. If the helper dies, the first watch run that finds the hold on a server over two minutes old does the same and saves straight away.

The first failure wins. Resurrect's clean-up ignores `keelbox-kept`. Later starts still read `last`. Only a successful retry from the copy or an explicit drop removes it. A later failure may concern a different layout, but replacing the copy could lose the only record of a missing pane. Doctor and tmux on attach explain both choices.

`Ctrl-b Ctrl-r` tries the copy if present, otherwise `last`. The pinned script has no file argument, so the helper overrides its file lookup in the retry process alone. A retry leaves saves running and never repoints `last`.
