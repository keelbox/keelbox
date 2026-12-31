# Limit what a box can reach

Use `internet-only` to allow downloads while limiting home network access.

```sh
keelbox network acme --internet-only
keelbox doctor acme
```

During setup, choose **The internet only** or **The internet and the local network**. Scripts need `--outbound internet-only` or `--outbound open`.

Only `keelbox network acme --open` lifts a live or applied limit. Editing or deleting `outbound` cannot lift it. Run `keelbox network acme --internet-only` to repair it.

Non-root host accounts, including the admin, need exceptions for direct access to private and on-link addresses. These include private tailnet addresses and private container addresses on custom-named Docker bridges. If Docker shares your LAN bridge (`br0`), the limit also blocks LAN traffic forwarded to private VM addresses.

Broadcast and multicast are refused, including application mDNS. Ubuntu's resolver and Avahi retain mDNS. SSH and previews can reply. Local services, configured DNS and standard Docker networks stay reachable, subject to the [SSH and metadata rules](../security-model.md#the-agents-network-rule).

**Code can still leave over the internet.** Root services can reach further. Set tailnet policy for the box because Tailscale can still relay connections to peers and subnet routes.

Doctor checks DNS hourly by default. It queries a random name under `archive.ubuntu.com` to avoid cached answers, then `archive.ubuntu.com` itself. Each gets one retry. Doctor sends no box identifier and never connects to the returned address.

Check warnings about local DNS forwarders, apt mirrors and proxies.

keelbox checks `archive.ubuntu.com` before changing rules and `security.ubuntu.com` afterwards. An unfinished first check leaves rules unchanged. An unfinished second check or lost DNS restores previous rules or open mode. If neither resolves, the rules stay and keelbox warns. Check the suggested upstream before using `--allow`. If unsure, run `keelbox network acme --open`.

## Find a refusal

```sh
keelbox network acme
keelbox network acme --json
```

Compare live and configured modes. Refusals show destination, port, account, count and last time. Forwarded containers lack a host account. Zero means no recorded TCP or UDP port. Samples cover this boot's last hour and can miss refusals.

The agent's `keelbox network` reads a snapshot updated about every two minutes. Check who owns a destination before allowing it.

## Make one exception

For HTTPS, allow your Git server on port 443. This permits TCP and UDP for **every account**. UFW still applies.

```sh
keelbox network acme --allow 192.168.1.5:443 --why "Local Git server"
keelbox network acme --allow '[fd00::5]:443' --why "Same server over IPv6"
keelbox network acme --remove 192.168.1.5:443
keelbox network acme --remove '[fd00::5]:443'
```

Omitting the port admits every protocol. A CIDR such as `192.168.1.0/28` admits several machines. One entry cannot cover a whole private range. See the [config reference](../reference/config.md).

Or edit the YAML and run `keelbox apply acme`.

```yaml
host:
  firewall:
    outbound: internet-only
    outbound_allow:
      - {to: 192.168.1.5, port: 443, why: Local Git server}
```

Apply pending limits with `keelbox network acme --internet-only` before editing exceptions. Repair and `--open` save live exceptions. Your YAML's reason wins for matching addresses and ports. keelbox prints commands to restore replaced reasons and omitted exceptions.

Even in open mode, `--remove` deletes a YAML-only exception and reports that the box did not have it.

Older boxes may need a full apply, including other pending edits. If another apply finishes with the limit still active, repeat `keelbox network acme --open` to lift it.
