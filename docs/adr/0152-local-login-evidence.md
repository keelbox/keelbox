# 0152. Require evidence of a local login before ruling out SSH

Date 2026-12-31. Status accepted. Amends [0143](0143-existing-accounts.md).

## Context

On Ubuntu 24.04 and 26.04, sudo discarded `SSH_CONNECTION` inside zellij. The terminal server's parent was PID 1. Local apply took the shell for a console and enabled UFW with a saved SSH rule for another address. Every new login failed. Any program that outlives its login can have the same ancestry, so a list of terminal programs cannot close the gap.

## Decision

When UFW could restrict SSH, local plan and apply treat the client as unknown and stop, even with `--adopt`. Two things change that. keelbox follows its own parent chain in one `ps` snapshot.

1. The chain reaches a root SSH monitor (`sshd`, `sshd-session`, `sshd-auth`, `dropbear` or `tailscaled`) and `SSH_CONNECTION` holds an address that is neither loopback nor the server's own. The firewall check uses that address. A loopback or own address belongs to the last hop of `ssh localhost`, a second login on the same machine or a tunnel. It hides where the person is.
2. `SSH_CONNECTION` is empty and the chain shows a local command:
   - root's `login` directly under PID 1, which is a text or serial console. A `login` under another parent can belong to a web terminal, telnet or Tailscale SSH.
   - root's `lxd-agent`, `incus-agent` or `qemu-ga` directly under PID 1, through which the host of a virtual machine runs a command.
   - parent zero above a process other than PID 1, which is a command that a container's host started.

A recognised terminal server or remote editor in the chain leaves the client unknown, because another client can attach. So does a missing row, a cycle or a chain that only ends at PID 1.

A desktop terminal is not evidence. Its shell runs under the user's systemd manager, and a VNC or remote desktop session has the same chain.

## Consequences

Someone at a desktop has to use a text console or another computer, but only when UFW would restrict SSH. With SSH open, an unknown client gets no question and no stop. Process names can be changed by the user, so this guards against accidents and proves no admin or tailnet login. Someone who starts a server at the console and later uses it from elsewhere still counts as local.
