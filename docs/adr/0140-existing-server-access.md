# 0140. Keep the first login until the admin connects

Date 2026-12-30. Status accepted.

## Context

A server may listen on several ports, restrict logins by account or address, or rate-limit SSH. A key in a file proves neither that sshd will admit the admin nor that sudo will work. UFW can replace a limit or deny when given an allow for the same endpoints.

## Decision

Read the expanded listeners from `sshd -T`. An active `ssh.socket` owns its listeners instead. Include the local end of this connection. Stop on unknown ports. Use this set for UFW, the agent's network restrictions, review, doctor and the cloud firewall after apply. The public connection port can be translated.

Ubuntu can start OpenSSH Server during installation. If both server and package are absent locally, plan for port 22 and put the key-only drop-in in place before apt runs, including on retries. There is no SSH login to preserve. On an existing server, show any public UFW opening while password login may still work.

Evaluate `sshd -T -C` for the admin and any agent with SSH keys using the session addresses and port. At the console and in scheduled checks use global settings and leave source restrictions for an actual connection. Preserve source restrictions in suggested changes. Check the account lists against the groups the accounts will have.

Keep bootstrap access until a separate apply arrives over SSH as the admin and runs with sudo. A console run cannot establish that. Keep the login in `target.ssh.user` and any bootstrap grant it needs until the owner switches to the admin. A refused second login after a successful apply with the configured account warrants a warning. An explicit bootstrap via `--ssh-user` still requires a successful handover. A failed admin apply is always an error.

Only an admin connection over the tailnet proves that public SSH can close. A public connection takes precedence in `auto` and `lan`. In `closed`, retain valid proof even on loopback or outside the tailnet. Do not make the change that closes SSH from a session it would refuse. Stop and ask for an apply over the tailnet.

keelbox uses OpenSSH batch mode. It cannot answer an interactive or PAM challenge and cannot assume a second distinct key is available. When the login requires more than a single key, stop before changes, even with `--adopt`. When a public key alone is already an alternative, replacing the global methods with the managed key-only policy can still remove a second factor for others. Mark this at review and require acceptance, including on a later apply.

Run box commands with `LC_ALL=C.UTF-8` and empty `LANGUAGE` so translated output cannot change a decision. Only manage UFW rules identified by both shape and keelbox comment. Check inbound rules in order for the peer's address family, including interface prefixes ending in `+` and managed rules that will remain. Forwarded traffic does not count. Add the tailnet rule unless an inbound rule already names that interface.

Judge SSH access with UFW active and incoming denied, even before enabling UFW or tightening the default. A permit for a source or interface can be the entire SSH policy even without a port number. Preserve it across address changes, console runs and later changes of `public_ssh`. Neither `open` nor `lan` grants a wider UFW exception. Keep limits. In UFW 0.36.2, `prepend` chooses the first position separately in each address family and appends to an empty list. Use it for a deliberate exception for this computer.

Stop if the rules would refuse the connecting client, including an IPv6 client without `IPV6=yes`. Match interface rules against the address on the box, including an owner's `tailscale0` when keelbox leaves Tailscale alone. Even if this client can reconnect, list newly restricted SSH access under **Cuts off** with the affected sources and the command to keep access. Require acceptance on later applies too. A local SSH shell supplies addresses for UFW admission only (ADR 0143).

Install UFW only when enabled and stop before it could displace persistent firewall packages. Attach the cloud firewall before setup and reconcile recorded ports and policy even if a later step fails. Stop for an incompatible outgoing default or uncertain access from this computer. Offer the full plan before acceptance. Leave an explicit Docker log driver and its options alone.

## Connection limits

Count new connections to one pinned box with a working control socket, without retries. Upload and execution share a connection. A detached apply normally takes four, for the initial state, launch, new state and follow. Repeating as admin takes eight. For an existing server, `up` adds a TCP probe, inspection and impact review. That makes seven connections with the admin alone or eleven with a handover, before sign-ins. A tailnet check can add two public connections before trying the tailnet. Cloud reconciliation can add another.

`status --all` uses one per box plus a TCP probe when trying a known tailnet address. `doctor` can use one for the report, four for sign-in checks, one for a cloud firewall check and three for Remote Control. Address probes, first contact, retries and further applies can add connections. UFW can refuse the sixth in 30 seconds. Show the limit and an exemption in the plan. Keeping separate logins preserves the check that the admin can start a fresh session.

## Consequences

An owner with complex rules can manage UFW separately. Existing rules may still admit packets after closure. Doctor groups the affected ports into one warning, excluding LAN sources in `lan`. The owner can keep those rules and select `open` to lift the sshd restriction.
