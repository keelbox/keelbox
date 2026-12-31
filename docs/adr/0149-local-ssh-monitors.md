# 0149. Recognise local Dropbear and Tailscale SSH sessions

Date 2026-12-30. Status accepted. Amends [0147](0147-local-ssh-ancestry.md).

## Decision

Accept root's `dropbear` and `tailscaled` as SSH ancestors for local UFW checks. Both can start a shell without an OpenSSH ancestor. The checks for detached terminals and missing addresses still apply. Only a remote run can prove an outside admin or tailnet login.

[Tailscale starts the session and sets `SSH_CONNECTION`](https://github.com/tailscale/tailscale/blob/main/ssh/tailssh/incubator.go). When `tailscaled` [intercepts port 22](https://tailscale.com/docs/features/tailscale-ssh#advertise-ssh-on-the-host), the host's UFW port rules do not decide admission for that session. Still review restrictions on other clients. A tailnet address alone does not identify Tailscale SSH.
