# 0099: Host keys your ssh or your tailnet already vouches for

Date: 2026-12-01. Status: accepted. Extends ADR 0007 (host-key pinning).

## Context
For an existing server, `keelbox up` asked for the host key fingerprint before connecting, and at the first connection showed every key the server offered and asked `Trust and pin these host keys?`. Few people have the fingerprint to hand, so the first question was mostly skipped; the second listed three keys while the command it suggested printed one, and did not say which line to compare. Often the user has already settled the question another way: they have connected with `ssh` and accepted the key, or the address is a machine on their tailnet, which Tailscale has already authenticated. keelbox also fetched the key with `ssh-keyscan` and checked the port with its own connection, neither of which reads `~/.ssh/config`, so a server reachable only through a jump host could not be set up from the laptop at all.

## Decision
- **The fingerprint is not asked for up front.** `--host-key` still gives it, and a run without a terminal still needs it for a server keelbox has not reached.
- **At a terminal, keelbox pins a key something you already trust vouches for**, and says which:
  - your own `known_hosts` files, as `ssh -G` names them for the host (its `HostName`, port and `HostKeyAlias`), hold the key the server offers;
  - every address the host name resolves to is the own tailnet address of one peer in `tailscale status --json`, the tailnet is running, the peer is not shared in from another tailnet (`ShareeNode`), and the ssh config sends no jump host or proxy command. Traffic to a peer's tailnet address is encrypted to that peer's node key, so the key it offers is that machine's.
- **Otherwise it asks about one key:** the ed25519 key when the server offers one, with the command that prints the same fingerprint on the server, and `Does it match? Trust it from now on?`, No by default. Only the key shown is pinned.
- **The key is fetched the way your ssh reaches the server.** Where `ssh -G` says ssh connects straight to the host and port, `ssh-keyscan` fetches it as before. Where the config sends ssh elsewhere (`ProxyJump`, `ProxyCommand`, another `HostName` or port), an `ssh` connection that offers no way to log in records the key in a throwaway `known_hosts`, and ssh's own error says why when it cannot. The port check that explains a failure is skipped for such a host, since keelbox's own connection would not take the same path.
- **Without a terminal nothing changes:** the config's `target.ssh.host_key` or a key keelbox generated is the only way a key is trusted, so a run in CI never trusts by inference.

## Consequences
- A server you have used with `ssh`, or one on your tailnet, is set up with no host key question. The note names the key pinned and why.
- keelbox's trust is now partly the user's ssh trust: a key the user accepted carelessly in `~/.ssh/known_hosts` is accepted here too. The note says so at the time.
- The tailnet rule depends on the laptop's `tailscale` CLI, looked for on `PATH` and in the macOS app. Without it, keelbox asks as before.
- A name that resolves differently for ssh than for keelbox (an `/etc/hosts` entry, a split resolver) could in principle pass the tailnet check while ssh connects elsewhere; both resolve through the system resolver, and every address must be the same peer's.
- `ssh -G` runs once per new host, and the jump host's own host key is checked by the user's ssh as usual.
