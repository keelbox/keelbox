# A box in a VM on Linux or macOS

```sh
keelbox up devbox --provider vm
keelbox attach devbox
```

keelbox runs Ubuntu 24.04 locally without a cloud account or bill.

## What you need

Allow at least two CPUs, 8 GB RAM and about 20 GB free disk space. The disk grows to your limit.

Macs need only Apple silicon and macOS 13 or later.

On Linux use the native amd64 or arm64 build, glibc 2.34 or later and a regular account with read and write access to `/dev/kvm`. You need QEMU 7.2 or later, its image tools, UEFI firmware, OpenSSH, passt and an upstream IPv4 nameserver.

Use Ubuntu 26.04 or another system with passt dated 2024-12-11 or later. Ubuntu 24.04's older package lets guests reach host loopback.

```sh
# Ubuntu 26.04, amd64
sudo apt install qemu-system-x86 ovmf qemu-utils passt openssh-client

# Ubuntu 26.04, arm64
sudo apt install qemu-system-arm qemu-efi-aarch64 qemu-utils passt openssh-client
```

If `/dev/kvm` is missing, enable hardware virtualisation in firmware or nested virtualisation on the outer host. If the `kvm` group owns the device and you lack access, run `sudo usermod -aG kvm "$USER"`, then log out and back in.

## Set it up

Choose “An Ubuntu VM on this computer” in `keelbox up`. If the choice is missing, `keelbox up devbox --provider vm` tells you why.

Defaults are half the host's cores (2 to 4), a quarter of its memory (4 to 8 GB) and 64 GB of disk. Without a terminal use `--cpus`, `--memory`, `--disk` and `--autostart`.

keelbox downloads its own Lima and Ubuntu image (about 650 MB) and verifies both checksums. It leaves other Lima installations alone. If interrupted, `keelbox up devbox` resumes setup.

## Turn it off and on

```sh
keelbox stop devbox
keelbox start devbox
```

`stop` keeps the disk and allows five minutes for shutdown. `keelbox ls`, `status` and `ssh` leave stopped VMs off. So does `attach`, unless you [share memory across boxes](#share-memory-across-boxes).

If the Linux host disk fills, QEMU pauses and SSH hangs. Free space, then run `keelbox stop devbox`. QEMU stays paused. After more than three minutes Lima cuts power, risking lost writes. Restart with `keelbox start devbox`.

For automatic starts set `target.vm.autostart: login` (default `"off"`) and run `keelbox start devbox`. Your last box selection stays unchanged. macOS uses a login item.

On Linux the VM starts with your systemd user manager (250 or later), possibly at boot with lingering enabled. keelbox checks the VM identity and autostart setting and waits up to a minute for DNS and an IPv4 default route. If the network takes longer, run `keelbox start devbox` once connected.

Without lingering, your last logout can end the VM. The service requests shutdown but may get only seconds. Run `keelbox stop devbox` before logout or host shutdown. Check the limit with `systemctl show "user@$(id -u).service" -p TimeoutStopUSec`.

## Sleep

The VM and agent pause while the host sleeps. For overnight work keep the computer awake and plugged in, or use [a server](where-to-run.md).

## Reach it from other devices

Choose Tailscale to [attach from another computer](sessions.md#from-a-second-computer). Only the host manages the VM. [Phone alerts and the Claude app](sessions.md#phone-alerts-and-the-claude-app) work without Tailscale.

## Your files

No host folder is shared. Clone repositories inside the box. On a Mac, FileVault covers the VM disk when enabled. Time Machine copies the whole disk file when it changes. [Back up the box](backups.md) for individual files.

## Change its size

```sh
keelbox resize devbox --memory 12 --disk 100
```

A running box restarts. The disk only grows.

## Network

With `open`, the guest reaches the internet, LAN, tailnet and the host's LAN address, including Mac Remote Login or file sharing. Host loopback stays separate. Use [internet-only](limit-what-a-box-can-reach.md) to limit access.

On Linux, passt connects over IPv4 as your user. The host firewall cannot distinguish these connections from your own. Root services can still reach Docker, LXD and other VM networks. Publishing a port on `127.0.0.1` leaves the container's own address reachable. Stop private services, require a password or use a separate machine.

The Linux guest keeps its initial DNS resolver. After changing networks, run `keelbox stop devbox && keelbox start devbox`.

The SSH forward binds only to host loopback. For a dev server use [a preview](previews.md). See the [security model](../security-model.md#a-local-vm).

## Remove it

```sh
keelbox destroy devbox
```

Start it first to check for work held only there. `destroy` deletes the VM and disk, then lists [access to revoke](removing-a-box.md#what-stays-elsewhere). The last deletion removes keelbox's Lima and image. `keelbox forget devbox` keeps the VM and config for `keelbox up devbox`.

## Share memory across boxes

```sh
keelbox pool 8
keelbox pool
keelbox pool idle devbox 30
keelbox pool idle devbox
keelbox pool awake devbox
keelbox pool off
```

An 8 GiB budget fits two 4 GiB VMs. With a budget, `attach` wakes stopped VMs. During a reboot or shutdown, `start`, `up` and `attach` wait up to five minutes for SSH or shutdown.

Running VMs, pending starts and VMs set to start at login count, even after `forget`. To release a login reservation, set `target.vm.autostart: "off"`, run `keelbox start devbox`, then `keelbox stop devbox`.

While running, the VM accepts idle intervals of 2 to 1440 minutes. Activity or a missed two-minute check resets the timer. On Mac VMs predating idle shutdown, use `stop` or migrate to a new VM.

SSH commands, open agents, Remote Control, containers, backups and package installs keep the VM awake. So do jobs in agent or admin sessions, including `sudo` and background jobs in detached tmux panes.

A running `opencode serve` keeps the VM awake. Stop it on the box with `opencode service stop`.

Other system services, cron jobs and timers can go unnoticed. Shutdown ends them. Run `keelbox pool awake devbox` before unattended work. `pool off` ends only the budget and wake on attach.
