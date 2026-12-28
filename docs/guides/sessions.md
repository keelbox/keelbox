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

After `Ctrl-b` the status line lists these keys, fewer when narrow. Tabs show the windows, named after the program or, at a prompt, the directory: a blue dot marks new output, a buff dot a bell. Clicking the box name is `Ctrl-b w`.

To have agents ring the bell: `"preferredNotifChannel": "terminal_bell"` in `~/.claude/settings.json`; `notifications = true` and `notification_method = "bel"` under `[tui]` in `~/.codex/config.toml`.

## The welcome

New sessions explain how to start an agent and reconnect. Restored sessions skip this welcome. Turn it off with `sessions.welcome: false` and `keelbox apply acme`.

The welcome and status line come from files the agent can change, so they are not a check of the box. `keelbox doctor acme` is.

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

1. Run `keelbox keys --mine` on the new computer. Copy the public line. Keep the private key there.
2. On the first computer, paste the line in quotes. Check the fingerprint before confirming.

   ```sh
   keelbox keys add acme 'ssh-ed25519 AAAA... me@laptop'
   keelbox keys acme
   ```

   This gives access to the agent and the admin with sudo. For the agent alone, add `--agent-only`.
3. Copy the updated `~/.config/keelbox/boxes/acme.yaml` to the same path on the new computer. If set, point `target.ssh.identity_file` at its private key.
4. Join the tailnet if public SSH has closed. Run `keelbox attach acme`. Check any host key prompt against `ssh-keygen -lf ~/.config/keelbox/known_hosts` on the first computer.

To withdraw access, run `keelbox keys remove acme me@laptop` from another computer. [Refresh stale copies](troubleshooting.md#apply-would-take-ssh-keys-off).
