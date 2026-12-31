# 0147. Check the ancestry of an inherited SSH address

Date 2026-12-30. Status accepted. Amends [0143](0143-existing-accounts.md).

## Decision

A detached terminal can retain an earlier login's `SSH_CONNECTION`. A list of terminal programs cannot identify every such shell. For local UFW admission, use the address only if the parent chain reaches root's `sshd`, `sshd-session` or `sshd-auth`. Otherwise treat an inherited address as an unknown client. The same applies if the process check fails, a recognised terminal server intervenes or sudo has stripped the address from an SSH session.

Without an address or SSH ancestor, a complete chain to init or parent zero still permits a console or container shell. The remote script and its detached unit continue to pass the connection explicitly. Only that path can prove an outside admin or tailnet login.
