# 0150: Leave ordinary routing to the server

Date: 2026-12-30. Status: accepted. Amends [ADR 0012](0012-rootless-docker.md) and [ADR 0038](0038-adoption-impact.md).

## Context

Docker sends forwarded traffic through `DOCKER-USER` even on a server routing for a VPN or a VM. In 0.7.0 the last rule in `KEELBOX-DOCKER` dropped every new connection left after the exceptions. Dropping every new DNAT connection instead still breaks Kubernetes Services and port forwards to guests and other machines.

Running the guard only after Docker also left published ports reachable from outside during startup. Measurements on real machines found about 10 ms on restart and up to 260 ms at boot.

## Decision

### Forwarding

Keep the returns for related and established connections, arrivals on `tailscale0`, `docker0` and `br-+`, and the source, protocol and original port exceptions in `host.firewall.allow`. Drop other new connections leaving through `docker+`, `br-+` or a bridge name discovered on the system daemon. Precede each named drop with `-i NAME -o NAME -j RETURN` so containers on that bridge can talk when `bridge-nf-call-iptables=1`. An input-only return would also exempt traffic to other bridges. Ordinary outbound connections match no drop.

For remaining new DNAT connections return on the following interfaces. A trailing `+` means a prefix. The names are conventions. They do not establish who created an interface.

| Interfaces | Basis |
|---|---|
| `eno+`, `enp+`, `ens+`, `enx+`, `enP+`, `end+`, `enX+`, `enu+`, `eth0+` through `eth9+`, `wlan+`, `wlp+`, `wlo+`, `wls+`, `wlx+`, `wwan+`, `wwp+`, `wwo+`, `wws+`, `wwx+`, `bond+` | [systemd naming](https://www.freedesktop.org/software/systemd/man/latest/systemd.net-naming-scheme.html) and [Linux Ethernet bonding](https://docs.kernel.org/networking/bonding.html) |
| `wg+`, `tun+`, `tap+`, `ppp+`, `tailscale+`, `zt+` | [WireGuard](https://www.wireguard.com/quickstart/), [Linux TUN/TAP](https://www.kernel.org/doc/html/latest/networking/tuntap.html), [pppd](https://github.com/ppp-project/ppp/blob/master/pppd/pppd.8), [Tailscale](https://tailscale.com/blog/2021-05-life-of-a-packet), [ZeroTier](https://docs.zerotier.com/route-between-phys-and-virt/) |
| `cni+`, `flannel+`, `kube+` | [CNI bridge](https://www.cni.dev/plugins/current/main/bridge/), [Flannel backends](https://github.com/flannel-io/flannel/blob/master/Documentation/backends.md), [kube-proxy's kube-ipvs0](https://github.com/kubernetes/kubernetes/blob/master/pkg/proxy/ipvs/proxier.go) |
| `cali+`, `vxlan.calico`, `vxlan-v6.calico`, `wireguard.cali`, `cilium+`, `lxc+` | [Calico](https://docs.tigera.io/calico/latest/operations/troubleshoot/troubleshooting) also uses `tunl` and `wg-v6.cali`, already covered above. Cilium uses [host interfaces](https://docs.cilium.io/en/stable/helm-reference/) and [per-pod links](https://docs.cilium.io/en/stable/network/concepts/routing/). |
| `virbr+`, `vnet+`, `lxdbr+`, `incusbr+`, `vmbr+` | libvirt [bridges](https://libvirt.org/formatnetwork.html) and [guest devices](https://libvirt.org/formatdomain.html), [LXD](https://github.com/canonical/lxd/blob/main/doc/howto/network_bridge_firewalld.md), [Incus](https://linuxcontainers.org/incus/docs/main/howto/initialize/), [Proxmox VE](https://pve.proxmox.com/pve-docs/pve-admin-guide.html#sysadmin_network_configuration) |

Drop remaining new DNAT connections. Require [both matches](https://man7.org/linux/man-pages/man8/iptables.8.html) in `-m conntrack --ctstate NEW -m conntrack --ctstate DNAT`. A comma would match either state. This last drop covers a later Docker publication on an unknown bridge. All other forwarding falls through. RETURN hands the packet back to the remaining rules in `DOCKER-USER`, Docker's chains and the host's forwarding rules, including UFW and the FORWARD policy.

Discovered Docker bridges take precedence over these conventions, even a bridge named `lxdbr7`. A bridge with a returned name created after discovery can expose published ports until the guard runs again. [Direct routing](https://docs.docker.com/engine/network/port-publishing/#gateway-modes) skips DNAT on any bridge. Refresh the guard after creating a custom bridge, before publishing or routing to it. The two Docker prefixes can also catch unrelated interfaces.

### Internet-only

Inspect system Docker bridges even with Docker setup off. The outbound hook filters traffic entering on a custom bridge, except traffic staying on that bridge. Sharing a LAN bridge such as `br0` with Docker therefore blocks LAN connections forwarded to private VM addresses on other interfaces. Non-root host accounts need an exception for private container addresses on custom-named bridges.

Allow 20 seconds to list and inspect networks, then retry once on failure. Watch makes one 10 second attempt for both the refresh and the snapshot, leaving its one-minute unit time to undo rules that break DNS. Its next run is the retry. Interface, route and DNS discovery still get five seconds. On a second failure warn and use the same names as when Docker is stopped. Combine the guard cache, boot file and live table because the cache omits some prefixes and an interrupted update can leave different rules on disk and in the kernel. Discard retained names when `docker.service` reports `not-found`. A successful discovery replaces them, including with an empty list.

### Review

Read both NAT tables, skipping Docker's chains, local OUTPUT and explicitly exempt inputs. Ask `ip route get` once per distinct translated address, including destinations in `KUBE-*` chains. Skip `local` routes because INPUT handles delivery to the host. Use the same Go list as the script and give discovered Docker bridges precedence. Show up to five possible cuts plus a count of the rest, with first-apply consent. Keep unresolved destinations and failed lookups. Warn separately on unreadable NAT tables. This estimate misses native nftables forwards and cannot follow every chain, policy route or source restriction.

### Startup

In the pinned Docker 29 series, Moby's [iptables backend](https://github.com/moby/moby/blob/docker-v29.9.3/daemon/libnetwork/firewall_linux.go) preserves existing rules in `DOCKER-USER`. [NewChain and EnsureJumpRule](https://github.com/moby/moby/blob/docker-v29.9.3/daemon/libnetwork/iptables/iptables.go) reuse an existing chain but delete any existing jump from FORWARD and reinsert it at the head in separate commands. The [network controller](https://github.com/moby/moby/blob/docker-v29.9.3/daemon/libnetwork/controller.go) does this before [ordinary restart-policy containers start](https://github.com/moby/moby/blob/docker-v29.9.3/daemon/daemon.go#L619-L654). This order matters. It gives no continuous FORWARD hook for containers already running with live restore. Docker's native nftables backend has no such hook.

Install the script and enable the early oneshot before package installation or daemon configuration can start Docker. Docker wants the unit, so it waits for completion but can start on failure. Without `RemainAfterExit` the oneshot runs again on restart. Keep normal service dependencies and order it after `ufw.service` and before `docker.service`. UFW runs before `network-pre.target`. No Docker port needs this guard before the network is configured, and forcing it ahead of that target could introduce a cycle with normal boot and mounting `/var`.

The early pass never contacts Docker. It reads the last complete discovery from root's mode 0600 `/var/lib/keelbox/docker-bridges`. The later pass discovers bridges through the system socket and atomically replaces that file, including on an empty result. A failed list or inspect retains the cache. Both passes validate names as 1 to 15 ASCII letters, digits, dots, underscores or hyphens. With no cache the Docker prefixes and DNAT rules still apply.

Read chains individually. With iptables-nft one native rule in INPUT can make a whole-table listing fail. Both passes read `DOCKER-USER` directly, so they still guard a readable chain even if FORWARD contains a native rule. Exit 4 (including lock timeout) fails immediately. On other errors probe FORWARD. Create the missing chain only if FORWARD is readable and neither read reports incompatibility. If FORWARD is incompatible, even a successful creation would leave Docker's hook unverified. Fail that family visibly. Only an ordinary IPv6 probe failure allows skipping the family. Always try both families.

Use `-w 10` for reads, writes and [restore](https://man7.org/linux/man-pages/man8/iptables-restore.8.html). The [nft compatibility tools](https://manpages.ubuntu.com/manpages/noble/man8/xtables-nft.8.html) accept the wait without locking. Both units allow 140 seconds for up to eight lock waits and, in the later unit, two 20-second Docker calls.

Only Docker hooks `DOCKER-USER` into FORWARD, so a new chain without Docker is inert. Restore with `--noflush` replaces only our chain and repairs the first jump in the same transaction. On a box with Docker running, the script's change hook starts or refreshes the guard without restarting Docker. This also saves custom names before adoption can restart the daemon. The later service remains tied to Docker and repairs an early failure.

Doctor reports that failure even after repair. It checks the FORWARD jump, the first rule in the user chain and the bridge and DNAT drops for each family Docker manages. Report disabled families and the native nftables backend from `daemon.json`. Warn on unavailable IPv6 filtering unless the kernel disables IPv6 or `ip6tables` is false. Check live bridge names when Docker is running. A missing bridge drop makes the service step pending so apply restarts the guard alone.

With `runtime.docker: false`, keep updating the guard while its unit is enabled. Otherwise the 0.7.0 blanket drop would persist. A unit the owner disabled stays off. Leave a stopped Docker alone. Doctor checks an enabled guard and offers cleanup if the Docker unit is gone. Disable both units, run the updated script's `remove` command and delete the script.

Ubuntu's `ufw-init-functions` with `MANAGE_BUILTINS=no` and `IPV6=yes` keeps other chains across reload, disable and enable. Docker's userland proxy uses INPUT. A published port on `docker0` answered over IPv6 with UFW disabled and briefly during reload. `MANAGE_BUILTINS=yes` flushes built-in chains. `IPV6=no` can replace the IPv6 filter table. Restarting Docker restores its iptables hooks after a flush and stops containers without a restart policy.

On removal delete our jump and chain. A per-family marker under `/run` records creation of `DOCKER-USER` this boot. Only try to delete a marked chain. The kernel refuses deletion while it contains rules or has references.

Uninstall verifies the cache and markers during planning and checks again before removal. Any guard file triggers cleanup with the embedded script, even if all installed files were edited. Keep and name edited scripts and units. Check only `-S KEELBOX-DOCKER` in each family. A successful read means the chain remains. Exit 4 or an incompatible chain also stops removal. An unrelated native rule in FORWARD must not prevent a retry. If the command is missing, warn that rules may remain until reboot and continue.

## Checks

The sim covers upgrade, Review, SSH advice, doctor and idempotent bridge repair. A shell test with stand-ins checks both restore transactions, ordering, cache permissions and validation, failed reads, failed discovery and removal. The LXD test `TestExistingRouter` checks routing, two port forwards, bridge repair, same-bridge and outbound HTTP, UFW operations, Docker publications through restart and reboot, and native INPUT rules. Only a real machine can establish the actual startup timing.
