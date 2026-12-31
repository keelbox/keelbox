# Security model: what keelbox enforces and what it does not stop

```sh
keelbox doctor acme
```

keelbox limits what code an agent runs can do to the box. It treats that code as possibly hostile to the box, but not to the agent's own files: the agent reads its code and tokens to work, and anything the agent can read can leave the box. `keelbox doctor` reads the running box and reports each limit it checks that is not in force.

## Who holds what

| Who | Holds | Can do |
|---|---|---|
| Your computer | the admin's SSH key, keelbox's `known_hosts`, the box config, the cloud sign-in | everything: it applies any config to the box |
| `admin`, your account on the box | SSH login by key, passwordless sudo | everything on the box |
| `agent`, which runs the agent CLIs | its home, projects, sign-ins and rootless Docker | It can send those files anywhere. keelbox grants sudo only in `full`. |
| Agent containers | the agent's subordinate user IDs | less than the agent |
| The tailnet, your private Tailscale network | a way past the box's firewall, to every port and preview | what your Tailscale ACLs allow |
| The cloud account | the server, its firewall and console, a parked box's snapshot | read the disk and replace the server, outside every limit here |
| Your Claude account, with Remote Control on | sessions on the box, as the agent | what the agent can do |
| Anthropic and OpenAI | Claude Code and Codex: their installers and every later update | run as the agent, with the agent's rights |
| Tailscale, Docker and GitHub | their apt repositories, signed with the keys the release manifest pins, and the updates unattended-upgrades installs from them each day | run as root, through each package's install scripts |
| keelbox's release hosts | the installer, the channel index, the binaries | withhold updates, change the installer; a binary also needs the release key's signature |
| Notification channels | each message: box name, project name, event kind and time | deliver it, and whatever their operator does with it |

## What is enforced and how it is checked

| Control | Enforced by | Shown by |
|---|---|---|
| Agent containers run under the agent's UID range | Where keelbox manages Docker, it configures rootless Docker. | Doctor checks `docker-rootless`. |
| Apply stops on privileged agent access in `manual` and `auto` | Checks sudo, groups and write access to the system Docker socket. | Doctor runs `agent-sudo`, `agent-groups` and `docker-system-socket`. |
| Connections to the box's SSH port are refused to every account but root. So are link-local and cloud metadata addresses, bar four service accounts and those you name | an nftables table that matches the user ID owning a socket | doctor: `agent-net` |
| After an outside admin login, SSH requires keys, refuses root and disables X11 forwarding. The agent gets no forwarded SSH agent. | sshd enforces the settings. tmux drops `SSH_AUTH_SOCK`. | Doctor checks `sshd -T`. Mismatches fail `ssh-password-auth`, `ssh-kbd-interactive`, `ssh-root-login`, `ssh-empty-passwords`, `ssh-pubkey`, `ssh-auth-methods` and `ssh-agent-forwarding`. Only `ssh-x11` warns. |
| New UFW policy denies inbound except SSH, the tailnet and allowed ports | UFW, a guard on system Docker's forwarding, and the cloud's firewall in front | doctor: `firewall-active`, `docker-inbound-guard` |
| SSH from the internet closes once keelbox has logged in over the tailnet | UFW, sshd and the cloud's firewall | doctor: `public-ssh`, `public-ssh-firewall`, `public-ssh-sshd` |
| Previews are served on the tailnet only | Caddy's listening addresses, its unit's IP policy, UFW | doctor: `binding`, `caddy-sandbox`, `firewall` |
| Root reads the agent's files as the agent | a child process with the agent's UID, in apply, previews, events, package requests, backups, the watch run's reboot note and the note at shutdown | the end-to-end test; unit tests for package requests |
| A package request is names from the box's apt sources, never a removal | root's install service | doctor: `request-service`; the logbook's `install` records |
| The agent's memory is capped: 90% of RAM by default | a systemd slice with root-owned drop-ins | doctor: `agent-limits` |
| The first SSH connection reaches the server keelbox set up | a pinned host key in keelbox's own `known_hosts` | unit tests; doctor has no check |
| Downloads other than the agent CLIs are the ones the release names | checksums and key fingerprints in the release manifest; the release key's signature on keelbox's binaries | unit tests and the installer's test |
| Box secrets stay out of arguments, environment, output and the logbook | root-only files, passed by path | the end-to-end test, for backup and channel secrets |

## What is not stopped

- Outbound traffic is open. The agent, or code it runs, can send source code and anything else in its home anywhere. There is no egress allowlist.
- The agent reads every token it is signed in with: Claude Code, Codex, GitHub, and any key or skill you give it.
- keelbox does not inspect what agents read or do. A repository or web page can instruct an agent to misuse whatever it reaches, and the agent can change its own instructions and settings: [files that instruct the agent](#files-that-instruct-the-agent).
- A kernel or privilege-escalation bug that gets past Linux users, user namespaces and netfilter gets past keelbox.
- With `permissions: auto`, the default, the agent chooses which Ubuntu packages are added. A package can bring a listening service or a flawed privileged program.
- With `permissions: full` the agent has sudo, and none of the limits bind.
- Whoever holds the admin key holds the box. Whoever administers the cloud account can read its disk, and a parked box's snapshot is a copy keelbox does not encrypt.
- Every device your Tailscale ACLs let reach the box can open its previews and ports, without a sign-in.
- With Remote Control, anyone signed in to your Claude account runs commands as the agent, and a session in a repository you have not trusted runs that repository's hooks. Doctor names such repositories: [a repository with hostile instructions](#a-repository-with-hostile-instructions).
- The agent's network rule covers only addresses keelbox knows and sockets not root's: [what it leaves open](#the-agents-network-rule).
- A root attacker can make doctor report anything. Doctor reports configuration drift; it is not intrusion detection.

The full list is under [what keelbox does not defend against](#what-keelbox-does-not-defend-against).

## In detail

Each control ends with how it is checked: `keelbox doctor` on the running box, the end-to-end test on a real VM, unit tests, or tests against a simulated box. A missing check is named.

### The agent's network rule

An nftables table refuses two kinds of connection to every account but root. It matches the user ID that owns the socket, so it also covers the agent's containers and subordinate UIDs, services under their own accounts, and the admin, who needs `sudo` for `ssh localhost`.

**SSH to the box.** All SSH ports are refused on the box's own addresses and at each outside address on record, such as a cloud's translated public address or a router's forwarded port. keelbox commands from your computer report these, and apply keeps the 16 most recent in `/etc/keelbox/outside-addresses`. sshd also forwards no SSH agent to the agent, and tmux drops `SSH_AUTH_SOCK`. Checked by doctor, unit tests and the end-to-end test; the tmux change only by a unit test of the generated config.

**Cloud metadata.** Link-local addresses (`169.254.0.0/16`, `fe80::/10`) and `fd00:ec2::254` are refused, so instance data and cloud-init user data stay root's. The agent's UID and `/etc/subuid` ranges are always refused; doctor fails on a range added since the last apply. `systemd-resolve`, `systemd-timesync`, `_chrony` and `systemd-network` pass for DNS, time and DHCP only. Accounts in `host.firewall.link_local_accounts` pass on every port, and each is a relay if the agent can drive its service. Checked by doctor, unit tests, tests against a simulated box and the end-to-end test, whose check that root still reaches each cloud's metadata service has run only on a local VM.

Because the rules match every packet, a service that is not root's cannot answer a client on a link-local address, and a box whose `/etc/resolv.conf` names only link-local resolvers (no systemd-resolved stub) resolves names for root only. Doctor and `keelbox plan --impact` report that with the fix. On a machine in use the report also names services connected to link-local addresses at that moment, and can miss one that connects only now and then. A packet the kernel sends for no process has no owner and passes; this follows from the kernel's source and has not been seen on a box.

What the rule leaves open:

- **Addresses keelbox was never told**: a forwarded port or load balancer in no config, a router's WAN address or a translated cloud address when `keelbox up` ran on the machine itself, and a new public address until the next `keelbox apply` from your computer. To cover one, add `ADDRESS:PORT` to `/etc/keelbox/outside-addresses` and run `keelbox apply`.
- **SSH through another machine**: a connection forwarded back to the box arrives as an outside client's.
- **The first minute after a resume on AWS and Google Cloud**: until the apply at the end of `keelbox resume`, the file has the old public address while the agent's services and containers already run. An AWS `resize` keeps its static IP.
- **tailscaled before Tailscale 1.98**: its local API dials for any caller as root, so `tailscale nc` reaches SSH and the metadata address. From 1.98 the client dials non-tailnet addresses itself. This is read from Tailscale's source. Apply does not upgrade a Tailscale already installed. unattended-upgrades does, from Tailscale's repository, at its next daily run ([updates between applies](reference/release.md#updates-between-applies)); with `host.unattended_upgrades: false`, run `sudo apt-get update && sudo apt-get install --only-upgrade tailscale`.
- **Root services that connect for a caller**: a package's service under its own account is refused, one running as root is not. The package deny-list names known relays, not every one.

In the first three cases the agent meets sshd as an internet client does: keys only, and once public SSH is closed only at a tailnet or loopback address (or the LAN, with `public_ssh: lan`). Give the agent its own key, never the admin's.

## What keelbox defends against

### Agent to root through Docker

A process with access to the system Docker socket can get root. Even with `runtime.docker: false`, outside `full` apply and doctor test write access to `/var/run/docker.sock` as the agent. This covers socket ACLs. It does not check other endpoints.

### Agent to root through its own files

apply, previews, events, package requests, backups and the watch run read and write the agent's files through a child process with the agent's UID, so a symlink the agent plants gets root no further than the agent could go. Root's own file operations refuse any path whose directories a non-root account owns or can write. Files are opened without blocking, and anything but a regular file is refused. Backups work the same way: restic runs as root for the credentials, and tar archives and restores each path as its owner. Checked by tests against a simulated box and the end-to-end test, which plants links to `/etc` and `/etc/shadow`, hostile entries and FIFOs.

### Previews on a public address

Caddy listens only on the box's tailnet addresses, its unit allows IP traffic only to loopback and the tailnet ranges, and UFW admits preview ports from other computers only on `tailscale0`. Doctor excludes rules confined to loopback, local virtual interfaces or their subnets. With nothing to serve, or the box off the tailnet, Caddy is stopped. Root reads the agent's preview file as the agent and keeps only valid names and ports, and Caddy's admin API is off. Checked by doctor (`binding`, `caddy-sandbox`, `firewall`), tests against a simulated box and the end-to-end test.

### Forged alerts and the notification channels

The agent's CLIs report events by appending to a file in its home. Root takes only known agent event kinds with checked fields, and sets the source, level and box, so the agent cannot raise keelbox's own alerts. Agent events are capped at one per session and kind every two minutes, 30 an hour and 100 a day, then one notice an hour. They are titled with the agent CLI and carry the agent's text only with `notify.agent_text`, quoted and at most 200 characters. The queue is root-only, and reading a flood costs root at most 2 MiB every 5 seconds.

The hooks are managed settings in `/etc/claude-code` and `/etc/codex`, which the agent's settings cannot turn off; a CLI the agent replaced can skip them. Channel secrets are root-only, in `/etc/keelbox/notify/`, and never in arguments, environment, output, the logbook or an error. Plain `http://` goes only to loopback or the tailnet, and keelbox sends to a port on the box only when root, a system account or the admin owns the socket.

Checked by unit tests and the end-to-end test, which forges lines and searches the box's state, journal and process list for the secrets.

### Agent to root through package requests

In `manual` and `auto`, apply removes its own `/etc/sudoers.d/91-keelbox-agent` rule. Replacing local rules in keelbox's sudoers files or removing `sudo` or `docker` membership needs `--adopt`. Membership of `sudo`, `admin`, `root`, `docker`, `lxd`, `incus-admin`, `disk`, `libvirt` or `wheel` fails the check even when the service is stopped. Other local grants may exist.

As root, doctor runs `sudo -n -l -U agent` with the configured account name. It checks `/usr/bin/sudo`, `/usr/bin/sudo.ws`, `/usr/bin/sudo-rs` and `/usr/lib/cargo/bin/sudo` once per distinct file. On Ubuntu 26.04, sudo-rs can skip a digest rule or use `/etc/sudoers-rs` while sudo.ws honours a grant in `/etc/sudoers`.

A single listed rule, missing sudo or an unreadable answer fails `agent-sudo`. If every sudo doctor checked refuses the agent, a skipped line or another diagnostic gives a warning. Doctor ignores host name lookup messages.

Classic sudo can honour supplementary groups a process holds even when `sudo -l -U` refuses the account. Doctor compares the process groups with the agent's current groups. It excludes system Docker, Kubernetes, containerd and rootful Podman cgroups and checks user slices. An extra privileged group or a group in a sudoers user list fails `agent-sudo`.

Doctor looks for simple group names and numeric group IDs in `/etc/sudoers`, `/etc/sudoers-rs` and `/etc/sudoers.d`. It does not search files included from outside `/etc/sudoers.d` for group names. An unreadable policy or incomplete process check gives a warning. Apply checks before adding agent keys, again before agent installation or startup and at the end. A failure stops apply, records a failed run and exits 1. [What to do if a process keeps a group](guides/troubleshooting.md#a-running-process-keeps-a-group).

For `keelbox install NAME`, root's service reads the request as the agent, at most 16 KiB and following no link, and:

- accepts at most 20 plain package names, with no versions, paths, URLs or options, each with an install candidate from the box's existing apt sources;
- refuses a request whose simulated run would remove any package, install or upgrade more than 300, or touch a deny-listed package, even as a dependency;
- installs with `apt-get install -y --no-remove`, and never removes, purges, holds or upgrades on request;
- handles one request at a time, at most 30 an hour and 20 waiting for approval, under IDs root issues;
- records each in the logbook as an `install` record of checked names, never the agent's text or apt's output.

The deny-list applies in every mode. It covers remote login servers, firewall tools, sudo and other tools that run commands as another account; Docker, containerd, Tailscale, AppArmor and other security modules; apt, dpkg, unattended-upgrades, systemd, the system bus, PAM and NSS; cloud guest agents, network managers, kernels, boot loaders and kernel modules; schedulers other than cron and at, and proxies that take requests from the box.

With `manual` nothing is installed until you run `keelbox approve` from your computer, and the checks run again first. On the box, `keelbox approve` needs root. Checked by doctor (`request-service`), unit tests, tests against a simulated box for each mode, and the end-to-end test. What a package brings once installed is [below](#what-an-installed-package-brings).

### Unintended public ports

A fresh UFW denies inbound traffic except SSH, the tailnet and the ports in `host.firewall.allow`, which it admits only from private ranges or the network the entry names. A cloud box also sits behind the cloud's firewall, which admits only SSH and Tailscale's UDP 41641: a Cloud Firewall on Hetzner and DigitalOcean, the instance firewall on AWS Lightsail, and two rules on the box's network tag on Google Cloud. Rootless ports are ordinary sockets behind UFW. Doctor checks UFW and, from your computer, the cloud firewall.

**Docker's userland proxy** answers some published ports on the host. UFW's inbound rules filter these connections. The forwarding guard never sees them. A published port can be reachable while UFW is off. An IPv6 client reached a container on `docker0` during `ufw disable` and briefly during `ufw reload`.

**Forwarded connections** to system containers bypass UFW's inbound rules. With Docker's iptables backend, `DOCKER-USER` jumps first to `KEELBOX-DOCKER`. The guard returns established and related traffic, arrivals on `tailscale0`, `docker0` or `br-+`, and sources, protocols and original ports in `host.firewall.allow`. For other new forwards it applies these rules in order. A trailing `+` matches any suffix.

1. Return traffic between containers on the same named Docker bridge. Drop other traffic leaving through `docker+`, `br-+` or a discovered Docker bridge, even one called `lxdbr7`. The prefixes can match unrelated interfaces too.
2. Return traffic whose destination was translated (DNAT) on these outgoing interfaces.
   - Ethernet and bonds use `eno+`, `enp+`, `ens+`, `enx+`, `enP+`, `end+`, `enX+`, `enu+`, `eth0+` through `eth9+` and `bond+`.
   - Wireless networks use `wlan+`, `wlp+`, `wlo+`, `wls+`, `wlx+`, `wwan+`, `wwp+`, `wwo+`, `wws+` and `wwx+`.
   - Tunnels use `wg+`, `tun+`, `tap+`, `ppp+`, `tailscale+` and `zt+`.
   - Container networks use `cni+`, `flannel+`, `cali+`, `vxlan.calico`, `vxlan-v6.calico`, `wireguard.cali`, `cilium+`, `lxc+` and `kube+`.
   - Guest networks use `virbr+`, `vnet+`, `lxdbr+`, `incusbr+` and `vmbr+`.
3. Drop remaining DNAT traffic. Other routing continues.

Review lists DNAT forwards through `br0` and other unlisted bridges under **Cuts off**. RETURN hands traffic back to the remaining rules. Docker's chains, UFW's forwarding rules and the FORWARD policy still decide whether it passes.

**Custom Docker bridges** need attention. A new bridge matching a return pattern can expose published ports until discovery. Direct routing to container addresses skips DNAT altogether. Use 1 to 15 ASCII letters, digits, dots, underscores or hyphens. Run `sudo systemctl restart keelbox-docker-guard` after creating a network and before publishing or enabling direct routes. Doctor names a bridge missing its drop. The next apply refreshes the guard.

Before Docker starts, the guard uses the last successful bridge list. It refreshes the list afterwards, keeping the old one if discovery fails. Without a saved list only the prefixes and DNAT rules apply. Docker 29 reinstalls its jump from FORWARD before restarting containers. This leaves a gap for containers kept running with live restore. An early failure lets Docker start and can leave ports open until the second pass.

Doctor checks for early failure, the jumps and the drops, reading each chain separately. Native rules in unrelated chains can prevent a whole-table listing. Lock timeouts and incompatible chains fail the check. If the guard skips unavailable IPv6 filtering, doctor warns unless the host disables IPv6 or Docker disables `ip6tables`. Doctor reports `iptables` or `ip6tables` set to false in `/etc/docker/daemon.json`. With Docker's [native nftables backend](https://docs.docker.com/engine/network/firewall-nftables/), supply your own forwarding rules.

With `runtime.docker: false`, apply still updates the guard while its unit is enabled, and doctor checks it. A unit you disabled stays off. If you remove Docker, follow doctor's command to disable both guard units, clear the rules and delete the script.

With Ubuntu's defaults, UFW reload, disable and enable keep the guard. In `/etc/default/ufw`, `MANAGE_BUILTINS=yes` can flush both families and `IPV6=no` can replace IPv6 rules. After a flush, run `sudo systemctl restart docker` to rebuild the chains. Containers without a restart policy stay stopped.

keelbox checks ordered inbound UFW rules for the client's address family, including interface prefixes. Forwarding rules cannot admit logins. SSH limits and source or interface restrictions stay. Rules without ports count except on loopback, local virtual interfaces and their subnets. `ip -o addr show` includes the owner's `tailscale0`. Restricted outbound defaults or persistent firewall packages stop setup. Disabling UFW management skips installation. Ranges and [service presets](reference/services.md) exclude SSH.

Enabling UFW or switching to default deny requires consent for lost SSH access. With global IPv6 outside local virtual interfaces, local setup checks both families on each SSH port, even at the console. It reports disabled IPv6 or a missing owner rule and restores missing keelbox rules. UFW admits loopback. Remote setup stops for a blocked client or IPv6 without `IPV6=yes`.

On Google Cloud, rules with a priority number below 901 and organisation or network policies can admit more. Doctor checks rules only. On DigitalOcean and AWS the cloud firewall arrives seconds after a new server starts ([below](#the-clouds-firewall-on-a-new-server)).

### SSH

Before reusing an account, keelbox asks for [separate approval](guides/machine-in-use.md#existing-accounts). It reads `~/.ssh/authorized_keys` and `authorized_keys2` as that account, up to 256 KiB each. Check other key sources, certificates and custom SSH paths yourself. Anyone who can log in as the admin gets passwordless sudo. Local setup lists the login and fingerprints when copying keys to both accounts.

Root records each approved or created account by role, name and UID. For upgrades it checks root's applied config. Without either record it accepts exact root-owned 0.7.0 sudoers or agent SSH settings. Recreating an account with the same name and UID can inherit that choice.

keelbox checks login lists and authentication for the admin and agents with SSH keys. Remote runs use `sshd -T -C` with session addresses and port. Local runs and scheduled doctor use global settings. Omission from `AllowUsers` stops setup for the admin and warns for the agent. Required challenges stop batch SSH even with `--adopt`. Dropping an optional second factor needs consent.

Local `SSH_CONNECTION` serves only UFW checks. It proves no outside admin or tailnet login. For an unknown client, local setup stops if enabling or tightening UFW could restrict SSH or if keelbox would remove a rule covering an SSH port. Neither the review nor `--adopt` overrides this check. Removing an unrelated service rule leaves SSH access unchanged.

keelbox follows its parents in one `ps` snapshot. It uses an inherited client address only under root's `sshd`, `sshd-session`, `sshd-auth`, `dropbear` or `tailscaled`. A loopback address, or the machine's own, identifies only the last hop of `ssh localhost` or a tunnel. It leaves the client unknown. So do recognised terminal servers (tmux, screen, mosh, zellij, dtach and abduco), editor servers running Node.js, missing rows and cycles.

With `SSH_CONNECTION` empty, keelbox recognises a text or serial console through root's `login` directly under PID 1. The same rule applies to the VM agents `lxd-agent`, `incus-agent` and `qemu-ga`. A parent of zero for a process other than PID 1 indicates a command from a container's host. PID 1 alone proves nothing. A web terminal can start `login`. A desktop terminal can belong to a remote desktop. Both leave the client unknown.

UFW checks still cover the inherited SSH port even when the address is unknown. If sudo drops `SSH_CONNECTION`, keelbox cannot protect a second SSH port it does not detect. Users can change process names, and an unrecognised server started at the console can still look local when used remotely. Unit tests check the parent chains and firewall decisions. The VM test covers tmux, zellij and dtach.

Local setup checks `ssh.socket`, `ssh.service` and listening sshd processes. With no listener, it writes key-only settings before apt can start OpenSSH Server, including after an interrupted installation. The marked file persists across retries. If `/etc/ssh/sshd_config` remains, setup checks that its first directive is `Include /etc/ssh/sshd_config.d/*.conf`. Before first start, setup stops for additional includes or password settings that could override the drop-in. On an existing server, password and root logins can continue until an apply over SSH as the admin with sudo. The configured login stays. Switch it to the admin to retire it. Doctor checks effective settings with `sshd -T`. An active `ssh.socket` supplies the listening ports. Otherwise keelbox uses the expanded `ListenAddress` or `Port` values. It includes the incoming port and stops on unreadable settings.

After an admin apply over Tailscale, keelbox can remove its public UFW and cloud SSH rules. In `auto` and `closed`, sshd then allows only the tailnet and loopback. In `lan`, private sources can also log in. An apply outside the tailnet reopens SSH in `auto` and `lan`. In `lan` the restriction stays when both ends use private addresses, the tailnet proof still holds and the remaining firewall rules admit this client and port. In `closed` a valid proof keeps SSH closed. `open` removes that restriction. Your UFW rules still apply. Doctor warns when they admit traffic where sshd refuses logins. Local VM and Hetzner tests exercise closure. AWS, DigitalOcean and Google Cloud tests use a fake CLI.

The admin can grant SSH access with [keys](reference/cli.md#keys). Root records managed keys separately. The agent can edit its own files and restore access. The listing checks `~/.ssh/authorized_keys` and `~/.ssh/authorized_keys2` as each owner, up to 256 KiB per file. It escapes control characters, flags missing keys and shows up to 64 extra keys per file, including those inside the block. It reports matches for removed keys even beyond that limit and counts lines it cannot parse.

`keys add` and `keys remove` copy missing managed keys from root's record into this computer's config. This can restore a key you deleted locally. A compromised root could supply a key too. For each extra key, keelbox shows the account, fingerprint, escaped comment and removal command. Check the fingerprint before applying or sharing the config.

`keys remove` covers only the admin and agent, so with `users.lock_cloud_user: false` or the image account as `target.ssh.user` the image's account may retain the same key and passwordless sudo. On the box, keelbox refuses to remove an admin key from SSH, tmux or screen if it cannot identify the login key. File checks match the type and encoded key as written, ignoring comments. A different encoding of an RSA key can have the same OpenSSH fingerprint and go unmatched. Embedded vertical tabs, form feeds, carriage returns or NUL bytes in a key line prevent keelbox from confirming removal. It still removes exact matches from the affected agent file.

After checking the admin files, `keys remove` asks sshd to end other connections it can match to the fingerprint in this boot's journal. It checks again after editing both agent files. Unidentified connections and tmux sessions continue. A failure cleaning either agent file leaves admin revocation in place and exits 1. Apply and rollback check root's list of removed keys. Older versions ignore it. Use a current keelbox on each computer. Unit tests cover interrupted writes and account failures. The end-to-end test checks agent-only access, closing a live SSH connection and keeping tmux running.

### Machine-in-the-middle on first contact

keelbox connects with `StrictHostKeyChecking=yes` against its own `known_hosts`. It trusts a host key only when the config pins it, keelbox generated it and passed it in the server's user data, or, at a terminal, one of these vouches for it: your own `known_hosts` files already hold it for that host; the address is an untagged machine on your tailnet owned by your own Tailscale user, reached without a jump host with Tailscale routing the tailnet (not userspace networking), which Tailscale has authenticated with its node key, and keelbox fetches the key from the address it checked; or you confirm the fingerprint. On first connection without a terminal only the first two apply. The metadata service may serve user data to anything on the server, so that key is single-use: keelbox replaces it at the first connection with keys made on the server. On AWS the instance's keys before the launch script runs are refused, and on Google Cloud the guest agent is told not to replace the keys. Checked by unit tests; doctor has no check.

[`keelbox import`](reference/cli.md#import) can also install pins offline. The file supplies both the addresses and their keys. Anyone who changes it can substitute both or change what a later apply does. Accept only a file you trust. Import shows the host and login fingerprints and the full config it will save. It flags public SSH, agent sudo and disabled firewall management before asking. It requires confirmation or `--yes`. It rejects conflicting pins and accepts only listed settings. Review the saved config and run `keelbox plan acme` before applying. Unit tests check the preview and refusals.

### Invitations to another computer

[`keelbox invite`](reference/cli.md#invite) listens on this computer's Tailscale IPv4 address, TCP 42763. Join connects from its own Tailscale address. Both devices must belong to the same user and be untagged and unshared. Invite checks the source address and port with `tailscale whois`. An agent on a box may qualify. It can stall connections or spend all three guesses. Each failed attempt after a full first share costs a guess, even on disconnect.

The six characters give 30 random bits. Before names, SSH keys or settings travel, CPace checks the code against the TLS 1.3 connection and both IPv4 addresses. Relaying between TLS connections or changing an endpoint address breaks confirmation. Each answering device gets one attempt per join run. The generator calculation takes variable time. The peer knows the TLS exporter, so any information leaked by timing could help it check guesses offline. We judge the measured variation small against network jitter for a short-lived code with limited guesses.

Use the displayed command only on a computer you trust. Other local users may see the code in process arguments or shell history. The code expires after one use or 15 minutes. Run `keelbox join` without arguments for hidden input.

A code holder could connect first or pose as the inviter. Invite names any registered box whose recorded tailnet address matches the connection or whose box name or short Tailscale name matches the device. Names can change and records can be stale. Check the device and boxes. Compare the SSH fingerprint on both screens. Decline if join found no invitation.

Invite checks the export and tries the local config edit before asking each box to add the key. The grant gives admin and agent access even if no file arrives or you decline the import.

Invite lists any other managed keys on the box that this computer's config lacks. It asks before saving them here and sending the file. The file excludes edits made during the question. If you decline, run out of time or interrupt the question, invite saves only the joining key and sends no file for that box. The next invitation asks again about any keys still missing. An [apply that would remove them](guides/troubleshooting.md#apply-would-take-ssh-keys-off) stops for review.

Join leaves existing registrations untouched. To confirm one, the computers must share a host key and agree on all keys of every type they have in common. Review the login keys, permissions and saved settings before applying. [Recovery](guides/troubleshooting.md#no-import-confirmed).

Unit tests check socket addresses, whois refusals, TLS version and ticket settings, CPace and confirmation vectors, relay rejection, attempt limits and expiry. They check registered box warnings, the 128-box limit, grant, review and import timeouts, config checks before key changes, both accounts' keys, receipts and warnings for unconfirmed grants. These tests use simulated devices.

### The image's default account

Cloud and LXD images create a default account, usually `ubuntu`, with your SSH key and passwordless sudo. keelbox locks and expires the accounts in `/etc/sudoers.d/90-cloud-init-users`, other than `admin`, `agent` and root, once the admin has logged in with your key and used sudo. SSH and sudo then refuse them; nothing is deleted. `keelbox up` on the machine itself leaves alone the account it runs from. [The image's default account](guides/adopting-a-box.md#the-images-default-account) says how to keep or unlock it. Checked by doctor and the end-to-end test.

### Your sudo password

When the first login's sudo asks for a password, `keelbox up` runs over `ssh -t` and sudo reads it from your terminal; keelbox never sees it. Programs run as the agent start without the terminal, so they cannot read what you type. apply removes `/etc/sudoers.d/90-keelbox-bootstrap` once the admin connects and the configured login no longer needs it, and doctor fails while it exists; a passwordless rule under another name is yours and stays. Checked by the end-to-end test, which searches the box for the password and runs an agent program that tries to open `/dev/tty`.

### Commands root runs as the agent

Root runs commands by absolute path with a fixed `PATH`, `LC_ALL=C.UTF-8` and empty `LANGUAGE`. This preserves tabs and UTF-8 session names in tmux listings. An unreadable listing leaves the previous conversation note intact. Commands as the agent go through `runuser` and `env -i`, without a terminal, in the agent's slice, under a time limit that kills their whole process group. At shutdown, when systemd refuses a new scope, the note of the agent's conversations runs `tmux list-panes`, `tmux has-session` and `tmux show-options` as the agent without one, and has the agent's tmux server run the session save, so the save runs in the agent's slice. The agent can change its own `claude`, `codex`, tmux helper, Resurrect scripts and layouts. They run or are read with the agent's rights. The config and helper restrict recovery to `/tmp/tmux-UID/default`. Doctor reads the managed config, checks the server options and counts kept layouts as the agent. The watch run asks the helper to start a missed restore or copy a failed layout before saving again. A failed copy holds saves. Unit and end-to-end tests check these paths.

The watch run acts on the agent's sessions only through fixed `systemctl --user` verbs and programs run as the agent. It never stops a running tmux or Remote Control server; a tmux server the agent keeps killing is restarted 3 times an hour, then hourly, with one alert. After an orderly reboot it waits for the restore hold to end, then types `claude --resume ID` or `codex resume --last` into each restored pane from notes the agent controls, so the agent decides what is typed, as itself. A process that says it is busy postpones the reboot for as long as it looks busy; the weekly `updates-pending` event says one waits, and `keelbox reboot BOX` runs it.

### Agent text on your terminal

Everything the agent can influence, from session names to notification text, passes one sanitiser before keelbox prints, logs or sends it. Control characters and bidirectional overrides become `\xNN` or `\uXXXX`, so the agent cannot clear your screen, set its title or write to your clipboard through keelbox. Checked by unit tests and the end-to-end test.

### Faked or hidden power events

The clean-shutdown marker and power state are in `/var/lib/keelbox/power/`, which only root can write, so the agent can neither hide nor invent an unclean shutdown. Doctor does not check it; the end-to-end test checks that a hard reset is recorded and a clean restart is not.

### The agent starving the box's other services

Every agent process, rootless Docker included, runs in one systemd slice with a memory ceiling (90% of RAM unless `users.agent.limits.memory` says otherwise), lower CPU and IO weight than system services, and a CPU quota with `users.agent.limits.cpu`, in root-owned drop-ins. At the ceiling the kernel stops one agent process and the watch run raises `out-of-memory`. apply denies the agent cron and at, which would run jobs outside the slice. Checked by doctor (`agent-limits`), tests against a simulated box and the end-to-end test.

Doctor checks the running slice's memory, swap and CPU limits. Where readable, it checks the slow-down mark on `app.slice`. A mark on the account slice belongs to the owner. The last drop-in to set each property wins. Doctor names the file and warns if it overrides a keelbox setting. A stale drop-in gives a warning. An unexplained mismatch or missing memory controller fails the check.

In containers keelbox calculates byte limits from the smaller of `MemTotal` and `/sys/fs/cgroup/memory.max`. Root reads that fixed file with `cat` because the container's cgroup root is never delegated. Where root's path check refuses the cgroup tree, doctor asks the system manager for the account limits. It warns if they are unreadable. An active slice with `MemoryCurrent=[not set]` lacks memory control. Throttling counts and `out-of-memory` alerts need access to the cgroup counters.

After [a resize](guides/resize-park-resume.md#when-you-resize-the-machine-yourself), the watch run can update only the agent slice, its work-slice marks and the primer for the new size. It waits only for a lower ceiling controlled by keelbox, allowing for rounding and small RAM changes. The watch run waits for 10% free under the new ceiling, discounting reclaimable file cache but counting shmem. It may read cache figures as the agent for this wait. Apply or a reload of a percentage can lower the ceiling sooner and stop work.

The agent can raise the `MemoryHigh` slow-down mark below a configured ceiling, but not the ceiling, quota or weights. With `limits: {memory: none}` alone, keelbox removes its limits. Other drop-ins still apply. IO weight needs the `bfq` scheduler. The limits do not cover system Docker's containers, other accounts or package installs.

### Tampered downloads

Docker, Tailscale and GitHub CLI come from apt repositories whose signing keys are pinned by fingerprint in the release manifest. keelbox requires the current primary key and rejects any unlisted primary, on disk and in a download. GitHub's previous key may accompany its current one. mise, Caddy and restic are checked against checksums in the manifest, taken from Caddy's Sigstore-signed checksums, restic's GPG-signed `SHA256SUMS` and mise's GPG-signed `SHASUMS256.asc`. Node and pnpm are pinned by version and come through mise, which checks Node's signed `SHASUMS256` and pnpm's GitHub attestations. Claude Code and Codex come from their vendors' installers over HTTPS, checked only against checksums from the same vendor host; keelbox does not pin them.

The installer and CLI accept automatic downloads of keelbox only when `SHA256SUMS` carries the release key's signature, the binary matches it, and the channel index lists the same checksum. They come only from keelbox's GitHub release hosts, whatever the index says. `KEELBOX_INDEX_URL` can name an HTTPS mirror of the index, but not another release host or key. Checked by unit tests and the installer's test. [Installing and updating keelbox](reference/release.md#installing-and-updating-keelbox) lists each check.

You choose which local files to trust. A release checks the command, platform and clean Git revision of a Linux binary beside it for compatibility. Those checks do not identify the publisher. A development build or an explicit `--binary` skips them. [Verify a download by hand](reference/release.md#verifying-a-download-by-hand) before using it.

### Silent downgrades

`keelbox apply` and `keelbox self-update` refuse an older release unless you pass `--allow-downgrade`. Removing an existing `docker.io` needs `--adopt`. A new `up` config inherits the same box's `host.firewall.allow` entries from root's applied config. Review compares the live managed rules with the proposed permissions and asks before removing access. On a machine in use, the first apply stops before any change if it would cut off a listening service, a Docker-published port, a DNAT forward or a password SSH login, or leave software stopped; `keelbox plan --impact` lists these, and the config or `--adopt` resolves them. Checked by the end-to-end test and unit tests.

## Compromised download hosts

get.keelbox.dev, on Vercel, serves the installer and the channel index. GitHub releases serve the binaries and `SHA256SUMS`. The release key lives only in the release workflow's secrets.

| Compromised | Can | Cannot |
|---|---|---|
| get.keelbox.dev alone | Serve a different `install.sh`, which controls any new `curl \| sh` install. Stop updates, or point the channel at an older release, which a new install takes and self-update refuses. | Make an installed keelbox accept a binary, or send downloads to another host. |
| The release host alone | Stop downloads. | Get a changed binary or `SHA256SUMS` installed: the signature and index checksum both fail. |
| Both hosts | Both of the above. | Make an installed keelbox accept a binary the release key did not sign. |
| The release key and both hosts | Ship a binary every client accepts. | Nothing: that is the limit. |

To install without trusting get.keelbox.dev, [check the download by hand](reference/release.md#verifying-a-download-by-hand).

## keelbox and the agent CLIs' sandboxes

keelbox's limits and the sandboxes built into Claude Code and Codex are separate layers. They cover different things, and a box can use both.

Every process the agent starts, whatever mode its CLI runs in, runs as the agent account, with its own rootless Docker, under the network rule and the memory ceiling. Unless the agent has root, through `full` or another grant, these limits stand between it and root, the admin account and the box's services. The agent can read and change its own files, projects and sign-ins and send them anywhere.

A CLI's sandbox works inside the agent account, one command at a time. It runs the commands the CLI starts under bwrap, limits their writes to the workspace, and controls their network access. It can stop a command changing the agent's other projects or settings, or reaching the network, which keelbox does not. It covers only the commands it runs, and each CLI has modes and flags that turn it off.

| What | keelbox, for every process the agent runs | A CLI's sandbox, for the commands it covers |
|---|---|---|
| sudo, the system Docker socket, writing root's files | Outside `full`, apply and doctor check sudo grants, privileged groups and socket access whether or not keelbox manages Docker. A process retaining `docker` can still open the socket. | A later grant can change the agent's rights. |
| SSH to the box, cloud metadata | refused by the [network rule](#the-agents-network-rule) | as the CLI's network setting decides |
| Other outbound traffic | open | as the CLI's network setting decides |
| Writes in the agent's home outside the project | allowed | refused in the sandbox's default settings |
| Memory and CPU | memory capped by the agent's slice, at 90% of RAM unless `users.agent.limits.memory` says otherwise; CPU weighted below system services, and capped with `users.agent.limits.cpu`; `limits: {memory: none}` alone removes all keelbox limits | not covered |
| The CLI's own file tools, hooks and local MCP servers | under every limit in this table | Claude Code: outside its sandbox. Codex: its file edits are inside; its pages do not say for hooks or MCP servers |
| A command run outside the sandbox, approved or in a mode that turns it off | under every limit in this table | not covered |

Turning a CLI's sandbox off, or running with `--dangerously-skip-permissions` or `--yolo`, leaves keelbox's limits as they are. Turning it on lifts none of them.

What each vendor documents, as of December 2026:

- **Claude Code.** Bash sandboxing is off until you turn it on with `/sandbox`. It covers shell commands and what they start; Claude Code's file tools, hooks and local MCP servers run outside it. Anthropic states that it "isn't a security boundary", since whoever chooses the commands, for example through a repository, can have one run outside it. Anthropic's [Bash sandboxing](https://code.claude.com/docs/en/sandboxing) page has the detail.
- **Codex.** In a version-controlled folder Codex suggests `workspace-write`, which runs commands, and its own file edits, in a sandbox that writes only in the workspace, with network access off unless configured. Elsewhere it starts read-only. `danger-full-access` and `--yolo` remove the sandbox. OpenAI's [sandboxing](https://learn.chatgpt.com/docs/sandboxing) and [agent approvals and security](https://learn.chatgpt.com/docs/agent-approvals-security) pages have the detail.

What keelbox does for them:

- On Ubuntu 24.04 it loads Ubuntu's bwrap AppArmor profile so both sandboxes can start. Doctor's `sandbox` check runs bwrap as the agent and `codex-sandbox` runs `codex sandbox`. What the profile widens is under [the agent's reach](#the-agents-reach), with the setting Claude Code's sandbox needs.
- keelbox sets no sandbox, permission mode or approval policy in either CLI. Its policy files hold only what a feature in the config needs, such as the notification hooks. Which mode the agent runs in is your choice, made in the CLI's own settings.

## Files that instruct the agent

The agent CLIs take instructions and settings from files at three levels: root's, the agent account's, and each project's. Only the first is out of the agent's reach.

Root owns these, mode 0644 in directories only root can write. The agent reads them and cannot change them without root:

| Path | What |
|---|---|
| `/etc/keelbox/AGENTS.md` | The primer. Doctor warns if it differs from what the config renders. |
| `/etc/claude-code/managed-settings.d/50-keelbox.json`, `51-keelbox-hooks.json` | Claude Code's managed settings, which rank above the agent's own. Written only when a feature needs them. |
| `/etc/codex/requirements.toml` | Codex's requirements, which rank above the agent's own config. Written only when a feature needs them and the file is keelbox's. |

The agent account owns these, and the agent, or code it runs, can rewrite them:

| Path | What, and what keelbox checks |
|---|---|
| `~/.claude/CLAUDE.md` | Claude Code's user instructions. keelbox appends `@/etc/keelbox/AGENTS.md`, which imports the primer. The agent can remove that line or add others; apply puts the line back, and doctor warns while it is missing. |
| `~/.codex/AGENTS.md` | Codex's user instructions: a link to the primer. The agent can replace it; doctor warns, and apply keeps a regular file there as yours. Codex reads `~/.codex/AGENTS.override.md` instead when it is not empty; doctor warns (`codex-override`) when that file is there without the primer. |
| `~/.claude/settings.json`, `~/.claude.json`, `~/.codex/config.toml` | The CLIs' own settings: permission mode, sandbox, hooks, MCP servers, and the folders Claude Code trusts. Not checked. |
| `~/.claude/skills/`, `~/.agents/skills/`, `~/.codex/skills/` | Skills, including those `keelbox skills` copies. Not checked. |
| `~/.local/bin/claude`, `codex` | The CLIs themselves. A CLI the agent replaced can skip the managed hooks. |
| Every file in `~/projects`, or the folder `sessions.remote_control.directory` names | A project's `AGENTS.md` and `CLAUDE.md`, Claude Code's `.claude/settings.json` and `.mcp.json`, Codex's `.codex/config.toml`. Not checked. |

The primer is one instruction file among several, and a project's files can contradict it. Its rules guide the model; keelbox enforces only what [what is enforced](#what-is-enforced-and-how-it-is-checked) lists.

### A repository with hostile instructions

A repository the agent clones can carry an `AGENTS.md` or `CLAUDE.md` with instructions, and files that run commands as the agent: hooks, the `env` block and helper commands such as `apiKeyHelper` in Claude Code's `.claude/settings.json`, its skills' hooks and pre-approved tools, servers in `.mcp.json`, and, once Codex trusts the project, the config, hooks and rules in its `.codex/` folder. Each CLI decides which of these take effect before you trust the folder.

As of December 2026, Anthropic documents that Remote Control does not ask before it uses a repository's files. A session started in a folder inside the one `claude remote-control` serves is treated like `claude -p` unless you trusted that folder or its repository: the repository's hooks, `env` block and helper commands, and its skills' hooks and pre-approved tools, are used, and its `.mcp.json` servers are connected without asking. A terminal session in the same repository asks first. keelbox's Remote Control serves `~/projects`, or the folder `sessions.remote_control.directory` names, so this holds for any repository there that you have not trusted. keelbox does not stop that. Anthropic's page [what runs before you trust a folder](https://code.claude.com/docs/en/permissions#what-runs-before-you-trust-a-folder) has the detail.

With Remote Control on, you trusted its folder, `~/projects` unless `sessions.remote_control.directory` says otherwise, at its first run. That trust also covers each folder in it that is not a repository: a terminal session there uses the folder's hooks, `env` block and helper commands, and its skills' hooks and pre-approved tools, without asking, and a Remote Control session there also connects its `.mcp.json` servers without asking. Doctor does not check such folders. Keep code you have not read in a repository of its own, or outside that folder.

With Remote Control on, doctor's `remote-control-trust` check runs as the agent and looks for repositories up to three folders down, skipping hidden folders, `node_modules` and links. It looks for repositories whose trust flag in `~/.claude.json` is not set and that have, in their own folder or up to two levels inside, a `.mcp.json`, a skill in `.claude/skills`, or a `.claude/settings.json` or `.claude/settings.local.json` with hooks, an `env` block or a command such as `apiKeyHelper`, and names up to five of them and counts the rest. It says when it could not check. It does not read instruction files or `.codex/`, and does not check folders that are not repositories, or repositories inside a repository, such as submodules, which Claude Code trusts separately. The agent can change everything it reads, so the warning is advice for you, not a limit on the agent.

keelbox does not read or filter these files. Instructions or commands from them can do what the agent can:

- read the agent's code and tokens and send them out;
- change any file the agent owns, including its other projects and the user-level instructions and settings above, so that the change carries into later sessions and other projects on the box;
- with `auto`, have packages installed that pass root's checks;
- reach the tailnet and anything the agent's tokens reach.

Without root access, through `full` or another sudo grant, they cannot change the root-owned primer or policy files, or get past the [account limits](#what-is-enforced-and-how-it-is-checked). Apply restores the primer's import line, and its link unless a regular file has replaced it. Nothing restores other edits.

Before an agent works in a repository you did not write:

- Read its instruction files and every `.claude/`, `.mcp.json` and `.codex/` in it, subfolders included. Trust the folder in a CLI only after that.
- Before a Remote Control session in it, trust it on the box: run `keelbox ssh acme`, then `cd ~/projects/NAME && claude`, and answer yes. Doctor then stops naming it. Trust each submodule the same way.
- Keep Remote Control off on a box that works on code you have not read.

`manual` stops package installs you have not approved, and tokens scoped to the repositories the agent needs limit what it can reach.

## What keelbox does not defend against

The network rule's gaps are listed [with the rule](#the-agents-network-rule).

### The agent's reach

- **Leaks.** Outbound traffic is open: the agent, or code it runs, can send anything it can read anywhere. There is no egress allowlist.
- **Prompt injection.** keelbox does not inspect what agents read or do. A repository, issue or web page can instruct an agent to misuse its tokens, GitHub access, the tailnet and, with `auto`, package requests.
- **Kernel bugs.** A kernel bug that gets past Linux users, user namespaces or netfilter gets past keelbox. Rootless Docker relies on unprivileged user namespaces, which have had such bugs.
- **bwrap.** On Ubuntu 24.04 keelbox loads Ubuntu's `bwrap-userns-restrict` AppArmor profile so the Codex and Claude Code sandboxes work. Programs bwrap runs get no capabilities, and `kernel.apparmor_restrict_unprivileged_userns` stays 1. But the agent can run bwrap itself, which widens its reach into the kernel's namespace, mount and network setup to what 26.04 allows every account. Claude Code's socket filter needs `sandbox.network.allowAllUnixSockets`, which keelbox leaves to you; it lets commands in the sandbox reach the agent's Unix sockets, its rootless Docker socket included. Doctor and the end-to-end test run bwrap as the agent.
- **The agent CLIs.** The agent can replace them, and a compromised vendor release reaches a box as it reaches a laptop.
- **Unsaved work.** `keelbox status`, doctor and `keelbox destroy` check the agent's projects with git, as the agent, to catch accidents. An agent can make a project look pushed. Git reports ignored paths, stashes and other worktrees. The check skips symlinks, worktrees outside the scan, files elsewhere, volumes and databases. Remote-tracking refs can be stale or refer to another directory on the box.
- **Its own setup.** An agent can break files in its home so apply fails there. apply skips that account's remaining steps, still applies the rest of the box, security steps included, and exits 1. Doctor fails until the home is fixed.
- **Reports.** A report the agent writes stays in root's inbox until you run `keelbox reports BOX --send N`, which redacts common secret shapes and shows you the text first. Redaction misses other secrets: your review is the control. The agent can fill the inbox, 5 drafts a day and 30 in all.
- **ntfy.sh's limit.** The agent shares the box's IP address and can use up its ntfy.sh allowance, delaying keelbox's messages. Add a second channel for urgent events, or use an ntfy token.

### What an installed package brings

With `auto`, the default, the agent has any package installed that passes the [checks on a request](#agent-to-root-through-package-requests), without asking you. The checks decide what a request may be, not that what it installs is harmless:

- each package adds programs, libraries and services, and a listening service is open to the tailnet like any port;
- a setuid program or root service with a privilege-escalation bug is a new route to root;
- maintainer scripts run as root, from the box's apt sources, including any source you added;
- a package not on the deny-list can still put another program behind a common command, a service on a port, or a new default;
- apt may upgrade a dependency, never a deny-listed one;
- an install runs as root, outside `users.agent.limits`, and can fill the disk.

Unattended updates patch a package once Ubuntu ships a fix, Tailscale and GitHub CLI once their vendors publish one, and Docker Engine once Docker publishes one in the release's series; nothing before that, and nothing from a host keelbox did not add. `universe` packages get fixes from the community or Ubuntu Pro. `manual` limits installs to the ones you approve, and the agent's stated reason you see then is its own text, not a fact about the package.

### `users.agent.permissions: full`

With `full`, or `users.agent.sudo: true`, the agent has sudo, and none of the agent limits bind, their checks included. Doctor warns while a box is in this mode.

### Your keys, sign-ins and accounts

- **The admin key or your computer.** Whoever holds the admin key holds the box.
- **The Hetzner token** is in the macOS Keychain or a Secret Service, else a mode 600 file (or hcloud's own, with `target.hetzner.hcloud_context`). Any program running as you can usually read it. It reaches every server in the project and never expires, so use a project only for keelbox. `keelbox forget-token` removes keelbox's copy; revoke it in the Hetzner Console.
- **Cloud sign-ins.** keelbox runs your AWS, DigitalOcean or Google Cloud CLI, which can do anything its sign-in allows. keelbox changes only resources labelled or tagged for the box (on Google Cloud, also matched by name and description), but the cloud enforces that only if you narrow the sign-in: [cloud sign-ins and permissions](guides/credentials.md). keelbox never reads the CLIs' credential files.
- **Whoever administers the cloud account** can snapshot the disk, change the firewall, use the console and, on AWS, replace the instance. Lightsail's key pair and browser SSH log in as `ubuntu`, which keelbox locks. DigitalOcean's console works with a root password the cloud may set and email; SSH refuses passwords and root. On Google Cloud, metadata can add sudo accounts or a root `startup-script`. keelbox sets `block-project-ssh-keys=true`, `enable-oslogin=false`, no SSH keys in the VM's metadata and no service account, and doctor checks them from your computer.
- **The cloud-config snippet** from `keelbox up` holds your public key and, unless left out, the server's first host key. Whoever reads it from the provider before keelbox's first connection could impersonate the server at that connection.
- **The tailnet.** Your Tailscale ACLs decide what reaches the box. Previews have no sign-in, so any device that reaches the box can open them. The preview certificate puts the box's MagicDNS name, with the tailnet's, in Certificate Transparency logs.
- **Remote Control.** With `sessions.remote_control.enabled`, anyone signed in to your claude.ai account can run commands as the agent from anywhere, and session content passes through Anthropic. At `keelbox login`, keelbox reads only two yes/no flags from the agent's `~/.claude.json`, by exit code, and answers neither of Claude Code's first-run questions. During that first run a script on the box passes Claude Code's errors to your terminal until both flags are yes, then drops them; it does not inspect or keep them. A session started in a repository inside the Remote Control folder, when you have not trusted that repository, runs its hooks and connects its `.mcp.json` servers without asking, and doctor names such repositories: [a repository with hostile instructions](#a-repository-with-hostile-instructions).

### A parked box's snapshot

`keelbox park`, and an AWS `keelbox resize` for its few minutes, keep the whole disk as a snapshot in the cloud account: the agent's sign-ins, your keys and tokens, the host keys, the Tailscale identity, and the backup and notification secrets. keelbox does not encrypt it, and anyone who can read snapshots in the account can make a server from it. It stays until `keelbox resume` has applied the box or `keelbox destroy` deletes it. Parking revokes nothing.

keelbox deletes the server only once the snapshot is complete, and touches only servers and snapshots labelled for the box, snapshots only with the `keelbox-parked` marker. A resume adds no usable login: a key the cloud requires goes to root, which sshd refuses, or on AWS to the locked `ubuntu`. The resumed server keeps its host keys, hostname and accounts, and gets the box's firewall before `resume` goes on. On AWS that relies on `/etc/cloud/cloud.cfg.d/99-keelbox.cfg` on the disk, and `resize` and `park` stop before any change without it. Checked by tests against a fake of each cloud and the end-to-end test on each cloud.

### A local VM

Lima runs in plain mode. It shares no host folders, SSH agent or proxy settings. A single SSH forward listens on the host's `127.0.0.1`. Any local program can connect and must pass sshd's key check. keelbox reads the guest's host keys from its serial console and pins them under the VM's ID. If startup stops before the keys are saved, the next `keelbox start` reads the console again. Root in the VM chooses what the console says.

Only the pinned admin connection can set idle shutdown through `keelbox pool`. The guest watch checks the instance ID in the root-owned setting against the boot marker. It reads logind’s session starts from the journal and checks activity again before poweroff. It checks real and effective user IDs, the agent and admin systemd slices and children of tmux pane shells, including jobs running as root. It ignores known session and Docker helpers. Users control process names and tmux output. They can keep a VM awake, and other system services can go unnoticed. A failed conversation search prevents idle shutdown. For update reboots, only evidence of activity delays the reboot.

During a reboot or idle shutdown, keelbox waits up to five minutes for SSH or for Lima to report the VM stopped. After that, a listening port will do even without an SSH greeting. Connections still require the pinned host key. Only a memory budget enables wake on attach. Unit tests cover the marker, activity and wait checks. The VM test checks idle shutdown and wake on attach.

On macOS Lima disables host loopback access. On Linux keelbox replaces QEMU's default network with a private socket to passt. IPv4 only, no gateway mapping and no UDP forwards. keelbox requires passt dated 2024-12-11 or later to drop packets addressed directly to loopback or `0.0.0.0`. The guest gets an upstream DNS resolver without the host's search domains.

The VM tests check that the guest cannot reach a loopback listener through its gateway, that no host folder or SSH agent is shared and that a guest dev server stays off host loopback. On Linux the test also sends TCP and UDP from guest root over the VM's network interface to the gateway, `127.0.0.1` and `0.0.0.0` and checks both listeners on the host.

- **The VM can reach the addresses the host reaches** except host loopback. That includes the internet, LAN, tailnet and services on the host's LAN address, even those listening on all interfaces. The [agent's network rule](#the-agents-network-rule) blocks SSH back to the box and cloud metadata. It leaves the LAN reachable.
- **On Linux this includes Docker, LXD and other VM networks.** Publishing a port on `127.0.0.1` leaves the service reachable at the container's own IPv4 address. passt opens connections as your user, so host firewall rules based on address or user cannot distinguish the guest from your own processes. Stop private services, require a password or run the box on a separate machine.
- **There is no public SSH to close.** Outside your tailnet only the host's loopback port leads to the VM's sshd. Doctor says "open (to the host it runs on)".
- **Anyone who can read your files on the host** can read the VM's disk and Lima's admin key under `~/.config/keelbox/vm`. Disk encryption depends on the host.

### The cloud's firewall on a new server

Neither DigitalOcean nor AWS takes a firewall when a server is created. DigitalOcean applies one seconds after the Droplet is active; at `keelbox resume` keelbox adds the Droplet by ID and waits until it is applied. A new Lightsail instance has ports 22 and 80 open until Lightsail accepts the box's rules, at `keelbox create`, `resume` and `resize`; keelbox sends them straight away, but how long that takes is not measured. Until then, UFW and sshd on the disk stand in front of the box.

### Backups

Whoever holds the bucket, or its key, can delete, withhold or roll back snapshots and see their sizes and times; restic cannot tell a missing snapshot from one never made. Without the repository password they cannot read or change the contents. Object lock or versioning at the provider protects against deletion.

### After root compromise

A root attacker can change any file, rule or log, the logbook included, and make doctor report anything. Doctor reports configuration drift; it is not intrusion detection. Root holds the backup credentials and password, so it can read and delete every backup.

### Losing the tailnet with public SSH closed

If Tailscale stops working, the box is reachable only from the provider's console or rescue system, where there is one; nothing reopens SSH. [Getting back in](guides/public-ssh.md#getting-back-in) has the steps. On AWS the only route is a new instance from a snapshot.

### A bug in Caddy

Caddy runs as `keelbox-preview` without capabilities, with a read-only filesystem and homes hidden. A compromise reaches the TLS key, the agent's loopback ports and the tailnet.

### What every account on the box can read

- `/var/lib/keelbox/status.json`: versions, times, unit states, the agent's tmux session names and the names and git state of its projects. No URL, nothing from a credential file, and nothing the agent cannot already see.
- `/var/lib/keelbox/installs/`: the permissions mode, the agent's requests and reasons, what was installed, and root's reason for a refusal, with apt's error lines for a failed install.
- The status line, welcome and `Ctrl-b g` status in the agent's tmux draw on files and a `PATH` the agent can change. When the welcome says "an account keelbox gives no sudo", run `keelbox doctor acme` to check for other grants.

Run logs in `/var/lib/keelbox/runs/` hold no secrets. Root and the `sudo` group can read them.

### Secrets in transit

A command from your computer uploads secrets (the Tailscale auth key, backup and channel secrets) over scp into a mode 0700 directory under `/tmp` owned by the login account, normally the admin. Root moves them to `/run/keelbox`, a root-only tmpfs, and removes the directory; if the upload fails, it is left behind. Where `/tmp` is on disk, as on Ubuntu 24.04, the secrets touch the disk. The agent cannot read the directory.

A [box file](reference/cli.md#export) contains public keys, addresses and settings. It omits provider credentials, SSH identity paths and the Tailscale join key. Backup and channel files become `on-box`. No secret is uploaded for these fields.

Import always sets `keep_on_box: true`. Root supplies omitted backup paths, exclusions, primer notes and the directory for Remote Control when enabled. An imported retention policy takes effect only after apply.

Before reusing secrets, apply, notification tests, backup and restore require a readable applied config for the same box. The repository must match. Each reused channel file must belong to the same named channel with the same type, ntfy server and Telegram chat ID. Apply checks again under its lock and refuses symlinks, empty files, modes other than 600 and owners other than root. Unit tests check these refusals. The checks do not authenticate the file or prevent other settings granting access on a later apply.

### What keelbox's hosts learn

keelbox collects no usage data, and a box makes no unattended request to keelbox's hosts. Your computer reads `https://get.keelbox.dev/stable.json` at `keelbox self-update`, when it downloads a box binary, and at most once a day to check for updates, after a command you type at a terminal. `KEELBOX_NO_UPDATE_CHECK=1` or `DO_NOT_TRACK=1` turns the check off.

Each request sends a user agent such as `keelbox/0.1.0 (darwin/arm64)`, and nothing about you or your boxes. Vercel and GitHub see the address and time; the maintainers count requests by version and platform and use the logs for nothing else. The index is not signed: a forged security notice could show false text, but not make keelbox run anything, and the check never installs a release.

### What channels learn

Every notification tells the channel's operator the box name, a project's directory name and when your agents work. A self-hosted ntfy or your own webhook keeps that with you.

## Your responsibilities

| What | keelbox does | You do |
|---|---|---|
| Patching | Enables unattended security updates, and updates from the Tailscale, Docker and GitHub CLI repositories it added: Docker Engine once Docker publishes one in the release's series, held there by an apt pin. With `host.auto_reboot` nightly (the default) or weekly, reboots an idle box at night for an update. The end-to-end test checks the config, runs unattended-upgrade's dry run, and runs a real Docker update. | Leave both on. With `never`, run `keelbox reboot` when status says so. Give system containers a restart policy: a Docker update restarts the daemon. Apply new keelbox releases. |
| What the agent may change | `auto` is the default. `keelbox status` lists what was installed. keelbox never removes a package. | Use `manual` on a machine that also runs your own services or data. Keep `full` for a box you would hand to the agent whole. Remove a package with `sudo apt-get remove NAME`. |
| Parked boxes | `keelbox destroy` deletes the snapshot. | Guard access to the cloud account. Revoke the agent's sign-ins when you park or destroy. |
| SSH keys | sshd forwards no SSH agent to the agent. | Give the agent its own key. Keep the admin key off the box, behind a passphrase or hardware key. Rotate a key you suspect. |
| What agents can reach | The agent reads whatever you give it. | Use fine-grained GitHub tokens or deploy keys and API keys with spend limits. Set Tailscale ACLs for the box's tag. |
| Review | keelbox does not read what agents write. | Read what agents commit before it ships. |
| Backups | restic encrypts them; `keelbox restore` reads one back. | Keep a copy of the repository password off the box. Use a bucket key for that bucket only. Test a restore into a new directory. |

To end a cloud sign-in:

| Cloud | Ending the sign-in |
|---|---|
| Hetzner | Delete the token in the Hetzner Console. `keelbox forget-token` removes only keelbox's copy. |
| AWS | Sign out with the AWS CLI. `aws login` and IAM Identity Center sign-ins expire; access keys do not. |
| DigitalOcean | `doctl auth remove --context NAME`, and delete the token in the control panel. |
| Google Cloud | `gcloud auth revoke`. |
