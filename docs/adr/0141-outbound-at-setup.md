# 0141. Ask which networks a new box may reach

Date 2026-12-30. Status accepted. Amends [0123](0123-internet-only.md) and [0025](0025-keelbox-up.md).

## Decision

Ask on every new box, including cloud servers and VMs. An address seen during setup tells us little about the networks the box will join. A private network may appear later, including when the owner signs in to Tailscale.

List **The internet only** first and say that Enter selects it. An agent fetching packages needs the internet. It rarely needs a home NAS or printer. An occasional database on the LAN can have a single exception, for example `keelbox network acme --allow 192.168.1.5:5432 --why "Development database"`. For a box that regularly uses several local machines, the second answer is **The internet and the local network**.

The first answer limits direct connections from all accounts except root, including the admin, to private and on-link destinations. That includes private Tailscale peers. Incoming SSH can still get replies. A root service can relay traffic, so the owner still needs tailnet access rules. The box can query configured DNS servers on the LAN. Keep the checks, warnings and rollback for a local forwarder with a private upstream from [0124](0124-internet-only-recovery.md) and [0134](0134-network-checks-and-bring.md).

## Compatibility

Write `host.firewall.outbound` as `internet-only` or `open`. Review the answer and print the command to change it. On a terminal `--yes` still asks. Without a terminal a new box needs `--outbound internet-only` or `--outbound open`. Stop with exit 2 before setup if it is missing.

Leave the key commented out when nobody chose a mode. An absent key defaults to `open`. A pending cloud-config keeps the answer already reviewed. An old wizard draft could contain `open` without anyone choosing it. Ask again in that case.

## Changing an existing limit

A second computer may hold an older answer. If either the live table or the applied config says `internet-only`, stop an apply that would open access, even with an explicit `outbound: open`. Check again under the apply lock. An interrupted change can leave the two copies out of step.

Run `keelbox network acme --internet-only` to keep or repair the limit. Only `keelbox network acme --open` lifts it. Both commands keep the box's exceptions and update the YAML on the computer that ran them.
