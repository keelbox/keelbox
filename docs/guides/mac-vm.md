# A box in a VM on Linux or macOS

```sh
keelbox up devbox --provider vm
keelbox attach devbox
```

keelbox makes an Ubuntu 24.04 VM on this computer and sets it up like any other box. There is no cloud account or bill. The box works while the computer is awake.

## What you need

Allow at least two CPUs, 8 GB of memory and about 20 GB of free disk. The disk file grows as the box fills it, up to the size you choose.

On a Mac you need Apple silicon and macOS 13 or later. There is nothing else to install.

On Linux use the native amd64 or arm64 build on a system with glibc 2.34 or later for Lima. Run keelbox as a regular user with read and write access to `/dev/kvm`. You need QEMU with its socket network backend, its image tools, UEFI firmware, OpenSSH and passt with an upstream IPv4 nameserver.

Use Ubuntu 26.04 on the computer running the VM. Ubuntu 24.04's passt package is too old. It lets the guest reach services on the host's loopback. keelbox requires a passt build dated 2024-12-11 or later. On Ubuntu 26.04 install the packages for your CPU.

```sh
# amd64
sudo apt install qemu-system-x86 ovmf qemu-utils passt openssh-client

# arm64
sudo apt install qemu-system-arm qemu-efi-aarch64 qemu-utils passt openssh-client
```

If `/dev/kvm` is missing, enable hardware virtualisation in the firmware. Inside a VM the outer host must allow nested virtualisation. If the device belongs to the `kvm` group and you lack access, run `sudo usermod -aG kvm "$USER"`, then log out and back in. keelbox requires KVM and refuses emulation.

## Set it up

Choose “An Ubuntu VM on this computer” in `keelbox up`. The default is half the host's cores (2 to 4), a quarter of its memory (4 to 8 GB) and 64 GB of disk. Without a terminal use `--cpus`, `--memory`, `--disk` and `--autostart`.

keelbox downloads its own Lima and Ubuntu image, about 650 MB together, and checks both against the release checksums. It leaves any other Lima installation alone. If setup stops, `keelbox up devbox` carries on with the same VM.

## Turn it off and on

```sh
keelbox stop devbox
keelbox start devbox
```

`stop` waits up to five minutes for Ubuntu to shut down. The disk stays. `keelbox ls`, `attach` and `status` leave a stopped VM off and suggest `keelbox start devbox`.

Set `target.vm.autostart: login` in the config and run `keelbox start devbox` for automatic starts. The default is `"off"`. Automatic starts leave your last box selection unchanged. macOS uses a login item.

On Linux you need systemd 250 or later. The VM starts with your user manager if the config still names the same VM and requests automatic startup. With lingering enabled this can be at boot. keelbox waits up to a minute for DNS and an IPv4 default route. If the network takes longer, run `keelbox start devbox` once connected.

Without lingering, logging out of your last session can end the VM. The login service asks Ubuntu to shut down, but the host may give your user manager only seconds to finish. Run `keelbox stop devbox` before logging out or shutting down the host. Check the host limit with `systemctl show "user@$(id -u).service" -p TimeoutStopUSec`.

## Sleep

The VM and agent pause while the host sleeps. For overnight work keep the computer awake and plugged in, or use [a server](where-to-run.md).

## Reach it from other devices

Say yes to Tailscale to reach the box from [a phone](sessions.md) or another computer. Only this computer manages the VM.

## Your files

Clone repositories inside the box. No host folder is shared. [Back up the box](backups.md) for copies of individual files.

## Change its size

```sh
keelbox resize devbox --memory 12 --disk 100
```

A running box restarts. The disk only grows.

## Network

On Linux the guest keeps the DNS resolver it started with. After changing networks, run `keelbox stop devbox && keelbox start devbox`.

The guest reaches the internet, your LAN, tailnet and services on the host's LAN address. The SSH forward binds only to host loopback. For a dev server use [a preview](previews.md). See the [security model](../security-model.md#a-local-vm).

## Remove it

```sh
keelbox destroy devbox
```

Start the VM first so keelbox can check for work that exists only there. After deleting the VM and its disk, keelbox lists [access to revoke](removing-a-box.md#what-stays-elsewhere). Removing the last VM removes keelbox's Lima and image too. `keelbox forget devbox` keeps the VM and config. Run `keelbox up devbox` to take them up again.
