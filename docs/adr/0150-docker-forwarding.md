# 0150: Leave ordinary routing to the server

Date: 2026-12-30. Status: accepted. Amends [ADR 0012](0012-rootless-docker.md) and [ADR 0038](0038-adoption-impact.md).

## Context

Docker sends forwarded traffic through `DOCKER-USER` even on a server routing for a VPN or a VM. The last rule in `KEELBOX-DOCKER` dropped every new connection left after the exceptions. Even a server with forwarding enabled and a UFW forward policy of ACCEPT lost those routes.

## Decision

Keep the existing returns for related and established connections, `tailscale0`, `docker0`, `br-+` and the source, protocol and original port exceptions in `host.firewall.allow`. Drop new connections leaving through `docker+`, `br-+` or a bridge name read from the system daemon at guard start. Only accept names of 1 to 15 ASCII letters, digits, dots, underscores or hyphens. A prefix can also catch an unrelated interface.

Separately require [both matches](https://man7.org/linux/man-pages/man8/iptables.8.html) in `-m conntrack --ctstate NEW -m conntrack --ctstate DNAT`. A comma would accept either state for the drop. [DNAT](https://man7.org/linux/man-pages/man8/iptables-extensions.8.html) covers translated publications even on a custom bridge created later. Keep this rule and both prefixes if Docker discovery fails. [Direct routing](https://docs.docker.com/engine/network/port-publishing/#gateway-modes) skips DNAT. A custom name outside the prefixes needs successful discovery before using direct routes. Restart the guard after creating such a network. Restarting Docker also runs the guard.

A forward to another machine has the same DNAT state. Exempting addresses outside today's Docker subnets could admit a later container on one of those addresses. Keep the drop. Review lists possible forwards outside Docker's chains from each family's NAT table, with first-apply consent. It skips local OUTPUT and explicitly exempt inputs. Rule order, custom chain reachability and native nftables rules are outside this check. A failed read gets a warning, since a fresh machine may lack the tools.

Use [iptables-restore and ip6tables-restore with `--noflush`](https://man7.org/linux/man-pages/man8/iptables-restore.8.html) to replace only the declared chain and insert a missing jump at the same commit. An existing guard remains in force through the rebuild. The script's change hook restarts the active unit on upgrade. The unit, script, chain and jump keep their names.

## Checks

The sim checks upgrade and review. A shell test captures each restore transaction with stand-ins. The LXD test `TestExistingRouter` compares routed traffic, a port forward and Docker publications before setup, after setup and after reboot.
