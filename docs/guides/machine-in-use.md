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

If SSH outlives server removal, run the displayed `sudo systemctl stop` command at the console. SSH access ends until setup finishes.

If SSH is idle, setup requires keys before OpenSSH Server starts. A retained `/etc/ssh/sshd_config` must start with `Include /etc/ssh/sshd_config.d/*.conf`. An existing listener, including `ssh.socket`, can still accept passwords on newly admitted ports. To finish, [connect from another computer](adopting-a-box.md) as `admin` and run `keelbox apply acme`.

## Existing accounts

Review marks existing accounts `!` and shows SSH fingerprints, comments, agent groups and sudo access. Unmanaged keys stay. Admin logins grant root. If unsure, choose a fresh name.

Without a terminal, set `users.admin.name` or `users.agent.name` to a free name, or copy that account's `reuse_existing` value from `keelbox plan acme --impact` into its config section. Neither `--yes` nor `--adopt` accepts an account. Configured boxes remember your choice. Resume with `keelbox up acme` to review unrecorded accounts.

## What keelbox up asks

**Just the basics** skips Docker, its guard, swap and developer tools. It ignores saved reboot schedules. Use `--auto-reboot` to choose one. Published system Docker ports stay reachable past UFW. **The internet only** limits [outbound connections](limit-what-a-box-can-reach.md) for non-root accounts and system Docker containers on bridge networks. Review marks this change `*` and names running containers. Incoming SSH still gets replies.

On a new computer, `up` copies the box's `host.firewall.allow`. Step 4 lists listeners as root. Enter skips restricted services. Blocking one address alone leaves defaults unchanged. Choosing restricted ports or `all` can widen access.

| Question | Preselected | Written to the config |
|---|---|---|
| `Keep SERVICE reachable on your LAN?` | Yes unless restricted | a `service` entry in `host.firewall.allow` |
| `Other ports to keep open on the LAN` | All unrestricted ports | one `host.firewall.allow` entry per port |
| `Keep SSH open to your LAN as well?` | Yes | `host.firewall.public_ssh: lan` |
| `Limit the agent to 75% of CPU and memory, so the other services keep the rest?` | Yes | `users.agent.limits` |

Limits include agent containers. One answer covers each [known service](../reference/services.md). UFW keeps your rules, logging and outgoing policy. A restrictive outgoing default stops setup.

Setup stops if UFW might block your [SSH client](troubleshooting.md#ufw-cannot-confirm-ssh-access). Desktop and web terminals and `ssh localhost` hide it. Use a text console or [another computer](troubleshooting.md#ufw-cannot-confirm-ssh-access).

`ufw show added` can hide IPv4-only restrictions. To keep IPv6, set `IPV6=yes` in `/etc/default/ufw`, then re-add your SSH rule. For unrestricted SSH on port 22, run `sudo ufw allow 22/tcp`.

Address and interface restrictions stand even if UFW is off. Tailscale setup adds an inbound rule unless one already names `tailscale0`. [Closing public SSH](public-ssh.md) keeps your rules.

Before changing address, substitute the new address and port in `sudo ufw prepend allow from 203.0.113.5 to any port 22 proto tcp`. After closure, also set `host.firewall.public_ssh: open` and run `keelbox apply acme`.

If `iptables-persistent` or `netfilter-persistent` is installed, set `host.firewall.enabled: false` and remove `host.firewall.allow`, or back up the rules and remove those packages first.

## What the Review step lists

Type `plan` at `Go ahead?` for every step.

| Group | What it lists |
|---|---|
| Opens access | public SSH if reopened |
| Cuts off | LAN services, published container ports, DNAT forwards, password SSH logins, the image's default account, link-local connections and DNS only root would reach |
| Replaces | Ubuntu's `docker.io`; an agent CLI the agent account already has |
| Restarts | system Docker at apply and unattended updates, containers left stopped, tailscaled at Tailscale updates (no `*`) |
| Changes | root's SSH login, the agent's limits, doctor's scheduled check, the network limits, nightly reboots |
| Keeps | your UFW rules, the ports you kept, the system Docker containers, your accounts |

Only root can use [local SSH over TCP](../security-model.md#the-agents-network-rule). `host.firewall.link_local_accounts` keeps an account's link-local access.

Review checks DNAT routes with `ip route get`. It misses native nftables forwards and flags unreadable NAT tables. **Cuts off** lists up to five [Docker guard](../security-model.md#unintended-public-ports) risks, including unknown routes, and counts the rest.

**Cuts off** names clients keeping access and SSH listeners losing rules. Unattended `up` needs `--adopt` even on configured boxes.

## Routed traffic

Before enabling UFW, Review checks forwarding. With Docker or Tailscale, it warns without asking if only some LAN interfaces have default routes. With UFW active, `plan --impact` suggests guest and VPN rules.

Replace `lxdbr0` with your trusted guest bridge. Allow only services it provides.

```sh
sudo ufw route allow in on lxdbr0
sudo ufw allow in on lxdbr0 to any port 67 proto udp
sudo ufw allow in on lxdbr0 to any port 547 proto udp
sudo ufw allow in on lxdbr0 to any port 53
```

## plan --impact and --adopt

```sh
keelbox plan acme --impact    # the same groups, plus the YAML that keeps the marked ports
keelbox apply acme --adopt    # accept changes marked *
```

`plan --impact` reads firewall rules without probing your LAN. A first apply stops for `*` changes (exit 1). Restricting SSH or dropping an optional second factor always needs acceptance. A required challenge stops setup.

Replacing Ubuntu's Docker with Docker Engine requires `--adopt`. Containers stop. Images, volumes, `log-driver` and its options stay. `runtime.docker: false` skips Docker setup and updates an enabled guard. Outside `full`, [privileged access](troubleshooting.md#the-agents-sudo-rights) blocks agent installation even with Docker setup off.

See [files on the box](../reference/box-files.md).

## A machine at home

Apply this to prevent sleep.

```yaml
host:
  power:
    sleep: never
```

The machine refuses suspend even with the lid closed. Shutdown still works. Nightly reboots wait for the agent and users to become idle. `host.auto_reboot: never` stops them.

## After a power cut or crash

After an unclean shutdown or hard reset, the box sends `power-back` to your [notification channels](notifications.md) three minutes into the next boot. The `power` row of `keelbox status acme` records it until reboot.

With recovery enabled, tmux restores the last layout. See [after a reboot](sessions.md#after-a-reboot) for resuming work.
