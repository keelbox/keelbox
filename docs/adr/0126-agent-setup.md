# 0126. Keep each agent CLI's setup independent

Accepted on 2026-12-30. Amends [ADR 0125](0125-antigravity-and-opencode.md) and [ADR 0017](0017-account-scoped-failures.md).

## Setup and repair

Several CLIs share one account. A conflict in one CLI's settings used to skip all their installers. A step can now name its CLI alongside its account. After a settings failure, apply skips that CLI's later steps as the agent, including its installer, and records a partial run. Root still applies the managed policy even if the agent breaks its home. If keelbox cannot build the shared policy, it stops before writing any of it. Earlier failures affecting the whole account still take precedence.

Antigravity's [global hooks](https://antigravity.google/docs/hooks/) are a map that the user also edits with `/hooks`. The named `Managed by keelbox` entry takes the place of a marked block in JSON. Apply compares its value, keeps other entries and removes the file only when removing the last entry. A malformed file stays untouched. Apply also keeps a personal Codex primer link, as doctor advises.

OpenCode prints `opencode v2.7.0`. Check the version after the command name against the supported range. A working version outside the range still needs the owner's intervention. If either installed binary fails to run, verify and extract the pinned archive as the agent before moving the old file aside. Both moves refuse to overwrite a file. Default backups omit both binary directories, including failed copies, because apply can reinstall the tools.

## Sign-in and alerts

[OpenCode's provider list](https://opencode.ai/docs/cli/providers/) can succeed without a connection. Scripts continue with instructions to check or sign in. Recording a previous login would tell us nothing about a later logout.

Every [server plugin instance](https://opencode.ai/docs/build/plugins/server/) sees the event stream. Match the session directory to the instance and check [the parent ID](https://github.com/anomalyco/opencode/blob/v2.7.0/packages/schema/src/session.ts) before reporting an outcome. Forward permission questions from children too. Antigravity's root conversation ID distinguishes a child stop. Neither CLI sends conversation text to keelbox.

## Reboots

A pane can outlive a permission change. Recognise all three exact launcher settings and resume with the current launcher. Keep unfamiliar settings out of the replay. For idle checks count recent writes under Antigravity's transcript directory and to OpenCode's default database or write-ahead log. This uses file times only. Background writes can delay a reboot and custom locations can hide activity.

## VM idle shutdown

The [VM idle check](../../internal/watch/idle.go) also counts running processes. An agent's `opencode serve` keeps the VM awake even without database writes. Run `opencode service stop` as the agent on the box to stop it.
