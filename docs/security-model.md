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
| `agent`, which runs the agent CLIs | its home, projects, sign-ins and rootless Docker | It can send files to the internet. keelbox grants sudo only in `full`. |
| Agent containers | the agent's subordinate user IDs | less than the agent |
| The tailnet, your private Tailscale network | a way past the box's firewall, to every port and preview | what your Tailscale ACLs allow |
| The cloud account | the server, its firewall and console, a parked box's snapshot | read the disk and replace the server, outside every limit here |
| Your Claude account, with Remote Control on | sessions on the box, as the agent | what the agent can do |
| The agent CLI vendors | Their installers, releases and updates | They run as the agent with its rights. |
| Tailscale, Docker and GitHub | their apt repositories, signed with the keys the release manifest pins, and the updates unattended-upgrades installs from them each day | run as root, through each package's install scripts |
| keelbox's release hosts | the installer, the channel index, the binaries | withhold updates, change the installer; a binary also needs the release key's signature |
| Notification channels | each message: box name, project name, event kind and time | deliver it, and whatever their operator does with it |

## What is enforced and how it is checked

| Control | Enforced by | Shown by |
|---|---|---|
| Agent containers run under the agent's UID range | Where keelbox manages Docker, it configures rootless Docker. | Doctor checks `docker-rootless`. |
| Apply stops on privileged agent access in `manual` and `auto` | Checks sudo, groups and write access to the system Docker socket. | Doctor runs `agent-sudo`, `agent-groups` and `docker-system-socket`. |
| Only root can connect to local SSH over TCP or the systemd `.host` socket. Link-local and metadata limits have account exceptions. | nftables checks socket ownership. systemd sets mode 0600. | Doctor checks `agent-net` and `ssh-unix-local`. |
| After an outside admin login, SSH requires keys, refuses root and disables X11 forwarding. The agent gets no forwarded SSH agent. | sshd enforces the settings. tmux drops `SSH_AUTH_SOCK`. | Doctor checks `sshd -T`. Mismatches fail `ssh-password-auth`, `ssh-kbd-interactive`, `ssh-root-login`, `ssh-empty-passwords`, `ssh-pubkey`, `ssh-auth-methods` and `ssh-agent-forwarding`. Only `ssh-x11` warns. |
| New UFW policy denies inbound except SSH, the tailnet and allowed ports | UFW, a guard on system Docker's forwarding with `runtime.docker: true`, and the cloud's firewall in front | doctor: `firewall-active`, `docker-inbound-guard` |
| By default, public SSH closes after an admin apply over the tailnet | UFW, sshd and the cloud's firewall | doctor: `public-ssh`, `public-ssh-firewall`, `public-ssh-sshd` |
| Previews are served on the tailnet only | Caddy's listening addresses, its unit's IP policy, UFW | doctor: `binding`, `caddy-sandbox`, `firewall` |
| Root reads the agent's files as the agent | a child process with the agent's UID, in apply, previews, events, package requests, backups, the watch run's reboot note and the note at shutdown | the end-to-end test; unit tests for package requests |
| A package request is names from the box's apt sources, never a removal | root's install service | doctor: `request-service`; the logbook's `install` records |
| The agent's memory is capped: 90% of RAM by default | a systemd slice with root-owned drop-ins | doctor: `agent-limits` |
| The first SSH connection reaches the server keelbox set up | a pinned host key in keelbox's own `known_hosts` | unit tests; doctor has no check |
| Downloads other than the agent CLIs are the ones the release names | checksums and key fingerprints in the release manifest; the release key's signature on keelbox's binaries | unit tests and the installer's test |
| Box secrets stay out of arguments, environment, output and the logbook | root-only files, passed by path | the end-to-end test, for backup and channel secrets |

## What is not stopped

- [Internet-only](guides/limit-what-a-box-can-reach.md) limits which machines are reachable. It does not stop code or credentials being sent to the internet.
- The agent reads every token it is signed in with: Claude Code, Codex, Antigravity, OpenCode providers, GitHub and any key or skill you give it.
- keelbox does not inspect what agents read or do. A repository or web page can instruct an agent to misuse whatever it reaches, and the agent can change its own instructions and settings: [files that instruct the agent](#files-that-instruct-the-agent).
- A kernel or privilege-escalation bug that gets past Linux users, user namespaces and netfilter gets past keelbox.
- With `permissions: auto`, the default, the agent chooses which Ubuntu packages are added. A package can bring a listening service or a flawed privileged program.
- With `permissions: full` the agent has sudo, and none of the limits bind.
- Whoever holds the admin key holds the box. Whoever administers the cloud account can read its disk, and a parked box's snapshot is a copy keelbox does not encrypt.
- Every device your Tailscale ACLs let reach the box can open its previews and ports, without a sign-in.
- With Remote Control, anyone signed in to your Claude account runs commands as the agent, and a session in a repository you have not trusted runs that repository's hooks. Doctor names such repositories: [a repository with hostile instructions](#a-repository-with-hostile-instructions).
- Root's sockets are outside [the network rule](#the-agents-network-rule).
- A root attacker can make doctor report anything. Doctor reports configuration drift; it is not intrusion detection.

The full list is under [what keelbox does not defend against](#what-keelbox-does-not-defend-against).

## In detail

Each control ends with how it is checked: `keelbox doctor` on the running box, the end-to-end test on a real VM, unit tests, or tests against a simulated box. A missing check is named.

### Removing keelbox

[Uninstall](guides/removing-a-box.md) checks a second login before changing access. Over SSH it opens a fresh connection with connection sharing off and checks that sudo runs as root. Locally it checks logind for another console login with sudo or root access. It validates sudoers and sshd, reloads SSH and checks the login again. A failed check restores the access files changed in that step. Sim tests cover each failed check and the rollback.

Removing the network and SSH rules can reopen password login, forwarding, public SSH, and the agent's access to local SSH and metadata. Removing `internet-only` also lifts private network restrictions on forwarded traffic. Close unwanted published ports first. Uninstall checks the guard cache and markers before changes. It disables both guard units and uses the embedded script to remove the IPv4 and IPv6 guard jumps and chains, even if you edited the installed script. Edited files stay. If `iptables` or `ip6tables` is missing, uninstall warns that rules may remain until reboot. Docker keeps running. Its own rules and the owner's rules in `DOCKER-USER` stay. UFW and every rule in it stay as they are. With `--remove-agent`, the agent's sessions end before its network rules go, and its account goes last. Without it, stop untrusted workloads first.

### The agent's network rule

An nftables table always refuses two kinds of connection to every account but root. It matches the user ID that owns the socket, so it also covers the agent's containers and subordinate UIDs, services under their own accounts, and the admin, who needs `sudo` for `ssh localhost`.

**SSH to the box.** The table refuses TCP connections to detected SSH ports on the box's own addresses and at each outside address on record, such as a cloud's translated public address or a router's forwarded port. keelbox commands from your computer report these, and apply keeps the 16 most recent in `/etc/keelbox/outside-addresses`. sshd also forwards no SSH agent to the agent, and tmux drops `SSH_AUTH_SOCK`. Checked by doctor, unit tests and the end-to-end test; the tmux change only by a unit test of the generated config.

On Ubuntu 26.04, [systemd](https://github.com/systemd/systemd/blob/v259/src/ssh-generator/ssh-generator.c) also provides `ssh .host`. Apply restricts `/run/ssh-unix-local/socket` to root. Doctor checks the drop-in and the active socket's owner and mode. Apply and uninstall rebind this listener only when the unit is loaded and active. Existing sessions keep running. If the unit is masked but still active, apply stops. Run `sudo systemctl stop sshd-unix-local.socket` before retrying. If uninstall cannot read the unit's state, it warns that the socket stays limited to root until it restarts.

**Other SSH sockets.** A VM with `sshd-vsock.socket` and [local vsock transport](https://man7.org/linux/man-pages/man7/vsock.7.html) can accept connections from the agent on port 22 via CID 1 or the VM's own CID. SSH authentication still applies. keelbox leaves this host access path, the container export `/run/host/unix-export/ssh` and any extra systemd SSH sockets unchanged. Neither the IP rules nor the local socket mode covers them.

**Cloud metadata.** Link-local addresses (`169.254.0.0/16`, `fe80::/10`) and `fd00:ec2::254` are refused, so instance data and cloud-init user data stay root's. The agent's UID and `/etc/subuid` ranges are always refused; doctor fails on a range added since the last apply. `systemd-resolve`, `systemd-timesync`, `_chrony` and `systemd-network` pass for DNS, time and DHCP only. Accounts in `host.firewall.link_local_accounts` pass on every port, and each is a relay if the agent can drive its service. Checked by doctor, unit tests, tests against a simulated box and the end-to-end test, whose check that root still reaches each cloud's metadata service has run only on a local VM.

Because the rules match every packet, a service that is not root's cannot answer a client on a link-local address, and a box whose `/etc/resolv.conf` names only link-local resolvers (no systemd-resolved stub) resolves names for root only. Doctor and `keelbox plan --impact` report that with the fix. On a machine in use the report also names services connected to link-local addresses at that moment, and can miss one that connects only now and then. A packet the kernel sends for no process has no owner and passes; this follows from the kernel's source and has not been seen on a box.

**Optional outbound limits.** With `host.firewall.outbound: internet-only`, the table refuses direct connections to RFC 1918 addresses, `100.64.0.0/10`, `fc00::/7` and connected IPv4 and IPv6 prefixes. This covers direct connections to private tailnet addresses. It also refuses IPv4 limited broadcast and IPv4 and IPv6 multicast, even with an outbound exception. Applications lose direct mDNS discovery. The table lets systemd-resolved and Avahi send mDNS queries and systemd-resolved send LLMNR queries. Ubuntu's time and DHCP accounts keep their service ports. The kernel and systemd-network can still send IPv6 neighbour messages.

The SSH checks come first. Other services at the box's own addresses stay reachable. The rule passes replies to incoming connections, traffic to standard Docker bridges and the destinations in `outbound_allow`. It allows configured DNS endpoints on TCP and UDP 53 or their explicit ports, and TCP 853 for DNS over TLS. The existing link-local limits still apply to remote resolvers. Only resolved gets the additional link-local resolver ports. Before changing the rules, keelbox looks for private upstreams in common dnsmasq, Unbound and Pi-hole files. It can miss custom locations and names.

**DNS checks.** Before loading internet-only rules, keelbox runs `getent ahosts archive.ubuntu.com.` as a system account. Afterwards the same account looks up `security.ubuntu.com.`, because a forwarder on the box could answer the first name from its cache. It uses `_apt` or, if necessary, `daemon`. Both normally follow the agent's path to the local stub or configured resolver. keelbox excludes root, UIDs of 1000 or more, the agent's UID and subordinate UIDs, and accounts with special rules in either table. An agent without sudo cannot signal the lookup to trigger a rollback.

Each lookup gets 15 seconds. keelbox retries once if it times out, fails to start or is killed. If neither account qualifies or the first check cannot finish, the live rules stay unchanged. An incomplete second check or a successful lookup followed by `getent` exit 2 triggers recovery. keelbox restores the previous live table or loads the base SSH and link-local rules in open mode if the table was missing. It reports the outcome and reverts the boot file change. Exit 2 both times means DNS already failed. keelbox keeps the rules and warns.

A cached second mirror can hide a lost upstream during a change. On limited boxes, doctor's `outbound-dns` check asks the same resolver for a fresh random name under `archive.ubuntu.com.`. It allows eight seconds for a positive or negative answer, then requires `archive.ubuntu.com.` itself to resolve. It retries each failed check once. A quick refusal alongside a cached mirror can hide an outage. A slow resolver can trigger a warning. The query carries no box identifier. Doctor makes no connection to the returned address.

Rootless Docker uses the agent's sockets. System Docker bridge traffic has no socket owner. A forward hook applies the destination rules before `DOCKER-USER` on `docker0`, `docker_gwbridge` and `br-` followed by a hexadecimal digit. The same name test lets accounts reach standard Docker networks immediately. It excludes known non-Docker names such as `br-lan`, `virbr0` and `lxdbr0`. Discovery excludes other matching names unless all twelve characters after `br-` are lower-case hexadecimal digits. Until then a new bridge such as `br-corp` can be mistaken for Docker.

Apply and watch inspect a running system daemon for custom bridge names even with Docker setup off. If discovery fails twice, they warn and keep names from the guard cache, boot file and live rules. They keep the same names while Docker is stopped and drop them when `docker.service` is missing. Apply checks again if it starts Docker. The hook checks connections leaving each bridge and permits connections within it. Non-root host accounts need an exception to reach private container addresses on custom-named bridges.

Other drivers, traffic terminating on the host and traffic inside a container network namespace may take other paths. The SSH check and account exceptions apply to host sockets. In internet-only mode the forward hook refuses link-local and metadata destinations for system Docker containers on these bridges too. The shared rules still allow replies, configured DNS and explicit destination exceptions.

Apply reads interface prefixes and on-link routes on broadcast Ethernet interfaces, including IPv6 routes marked `ra`, `kernel` or `static`. It skips broad public prefixes (shorter than IPv4 /16 or IPv6 /48) and reports them in doctor and `keelbox network`. VPN routes alone do not define a LAN. The watch run refreshes the rules about every two minutes. Until then a new public network may be reachable or DNS may fail. Doctor compares the live hooks and rules with the config and current network. Where it has a suitable address, it tries TCP port zero as the agent over loopback and checks the refusal counter. The simulator exercises both hooks.

For new boxes, `up` highlights `internet-only` and shows the choice before setup. Without a terminal, pass `--outbound internet-only` or `--outbound open`. Apply checks the live rules and applied config before changes and again under lock. Even `outbound: open` cannot lift a limit in either. Only `keelbox network acme --open` lifts it. The simulator checks both cases. The refusal report requires the kernel prefix followed by adjacent `IN=` and `OUT=` interface fields. Only the input may be empty. A 15-byte process name alone cannot supply both fields. Unit tests cover resuming setup and parsing the journal.

What the rule leaves open:

- **Addresses keelbox was never told**: a forwarded port or load balancer in no config, a router's WAN address or a translated cloud address when `keelbox up` ran on the machine itself, and a new public address until the next `keelbox apply` from your computer. To cover one, add `ADDRESS:PORT` to `/etc/keelbox/outside-addresses` and run `keelbox apply`.
- **SSH through another machine**: a connection forwarded back to the box arrives as an outside client's.
- **The first minute after a resume on AWS and Google Cloud**: until the apply at the end of `keelbox resume`, the file has the old public address while the agent's services and containers already run. An AWS `resize` keeps its static IP.
- **Tailscale relays.** On Linux an account that can use the local daemon socket, including the agent on a standard installation, can run `tailscale nc`. In Tailscale 1.106.7 the [dial handler](https://github.com/tailscale/tailscale/blob/v1.106.7/ipn/localapi/localapi.go#L1323-L1367) needs no [operator permission](https://tailscale.com/docs/reference/tailscale-cli). The [operator check](https://github.com/tailscale/tailscale/blob/v1.106.7/ipn/ipnserver/server.go#L336-L354) controls write access. Leaving the agent out does not prevent this dial. For a [Tailscale route](https://github.com/tailscale/tailscale/blob/v1.106.7/net/tsdial/tsdial.go#L704-L722), root's daemon opens the TCP connection. That includes peers and accepted subnet routes, subject to the box's [tailnet policy](https://tailscale.com/docs/features/access-control). For an address outside those routes, the daemon tells the [client](https://github.com/tailscale/tailscale/blob/v1.106.7/client/local/local.go#L1110-L1152) to connect as the caller. Before 1.98 the daemon could also dial ordinary LAN, SSH and metadata addresses. Apply does not upgrade an existing installation. Check with `tailscale version` and upgrade with `sudo apt-get update && sudo apt-get install --only-upgrade tailscale`.
- **Mounted shares.** Kernel clients for NFS and CIFS can use sockets outside the account's ownership. The rule does not revoke access to mounted files. Check mount permissions and server access separately.
- **Routed IPv6.** Global IPv6 addresses on another home network reached through the router stay reachable. Only directly connected public prefixes count as local.
- **Azure.** The [platform address](https://learn.microsoft.com/en-us/azure/virtual-network/what-is-ip-address-168-63-129-16) `168.63.129.16` stays reachable. The link-local metadata rule does not cover it.
- **NAT64.** keelbox checks the IPv6 destination before translation. It has no special rule for `64:ff9b::/96`. [RFC 6052](https://www.rfc-editor.org/rfc/rfc6052.html#section-3.1) requires translators to drop non-global IPv4 destinations under that prefix. A network-specific prefix or a translator that ignores this requirement can expose private IPv4 services.
- **A router's public address.** A router can forward a connection back to a LAN device. The SSH check covers only recorded address and port pairs.
- **Package downloads.** Root keeps its access. Apt normally downloads as `_apt`, so a private mirror or proxy can stop working. When standard apt sources or proxy settings name a private IP address, keelbox suggests an exception such as `keelbox network acme --allow 192.168.1.8:3142`. That opens the port to every account.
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

Live status reads the events as the agent and checks the CLI, process ID, start ticks and event time. An agent can invent or suppress its own state. The status probe reads process names, project names and tmux window IDs. It reads no command arguments or pane text.

The agent's CLIs report events by appending to a file in its home. Root takes only known agent event kinds with checked fields, and sets the source, level and box, so the agent cannot raise keelbox's own alerts. Agent events are capped at one per session and kind every two minutes, 30 an hour and 100 a day, then one notice an hour. They are titled with the agent CLI and carry the agent's text only with `notify.agent_text`, quoted and at most 200 characters. The queue is root-only, and reading a flood costs root at most 2 MiB every 5 seconds.

Claude Code and Codex hooks use administrator settings in `/etc/claude-code` and `/etc/codex`. Antigravity and OpenCode hooks run from the agent's home. In `auto`, keelbox leaves OpenCode's permission decisions intact, including saved approvals. The agent can change them or replace a CLI. Neither forwards message text. Channel secrets are root-only, in `/etc/keelbox/notify/`, and never in arguments, environment, output, the logbook or an error. Plain `http://` goes only to loopback or the tailnet, and keelbox sends to a port on the box only when root, a system account or the admin owns the socket.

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

A fresh UFW denies inbound traffic except SSH, the tailnet and the ports in `host.firewall.allow`, which it admits only from private ranges or the network the entry names. A cloud box also sits behind the cloud's firewall, which admits only SSH and Tailscale's UDP 41641: a Cloud Firewall on Hetzner and DigitalOcean, the instance firewall on AWS Lightsail, and two rules on the box's network tag on Google Cloud. Rootless ports are ordinary sockets behind UFW. Doctor checks the live UFW policy, boot enablement of `ufw.service` and, from your computer, the cloud firewall.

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

Review lists possible DNAT cuts through `br0` and other unlisted bridges under **Cuts off**. RETURN hands traffic back to the remaining rules. Docker's chains, UFW's forwarding rules and the FORWARD policy still decide whether it passes.

**Custom Docker bridges** need attention. A new bridge matching a return pattern can expose published ports until discovery. Direct routing to container addresses skips DNAT altogether. Use 1 to 15 ASCII letters, digits, dots, underscores or hyphens. After creating a network, run `sudo systemctl restart keelbox-docker-guard` before publishing or enabling direct routes. With `internet-only`, run `keelbox apply acme` before starting containers. A new custom name can miss outbound filtering until apply or the next watch refresh. Doctor names a bridge missing its drop. The next apply refreshes the guard.

If a Docker network shares your LAN bridge (for example, `br0`), `internet-only` also filters LAN traffic entering through that bridge. It refuses connections forwarded to VMs on private addresses on other interfaces unless you [allow the destination](guides/limit-what-a-box-can-reach.md#make-one-exception).

Before Docker starts, the guard uses the last successful bridge list. It refreshes the list afterwards, keeping the old one if discovery fails. Without a saved list only the prefixes and DNAT rules apply. Docker 29 reinstalls its jump from FORWARD before restarting containers. This leaves a gap for containers kept running with live restore. An early failure lets Docker start and can leave ports open until the second pass.

Doctor checks for early failure, the jumps and the drops, reading each chain separately. A direct `ACCEPT` in `FORWARD` before `DOCKER-USER` bypasses the guard for matching traffic. Doctor fails on an unconditional acceptance. It ignores rules limited to `RELATED,ESTABLISHED` in either order and warns on other conditional acceptances. It does not follow jumps into other chains such as `ts-forward`. Native rules in unrelated chains can prevent a whole-table listing. Lock timeouts and incompatible chains fail the check. If the guard skips unavailable IPv6 filtering, doctor warns unless the host disables IPv6 or Docker disables `ip6tables`. Doctor reports `iptables` or `ip6tables` set to false in `/etc/docker/daemon.json`. With Docker's [native nftables backend](https://docs.docker.com/engine/network/firewall-nftables/), supply your own forwarding rules.

Just the basics installs no guard. With `runtime.docker: false`, apply still updates the guard while its unit is enabled, and doctor checks it. A unit you disabled stays off. If you remove Docker, follow doctor's command to disable both guard units, clear the rules and delete the script.

With Ubuntu's defaults, UFW reload, disable and enable keep the guard. In `/etc/default/ufw`, `MANAGE_BUILTINS=yes` can flush both families and `IPV6=no` can replace IPv6 rules. After a flush, run `sudo systemctl restart docker` to rebuild the chains. Containers without a restart policy stay stopped.

keelbox checks ordered inbound UFW rules for the client's address family, including interface prefixes. Forwarding rules cannot admit logins. SSH limits and source or interface restrictions stay. Rules without ports count except on loopback, local virtual interfaces and their subnets. `ip -o addr show` includes the owner's `tailscale0`. Restricted outbound defaults or persistent firewall packages stop setup. Disabling UFW management skips installation. Ranges and [service presets](reference/services.md) exclude SSH.

[Review](guides/machine-in-use.md#routed-traffic) checks interface names, addresses and IPv4 and IPv6 default routes before enabling UFW. A bridge carrying a default route counts as an uplink. If UFW could block guest or VPN traffic, Review asks and suggests routing rules.

For two or more other interfaces, Review asks unless Docker or Tailscale could explain forwarding. In that case, if Review finds a default route, it names interfaces without one and warns about routed traffic without asking or suggesting a command.

Existing inbound restrictions still apply. Pressing Enter in `up` skips ports and services with a network refusal or only a limited permission. A ban on one address alone leaves the default unchanged. Review counts a general permission after such a ban as reachable. This estimate of service access does not change the SSH checks.

Enabling UFW or switching to default deny requires consent for lost SSH access. Removing a managed rule for a previous port also needs consent if another sshd or dropbear still listens there. With global IPv6 outside local virtual interfaces, local setup checks both families on each SSH port, even at the console. It reports disabled IPv6 or a missing owner rule and restores missing keelbox rules. UFW admits loopback. Remote setup stops for a blocked client or IPv6 without `IPV6=yes`.

On Google Cloud, rules with a priority number below 901 and organisation or network policies can admit more. Doctor checks rules only. On DigitalOcean and AWS the cloud firewall arrives seconds after a new server starts ([below](#the-clouds-firewall-on-a-new-server)).

### SSH

Before reusing an account, keelbox asks for [separate approval](guides/machine-in-use.md#existing-accounts). It reads `~/.ssh/authorized_keys` and `authorized_keys2` as that account, up to 256 KiB each. Check other key sources, certificates and custom SSH paths yourself. Anyone who can log in as the admin gets passwordless sudo. Local setup lists the login and fingerprints when copying keys to both accounts.

Root records each approved or created account by role, name and UID. For upgrades it checks root's applied config. Without either record it accepts exact root-owned 0.7.0 sudoers or agent SSH settings. Recreating an account with the same name and UID can inherit that choice.

keelbox checks login lists and authentication for the admin and agents with SSH keys. Remote runs use `sshd -T -C` with session addresses and port. Local runs and scheduled doctor use global settings. Omission from `AllowUsers` stops setup for the admin and warns for the agent. Required challenges stop batch SSH even with `--adopt`. Dropping an optional second factor needs consent.

Local `SSH_CONNECTION` serves only UFW checks. It proves no outside admin or tailnet login. Local plan and apply use the client address only under root's `sshd`, `sshd-session`, `sshd-auth`, `dropbear` or `tailscaled`. Loopback, or the machine's own address, identifies only the last hop of `ssh localhost` or a tunnel. It leaves the client unknown, as do a missing address under an SSH monitor and an inherited address without one. Setup stops for an unknown client if public SSH would newly close, enabling UFW or switching to default deny could block SSH, or a managed rule that could admit SSH would be removed or replaced. Removing an unrelated port such as 8080 alone does not trigger this check. Neither the review nor `--adopt` overrides the stop.

With no `SSH_CONNECTION`, keelbox follows its parent chain in one `ps` snapshot. It recognises root's `login` (text or serial console), `lxd-agent`, `incus-agent` or `qemu-ga` directly under PID 1. A process other than PID 1 with parent zero indicates a command from a container host. A web terminal can start `login`. Desktop terminals can run under the same user manager as remote desktops. Neither identifies a local login. Recognised terminal servers and remote editors, incomplete or cyclic chains and a chain ending at PID 1 alone leave the client unknown.

Before tightening UFW for an unknown client, keelbox also checks the inherited SSH port and other `sshd` and `dropbear` listeners in the inventory or `ss -Hltunp`. These extra ports must remain open to all clients. keelbox never opens a port on this evidence. Users can change process names, and a server started at a console can still look local when used remotely. Unit tests check the parent chains and firewall decisions. The VM test covers tmux, zellij and dtach.

The remote script and detached apply unit pass the connection explicitly. Tailscale SSH bypasses UFW's port 22 rules while `tailscaled` handles the session. Check another way in before stopping Tailscale. Ordinary SSH over the tailnet still uses the host firewall.

Local setup checks `ssh.socket`, `ssh.service` and listening sshd processes. With no listener, it writes key-only settings before apt can start OpenSSH Server, including after an interrupted installation. The marked file persists across retries. If `/etc/ssh/sshd_config` remains, setup checks that its first directive is `Include /etc/ssh/sshd_config.d/*.conf`. Before first start, setup stops for additional includes or password settings that could override the drop-in. On an existing server, password and root logins can continue until an apply over SSH as the admin with sudo. The configured login stays. Switch it to the admin to retire it. Doctor checks effective settings with `sshd -T`. An active `ssh.socket` supplies the listening ports. Otherwise keelbox uses the expanded `ListenAddress` or `Port` values. It includes the incoming port and stops on unreadable settings.

After an admin apply over Tailscale, keelbox can remove its public UFW and cloud SSH rules. In `auto` and `closed`, sshd then allows only the tailnet and loopback. In `lan`, private sources can also log in.

In `auto`, an apply from outside the tailnet reopens SSH to the internet, including a LAN apply after switching from `lan`. Plan and apply report this change without asking for consent. In `lan`, an outside apply also reopens SSH unless both ends use private addresses, the tailnet proof still holds and the remaining firewall rules admit this client and port. In `closed` a valid proof keeps SSH closed. `open` removes that restriction. Your UFW rules still apply. Doctor warns when they admit traffic where sshd refuses logins. Local VM and Hetzner tests exercise closure. AWS, DigitalOcean and Google Cloud tests use a fake CLI.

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

keelbox escapes control characters and bidirectional overrides in agent text it prints, such as session names. Unit tests and the end-to-end test check that this text cannot clear your screen, change its title or write to your clipboard.

While you are attached, a program in the agent's panes can write to your clipboard if your terminal accepts OSC 52. keelbox sets `set-clipboard on` in tmux so you can copy from those panes. Check what you paste before running it.

### Faked or hidden power events

The clean-shutdown marker and power state are in `/var/lib/keelbox/power/`, which only root can write, so the agent can neither hide nor invent an unclean shutdown. Doctor does not check it; the end-to-end test checks that a hard reset is recorded and a clean restart is not.

### The agent starving the box's other services

Every agent process, rootless Docker included, runs in one systemd slice with a memory ceiling (90% of RAM unless `users.agent.limits.memory` says otherwise), lower CPU and IO weight than system services, and a CPU quota with `users.agent.limits.cpu`, in root-owned drop-ins. At the ceiling the kernel stops one agent process and the watch run raises `out-of-memory`. apply denies the agent cron and at, which would run jobs outside the slice. Checked by doctor (`agent-limits`), tests against a simulated box and the end-to-end test.

Doctor checks the running slice's memory, swap and CPU limits. Where readable, it checks the slow-down mark on `app.slice`. A mark on the account slice belongs to the owner. The last drop-in to set each property wins. Doctor names the file and warns if it overrides a keelbox setting. A stale drop-in gives a warning. An unexplained mismatch or missing memory controller fails the check.

In containers keelbox calculates byte limits from the smaller of `MemTotal` and `/sys/fs/cgroup/memory.max`. Root reads that fixed file with `cat` because the container's cgroup root is never delegated. Where root's path check refuses the cgroup tree, doctor asks the system manager for the account limits. It warns if they are unreadable. An active slice with `MemoryCurrent=[not set]` lacks memory control. Throttling counts and `out-of-memory` alerts need access to the cgroup counters.

After [a resize](guides/resize-park-resume.md#when-you-resize-the-machine-yourself), the watch run can update only the agent slice, its work-slice marks and the primer for the new size. It waits only for a lower ceiling controlled by keelbox, allowing for rounding and small RAM changes. The watch run waits for 10% free under the new ceiling, discounting reclaimable file cache but counting shmem. It may read cache figures as the agent for this wait. Apply or a reload of a percentage can lower the ceiling sooner and stop work.

The agent can raise the `MemoryHigh` slow-down mark below a configured ceiling, but not the ceiling, quota or weights. With `limits: {memory: none}` alone, keelbox removes its limits. Other drop-ins still apply. IO weight needs the `bfq` scheduler. The limits do not cover system Docker's containers, other accounts or package installs.

### Tampered downloads

Docker, Tailscale and GitHub CLI come from apt repositories whose signing keys are pinned by fingerprint in the [release manifest](reference/release.md#release-manifest). When checking a keyring on disk or installing a download, keelbox requires the current primary key and rejects any unlisted primary. GitHub's previous key may accompany its current one. mise, Caddy and restic are checked against checksums in the manifest, taken from Caddy's Sigstore-signed checksums, restic's GPG-signed `SHA256SUMS` and mise's GPG-signed `SHASUMS256.asc`. Node and pnpm are pinned by version and come through mise, which checks Node's signed `SHASUMS256` and pnpm's GitHub attestations. Claude Code and Codex use current vendor installers over HTTPS. For Antigravity and OpenCode, apply checks initial and replacement archives against the vendors' SHA-512 and SHA-256 respectively in keelbox's manifest. Each CLI manages later updates.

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

Every process the agent starts, whatever mode its CLI runs in, runs as the agent account, with its own rootless Docker, under the network rule and the memory ceiling. Unless the agent has root, through `full` or another grant, these limits stand between it and root, the admin account and the box's services. The agent can read and change its own files, projects and sign-ins and send them to the internet.

A CLI's sandbox works inside the agent account, one command at a time. It runs the commands the CLI starts under bwrap, limits their writes to the workspace, and controls their network access. It can stop a command changing the agent's other projects or settings, or reaching the internet. It covers only the commands it runs, and each CLI has modes and flags that turn it off.

| What | keelbox, for every process the agent runs | A CLI's sandbox, for the commands it covers |
|---|---|---|
| sudo, the system Docker socket, writing root's files | Outside `full`, apply and doctor check sudo grants, privileged groups and socket access whether or not keelbox manages Docker. A process retaining `docker` can still open the socket. | A later grant can change the agent's rights. |
| SSH to the box, cloud metadata | refused by the [network rule](#the-agents-network-rule) | as the CLI's network setting decides |
| Other outbound traffic | as `host.firewall.outbound` decides | as the CLI's network setting decides |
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
| `~/.codex/AGENTS.md` | Codex reads the primer through a link or a marked block. Doctor warns about other replacements and apply keeps them. Codex reads `~/.codex/AGENTS.override.md` instead when it is non-empty. Doctor warns (`codex-override`) when that file lacks the primer. |
| `~/.claude/settings.json`, `~/.claude.json`, `~/.codex/config.toml` | The CLIs' own settings: permission mode, sandbox, hooks, MCP servers, and the folders Claude Code trusts. Not checked. |
| [Personal settings](guides/agents-here.md#your-personal-settings) | The agent can read and edit the files and their backups. Doctor does not check the imported text, MCP servers or plugins. |
| `~/.claude/skills/`, `~/.agents/skills/`, `~/.codex/skills/` | Skills, including those `keelbox skills` copies. Not checked. |
| `~/.gemini/AGENTS.md`, `~/.config/opencode/AGENTS.md` | Antigravity and OpenCode read the primer through links or marked blocks. Doctor warns about other replacements. |
| `~/.local/bin/agy`, `~/.gemini/config/hooks.json`, `~/.config/opencode/plugins/keelbox.js` | Doctor checks the launcher, the `Managed by keelbox` entry in Google's hook file and the [permission defaults](guides/work-on-the-box.md#agent-permissions) on disk. The agent can bypass them or change settings for a session. |
| `~/.local/bin/claude`, `codex`, `opencode` and `~/.local/share/keelbox/antigravity/agy` | The CLIs themselves. A CLI the agent replaced can skip the managed hooks. |
| Every file in `~/projects`, or the folder `sessions.remote_control.directory` names | A project's `AGENTS.md` and `CLAUDE.md`, Claude Code's `.claude/settings.json` and `.mcp.json`, Codex's `.codex/config.toml`. Not checked. |

The primer is one instruction file among several, and a project's files can contradict it. Its rules guide the model; keelbox enforces only what [what is enforced](#what-is-enforced-and-how-it-is-checked) lists.

### Personal settings from your computer

`settings` offers settings only for agents listed in the box config. It checks command names and paths on the box as the agent. It replaces MCP headers, environment values, unknown option values and suspect URLs with placeholders. It leaves servers with private box values alone.

Arguments mixing letters and digits also get placeholders unless they look like paths, versioned packages, addresses or recognised names. After `--host`, `settings` recognises lower-case hostnames of up to 15 characters. It recognises lower-case package names like `context7-mcp` in these positions.

- `npx` and `bunx` take a name first or after `-y`, `--yes` or `--package`.
- `uvx` takes a name first, as the value of `--from` or immediately after that value.
- `pnpm dlx` takes a name first.
- `python`, `python3` and versions such as `python3.13` take a module name after `-m`.

`settings` checks names and scans for credential assignments, passwords in tables, keys and tokens in prose, key patterns and credential URLs. When a credential label ends a line, it skips blank lines and checks up to 20 lines. It stops at the next blank line or, inside a code fence, at the closing fence. It looks past Markdown and comment marks, lone brackets, option names and variable names such as `GITHUB_TOKEN`. It flags a lone word or quoted phrase on the first remaining line. In that block and in cells beside or below a credential heading, it flags a first word or quoted value with a letter next to a digit. The `settings` text check can miss secrets. `settings` rejects shell substitutions, hooks and permission grants. Flagged documents require individual selection and travel in full.

`skills` checks every file for known key formats, including binary files. In text it also looks for private keys, logins in URLs and literal values that look like secrets. It flags credential filenames such as `.env`, `auth.json` and `credentials.json`, and a `SKILL.md` with hooks or shell substitutions, which run commands when the skill is used. A flagged file goes only if you choose it, and an incomplete skill only if you agree. `allowed-tools` is copied and pre-approves those tools while the skill runs.

Tests plant credentials and check previews and transfers. Read files yourself. The checks can miss secrets and the agent can send anything you supply elsewhere.

The agent's vendor CLI installs each chosen plugin by name. Its source can change and the plugin may run commands or bring its own hooks. Check each source before accepting. The previous file stays beside the new one and may hold credentials that were already on the box.

### A repository with hostile instructions

`keelbox bring` gives the agent the selected files and Git history. It checks names, including credential folders, and can miss secrets. Review flagged source and documentation before confirming. Source like `secrets.sh` and tracked files like `tokens/colors.json` follow the box's umask. The receiver limits sensitive files and untracked files sent with `--include` to their owner. Locally and over SSH, root checks the box, agent and projects directory against the applied config. The receiver runs as the agent, checks file hashes and refuses an existing destination.

For ignored files you explicitly include in a repository, the receiver adds exact paths to `.git/info/exclude`. This keeps those files out of ordinary `git add -A`. The agent can still read them, force an add or change the ignore rules.

A repository the agent clones can carry an `AGENTS.md` or `CLAUDE.md` with instructions, and files that run commands as the agent: hooks, the `env` block and helper commands such as `apiKeyHelper` in Claude Code's `.claude/settings.json`, its skills' hooks and pre-approved tools, servers in `.mcp.json`, and, once Codex trusts the project, the config, hooks and rules in its `.codex/` folder. Each CLI decides which of these take effect before you trust the folder.

As of December 2026, Anthropic documents that Remote Control does not ask before it uses a repository's files. A session started in a folder inside the one `claude remote-control` serves is treated like `claude -p` unless you trusted that folder or its repository: the repository's hooks, `env` block and helper commands, and its skills' hooks and pre-approved tools, are used, and its `.mcp.json` servers are connected without asking. A terminal session in the same repository asks first. keelbox's Remote Control serves `~/projects`, or the folder `sessions.remote_control.directory` names, so this holds for any repository there that you have not trusted. keelbox does not stop that. Anthropic's page [what runs before you trust a folder](https://code.claude.com/docs/en/permissions#what-runs-before-you-trust-a-folder) has the detail.

With Remote Control on, you trusted its folder, `~/projects` unless `sessions.remote_control.directory` says otherwise, at its first run. That trust also covers each folder in it that is not a repository: a terminal session there uses the folder's hooks, `env` block and helper commands, and its skills' hooks and pre-approved tools, without asking, and a Remote Control session there also connects its `.mcp.json` servers without asking. Doctor does not check such folders. Keep code you have not read in a repository of its own, or outside that folder.

With Remote Control on, doctor's `remote-control-trust` check runs as the agent and looks for repositories up to three folders down, skipping hidden folders, `node_modules` and links. It looks for repositories whose trust flag in `~/.claude.json` is not set and that have, in their own folder or up to two levels inside, a `.mcp.json`, a skill in `.claude/skills`, or a `.claude/settings.json` or `.claude/settings.local.json` with hooks, an `env` block or a command such as `apiKeyHelper`, and names up to five of them and counts the rest. It says when it could not check. It does not read instruction files or `.codex/`, and does not check folders that are not repositories, or repositories inside a repository, such as submodules, which Claude Code trusts separately. The agent can change everything it reads, so the warning is advice for you, not a limit on the agent.

keelbox does not read or filter these files. Instructions or commands from them can do what the agent can:

- read the agent's code and tokens and send them out;
- change any file the agent owns, including its other projects and the user-level instructions and settings above, so that the change carries into later sessions and other projects on the box;
- with `auto`, have packages installed that pass root's checks;
- reach the tailnet and anything the agent's tokens reach.

Without root access, through `full` or another sudo grant, they cannot change the root-owned primer or policy files, or get past the [account limits](#what-is-enforced-and-how-it-is-checked). Apply, network edits and confirmed resizes refresh complete primer blocks and restore missing links as the agent. Apply also restores Claude Code's import. Other edits remain.

Before an agent works in a repository you did not write:

- Read its instruction files and every `.claude/`, `.mcp.json` and `.codex/` in it, subfolders included. Trust the folder in a CLI only after that.
- Before a Remote Control session in it, trust it on the box: run `keelbox ssh acme`, then `cd ~/projects/NAME && claude`, and answer yes. Doctor then stops naming it. Trust each submodule the same way.
- Keep Remote Control off on a box that works on code you have not read.

`manual` stops package installs you have not approved, and tokens scoped to the repositories the agent needs limit what it can reach.

## What keelbox does not defend against

The network rule's gaps are listed [with the rule](#the-agents-network-rule).

### The agent's reach

- **Leaks.** Even with `internet-only`, the agent can send anything it can read to the internet.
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
- **Remote Control.** With `sessions.remote_control.enabled`, anyone signed in to your claude.ai account can run commands as the agent from anywhere, and session content passes through Anthropic. While connected, [Anthropic stores the transcript](https://code.claude.com/docs/en/remote-control), including messages, replies and tool activity. At `keelbox login`, keelbox reads only two yes/no flags from the agent's `~/.claude.json`, by exit code, and answers neither of Claude Code's first-run questions. During that first run a script on the box passes Claude Code's errors to your terminal until both flags are yes, then drops them; it does not inspect or keep them. A session started in a repository inside the Remote Control folder, when you have not trusted that repository, runs its hooks and connects its `.mcp.json` servers without asking, and doctor names such repositories: [a repository with hostile instructions](#a-repository-with-hostile-instructions).

### A parked box's snapshot

`keelbox park`, and an AWS `keelbox resize` for its few minutes, keep the whole disk as a snapshot in the cloud account: the agent's sign-ins, your keys and tokens, the host keys, the Tailscale identity, and the backup and notification secrets. keelbox does not encrypt it, and anyone who can read snapshots in the account can make a server from it. It stays until `keelbox resume` has applied the box or `keelbox destroy` deletes it. Parking revokes nothing.

keelbox deletes the server only once the snapshot is complete, and touches only servers and snapshots labelled for the box, snapshots only with the `keelbox-parked` marker. A resume adds no usable login: a key the cloud requires goes to root, which sshd refuses, or on AWS to the locked `ubuntu`. The resumed server keeps its host keys, hostname and accounts, and gets the box's firewall before `resume` goes on. On AWS that relies on `/etc/cloud/cloud.cfg.d/99-keelbox.cfg` on the disk, and `resize` and `park` stop before any change without it. Checked by tests against a fake of each cloud and the end-to-end test on each cloud.

### A local VM

Lima runs in plain mode. It shares no host folders, SSH agent or proxy settings. A single SSH forward listens on the host's `127.0.0.1`. Any local program can connect and must pass sshd's key check. keelbox reads the guest's host keys from its serial console and pins them under the VM's ID. If startup stops before the keys are saved, the next `keelbox start` reads the console again. Root in the VM chooses what the console says.

Only the pinned admin connection can set idle shutdown through `keelbox pool`. The guest watch checks the instance ID in the root-owned setting against the boot marker. It reads logind’s session starts from the journal and checks activity again before poweroff. It checks real and effective user IDs, the agent and admin systemd slices and children of tmux pane shells, including jobs running as root. It ignores known session and Docker helpers. Users control process names and tmux output. They can keep a VM awake, and other system services can go unnoticed. A failed conversation search prevents idle shutdown. For update reboots, only evidence of activity delays the reboot.

During a reboot or idle shutdown, keelbox waits up to five minutes for SSH or for Lima to report the VM stopped. After that, a listening port will do even without an SSH greeting. Connections still require the pinned host key. Only a memory budget enables wake on attach. Unit tests cover the marker, activity and wait checks. The VM test checks idle shutdown and wake on attach.

On macOS Lima disables host loopback access. On Linux keelbox replaces QEMU's default network with a private socket to passt. IPv4 only, no gateway mapping and no UDP forwards. keelbox requires passt dated 2024-12-11 or later to drop packets addressed directly to loopback or `0.0.0.0`. The guest gets an upstream DNS resolver without the host's search domains.

The VM tests check that the guest cannot reach a loopback listener through its gateway, that no host folder or SSH agent is shared and that a guest dev server stays off host loopback. On Linux the test also sends TCP and UDP from guest root over the VM's network interface to the gateway, `127.0.0.1` and `0.0.0.0` and checks both listeners on the host.

- **The VM can reach the addresses the host reaches** except host loopback. That includes the internet, LAN, tailnet and services on the host's LAN address, even those listening on all interfaces. The [agent's network rule](#the-agents-network-rule) blocks SSH over TCP back to the box and access to cloud metadata. In `open` mode it leaves the LAN reachable. Use [internet-only](guides/limit-what-a-box-can-reach.md) to limit access.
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

- The [logbook](reference/box-files.md#logbook) records changes, failures and package requests. Entries can name projects.
- `/var/lib/keelbox/status.json` lists versions, times, unit states, whether Tailscale, previews or reports are off, the agent's tmux session names and the names and git state of its projects. No URL, nothing from a credential file, and nothing the agent cannot already see.
- `/var/lib/keelbox/installs/`: the permissions mode, the agent's requests and reasons, what was installed, and root's reason for a refusal, with apt's error lines for a failed install.
- The status line, welcome and `Ctrl-b g` status in the agent's tmux draw on files and a `PATH` the agent can change. When the welcome says "an account keelbox gives no sudo", run `keelbox doctor acme` to check for other grants.

Run logs in `/var/lib/keelbox/runs/` hold no secrets. Root and the `sudo` group can read them.

### Secrets in transit

A command from your computer uploads secrets (the Tailscale auth key, backup and channel secrets) over scp into a mode 0700 directory under `/tmp` owned by the login account, normally the admin. Root moves them to `/run/keelbox`, a root-only tmpfs, and removes the directory; if the upload fails, it is left behind. Where `/tmp` is on disk, as on Ubuntu 24.04, the secrets touch the disk. The agent cannot read the directory.

A [box file](reference/cli.md#export) contains public keys, addresses and settings. It omits provider credentials, SSH identity paths and the Tailscale join key. Backup and channel files become `on-box`. No secret is uploaded for these fields.

Import always sets `keep_on_box: true`. Root supplies omitted backup paths, exclusions, primer notes and the directory for Remote Control when enabled. An imported retention policy takes effect only after apply.

Before reusing secrets, apply, notification tests, backup and restore require a readable applied config for the same box. The repository must match. Each reused channel file must belong to the same named channel with the same type, ntfy server and Telegram chat ID. Apply checks again under its lock and refuses symlinks, empty files, modes other than 600 and owners other than root. Unit tests check these refusals. The checks do not authenticate the file or prevent other settings granting access on a later apply.

### What keelbox's hosts learn

keelbox has no telemetry. A box makes no unattended request to keelbox's hosts. Your computer reads `https://get.keelbox.dev/stable.json` for installation, explicit updates and box binary downloads. The automatic update check uses the same file.

The first eligible command at a terminal explains the check and skips it. Later commands can check at most once a day. Set `KEELBOX_NO_UPDATE_CHECK=1` or `DO_NOT_TRACK=1` to stop automatic checks. See [when the check runs](https://github.com/keelbox/keelbox/blob/main/internal/cli/updatecheck.go), [the HTTP request](https://github.com/keelbox/keelbox/blob/main/internal/release/release.go) and [the user agent](https://github.com/keelbox/keelbox/blob/main/internal/release/notice.go).

The check sends a user agent such as `keelbox/0.7.0 (darwin/arm64)`. It carries no identifier, command or box name. [Vercel sees the connecting IP address](https://vercel.com/docs/headers/request-headers#x-forwarded-for). Requests for the file can be counted by version and platform. The index is unsigned. A forged notice could show false text. The check runs no commands and installs nothing.

### What installed tools send

Set these controls **on the box**. A variable in your laptop's shell does not configure the agent account or system services. These controls concern diagnostics. An agent can still send prompts and files to its model provider.

| Tool | What leaves the box | How to turn it off and what changes |
|---|---|---|
| [Tailscale](https://tailscale.com/docs/features/logging) | The client sends logs to `log.tailscale.com`, including when connections between machines start and end. | Start `tailscaled` with `--no-logs-no-support` on each device. Tailscale cannot provide support that needs those logs. Coordination still uses [device details](https://tailscale.com/legal/privacy-policy). |
| [GitHub CLI](https://docs.github.com/en/github-cli/github-cli/github-cli-telemetry) | GitHub receives pseudonymous usage events including command and flag names, platform and a device ID. GitHub excludes Enterprise Server targets and users signed in to an Enterprise Server host. | Run `gh config set telemetry disabled` as the agent. GitHub loses those usage events. Extensions have separate controls. Use `GH_TELEMETRY=log` to inspect an invocation locally. |
| [Claude Code](https://code.claude.com/docs/en/data-usage) | With the Claude API, Anthropic and logging providers receive performance and usage metrics by default. Some configurations also send redacted errors and stack traces to an error tracking service. | Set `DISABLE_TELEMETRY=1` for metrics. This also stops feature flag checks and can disable Remote Control. `DISABLE_ERROR_REPORTING=1` stops error reports independently, keeping those checks. |
| [Codex](https://learn.chatgpt.com/docs/config-file/config-advanced#metrics) | OpenAI receives anonymous health and usage metrics, including model, version and sign-in method. | Set `enabled = false` under `[analytics]` in [`~/.codex/config.toml`](https://learn.chatgpt.com/docs/config-file/config-basic). This disables built-in analytics and Statsig metrics. Custom OpenTelemetry exports are separate. |
| [Antigravity CLI](https://antigravity.google/docs/settings/?tab=cli) | With **Enable Telemetry** on, Google collects usage data to improve Antigravity. | Switch **Enable Telemetry** off in `/config`. This stops sharing that data across the account. Google keeps it off for business accounts. |

[OpenCode](https://opencode.ai/docs/troubleshooting/#export-telemetry) documents optional log and trace export to a collector you specify. Unset `OTEL_EXPORTER_OTLP_ENDPOINT` to stop sending diagnostics there.

### What channels learn

Channels you configure receive the box name and event. Agent alerts can reveal when you work, the CLI and the project directory name. With `notify.agent_text: true`, Claude Code and Codex alerts can include up to 200 characters of message text. Box alerts can include failed check details, disk mount paths and package names.

A JSON webhook receives every field of an individual event, including the shortened session hash for agent events. A text webhook gets the rendered message. A quiet-hours digest summarises events.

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
