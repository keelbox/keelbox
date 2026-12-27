# A box in a VM on Linux or macOS

```sh
keelbox up devbox --provider vm
keelbox attach devbox
```

keelbox makes an Ubuntu 24.04 VM on this computer and sets it up like any other box. There is no cloud account or bill. The box works while the computer is awake.

## What you need

Allow at least two CPUs, 8 GB of memory and about 20 GB of free disk. The disk file grows as the box fills it, up to the size you choose.

On a Mac you need Apple silicon and macOS 13 or later. There is nothing else to install.

On Linux use the native amd64 or arm64 build on a system with glibc 2.34 or later for Lima. Run keelbox as a regular user with read and write access to `/dev/kvm`. You need QEMU with its socket network backend, its image tools, UEFI firmware, OpenSSH and passt with an upstream IPv4 nameserver. On Ubuntu 24.04 or later install the packages for your CPU.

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

`stop` waits up to five minutes for Ubuntu to shut down. The disk stays. `keelbox ls` shows stopped VMs. `status` and `ssh` leave them off. By default, so does `attach`.

Set `target.vm.autostart: login` in the config and run `keelbox start devbox` for automatic starts. The default is `"off"`. Automatic starts leave your last box selection unchanged. macOS uses a login item. Linux needs an IPv4 default route and DNS.

On Linux you need systemd 250 or later. The VM starts with your user manager if the config still names the same VM and requests automatic startup. With lingering enabled this can be at boot. keelbox waits up to a minute for DNS. If the network takes longer, run `keelbox start devbox` once connected.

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

An 8 GiB budget fits two 4 GiB VMs. Allow extra memory for overhead. The host shares CPUs. With a budget, `attach` wakes stopped VMs. If SSH stops answering during shutdown, keelbox waits up to five minutes for shutdown to finish before restarting the VM.

Running VMs, pending starts and VMs set to start at login count, even after `forget`. An unknown size blocks a start only when the VM needs a reservation. To release a login reservation, set `target.vm.autostart: "off"`, run `keelbox start devbox`, then `keelbox stop devbox`.

Idle shutdown needs a VM created with a boot marker. Older Mac VMs lack it. Use manual `stop`, or create a new VM under another name and move your work.

Set 2 to 1440 idle minutes while the VM runs. Checks run every two minutes. The first quiet check starts the interval. Missed checks and activity reset it. Omit the minutes to see the last check. That login counts too.

Even short SSH commands keep the VM awake. So do open agents, a running Remote Control service, backups and package installs. Running containers count even with `runtime.docker: false`. The watch records idle shutdown requests in the logbook.

Other root services, cron jobs and timers can go unnoticed. Shutdown ends running processes. Run `keelbox pool awake devbox` before unattended work. Settings survive restarts. `pool off` disables only the budget and wake on attach.
