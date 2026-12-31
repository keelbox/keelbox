# Check the box and fix problems

```sh
keelbox status acme    # a short summary
keelbox doctor acme    # every check; exit 1 on any failure
keelbox ls             # every box this computer manages
```

None of these changes the box. `keelbox status --all` asks every box at once. After you fix a cause, run `keelbox apply acme`: it changes only what still differs from the config.

## Reading doctor

```text
sign-in
  ✓  tailscale                signed in
  !  gh                       not signed in: keelbox login acme gh
```

`✓` passed, `!` is a warning, `✗` a failure (`ok`, `warn`, `FAIL` without a terminal). Warnings and failures give the cause and the next command. If the box differs from the config, run `keelbox apply acme`. Failures and their commands appear again at the end. Use `keelbox doctor acme --verbose` for full details.

Doctor also runs hourly by default. If its report predates the last apply, `keelbox status` says so. Run `keelbox doctor acme` to check the fix now.

After a long stop, `watch/last-run` can warn for two minutes until keelbox checks the box and updates the status snapshot. If the heartbeat is still over ten minutes old after that, the check fails. Run `sudo journalctl -u keelbox-watch.service` as the admin. After a computer's sleep the check can fail until the next automatic check, within about two minutes. Scheduled doctor has its own timer. It allows up to 12 minutes after boot before warning about a result over 25 hours old.

The box records every apply in its logbook. To read the last five, as the admin:

```sh
keelbox ssh acme --admin
sudo tail -n 5 /var/lib/keelbox/logbook.jsonl | jq .
```

`result` is `ok`, `partial`, `failed` or `interrupted`. The fields are in [files on the box](../reference/box-files.md).

## Connecting

### Join finds no invitation

If the first computer asks to add a key, decline. Someone else may have used the code. Check `tailscale status` on both computers. Use the same account, untagged devices and IPv4. Allow TCP port 42763 between them. An invitation ends after one use, three failed attempts or 15 minutes. Run `keelbox invite acme` again and use the new code, or [transfer by hand](sessions.md#by-hand).

### Unknown field keep_on_box

An older keelbox is reading a box that `join` or `import` added. Run `keelbox self-update`. If that finds nothing newer, use the copy of keelbox that added the box.

### No import confirmed

The joining key may already grant admin access. Check `keelbox keys acme`. To revoke it, run the printed `keelbox keys remove` command.

If you decline, time out or interrupt the extra key question, invite saves only the joining key locally and sends no file for that box. It asks again on retry.

Each computer has 15 minutes for initial review. Invite allows five minutes per box and 30 minutes for all grants. Review files already sent. Repeat `keelbox invite` for the remaining boxes, then `keelbox join` with the new code. For a parked box run `keelbox resume acme` first.

### Join cannot match the SSH host keys

Two boxes may share a name. Check the fingerprints against the box's console. If you want to replace the existing registration, save any local edits first. On the new computer, `keelbox forget acme` removes that computer's registration of the existing box. Run `keelbox invite acme` on the first computer, then `keelbox join` on the new one.

### UFW cannot confirm SSH access

If keelbox names your client, check the address before running the printed `sudo ufw prepend allow` command.

For an unknown client, run `keelbox apply acme` from another computer that has the box's config. [A new one](adopting-a-box.md) runs `keelbox up` first. This covers desktop and web terminals, `ssh localhost` (loopback), `su -`, malformed `SSH_CONNECTION`, systemd, cron and cloud-init. Alternatively, use a text console (`Ctrl+Alt+F3`) or retry without sudo in a fresh OpenSSH shell outside tmux, screen, mosh, zellij and your editor.

For Ansible over SSH, omit `become` or use `sudo --preserve-env=SSH_CONNECTION`. An open rule for each SSH port clears this check. Allowing one address does not. If you manage UFW yourself, set `host.firewall.enabled: false`.

### Public SSH stays open

Apply says `public SSH stays open` or `SSH is open again`, or doctor reports a `public-ssh` warning. In `auto`, keelbox closes SSH from the internet only after an admin apply over the tailnet. If the box is not on the tailnet:

```sh
keelbox login acme tailscale
keelbox apply acme
```

If this computer is not on the tailnet, join it and apply again. See [closing public SSH](public-ssh.md).

### Locked out after public SSH closed

SSH at the public address is refused and the tailnet does not reach the box. Follow [getting back in](public-ssh.md#getting-back-in).

### The host key changed

`Host key verification failed`, or ssh warns that the host identification has changed, usually because the server was rebuilt at the same address. Check the new key in the provider's console, then:

```sh
ssh-keygen -R 203.0.113.10 -f ~/.config/keelbox/known_hosts
```

`does not offer the host key ... that target.ssh.host_key pins` means the server's key differs from the one in the box's config. If the server was reinstalled, compare its new key, then set `host_key` under `target.ssh` in the file the message names.

### Permission denied (publickey)

Before the first apply, connect as the image's account:

```sh
keelbox apply acme --ssh-user ubuntu    # or root
```

After it, keelbox connects as the admin with the keys under `users.admin`. If your private key is not the default one, set `target.ssh.identity_file`.

### sudo: a password is required

The account keelbox connects as needs a password for sudo. Run `keelbox up acme` in a terminal so sudo can ask you, or connect as root:

```sh
keelbox apply acme --ssh-user root
```

### The box binary cannot be downloaded

`fetch keelbox ... for linux/amd64`. This computer downloads the box's keelbox once per version from `get.keelbox.dev` and `github.com`. Check that both are reachable from here.

## Applying

### The machine is in use

`acme is in use, and this first apply would cut off or replace what it runs. Nothing has changed.` The message says how to keep each item. To accept every change instead:

```sh
keelbox apply acme --adopt
```

See [a machine already in use](machine-in-use.md) for what that accepts.

### An LXC container

`acme is an LXC container, and nothing has changed`. Docker and the agents' sandboxes need nesting on, and Tailscale needs `/dev/net/tun`. Only the container's host can change either, so the message prints the commands for it. Run them there, then `keelbox apply acme`.

On LXD or Incus the commands carry the container's name, or `NAME` when keelbox cannot read it; add `--project` or a `remote:` prefix as you would for that container. `Device already exists` means a `tun` device is there but does not work: `lxc config device remove NAME tun`, then add it again.

### A swap file in a container

A container uses its host's swap. An apply by an older keelbox may have left an unused `/swapfile` in it. To remove it, run `swapoff /swapfile; rm /swapfile` as root in the container. `swapoff` fails if the file was never on, which does no harm.

### A Proxmox container

`CTID` is the container's number. `pct set` replaces the whole features list and the whole `devN` entry, so read them first:

```sh
pct config CTID | grep -E '^(features|dev[0-9])'
pct set CTID --features nesting=1,keyctl=1   # keep the features listed above, comma-separated
pct set CTID --dev1 /dev/net/tun             # a devN not listed above
pct reboot CTID
```

In the web interface: Options, Features for nesting; Resources, Add, Device Passthrough for the device, from Proxmox 8.2. `--devN` needs Proxmox 8.1 or later. On older releases, add these lines to `/etc/pve/lxc/CTID.conf`, then reboot the container:

```text
lxc.cgroup2.devices.allow: c 10:200 rwm
lxc.mount.entry: /dev/net/tun dev/net/tun none bind,create=file
```

### The box cannot reach GitHub

Before the first successful setup, apply uses curl if available to check access to github.com. A failed connection stops setup before changes. Give the server IPv4 internet access or route it through NAT64 with DNS64. Check the clock, DNS and access to port 443.

A company proxy can block GitHub or package sources. The apply service needs direct access or a transparent proxy. It does not inherit your shell's `https_proxy`. Ask the network administrator to allow the source named in the error, then try again.

```sh
keelbox apply acme
```

### Import reports a host key conflict

This can also happen after a server changes address. A pinned tailnet route still works. Check the address and compare both sets of fingerprints with the box's console. Only if the local pin is stale, remove it with the command in the error. Use the exact name shown, including brackets and port where present.

```sh
ssh-keygen -R '[203.0.113.9]:2222' -f ~/.config/keelbox/known_hosts
```

Retry `keelbox import acme.keelbox` or, for an existing box, `keelbox doctor acme`.

### A backup or notification destination changed

Apply, notification tests, backup and restore check `on-box` settings against the last applied config. If someone changed settings on another computer, run `keelbox export acme fresh.keelbox` there. Transfer the file directly. Save any local edits before replacing this computer's copy.

```sh
keelbox forget acme
keelbox import fresh.keelbox
keelbox plan acme
```

If keelbox cannot read the applied config or the box name differs, check the box name on both computers. Restore the applied config with `keelbox apply acme` from the computer with the original files.

### The cloud cannot find an imported server

Check which account owns the server. Set `target.aws.profile`, `target.digitalocean.context`, `target.hetzner.hcloud_context` or `target.gcp.project` in the imported config. Run `keelbox doctor acme` again.

### Apply says a secret is missing on the box

On the computer with the original files, run `keelbox apply acme` to put root's copies back. Or replace `on-box` in the named field with the path of the original mode 600 file and run `keelbox apply acme`. Keep the original backup password to read existing snapshots.

### Apply would take SSH keys off

A config on another computer may lack a key or read a different `.pub` file. Run `keelbox keys acme`. Copy the latest config from the computer that added the key, or add the lines apply prints and run `keelbox apply acme`. To retire a key, use its fingerprint or unique comment.

```sh
keelbox keys remove acme me@laptop
```

### A config would restore a removed SSH key

Apply and rollback stop, even with `--remove-keys`. Take the line out of the old config or copy the updated one. Run `keelbox apply acme`. To restore access deliberately, run `keelbox keys add acme laptop.pub`.

After an interruption, check `keelbox keys acme` and repeat the change. If an agent file failed, admin revocation stands. Repair the named file and repeat the printed command. If keelbox could not edit your config, change the lines it prints by hand.

After the box sleeps, sshd's journal times can leave connections unmatched and open even after key removal.

### Another keelbox apply is running

An apply started on the box holds the lock. Wait, or look for a stuck one:

```sh
keelbox ssh acme --admin
pgrep -a keelbox
```

### The box is on a newer release

`the box is on release ...; this keelbox carries the older release ...`. Another computer applied a newer keelbox. Update this one:

```sh
keelbox self-update
```

To move the box back instead, see [the downgrade guard](upgrades.md#the-downgrade-guard).

### An agent CLI did not install

`agents/claude-code failed`, exit 1, `partial` in the logbook. The rest of the box is applied, and the logbook has the vendor installer's error. A failed download usually passes on a second try:

```sh
keelbox apply acme
```

### Steps skipped for one account

`skip ...: agent's step ... failed`, exit 1, `partial` in the logbook. A path in that account's home stopped a step, usually a symlink, a file root owns or a missing permission; the first failure names it. Only that account's later steps were skipped. Fix or move the path as that account (`keelbox ssh acme` for the agent), then apply.

### Closing your laptop during setup

On a server, apply runs on the box as a systemd unit, so a closed lid or lost Wi-Fi does not stop it. Ctrl-C asks whether to leave it running (preselected) or stop after the current step. A dropped connection is retried for 3 minutes, then keelbox exits 4. To come back:

```sh
keelbox up acme
```

It follows an apply that is still running, or reports how a finished one went, then does the steps left. The full log is on the box: `sudo journalctl -u 'keelbox-apply-*'`.

Setting up the machine you are on runs in your terminal, so closing it ends the apply. Run `keelbox up` again to carry on.

### Setup stopped without finishing

`setup on acme stopped without finishing`, a failing `setup-run` in doctor, or `interrupted` in `keelbox status`. The box restarted during an apply, or the apply was killed. Steps before that point are in place:

```sh
keelbox up acme
```

## Doctor failures

### A container setting

`container-nesting` or `container-tun` fails: the container's host must change a setting. `keelbox apply acme` prints the commands; see [an LXC container](#an-lxc-container).

### The agent's sudo rights

In `auto` or `manual`, apply stops and doctor fails if the agent has a sudo rule or privileged group. Remove the named grant as admin. For example, run `sudo gpasswd -d agent sudo` for a supplementary group. Keep the group's rule.

Apply removes its own `91-keelbox-agent` rule. Replacing local rules there or removing `sudo` or `docker` membership needs `--adopt`. An inconclusive sudo answer fails. Diagnostics alongside refusals warn.

Check the named program as admin. Substitute your agent's name.

```sh
keelbox ssh acme --admin
sudo visudo -c
sudo /usr/bin/sudo -n -l -U agent
```

For sudo-rs use `sudo visudo-rs -c` if installed. Ubuntu 26.04's `sudo.ws` can honour rules sudo-rs skips.

```sh
sudo visudo.ws -c
sudo /usr/bin/sudo.ws -n -l -U agent
```

For direct or primary group grants, edit the named file with `sudo visudo -f /etc/sudoers.d/zz-oops`.

### A running process keeps a group

Classic sudo can honour groups a process holds even when `sudo -l -U agent` refuses the account.

In `auto` and `manual`, a process retaining a privileged group, including `docker` or a [sudoers group](../security-model.md#agent-to-root-through-package-requests), stops apply and fails doctor. An incomplete process check warns.

For a supplementary `%build` grant, run `sudo gpasswd -d agent build` as admin. After removing membership, run `keelbox reboot acme` to end old processes. If the group returns, check systemd units with `User=agent` for `Group=build` or `SupplementaryGroups=build`. Substitute your account and group.

### An SSH setting

Doctor checks these effective settings with `sshd -T`. Only `ssh-x11` gives a warning. The other seven fail on a mismatch. Apply warns for all eight.

| Check | Expected setting |
|---|---|
| `ssh-password-auth` | `PasswordAuthentication no` |
| `ssh-kbd-interactive` | `KbdInteractiveAuthentication no` |
| `ssh-root-login` | `PermitRootLogin no` |
| `ssh-empty-passwords` | `PermitEmptyPasswords no` |
| `ssh-pubkey` | `PubkeyAuthentication yes` |
| `ssh-auth-methods` | `AuthenticationMethods publickey` |
| `ssh-x11` | `X11Forwarding no` |
| `ssh-agent-forwarding` | `AllowAgentForwarding no` for the agent |

sshd keeps the first value. Remove the conflicting line in the earlier file doctor names, then validate and reload.

```sh
keelbox ssh acme --admin
sudoedit /etc/ssh/sshd_config.d/00-oops.conf
sudo sshd -t && sudo systemctl reload ssh
```

Keep the admin session open while testing a new connection. If no file is named, check `/etc/ssh/sshd_config` and its `Match` blocks. Run `keelbox doctor acme` again.

### A Docker check

| Check | Cause | Look, on the box |
|---|---|---|
| `docker-rootless` | the agent's Docker daemon does not answer | as the agent: `systemctl --user status docker` |
| `docker-system-socket` | the agent can use root's Docker daemon | as the admin: `ls -l /var/run/docker.sock` |
| `docker-inbound-guard` | the [guard](../security-model.md#unintended-public-ports) failed, lacks rules or does not apply | follow doctor's instructions as the admin. Restarting Docker stops containers without a restart policy. |

Check `id agent` and `getfacl /var/run/docker.sock`. Remove the grant shown by doctor and correct the daemon's socket settings so a restart does not restore it.

### The network limits

keelbox stops every account but root from reaching link-local addresses and the box's own SSH port.

| Check | Cause | Fix |
|---|---|---|
| `agent-net` | the loaded rules are not the ones apply would load | `keelbox apply acme` |
| `resolver` | every nameserver in `/etc/resolv.conf` is link-local, so only root resolves names | the command below, as the admin |
| `link-local-accounts` (warning) | `host.firewall.link_local_accounts` names an account that gets no rule: not on the box, root, or the agent's | remove the name and apply |

```sh
sudo systemctl enable --now systemd-resolved && sudo ln -sf /run/systemd/resolve/stub-resolv.conf /etc/resolv.conf
```

### Remote Control needs you

`claude-remote-control` warns `needs you: signed in but not running`: Claude Code's two first-run questions are unanswered. Answer them:

```sh
keelbox login acme claude-code
```

Its log, as the agent: `journalctl --user -u keelbox-claude-remote-control.service`.

`remote-control-trust` warns about repositories in the Remote Control folder whose hooks or `.mcp.json` servers a session there would run without asking: [repositories in the folder](remote-control.md#repositories-in-the-folder).

### Codex does not read the primer

`codex-override` warns that `~/.codex/AGENTS.override.md` exists without the primer. Codex reads that file, when it is not empty, instead of `~/.codex/AGENTS.md`, so it no longer reads what keelbox tells it about the box. Move what it says into a project's `AGENTS.md`, then remove it:

```sh
keelbox ssh acme
rm ~/.codex/AGENTS.override.md
```

### Agent sandboxes

Doctor fails `sandbox` or `codex-sandbox`, or Codex stops with `bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted`. Claude Code and Codex run commands under bwrap, which Ubuntu allows only with an AppArmor profile; on 24.04 keelbox loads Ubuntu's as `/etc/apparmor.d/keelbox-bwrap`.

In an LXC container, `bwrap: Can't mount proc on /newroot/proc: Operation not permitted` means nesting is off: see [an LXC container](#an-lxc-container).

Run `keelbox apply acme` first. If the step `bwrap-userns` fails, the box's apt sources lack `noble-updates`, where Ubuntu ships the profile. Otherwise, as the admin:

```sh
sudo aa-status | grep bwrap
sudo apparmor_parser -r /etc/apparmor.d/keelbox-bwrap
sudo dmesg | grep -i apparmor | tail
```

Setting `kernel.apparmor_restrict_unprivileged_userns = 0` instead gives every program the agent runs a user namespace with capabilities.

### Claude Code's own sandbox

`apply-seccomp: write /proc/self/setgroups ... Permission denied` after `/sandbox` in Claude Code. Its Unix socket filter needs capabilities inside bwrap, which Ubuntu's profile denies on 24.04 and 26.04. The sandbox runs with this in the agent's `~/.claude/settings.json`:

```json
{"sandbox": {"network": {"allowAllUnixSockets": true}}}
```

Commands in the sandbox can then open every Unix socket the agent can, its Docker socket included. keelbox leaves this setting to you.

## Report a bug

Open an issue with the output of these, minus any addresses and names you want kept private:

```sh
keelbox version
keelbox doctor acme
```

Add the provider, the Ubuntu version and the failing command run with `--verbose`. Report a security problem as [SECURITY.md](../../SECURITY.md) says instead.
