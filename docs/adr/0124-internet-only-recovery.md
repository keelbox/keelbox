# 0124. Keep internet-only rules local to the intended networks

Date 2026-12-30. Status accepted. Amends [0123](0123-internet-only.md).

## Context

VPNs install routes without gateways. Two /1 routes can cover the internet. An interrupted apply can leave three different versions of the network policy in the live table, the boot file and the applied config. A local DNS forwarder can lose access to its upstream even when applications can still reach the stub.

## Decision

Use interface prefixes and explicit on-link routes on broadcast Ethernet devices. Ignore point-to-point links and gateway routes. Keep the fixed private ranges. Omit public prefixes shorter than /16 or /48 and report them. These bounds cover a large IPv4 LAN and an IPv6 site while limiting the effect of a bad mask.

Check SSH first. Return local destinations except for doctor's loopback TCP port zero probe, which still traverses the ordinary refusal path. Refuse broadcast and multicast before Docker and user exceptions. Keep the kernel's packets and narrow service exceptions for DHCP, neighbour discovery and name resolution. Match Docker bridge names in both directions by prefix so a newly created network works at once. Exclude discovered non-Docker names. The [security model](../security-model.md#the-agents-network-rule) describes name collisions, mounted shares and the root Tailscale daemon's dial path.

Show exceptions for literal private upstreams in common forwarder and apt settings before loading the table. Read explicit ports, zones and server names using [resolvectl syntax](https://man7.org/linux/man-pages/man1/resolvectl.1.html). Grant only configured resolvers automatically. Check DNS as the agent on each internet-only load, with different Ubuntu mirror names to reduce cache hits. If resolution was working and then fails, reload the previous live table in one transaction and let the file step restore the boot file. A failed restore is reported. Discovery and plan never run a lookup as the agent.

Check and replace the live table independently of the boot unit. In open mode restore a missing base table but leave unexpected live restrictions in place and report them. Keep the timer and locks of [0030](0030-day-two-runs.md). Publish the observed mode, active exception targets, differences and refresh failures in the snapshot. Keep reasons and command output private. Doctor reports the last failed refresh until the next successful one. On a configured box, stop `up --outbound` before any work and give the corresponding `keelbox network` command.

## Amendment after the second review, 2026-12-30

This replaces the DNS check and the rule for resuming setup above.

An agent could signal its own lookup and cause a rollback while the rules were being tightened. Use the same account before and after each internet-only load: `getent ahosts archive.ubuntu.com.` first, then `security.ubuntu.com.`. The names differ because the first lookup fills the cache of a forwarder on the box, which would then hide a lost upstream. Ubuntu's `_apt` takes the ordinary non-root path through the output hook. Like the agent it can reach the local stub or a permitted resolver, and the final link-local reject covers it. Fall back to `daemon` if needed. Exclude root, login UIDs, the agent's UID and subordinate ranges, and accounts with special rules in either table. Start in `/` because the home may be absent. Neither discovery nor plan runs the probe.

Give discovery five seconds, service warnings three seconds and each lookup attempt six seconds. Only [getent exit 2](https://man7.org/linux/man-pages/man1/getent.1.html#EXIT_STATUS) after success justifies rollback. [runuser](https://man7.org/linux/man-pages/man1/runuser.1.html#EXIT_STATUS) also reports signals and launch errors. Retry an incomplete check once. Keep the new rules and warn if the check is still inconclusive, neither account qualifies or the name fails both times. Doctor reports a separate `outbound-dns` result on limited boxes. A cache that already holds the second name can hide a lost upstream and a temporary failure can still trigger recovery.

Restore the saved live table in one nft transaction. If none existed, load the base table in open mode with the SSH and link-local limits. Report which rules are live or that restoration failed. The file step restores the previous boot file or removes a new one. In internet-only mode the forward hook also refuses link-local destinations for system Docker bridges, subject to the shared destination exceptions.

A 15-byte process name can supply the log prefix and the start of `IN=`. Require adjacent `IN=` and `OUT=` fields with interface names. Only the input may be empty.

Resume `up` when `--outbound` repeats the saved mode, including a pending cloud-config setup. Stop before any work for a different mode and give the matching `keelbox network` command.
