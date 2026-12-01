# 0099: Host keys your ssh or your tailnet already vouches for

Date: 2026-12-01. Status: accepted. Extends ADR 0007 (host-key pinning).

## Context
For an existing server, `keelbox up` asked for the host key fingerprint before connecting, and at the first connection showed every key the server offered and asked `Trust and pin these host keys?`. Few people have the fingerprint to hand, so the first question was mostly skipped; the second listed three keys while the command it suggested printed one, and did not say which line to compare. Often the user has already settled the question another way: they have connected with `ssh` and accepted the key, or the address is a machine on their tailnet, which Tailscale has already authenticated. keelbox also fetched the key with `ssh-keyscan` and checked the port with its own connection, neither of which reads `~/.ssh/config`, so a server reachable only through a jump host could not be set up from the laptop at all.

## Decision
- **The fingerprint is not asked for up front.** `--host-key` still gives it, and a run without a terminal still needs it for a server keelbox has not reached.
- **At a terminal, keelbox pins a key something you already trust vouches for**, and says which:
  - your own `known_hosts` files, as `ssh -G` names them for the host and account, hold the key the server offers for that address and port, and none of them marks it `@revoked`;
  - the host is a tailnet address, or a name every address of which is the own tailnet address of one peer in `tailscale status --json`; that peer is owned by the same Tailscale user as this machine, and neither is tagged (every tagged node shares one user), so a machine shared in, a tagged one or a colleague's does not count; the tailnet is running with Tailscale routing it here (`TUN`, not userspace networking, where 100.x leaves by the default route); and the ssh config sends no jump host or proxy command. The key is then fetched from the address checked, not the name again. Traffic to a peer's tailnet address is encrypted to that peer's node key, so the key it offers is that machine's.
- **Otherwise it asks about one key:** the ed25519 key when the server offers one, with the command that prints the same fingerprint on the server, and `Does it match? Trust it from now on?`, No by default. Only the key shown is pinned.
- **The key is fetched the way your ssh reaches the server.** Where `ssh -G` says ssh connects straight to the host, `ssh-keyscan` fetches it as before. Where the config sends ssh through a jump host or a command (`ProxyJump`, `ProxyCommand`), an `ssh` connection that offers no way to log in records the key in a throwaway `known_hosts`, and ssh's own error says why when it cannot. The port check that explains a failure goes through ssh along the same path. Both are limited to a minute, since ssh's `ConnectTimeout` covers only the last hop.
- **A Host alias for another address, or a `HostKeyAlias`, is refused** with the address to give instead. keelbox pins keys under the address it is given, and ssh looks them up under its `HostName` or alias, so a key pinned under an alias would never be found (ADR 0007: the host is an address, not an alias).
- **Without a terminal nothing changes:** the config's `target.ssh.host_key` or a key keelbox generated is the only way a key is trusted, so a run in CI never trusts by inference.

## Consequences
- A server you have used with `ssh`, or one on your tailnet, is set up with no host key question. The note names the key pinned and why.
- keelbox's trust is now partly the user's ssh trust: a key the user accepted carelessly in `~/.ssh/known_hosts` is accepted here too. The note says so at the time.
- The tailnet rule depends on the laptop's `tailscale` CLI, looked for on `PATH` and in the macOS app. Without it, keelbox asks as before.
- A key fetched from the checked tailnet address is pinned for the name; a later connection by name to another machine fails the pinned key, as for any host.
- Options keelbox passes to ssh do not reach a jump host: its own host key and sign-in are the user's ssh's, as with plain `ssh`, and it may ask on the terminal.
- `ssh -G` runs once per new host, and the jump host's own host key is checked by the user's ssh as usual.
