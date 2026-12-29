# Attach, leave and come back

```sh
keelbox attach acme                     # open session main, creating it if missing
keelbox attach acme --session review    # open or create another session
keelbox sessions acme                   # list the sessions
keelbox ssh acme                        # a shell as the agent, outside tmux
```

In tmux you work as the agent, normally without sudo. Run `claude` or `codex`.

## Leave

Press `Ctrl-b`, release it, then press `d`. Sessions survive disconnects. After a drop, `keelbox attach` reconnects.

`exit` or `Ctrl-d` ends the shell, and the session with it if that was its last window.

Run `keelbox attach acme` to return, even [from a second computer](#from-a-second-computer).

| Keys | What they do |
|---|---|
| `Ctrl-b c` | A new window |
| `Ctrl-b "` / `Ctrl-b %` | Split below / beside |
| `Ctrl-b w` | Every session and window, to pick one |
| `Ctrl-b g` | The box's status, until any key |
| `Ctrl-b [` | Scroll; `q` goes back |
| `Ctrl-b r` | Reload `~/.tmux.conf` |

After `Ctrl-b` the status line lists shortcuts. Window tabs show the program or directory. A blue dot marks new output, a buff dot a bell. Click the box name for `Ctrl-b w`.

To have agents ring the bell: `"preferredNotifChannel": "terminal_bell"` in `~/.claude/settings.json`; `notifications = true` and `notification_method = "bel"` under `[tui]` in `~/.codex/config.toml`.

## The welcome

New sessions explain how to start an agent and reconnect. Restored sessions skip this welcome. Turn it off with `sessions.welcome: false` and `keelbox apply acme`.

The agent can change the welcome and status line. Check the box with `keelbox doctor acme`.

## From a phone

1. Put the phone on the box's tailnet, the private Tailscale network between your devices.
2. Generate a key in the SSH app. Save the public line as `phone.pub` on your computer and run `keelbox keys add acme phone.pub --agent-only`.
3. Connect to `agent@acme` and run `tmux new -A -s main`.

To start Claude Code sessions without SSH, use [the Claude app](remote-control.md).

## After a reboot

Only the default tmux server [saves sessions](../reference/config.md#sessions) every 15 minutes. It restores windows, panes and directories at startup, trying an older save if the latest is empty or unreadable. The watchdog checks for a stopped server every two minutes.

After an [orderly reboot](../reference/config.md#auto_reboot), Claude Code and Codex can reopen conversations for 20 minutes after startup. After that or a crash, run `claude --continue` or `codex resume`.

If a restore fails or exceeds 15 seconds, keelbox keeps a copy before saving again. The five newest copies stay beside Resurrect's `last`. Press `Ctrl-b Ctrl-r` to retry the newest or run `~/.config/tmux/keelbox-restore drop` as the agent to discard all copies. A retry leaves busy panes alone and restores other sessions. A copy kept for a busy pane stays until a retry succeeds or you discard it. If saves pause, run `keelbox doctor acme`.

## Your own tmux settings

Put settings after `source-file` in `~/.tmux.conf`. The options `@resurrect-save` and `@resurrect-restore` have no effect. Add hooks with `set-hook -ga`. Using `set-hook -g` to replace `session-created` removes the welcome and delays recovery until a watch run after two minutes or `Ctrl-b Ctrl-r`. Replacing `client-attached` removes the notice. Use `set-hook -gu 'window-layout-changed[71]'` to stop pane titles.

## From a second computer

Use the same Tailscale account.

1. Run `keelbox invite` (all boxes) or `keelbox invite acme`.
2. Run the displayed `keelbox join` command on the new computer.
3. Check the device and boxes. Match SSH fingerprints before granting admin (sudo) and agent access.
4. Review extra keys before saving them locally and sharing them.
5. Review addresses, keys and permissions within 15 minutes. Accept, then run `keelbox attach acme`.

If [join fails](troubleshooting.md#join-finds-no-invitation), decline any key request.

### By hand

Copy `keelbox keys --mine` output from the new computer. Check the fingerprint. For agent access alone add `--agent-only`.

```sh
keelbox keys add acme 'ssh-ed25519 AAAA... me@laptop'
keelbox export acme
```

Send `acme.keelbox` directly. Run `keelbox import acme.keelbox`. Check addresses and fingerprints. VMs and local boxes need tailnet addresses. Set `target.ssh.identity_file` for a non-default key.

Revoke from another computer with `keelbox keys remove acme me@laptop`. [Refresh stale copies](troubleshooting.md#apply-would-take-ssh-keys-off).
