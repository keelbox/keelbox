# Update keelbox and the agent CLIs

```sh
keelbox update acme    # keelbox on this computer, then the box, in one command
```

To preview changes first, update in steps.

```sh
keelbox self-update    # keelbox on this computer; lists the boxes still on an older one
keelbox plan acme      # what the new release would change on the box
keelbox apply acme     # move the box to it
```

Each keelbox carries a [release manifest](../reference/release.md#release-manifest) of the Docker, Node, pnpm and tmux plugin versions it was tested with. Apply makes the box match its config and that manifest, installs the new keelbox on the box, and keeps the old one for a rollback.

## Upgrading from 0.7.0

Two checks changed in 0.7.1 and 0.8.0.

- A [backup](backups.md#what-is-backed-up) is partial if it skips files the agent cannot read or another file system mounted in the agent's home. `keelbox backup acme` exits 1. The first failed or partial run raises `backup-failed`. Doctor fails when the last complete backup is older than `backup.stale_after` (48 hours by default). Old snapshots stay until a complete run. Run `keelbox backup acme --list`, fix permissions or exclusions, then run `keelbox apply acme` and `keelbox backup acme`.
- In `auto` and `manual`, apply stops if the agent can gain root through a sudo rule, a group such as `docker` or `lxd`, or the system Docker socket. Follow the printed commands as admin to remove access, then retry `keelbox apply acme`.

## Automatic updates

| What | How | To change it |
|---|---|---|
| Ubuntu security updates | unattended-upgrades, daily | `host.unattended_upgrades: false` |
| Tailscale, Docker Engine (in its series) and GitHub CLI | unattended-upgrades, daily: [what restarts](../reference/release.md#updates-between-applies) | `host.unattended_upgrades: false` |
| A reboot those updates need | the box, once idle: [reboots](#reboots) | `host.auto_reboot` |
| Agent CLIs | their vendors | [the agent CLIs](#the-agent-clis) |

Everything else changes only on apply.

## Reboots

`keelbox up` offers nightly, weekly or manual reboots with Everything. The basics default to manual reboots. Nightly and weekly reboots wait until the box has been [idle](../reference/config.md#auto_reboot) for 30 minutes. Programs in tmux stop. After an orderly reboot, keelbox tries to [reopen local chats](sessions.md#after-a-reboot). To reboot now, run `keelbox reboot acme`.

## The update check

The first eligible terminal command explains the check and skips it. Later commands check the [channel index](../reference/release.md#the-stable-channel) at most once a day.

```text
keelbox: keelbox v0.1.1 is out; this is v0.1.0. Update: keelbox self-update
```

Security notices appear after every command until you update. `keelbox status acme` also reports when this computer last applied an affected release.

The [check](../security-model.md#what-keelboxs-hosts-learn) takes at most a second and installs nothing. It skips boxes, CI, development builds, `ssh`, `attach` and `login`. Set `KEELBOX_NO_UPDATE_CHECK=1` or `DO_NOT_TRACK=1` to disable it.

## The downgrade guard

Apply stops before making changes if this computer carries an older release ID than the box. Run `keelbox self-update` or request a downgrade explicitly.

```sh
keelbox apply acme --allow-downgrade
```

## Rollback

```sh
keelbox rollback acme
```

The previous keelbox reapplies the config on the box. Agent CLIs, projects, containers, volumes and sign-ins stay as they are. Rollback keeps SSH keys as applies left them and lists any differences. `--remove-keys` uses the saved config's keys.

For 0.7.0 or 0.7.1, remove `antigravity` and `opencode` from `agents`. Use `agents: []` if none remain. Remove `runtime.dev_tools` if set. This enables development tools. After edits, run `keelbox apply acme`. If rollback lists [network limits](limit-what-a-box-can-reach.md), run `keelbox network acme --open`, then the listed `--remove` commands. Retry rollback.

To keep the next apply from upgrading again, install the older release here.

```sh
curl -fsSL https://get.keelbox.dev | sh -s -- --version vX.Y.Z
```

## The agent CLIs

In `keelbox ssh acme`, run `claude update`, `codex update`, `agy update` or `opencode upgrade`. Claude Code and Antigravity also update in the background. Codex offers updates at startup. Antigravity and OpenCode start with [checked releases](../reference/release.md). Keep OpenCode on version 2 for the permission plugin.

- To stop Claude Code updating, set `DISABLE_AUTOUPDATER` to `1` in the `env` of the agent's `~/.claude/settings.json`. `claude install VERSION` installs a given version.
- To stop Codex asking, set `check_for_update_on_startup = false` in the agent's `~/.codex/config.toml`.

Apply never changes a CLI's version. It reinstalls one that does not run, at the vendor's current release.
