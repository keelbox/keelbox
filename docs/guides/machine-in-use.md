# A machine already in use, at home or this one

```sh
keelbox up                    # lists what it would change on the machine, then asks
keelbox plan acme --impact    # the same list for a config you wrote; changes nothing
```

## This machine

```sh
curl -fsSL https://get.keelbox.dev | sh -s -- up
```

Choose option 2, "This machine". For containers see [an LXC container](troubleshooting.md#an-lxc-container). Without `--ssh-key`, Review identifies the login and keys copied from `~/.ssh/authorized_keys` to both accounts. Each key grants passwordless sudo as the admin.

If SSH remains active after server removal, run the displayed `sudo systemctl stop` command at the console. It names only active units. SSH access ends until setup finishes.

If SSH is idle, setup requires keys before OpenSSH Server starts. A retained `/etc/ssh/sshd_config` must start with `Include /etc/ssh/sshd_config.d/*.conf`. An existing listener, including `ssh.socket`, can still accept passwords on newly admitted ports. To finish, [connect from another computer](adopting-a-box.md) as `admin` and run `keelbox apply acme`.

## Existing accounts

Review asks separately about each existing admin or agent account marked `!`. It shows SSH key fingerprints and comments, plus the agent's groups and sudo access. Keys outside the managed block stay. Anyone who can log in as the admin gets root. If in doubt, decline and choose a fresh name.

Without a terminal, set `users.admin.name` or `users.agent.name` to a free name, or copy that account's `reuse_existing` value from `keelbox plan acme --impact` into its config section. Neither `--yes` nor `--adopt` accepts an account. A box already set up remembers the choice. After an unfinished setup, run `keelbox up acme` to review any accounts without records.

## What keelbox up asks

On a new computer, `up` copies the box's saved `host.firewall.allow`. Step 4 asks which other services to admit.

| Question | Preselected | Written to the config |
|---|---|---|
| `Keep SERVICE reachable on your LAN?` | Yes | a `service` entry in `host.firewall.allow` |
| `Other ports to keep open on the LAN` | `all` (or `none`, or port numbers) | a `port` entry each in `host.firewall.allow` |
| `Keep SSH open to your LAN as well?` | Yes | `host.firewall.public_ssh: lan` |
| `Limit the agent to 75% of CPU and memory, so the other services keep the rest?` | Yes | `users.agent.limits` |

Limits include agent containers. One answer covers each [known service](../reference/services.md). UFW keeps your rules, logging and outgoing policy. A restrictive outgoing default stops setup.

Desktop and web terminals, tmux, screen, zellij and `ssh localhost` can leave your SSH client [unknown](troubleshooting.md#ufw-cannot-confirm-ssh-access). If a UFW change could then restrict SSH, setup stops even with `--adopt`. Use a text console (Ctrl+Alt+F3) or run `keelbox apply acme` from another computer.

`ufw show added` can omit the IPv4-only restriction. To keep IPv6, set `IPV6=yes` in `/etc/default/ufw`, then re-add your SSH rule. For unrestricted SSH on port 22, run `sudo ufw allow 22/tcp`.

Address and interface restrictions stand even if UFW is off. Tailscale setup adds a rule unless one already names `tailscale0` for inbound traffic. [Closing public SSH](public-ssh.md) removes only keelbox's public rules.

Before changing address, substitute the new address and port in `sudo ufw prepend allow from 203.0.113.5 to any port 22 proto tcp`. After closure, also set `host.firewall.public_ssh: open` and run `keelbox apply acme`.

If `iptables-persistent` or `netfilter-persistent` is installed, set `host.firewall.enabled: false` and remove `host.firewall.allow`, or back up the rules and remove those packages first.

## What the Review step lists

Type `plan` at `Go ahead?` for every step.

| Group | What it lists |
|---|---|
| Cuts off | LAN services, published container ports, DNAT forwards, password SSH logins, the image's default account, link-local connections and DNS only root would reach |
| Replaces | Ubuntu's `docker.io`; an agent CLI the agent account already has |
| Restarts | the system Docker daemon, and the containers that stay stopped, at the apply and at each unattended Docker update (listed, not marked `*`); tailscaled at each Tailscale update |
| Changes | root's SSH login, the agent's limits, doctor's scheduled check, the network limits, nightly reboots |
| Keeps | your UFW rules, the ports you kept, the system Docker containers, your accounts |

Only root can reach the machine's SSH ports and link-local addresses, including cloud metadata. `host.firewall.link_local_accounts` keeps an account's link-local access.

Review checks DNAT routes with `ip route get`. It misses native nftables forwards and flags unreadable NAT tables. **Cuts off** lists up to five [Docker guard](../security-model.md#unintended-public-ports) risks, including unknown routes, and counts the rest.

**Cuts off** lists networks losing SSH or a managed port and how to keep access. Unattended `up` needs `--adopt` even on a configured box.

## plan --impact and --adopt

For a config you wrote by hand:

```sh
keelbox plan acme --impact    # the same groups, plus the YAML that keeps the marked ports
keelbox apply acme --adopt    # accept changes marked *
```

`plan --impact` reads firewall rules without probing your LAN. A first apply stops for `*` changes (exit 1). Restricting SSH or dropping an optional second factor always needs acceptance. A required challenge stops setup.

Replacing Ubuntu's Docker with Docker Engine requires `--adopt`. Containers stop. Images, volumes, `log-driver` and its options stay. `runtime.docker: false` skips Docker setup and keeps an installed guard updated. Outside `full`, [privileged access](troubleshooting.md#the-agents-sudo-rights) blocks agent installation even with Docker setup off.

Every file keelbox writes is in [files on the box](../reference/box-files.md).

## A machine at home

To stop the machine sleeping, set this and apply:

```yaml
host:
  power:
    sleep: never
```

The machine refuses suspend even with the lid closed. Shutdown still works. Nightly reboots wait for the agent and users to become idle. `host.auto_reboot: never` stops them.

## After a power cut or crash

Three minutes after a boot that followed a power cut, crash or hard reset, the box sends a `power-back` message to your [notification channels](notifications.md). The `power` row of `keelbox status acme` shows it until the next boot.

The agent's tmux sessions come back as last saved, Remote Control starts again, and a due backup runs. Programs that ran in tmux do not restart: [after a reboot](sessions.md#after-a-reboot) says how to continue an agent.
