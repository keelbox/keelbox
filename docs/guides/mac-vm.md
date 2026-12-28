# A box in a VM on your Mac

```sh
keelbox up devbox --provider vm
keelbox attach devbox
```

keelbox makes an Ubuntu 24.04 VM on this Mac and sets it up like any other box. There is no account to open and no bill. The box works while the Mac is awake.

## What you need

- A Mac with Apple silicon, macOS 13 or later and 8 GB of memory. 16 GB leaves more room for macOS.
- About 20 GB of free disk to start with. The disk file grows as the box fills it, up to the size you choose.

You install nothing else. keelbox downloads Lima, which runs the VM, and the Ubuntu image, up to 650 MB together. It checks both against checksums in the release and keeps them to itself: a Lima from Homebrew is neither used nor changed.

## Set it up

`keelbox up` offers "An Ubuntu VM on this Mac" as a place for the box. It asks for:

| Question | Preselected |
|---|---|
| CPUs, memory and disk | half the Mac's cores (2 to 4), a quarter of its memory (4 to 8 GB), 64 GB of disk |
| When should macOS start the VM? | Never: you do |

The other questions, and signing in, are those of [your first box](../getting-started.md#step-4-agents-and-access). Without a terminal, use `--cpus`, `--memory`, `--disk` and `--autostart`.

If setup stops, `keelbox up devbox` carries on with the same VM. Repeating the size and autostart flags gives advice only when they differ from the config.

## Turn it off and on

```sh
keelbox stop devbox
keelbox start devbox
```

`stop` waits up to five minutes for Ubuntu to shut down. The Mac gets the memory back. The disk stays. `keelbox ls`, `attach` and `status` check the VM's own processes, so another program can take its port without making it look ready. If Lima is missing, they fall back to checking the port. They leave a stopped VM off and suggest `keelbox start devbox`.

To have macOS start the VM when you log in, set `target.vm.autostart: login` in the box's config and run `keelbox start devbox`. `"off"`, the default, ends that.

## Sleep

The VM pauses while the Mac sleeps, and so does the agent. Closing a MacBook's lid is enough. keelbox does not change the Mac's power settings. For work that runs overnight, keep the Mac awake and plugged in, or use [a server](where-to-run.md).

## Reach it from other devices

Say yes to Tailscale, and your phone and other computers reach the box at its tailnet address while the Mac is awake: [sessions from a phone](sessions.md). Without Tailscale only this Mac reaches it. Only this Mac starts, stops, resizes or deletes the VM.

## Your files

Projects live on the VM's disk. No folder of the Mac is shared with it, so clone repositories in the box. macOS's Time Machine copies the whole disk file each time it changes; [back up the box](backups.md) for copies of single files.

## Change its size

```sh
keelbox resize devbox --memory 12 --disk 100
```

A running box restarts. The disk only grows.

## Network

The box reaches the internet and whatever the Mac reaches: your LAN, and your tailnet while the Mac is on one. It also reaches the Mac's own services that listen on every network, such as Remote Login, file sharing or a dev server on `0.0.0.0`. It does not reach what listens on `127.0.0.1` only. From outside the Mac nothing reaches the VM but your tailnet. To see a dev server in the box, use [a preview](previews.md). More: [the security model](../security-model.md#a-vm-on-your-mac).

## Remove it

```sh
keelbox destroy devbox
```

Start the VM first so keelbox can check for work that exists only there. After deleting the VM and its disk, keelbox lists [access to revoke](removing-a-box.md#what-stays-elsewhere). With the last VM, keelbox's Lima and the Ubuntu image go too. `keelbox forget devbox` leaves the VM and its config on the Mac, and prints the command to take it up again.
