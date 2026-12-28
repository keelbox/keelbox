# 0116: Linux hosts for local VMs

Date: 2026-12-25. Status: accepted. Extends ADR 0112.

## Context

The VM provider already has a lifecycle for a local Ubuntu box. Linux can run the same guest under KVM. Lima's QEMU driver rejects `networkOpts.hostLoopback: false`, and its default user network maps a guest address to the host's loopback.

## Decision

Keep `target.provider: vm` and the same records, ownership checks, disk, serial console and SSH pins. Choose the Lima archive by host OS and architecture and the Ubuntu image by native architecture. Check every archive and image against the vendors' signed lists during pin refresh. Install Lima as `limactl-linux` on Linux because keelbox 0.6.0 writes the Mac build to `limactl` even there. On Linux record the extracted binary's checksum alongside the archive's to detect a replacement without discarding a working older Lima.

On amd64 and arm64 Linux use the system's QEMU, UEFI firmware and KVM. Use Lima's QEMU executable setting to invoke keelbox as a launcher. Pass through the known feature queries. For a boot require KVM and exactly one loopback SSH forward in the expected format. Replace QEMU's user network with a connected socket to passt, with gateway mapping off and just that TCP forward. Execute QEMU in place so Lima still owns the process. Closing the socket ends passt.

Give passt its own IPv4 subnet and tell the guest's sshd which address forwards SSH. Supply an upstream nameserver over DHCP. Pass `--search none` so the host's DNS search domains, which can name the owner's tailnet, stay on the host. Leave the Apple virtualisation backend and its network unchanged.

On Linux an optional systemd user service runs `keelbox start` at user manager startup. Lima's own service would bypass the launcher. A manual stop stays a stop. The service runs as the owner and keelbox leaves lingering unchanged.

## Consequences

- Linux hosts need the system packages and an accessible KVM device. keelbox runs without root and installs no host packages.
- The Linux guest reaches the IPv4 addresses the host reaches except host loopback. These include the LAN, tailnet, the host's LAN address, Docker, LXD and other VM networks. Publishing a container port on `127.0.0.1` leaves the container's own address reachable. passt opens sockets as the host user, so firewall rules based on addresses or user IDs cannot distinguish these connections from the owner's. Stop the service, require a password or use a separate machine.
- A change to Lima's QEMU arguments can block a start. Exercise the Linux VM test when changing the Lima pin.
- User manager startup can precede login when lingering is enabled. Ending the user session can also end the VM.

## Amendment, 2026-12-27

Require a readable passt build date of 2024-12-11 or later before creation and startup. Disabling gateway mapping alone leaves direct destinations open. Upstream rejected loopback in [f15be719](https://passt.top/passt/commit/?id=f15be719b370ab694b933ab7ceb7fc3481687284) and `0.0.0.0` for [TCP](https://passt.top/passt/commit/?id=3b59b9748aa13a244c173585dfbaf79dfff9ea8f) and [UDP](https://passt.top/passt/commit/?id=1db4f773e87fc77eae2c4965a6bb90fcb56a0ff3) in separate changes. The Linux VM test sends both protocols from guest root to all three destinations and checks host loopback listeners.

Recommend Ubuntu 26.04 for the host. Ubuntu 24.04's passt predates the fixes and reports an unknown version. Upstream's unofficial x86-64 packages lack published verification files. The guest stays on Ubuntu 24.04.

Omit the deprecated `-e`. Wait up to five seconds for passt's parent to exit after binding the SSH port and forking. Return startup errors before executing QEMU. At login wait up to a minute for DNS and an IPv4 default route. The guest keeps its initial resolver until stopped and started again.

Connect QEMU to passt with `-netdev stream`, which needs QEMU 7.2. The first version used `-netdev socket`. QEMU 10.2, which Ubuntu 26.04 ships, can abort the VM on that backend when a read finds no data ([fixed upstream](https://github.com/qemu/qemu/commit/2f19344d0343) after 10.2.1). It ended two of three test VMs during package downloads. `stream` had [the same flaw](https://github.com/qemu/qemu/commit/5b88a0279907), but it waits for data another way and did not fail under the same load.

Leave PID files to Lima. Since 2.3 it records the boot a PID file was written in and ignores one from an earlier boot. A PID reused within the same boot after a crash can still mislead it. A forced stop or destroy could then signal another process belonging to the same user. A second check in keelbox would have to recognise Lima's processes from their arguments, and a wrong answer there could orphan a running VM.
