# 0112: A box as an Ubuntu VM on the owner's Mac

Date: 2026-12-23. Status: accepted. Extends ADR 0007, 0021 and 0099.

## Context
keelbox needs an Ubuntu machine, and many owners have an Apple silicon Mac with room for one. Making a VM by hand means choosing a tool, an image, an account, a forward and a way to check the guest's host key before keelbox starts.

We tried Lima 2.3.1 with Apple's Virtualization framework on macOS 26 with a disposable Ubuntu 24.04 VM. The first apply made 88 changes and a second made none, also after a guest reboot and after a cold stop and start. Host keys, files, hostname and accounts stayed. The VM started in under ten seconds.

## Decision
- `target.provider: vm` is a box in a Lima VM on this Mac. It is reached over SSH like every other box, and apply, doctor and the agent's limits are the same as on a server.
- keelbox fetches what it needs itself: `limactl` from Lima's release and Ubuntu's dated cloud image, both pinned in the release manifest with a SHA-256 and followed by `make pins`. Nothing is installed with Homebrew, and a Lima the owner has is neither used nor changed. `limactl` alone, without the release's other files, is enough.
- Everything is under `~/.config/keelbox/vm`: `limactl`, a record per box, and a Lima home of keelbox's own with the disks. The record and the VM's own config carry the same random ID. Every start, stop, resize and deletion, also of a VM that never started, first checks that directory, name and marks agree with the record, and refuses otherwise. The record is written before the VM is made. A VM that never started holds nothing, and is made again once its marks are checked; one that has started is never replaced. An interrupted creation can leave an empty directory, which goes too. A directory with anything in it but no marks stays, and the error says how to give it up. Lima gives a VM whose disk is missing an empty one, also when launchd starts it, so each VM has the image under a name of its own, which goes after its first start: from then on there is nothing to make a disk from. `keelbox forget` leaves the VM with the box's config beside it, under the box's own name whatever the file was called, and `keelbox up` takes both up again.
- The VM runs in Lima's plain mode, with no mounts, no SSH agent, no proxy settings and none of the owner's own keys. One forward leads from a loopback port of the Mac to the guest's sshd. The guest cannot reach the Mac's loopback. This Mac always uses that port, also when the box is on the tailnet.
- The guest writes its SSH host keys to its serial console, which Lima keeps in a file on the Mac. keelbox pins them from there at each start it makes, before it connects, so a stop and a start also mend a pin that no longer fits. They are pinned under a name made from the VM's ID (ssh's `HostKeyAlias`), because every VM has the same address and ports can change hands.
- Two scripts run in the guest at every start, before keelbox can log in. One lets the admin's keys in the first time, in the block that apply keeps from then on, so a key taken off the config stays out. The other writes the sshd drop-in described below.
- `public_ssh` is `lan` for these boxes, and `auto` and `closed` are refused. A forwarded connection reaches the guest from 192.168.5.2, so closing SSH to private addresses would also stop Lima, which logs in at every start. No address outside the Mac but the tailnet's leads to that sshd, so apply closes nothing there and doctor does not warn that it is open.
- Reading commands never start a VM. `keelbox start` and `stop` do, and `keelbox up` starts a stopped one.
- keelbox asks Ubuntu to shut down over SSH and waits up to five minutes. `limactl stop` cuts the VM off after 30 seconds and reports success, so it is only for a guest that does not answer. Once Ubuntu has taken the shutdown it is only waited for: it refuses SSH by then. The record says so until the VM is off or has been started since, also when a stop or a start gives up waiting.
- Starting at login is a launchd job Lima writes for the owner's account. It is off unless chosen, and does not start the VM again when it ends: Lima's option for that is turned off, so a stop stays a stop.

## Alternatives
- **vfkit** drives the same framework with less around it. keelbox would then convert the image, find the guest's address and keep the process alive itself. A NAT address can also bring macOS's Local Network prompt.
- **Asking the owner to install Lima** (`brew install lima`) puts another tool's setup before the first question and leaves its version open.
- **A key made on the Mac and handed to the guest**, as on the clouds (ADR 0007), needs a rotation on the first connection. The console already carries the guest's own key.
- **Starting at boot**, before anyone logs in, is a system job in Lima, which needs the owner's password. Ending it also ends the VM it runs, and nobody has tried it on a Mac yet, so keelbox does not offer it.

## Consequences
- Lima's own key stays in the admin's `authorized_keys`, and Lima adds it again at each start. Its private half is in `~/.config/keelbox/vm/lima/_config` and goes when the last VM is destroyed, with Lima and the image. Whoever can read the owner's files on the Mac already controls the disk.
- The connection Lima starts a VM over stays open and reads as a login, which would hold back planned restarts for ever. A drop-in in the guest has sshd close it after five unused minutes.
- The guest can reach what the Mac can reach: the internet, the LAN, the tailnet's addresses while the Mac is on one, and the Mac's own services that listen on every network. The limits on the agent's own network still apply inside the guest.
- Any program on the Mac can connect to the forwarded port. It gets as far as sshd's key check.
- The VM pauses while the Mac sleeps, and the projects are on the VM's disk only.
- Another computer reaches the box at its tailnet address. Only this Mac can start, stop, resize or destroy it.
- Not tried yet: a new login. Intel and Linux hosts are refused.
