# Remove a box

```sh
keelbox uninstall nas   # take keelbox off a machine you keep
keelbox destroy acme    # delete a cloud server or local VM and its disk
keelbox forget acme     # stop managing a machine from this computer
```

## Uninstall on a machine you keep

Back up work, databases and credentials first.

```sh
keelbox uninstall nas --dry-run
keelbox uninstall nas
```

Keep another sudo session open. keelbox tests a fresh SSH login before and after SSH changes. Locally, check `sudo -i` on another console.

For a key-only VPS, use a computer with the admin key. Run `keelbox init nas.yaml --box nas --provider ssh`. Set `target.ssh.host` to the address, and `target.ssh.user` and `users.admin.name` to the sudo login. Run `keelbox ssh nas.yaml --admin` and compare the host key fingerprint. Then run `keelbox uninstall nas.yaml`.

- Accounts, homes, credentials, packages, Docker, Tailscale and edits stay. Edited units stop. Locked image accounts stay locked. The plan gives the unlock command.
- Scheduled backups, alerts, Remote Control and keelbox's vendor updates stop.
- The agent loses managed keys, shell settings and tmux startup. As admin, run `sudo -iu agent`. The plan gives replacement shell settings.
- UFW rules stay. Removing the SSH restriction can reopen public access. The plan explains how to keep it closed. Test another route before disconnecting Tailscale.
- Stop untrusted workloads. Close unwanted published ports first. Uninstall lifts outbound limits including `internet-only` for forwarded traffic and removes the guard without restarting Docker. Missing `iptables` or `ip6tables` can leave rules until reboot.

To remove managed admin keys and sudo access, connect through another sudo account with `--ssh-user sam`.

```sh
keelbox uninstall nas --remove-agent   # Keep the home.
keelbox uninstall nas --remove-home    # Delete the account and home, including projects and rootless Docker data.
```

Both end agent sessions and require typing the account name, even with `--yes`. A future account could inherit the retained home's user ID.

For older files the plan may suggest `keelbox apply nas` first. Save your edits before updating. If units, hooks or the binary remain, your config stays. Review them, delete unneeded ones and repeat uninstall. Otherwise keelbox archives registered configs as `.yaml.uninstalled`, removes notes, aliases and unshared pins, and records SSH removal locally. [Review what remains](#keep-the-machine-undo-keelbox).

## Delete a cloud server or local VM

`destroy` permanently deletes the machine and disk without a backup. To keep the disk, [park the box](resize-park-resume.md#park). It checks for work first.

Copy work off first, including overlooked files. Keep secrets out of Git.

```text
~/projects on acme may hold work that exists nowhere else:
  shop   not a git repository
  api    3 uncommitted changes, 2 commits not pushed
  notes  no remote
? Delete this work with the server? [y/N]
```

Destroy checks 50 entries under `~/projects`, including hidden entries, loose files and nested projects’ parents. It flags Git changes, stashes, ignored files such as `.env`, missing remotes, unpushed commits and unchecked worktrees. It skips ignored build directories and prunable worktrees. Remote refs can be stale or local. Check symlinks, volumes and databases separately.

A missing directory counts as empty. Work or an incomplete, failed or old scan asks first (default No) and stops unattended deletion. `--yes` skips typing the name. `--discard-work` skips checking.

Start a [local VM](mac-vm.md) with `keelbox start acme` for the same check.

| Cloud | What destroy deletes |
|---|---|
| Hetzner | the server and the firewall `keelbox-acme` |
| AWS | the Lightsail instance, the static IP `keelbox-acme` and every snapshot keelbox made of the box |
| DigitalOcean | the Droplet, the firewall `keelbox-acme` and the tags keelbox made |
| Google Cloud | the VM and its disk, the firewall rules `keelbox-acme-allow` and `keelbox-acme-deny`, and the address `keelbox-acme` |

`destroy` requires matching resource labels, tags or descriptions. It asks before deleting a parked snapshot and stops if a Lightsail snapshot is pending.

The config stays. `keelbox ls` shows `server destroyed` or `VM destroyed`. `keelbox up acme` creates an empty replacement.

## Forget a box

`keelbox forget acme` removes local records and pins after confirmation (`--yes` skips it). Services keep running. Local VMs retain their disk and config. Follow the printed reconnection command.

Destroy cloud servers first or delete them through the provider afterwards.

After forgetting your last box, remove the `keelbox ssh-config` Include line from `~/.ssh/config` and delete `~/.config/keelbox/ssh_config`.

## What stays elsewhere

`destroy` asks reachable boxes to leave Tailscale. `uninstall` does not. Check all access afterwards, including sign-ins keelbox never saw.

- The machine in the Tailscale admin console, and any auth key made for it.
- The agent's sign-ins: revoke its GitHub token and access in each agent's provider account.
- Deploy keys and API tokens you gave the agent.
- The Hetzner token. `keelbox forget-token` removes keelbox's copy. Delete the token itself in the Hetzner Console.
- `hetzner.token` and `tailscale.authkey` in `~/.config/keelbox`, if you made them.
- The keelbox binary and completions: [install keelbox](installing.md) lists them.

## Keep the machine, undo keelbox

Review [box files](../reference/box-files.md). Keep another sudo login open. Substitute your accounts and agent UID.

### Stop services first

Wait for any `keelbox-apply-<id>.service` to finish. Disable timers and paths with `sudo systemctl disable --now UNIT`. Stop services before removing units. Replace network rules or stop agent access first.

```text
/etc/systemd/system/keelbox-watch.timer          /etc/systemd/system/keelbox-watch.service
/etc/systemd/system/keelbox-backup.timer         /etc/systemd/system/keelbox-backup.service
/etc/systemd/system/keelbox-doctor.timer         /etc/systemd/system/keelbox-doctor.service
/etc/systemd/system/keelbox-events.path          /etc/systemd/system/keelbox-events.service
/etc/systemd/system/keelbox-install.path         /etc/systemd/system/keelbox-install.service
/etc/systemd/system/keelbox-previews.path        /etc/systemd/system/keelbox-previews.timer
/etc/systemd/system/keelbox-previews.service     /etc/systemd/system/keelbox-preview-caddy.service
/etc/systemd/system/keelbox-boot.service         /etc/systemd/system/keelbox-conversations.service
/etc/systemd/system/keelbox-agent-net.service    /etc/keelbox/agent-net.nft
```

Close unwanted published ports. Disable both guard units. For a 0.7.0 guard use `keelbox uninstall nas` from 0.8.0. From 0.7.1, clear both families, cache and markers with `sudo /usr/local/lib/keelbox/docker-user-guard.sh remove` before deleting the script.

```text
/etc/systemd/system/keelbox-docker-guard.service
/etc/systemd/system/keelbox-docker-guard-early.service
/usr/local/lib/keelbox/docker-user-guard.sh
/var/lib/keelbox/docker-bridges
/run/keelbox-iptables-docker-user                /run/keelbox-ip6tables-docker-user
```

As agent, disable unwanted services with `systemctl --user disable --now UNIT`. Stopping them can end sessions and containers. As admin, run `sudo loginctl disable-linger agent` if appropriate.

```text
~/.config/systemd/user/keelbox-tmux.service
~/.config/systemd/user/keelbox-claude-remote-control.service
~/.config/systemd/user/docker.service
/var/lib/systemd/linger/agent
```

### Restore access and system settings

Only [restore an image account](adopting-a-box.md#the-images-default-account) if it exists and keelbox locked it. Check `/etc/sudoers.d/90-cloud-init-users` and the logbook.

Remove only keelbox's key blocks from `~/.ssh/authorized_keys` on both accounts. Review UFW, nftables, Docker, sudo and SSH. Run `sudo visudo -c` and `sudo sshd -t` before reloading SSH. Test another login.

```text
/etc/ssh/sshd_config.d/01-keelbox.conf
/etc/systemd/system/sshd-unix-local.socket.d/90-keelbox.conf
/etc/ssh/sshd_config.d/02-keelbox-tailnet-only.conf
/etc/ssh/sshd_config.d/50-keelbox-vm.conf
/etc/sudoers.d/90-keelbox-admin   /etc/sudoers.d/91-keelbox-agent
/etc/sudoers.d/90-keelbox-bootstrap
/etc/cloud/cloud.cfg.d/99-keelbox.cfg
```

Remove unwanted drop-ins and restore sleep settings and masks. Rebind the local SSH socket if present.

```sh
sudo systemctl daemon-reload
if systemctl is-active --quiet sshd-unix-local.socket; then
    sudo systemctl try-restart sshd-unix-local.socket
fi
```

```text
/etc/systemd/system/user-UID.slice.d/50-keelbox-limits.conf
/etc/systemd/system/user@UID.service.d/50-keelbox-limits.conf
/etc/keelbox/agent-user/systemd/user/{app,background,user}.slice.d/50-keelbox-limits.conf
/etc/systemd/system/user.slice.d/50-keelbox-limits.conf
/etc/systemd/user.conf.d/50-keelbox-oom.conf
/etc/systemd/user/keelbox-tmux.service.d/50-keelbox-oom.conf
/etc/systemd/user/keelbox-claude-remote-control.service.d/50-keelbox-oom.conf
/etc/systemd/system/user@.service.d/50-keelbox-conversations.conf
/etc/systemd/logind.conf.d/60-keelbox.conf
```

Review inotify limits, AppArmor and terminal support. Restore shared files from your records, including hostname, locale, timezone, access lists and ID ranges. Disable any added swap before removing it. Reboot to clear runtime settings.

```text
/etc/sysctl.d/60-keelbox.conf   /etc/apparmor.d/keelbox-bwrap
/etc/terminfo/x/xterm-ghostty   /etc/cron.deny   /etc/at.deny
/etc/hostname   /etc/hosts   /etc/default/locale
/etc/subuid   /etc/subgid   /swapfile   /etc/fstab
```

### Review software and user files

Keep packages and repositories you use. Check unattended upgrades and Docker's settings before removing their overrides. Remove only keelbox's policy files.

```text
/etc/apt/apt.conf.d/21keelbox-auto-upgrades   /etc/needrestart/conf.d/keelbox.conf
/etc/apt/apt.conf.d/52keelbox-unattended-upgrades
/etc/apt/preferences.d/keelbox-docker   /etc/docker/daemon.json
/usr/share/keyrings/tailscale-archive-keyring.gpg   /etc/apt/sources.list.d/tailscale.list
/etc/apt/keyrings/docker.asc   /etc/apt/sources.list.d/docker.sources
/etc/apt/keyrings/githubcli-archive-keyring.gpg   /etc/apt/sources.list.d/github-cli.list
/usr/local/bin/mise   /usr/local/bin/restic   /usr/local/bin/caddy
/etc/claude-code/managed-settings.d/50-keelbox.json
/etc/claude-code/managed-settings.d/51-keelbox-hooks.json
/etc/codex/requirements.toml
```

As the agent, remove the `path` and `sessions` blocks, tmux source line, primer import, link or primer block. Keep personal `settings` blocks. Review `*.keelbox-*.bak` backups beside replaced files. Remove only the `Managed by keelbox` entry in `~/.gemini/config/hooks.json`. Review tools, copied skills, projects and restores before retiring accounts, including `keelbox-preview`.

```text
~/.bashrc   ~/.config/environment.d/99-keelbox.conf   ~/.gitconfig
~/.config/docker/daemon.json   ~/.config/mise/conf.d/keelbox.toml
~/.tmux.conf   ~/.config/tmux/keelbox.conf   ~/.config/tmux/keelbox-restore
~/.tmux/plugins/tmux-resurrect   ~/.local/share/tmux/resurrect/keelbox-kept-*
~/.claude/CLAUDE.md   ~/.codex/AGENTS.md
~/.gemini/AGENTS.md   ~/.config/opencode/AGENTS.md
~/.gemini/config/hooks.json   ~/.config/opencode/plugins/keelbox.js
~/.local/bin/agy   ~/.local/share/keelbox/antigravity/agy   ~/.local/bin/opencode   ~/.opencode/bin/opencode
~/.local/state/keelbox/events.jsonl   ~/.local/state/keelbox/install-request.json
~/.config/keelbox/previews.json   ~/projects   ~/keelbox-restore/
```

Check copied CLI settings.

```text
~/.claude/skills/   ~/.agents/skills/   ~/.codex/skills/
~/.claude/settings.json   ~/.claude.json   ~/.codex/config.toml
~/.claude/commands/   ~/.claude/agents/
~/.codex/prompts/   ~/.codex/agents/
~/.local/bin/claude   ~/.local/bin/codex   ~/.local/share/claude
```

### Remove remaining state last

Check backups before deleting secrets and state.

```text
/usr/local/bin/keelbox   /var/lib/keelbox/keelbox.previous   /var/lib/keelbox/originals/<hash>.json
/etc/keelbox/keelbox.yaml   /etc/keelbox/AGENTS.md   /etc/keelbox/outside-addresses
/etc/keelbox/ssh-keys.yaml   /etc/keelbox/removed-ssh-keys.yaml
/etc/keelbox/backup/   /etc/keelbox/notify/
/etc/keelbox/admin.account   /etc/keelbox/agent.account   /var/lib/keelbox/before.json
/var/lib/keelbox/logbook.jsonl   /var/lib/keelbox/status.json   /var/lib/keelbox/public-ssh.json
/var/lib/keelbox/backup/status.json   /var/cache/keelbox/restic/   /var/lib/keelbox/restore/
/var/lib/keelbox-preview/   /var/lib/keelbox/previews/tls/
/var/lib/keelbox/previews/caddy.json   /var/lib/keelbox/previews/status.json
/var/lib/keelbox/runs/   /var/lib/keelbox/reports/<id>.json   /var/lib/keelbox/doctor/last.json
/var/lib/keelbox/watch/vm-idle   /var/lib/keelbox/watch/state.json   /var/lib/keelbox/watch/resume.json
/var/lib/keelbox/power/state.json   /var/lib/keelbox/power/clean-shutdown
```

Review notification and package records too.

```text
/var/lib/keelbox/notify/queue/   /var/lib/keelbox/notify/cursor.json
/var/lib/keelbox/notify/ratelimit.json   /var/lib/keelbox/notify/last.json
/var/lib/keelbox/notify/events-run   /var/lib/keelbox/installs/mode.json
/var/lib/keelbox/installs/requests.json   /var/lib/keelbox/installs/installed.json
/var/lib/keelbox/installs/told.json   /var/lib/keelbox/installs/run
/var/lib/keelbox/installs/apt-update
```

Reboot clears `/run`. Identify temporary files individually before removing any.

```text
/run/keelbox/   /run/keelbox-start.lock   /run/keelbox.lock   /run/keelbox-daytwo.lock
/run/keelbox-installs.lock   /run/keelbox-logbook.lock   /run/keelbox-backup.lock
/run/keelbox-vm   /run/keelbox-tmux-saved
/run/user/UID/systemd/user.control/{app,background,user}.slice.d/50-MemoryHigh.conf
/tmp/tmp.XXXXXXXXXX/   /var/lib/keelbox/install.XXXXXXXX/
/var/lib/keelbox/stage/keelbox   /var/lib/keelbox/stage/keys.XXXXXXXX   /var/lib/keelbox/stage/bring.XXXXXXXX
/var/lib/keelbox/stage/rollback.yaml   /var/lib/keelbox/stage/uninstall.XXXXXXXX
/usr/local/bin/.mise.new-*   /usr/local/bin/.restic.new-*   /usr/local/bin/.caddy.new-*
```
