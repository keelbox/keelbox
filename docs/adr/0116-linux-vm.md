# 0116: Linux hosts for local VMs

Date: 2026-12-25. Status: accepted. Extends ADR 0112.

## Context

The VM provider already has a lifecycle for a local Ubuntu box. Linux can run the same guest under KVM. Lima's QEMU driver rejects `networkOpts.hostLoopback: false`, and its default user network maps a guest address to the host's loopback.

## Decision

Keep `target.provider: vm` and the same records, ownership checks, disk, serial console and SSH pins. Choose the Lima archive by host OS and architecture and the Ubuntu image by native architecture. Check every archive and image against the vendors' signed lists during pin refresh.

On amd64 and arm64 Linux use the system's QEMU, UEFI firmware and KVM. Use Lima's QEMU executable setting to invoke keelbox as a launcher. Pass through the known feature queries. For a boot require KVM and exactly one loopback SSH forward in the expected format. Replace QEMU's user network with a connected socket to passt, with gateway mapping off and just that TCP forward. Execute QEMU in place so Lima still owns the process. Closing the socket ends passt.

Give passt its own IPv4 subnet and tell the guest's sshd which address forwards SSH. Supply an upstream nameserver over DHCP. Leave the Apple virtualisation backend and its network unchanged.

On Linux an optional systemd user service runs `keelbox start` at user manager startup. Lima's own service would bypass the launcher. A manual stop stays a stop. The service runs as the owner and keelbox leaves lingering unchanged.

## Consequences

- Linux hosts need the system packages and an accessible KVM device. keelbox runs without root and installs no host packages.
- The Linux guest has IPv4 networking. Host LAN services and other machines reachable from the host remain in scope.
- A change to Lima's QEMU arguments can block a start. Exercise the Linux VM test when changing the Lima pin.
- User manager startup can precede login when lingering is enabled. Ending the user session can also end the VM.
