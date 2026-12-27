# A box in a VM on Linux or macOS

```sh
keelbox up devbox --provider vm
keelbox attach devbox
```

keelbox runs Ubuntu 24.04 on this computer without a cloud account.

## What you need

Allow two CPUs, 8 GB of memory and 20 GB of free disk. The disk grows as needed.

Macs need Apple silicon and macOS 13 or later.

On Linux use native amd64 or arm64, glibc 2.34 or later and a regular user with read/write access to `/dev/kvm`. QEMU needs its socket backend and passt needs upstream IPv4 DNS. On Ubuntu 24.04 or later install these packages.

```sh
# amd64
sudo apt install qemu-system-x86 ovmf qemu-utils passt openssh-client

# arm64
sudo apt install qemu-system-arm qemu-efi-aarch64 qemu-utils passt openssh-client
```

Missing `/dev/kvm`? Enable virtualisation in firmware or nested KVM in the outer host. For access through the `kvm` group, run `sudo usermod -aG kvm "$USER"`, then log out and back in.

## Set it up

Choose “An Ubuntu VM on this computer” in `keelbox up`. The default is half the host's cores (2 to 4), a quarter of its memory (4 to 8 GB) and 64 GB of disk. Without a terminal use `--cpus`, `--memory`, `--disk` and `--autostart`.

keelbox checks its own Lima and Ubuntu downloads (about 650 MB) against the release checksums. Resume an interrupted setup with `keelbox up devbox`.

## Turn it off and on

```sh
keelbox stop devbox
keelbox start devbox
```

`stop` waits up to five minutes for Ubuntu to shut down. The disk stays. `keelbox ls` shows stopped VMs. `status` leaves them off. By default, so does `attach`.

Set `target.vm.autostart: login` in the config and run `keelbox start devbox` for automatic starts. The default is `"off"`. Automatic starts leave your last box selection unchanged. macOS uses a login item. Linux needs an IPv4 default route and DNS.

Linux needs systemd 250 or later. Your user manager starts the VM if its config still matches and requests login startup. With lingering this can be at boot. If DNS takes over a minute, run `keelbox start devbox` once connected.

Without lingering, logging out can end the VM. The host may give Ubuntu only seconds to shut down. Run `keelbox stop devbox` before logout or shutdown. Check with `systemctl show "user@$(id -u).service" -p TimeoutStopUSec`.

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

The guest reaches the internet, your LAN, tailnet and services on the host's LAN address. The SSH forward binds only to host loopback. For a dev server use [a preview](previews.md). See the [security model](../security-model.md#a-local-vm).

## Remove it

```sh
keelbox destroy devbox
```

This deletes the VM and disk after checking for work only on the box. Removing the last VM removes keelbox's Lima and image too. `keelbox forget devbox` keeps the VM and config. Run `keelbox up devbox` to take them up again.

## Share memory across boxes

```sh
keelbox pool 8
keelbox pool
keelbox pool idle devbox 30
keelbox pool idle devbox
keelbox pool awake devbox
keelbox pool off
```

An 8 GiB budget fits two 4 GiB VMs. `attach` wakes stopped VMs. Unknown memory sizes block starts. The host shares CPUs. Running VMs, including forgotten ones, and login VMs count. Allow for overhead. Linux login starts run sequentially with or without a budget.

Idle shutdown needs a VM created with idle support. Older Mac VMs lack the boot marker. Keep using manual `stop`, or create a new VM under another name and move your work.

Set 2 to 1440 idle minutes while running. Omit minutes for the last check. The timer starts at the first quiet check. Checks run every two minutes. Activity or missed checks reset it. Open agents and running Docker containers keep the VM awake, even with `runtime.docker: false`.

Idle checks can miss work. Use `pool awake` before unattended jobs. Settings survive restarts. `pool off` disables only the budget and wake on attach.
