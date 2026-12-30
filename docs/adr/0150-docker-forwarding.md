# 0150: Leave ordinary routing to the server

Date: 2026-12-30. Status: accepted. Amends [ADR 0012](0012-rootless-docker.md) and [ADR 0038](0038-adoption-impact.md).

## Context

Docker sends forwarded traffic through `DOCKER-USER` even on a server routing for a VPN or a VM. In 0.7.0 the last rule in `KEELBOX-DOCKER` dropped every new connection left after the exceptions. Dropping every new DNAT connection instead still breaks Kubernetes Services and port forwards to guests and other machines.

Running the guard only after Docker also left published ports reachable from outside during startup. Measurements on real machines found about 10 ms on restart and up to 260 ms at boot.

## Decision

### Forwarding

Keep the returns for related and established connections, arrivals on `tailscale0`, `docker0` and `br-+`, and the source, protocol and original port exceptions in `host.firewall.allow`. Drop other new connections leaving through `docker+`, `br-+` or a bridge name discovered on the system daemon. These drops precede all outgoing interface exceptions, including when a Docker bridge is named `lxdbr7`.

For remaining new DNAT connections return on the following interfaces. A trailing `+` means a prefix. The names are conventions. They do not establish who created an interface.

| Interfaces | Basis |
|---|---|
| `en+`, `eth+`, `wl+`, `ww+`, `bond+` | [systemd naming](https://www.freedesktop.org/software/systemd/man/latest/systemd.net-naming-scheme.html) and [Linux Ethernet bonding](https://docs.kernel.org/networking/bonding.html) |
| `wg+`, `tun+`, `tap+`, `ppp+`, `tailscale+`, `zt+` | [WireGuard](https://www.wireguard.com/quickstart/), [Linux TUN/TAP](https://www.kernel.org/doc/html/latest/networking/tuntap.html), [pppd](https://github.com/ppp-project/ppp/blob/master/pppd/pppd.8), [Tailscale](https://tailscale.com/blog/2021-05-life-of-a-packet), [ZeroTier](https://docs.zerotier.com/route-between-phys-and-virt/) |
| `cni+`, `flannel+`, `kube+` | [CNI bridge](https://www.cni.dev/plugins/current/main/bridge/), [Flannel backends](https://github.com/flannel-io/flannel/blob/master/Documentation/backends.md), [kube-proxy's kube-ipvs0](https://github.com/kubernetes/kubernetes/blob/master/pkg/proxy/ipvs/proxier.go) |
| `cali+`, `vxlan.calico`, `vxlan-v6.calico`, `wireguard.cali`, `cilium+`, `lxc+` | [Calico](https://docs.tigera.io/calico/latest/operations/troubleshoot/troubleshooting) also uses `tunl` and `wg-v6.cali`, already covered above. Cilium uses [host interfaces](https://docs.cilium.io/en/stable/helm-reference/) and [per-pod links](https://docs.cilium.io/en/stable/network/concepts/routing/). |
| `virbr+`, `vnet+`, `lxdbr+`, `incusbr+`, `vmbr+` | libvirt [bridges](https://libvirt.org/formatnetwork.html) and [guest devices](https://libvirt.org/formatdomain.html), [LXD](https://github.com/canonical/lxd/blob/main/doc/howto/network_bridge_firewalld.md), [Incus](https://linuxcontainers.org/incus/docs/main/howto/initialize/), [Proxmox VE](https://pve.proxmox.com/pve-docs/pve-admin-guide.html#sysadmin_network_configuration) |

Drop remaining new DNAT connections. Require [both matches](https://man7.org/linux/man-pages/man8/iptables.8.html) in `-m conntrack --ctstate NEW -m conntrack --ctstate DNAT`. A comma would match either state. This last drop covers a later Docker publication on an unknown bridge. All other forwarding falls through. RETURN hands the packet back to the remaining rules in `DOCKER-USER`, Docker's chains and the host's forwarding rules, including UFW and the FORWARD policy.

A bridge with a returned name created after discovery can expose published ports until the guard runs again. [Direct routing](https://docs.docker.com/engine/network/port-publishing/#gateway-modes) skips DNAT on any bridge. Refresh the guard after creating a custom bridge, before publishing or routing to it. The two Docker prefixes can also catch unrelated interfaces.

### Review

Read both NAT tables, skipping Docker's chains, local OUTPUT and explicitly exempt inputs. Ask `ip route get` once per distinct translated address, including destinations in `KUBE-*` chains. Use the same Go list as the script and give discovered Docker bridges precedence. Show up to five possible cuts plus a count of the rest, with first-apply consent. Keep unresolved destinations and failed lookups. Warn separately on unreadable NAT tables. This estimate cannot follow every chain, policy route, source restriction or native nftables rule.

### Startup

In the pinned Docker 29 series, Moby's [iptables backend](https://github.com/moby/moby/blob/docker-v29.9.3/daemon/libnetwork/firewall_linux.go) preserves existing rules in `DOCKER-USER`. [NewChain and EnsureJumpRule](https://github.com/moby/moby/blob/docker-v29.9.3/daemon/libnetwork/iptables/iptables.go) reuse an existing chain but delete any existing jump from FORWARD and reinsert it at the head in separate commands. The [network controller](https://github.com/moby/moby/blob/docker-v29.9.3/daemon/libnetwork/controller.go) does this before [ordinary restart-policy containers start](https://github.com/moby/moby/blob/docker-v29.9.3/daemon/daemon.go#L619-L654). This order matters. It gives no continuous FORWARD hook for containers already running with live restore. Docker's native nftables backend has no such hook.

Install the script and enable the early oneshot before package installation or daemon configuration can start Docker. Docker wants the unit, so it waits for completion but can start on failure. Without `RemainAfterExit` the oneshot runs again on restart. Keep normal service dependencies and order it after `ufw.service` and before `docker.service`. UFW runs before `network-pre.target`. No Docker port needs this guard before the network is configured, and forcing it ahead of that target could introduce a cycle with normal boot and mounting `/var`.

The early pass never contacts Docker. It reads the last complete discovery from root's mode 0600 `/var/lib/keelbox/docker-bridges`. The later pass discovers bridges through the system socket and atomically replaces that file, including on an empty result. A failed list or inspect retains the cache. Both passes validate names as 1 to 15 ASCII letters, digits, dots, underscores or hyphens. With no cache the Docker prefixes and DNAT rules still apply.

Both passes create a missing `DOCKER-USER` in each family. Only Docker hooks it into FORWARD, so a new chain without Docker is inert. [Restore with --noflush](https://man7.org/linux/man-pages/man8/iptables-restore.8.html) replaces only our chain and repairs the first jump in the same transaction. On a box with Docker running, the script's change hook starts or refreshes the guard without restarting Docker. This also saves custom names before adoption can restart the daemon. The later service remains tied to Docker and repairs an early failure. Doctor reports the failure even after repair, checks both FORWARD jumps, the first rule in both user chains and the bridge and DNAT drops.

Ubuntu's `ufw-init-functions` with `MANAGE_BUILTINS=no` and `IPV6=yes` keeps other chains across reload, disable and enable. `MANAGE_BUILTINS=yes` flushes built-in chains. `IPV6=no` can replace the IPv6 filter table. Restart Docker to restore its hooks and both guards after such a flush.

On removal delete our jump and chain. A per-family marker under `/run` records creation of `DOCKER-USER` this boot. Only try to delete a marked chain. The kernel refuses deletion while it contains rules or has references.

## Checks

The sim covers upgrade, Review, SSH advice and doctor. A shell test with stand-ins checks both restore transactions, ordering, cache permissions and validation, failed discovery and removal. The LXD test `TestExistingRouter` checks routing, two port forwards, UFW operations and Docker publications through restart and after reboot. Only a real machine can establish the actual startup timing.
