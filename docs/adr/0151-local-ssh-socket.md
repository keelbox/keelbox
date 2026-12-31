# 0151. Restrict the local systemd SSH socket to root

Date 2026-12-30. Status accepted. Extends [ADR 0076](0076-network-limits-for-every-account.md).

## Context

The nftables rule covers IP traffic. Ubuntu 26.04's [SSH generator](https://github.com/systemd/systemd/blob/v259/src/ssh-generator/ssh-generator.c#L229-L260) also binds a Unix socket for `ssh .host`. Its [default mode](https://man7.org/linux/man-pages/man5/systemd.socket.5.html) is 0666. Any account can start authentication there.

## Decision

When `sshd-unix-local.socket` is loaded, set `SocketUser=root` and `SocketMode=0600` in its own drop-in. Reload systemd and use `try-restart` on that socket alone. An idle unit stays idle. Each accepted connection already has its own service. Leave TCP listeners and sessions running. Check the drop-in and the active socket's owner and mode on each apply and doctor run. Uninstall removes the verified drop-in and rebinds the running socket with the remaining settings.

## Other listeners

The generator binds `sshd-vsock.socket` to `vsock::22` on supported VMs. With a registered local transport, [Linux](https://github.com/torvalds/linux/blob/master/net/vmw_vsock/af_vsock.c#L523-L537) routes [CID 1 and the guest's own CID](https://man7.org/linux/man-pages/man7/vsock.7.html) locally. An agent can reach this wildcard listener and still needs valid credentials. A filesystem mode cannot restrict it. Disabling the listener would also remove access from the hypervisor.

Leave the VM listener, the container host's optional `sshd-unix-export.socket` and explicit listeners from `systemd.ssh_listen=` or `ssh.listen` under the owner's control. Document their reach separately. The simulator checks absence, inactivity, drift and removal. The VM test checks the result of connecting as root and as the agent.
