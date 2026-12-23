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

If setup stops, `keelbox up devbox` carries on with the same VM.

## Turn it off and on

```sh
keelbox stop devbox
keelbox start devbox
```

`stop` shuts Ubuntu down and gives the memory back to macOS; the disk stays. `keelbox ls` shows which VMs are stopped. Commands that use the box, such as `attach` and `status`, do not start a stopped one: they say how to.

To have macOS start the VM, set `target.vm.autostart` in the box's config and run `keelbox start devbox`:

| Value | Starts |
|---|---|
| `"off"` | when you run `keelbox start` |
| `login` | when you log in to the Mac |
| `boot` | when the Mac starts, before anyone logs in. macOS asks for your password to set this and to end it |

With FileVault on, a restarted Mac waits for someone to unlock its disk, and `boot` waits with it.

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

The box reaches the internet and whatever the Mac reaches: your LAN, and your tailnet while the Mac is on one. It does not reach what listens on the Mac's own `127.0.0.1`. From outside the Mac nothing reaches the VM but your tailnet. To see a dev server in the box, use [a preview](previews.md). More: [the security model](../security-model.md#a-vm-on-your-mac).

## Remove it

```sh
keelbox destroy devbox
```

This deletes the VM and its disk, after the same check for work that is only on the box as on a server. With the last VM, keelbox's Lima and the Ubuntu image go too. `keelbox forget devbox` leaves the VM and its config on the Mac; `keelbox up devbox` takes it up again as it was.
