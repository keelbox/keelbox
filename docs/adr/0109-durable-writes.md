# 0109: Which files keelbox flushes to the disk before relying on them

Date: 2026-12-22. Status: accepted.

## Context
keelbox replaced its binaries and several of its files by writing a temporary file and renaming it over the old one, or by writing in place with `install(1)`, without flushing either to the disk. On ext4 a new file's data, and the rename itself, can reach the disk many seconds after the rename returns; Ubuntu's cloud image mounts `/` with `commit=30`. An empty executable run by a shell prints nothing and exits 0, and systemd fails it with 203/EXEC.

On an LXD VM stopped with `lxc stop --force` just after the install had finished (`TestDurableInstall`), a fresh install by the installer came back missing in 5 of 5 rounds. An update by apply was never left empty, since ext4 flushes a file renamed over an existing one (`auto_da_alloc`). Its rename was lost in 1 of 10 rounds, and the old binary came back.

A flush costs most when other processes are writing. On ext4 in its default ordered mode, an `fsync` commits the journal, and the commit waits for data the other processes have written. Writes as the agent were measured on a 26.04 VM whose disk took 30 MB/s, while the agent wrote 50 MB a second, 10 writes each:

| Write as the agent | Median | Max | Over the 30 s limit |
|---|---|---|---|
| no flush (as before) | 1.1 s | 7.0 s | 0 |
| `fsync` of the file and the directory | 3.5 s | 13.3 s | 0 |
| `sync -- FILE`, uutils | 22.0 s | 35.0 s | 4 |

A second measurement, on a 4 GB VM with an unthrottled writer beside it, put the `fsync` row's median at 20 seconds and more, with 5 of 30 writes over the limit, where no flush had none. A first apply makes about 13 writes as an account.

`sync FILE` is no narrow flush everywhere. The uutils `sync` that Ubuntu 26.04 ships opens the file and then calls `sync()`, which waits for every dirty page on the machine.

## Decision
- **One helper.** `internal/durable` writes a temporary file beside the target, flushes it (`fsync`), renames it over the target and flushes the directory. A failure after the rename is reported as "written, but not confirmed on the disk". Two answers from the directory flush are not errors, as neither says anything about the disk: a file system that cannot flush a directory (`EINVAL`, `ENOTSUP`), and a directory the process may write in but not open (`EACCES`, `EPERM`).
- **Flushed:** files whose loss is not put back by itself, or breaks something until it is:
  - keelbox's own binary, from a release download, self-update, rollback and apply;
  - every file root writes on the box (`system.Real.WriteFile` and `CopyFile`): units, root's configs, `/usr/local/bin/keelbox`;
  - mise, restic and Caddy. They are unpacked under `/var/lib/keelbox/install.*`, which only root can change, and streamed to their paths by `CopyFile`, not `install(1)`. Apply removes any such directory left by a killed apply at its start; it holds the apply lock throughout, and only its steps make one.
  - the stored provider tokens, the laptop's `~/.ssh/config` and keelbox's `ssh_config`, the box config `apply` edits, and the agent skill files and Claude Code settings;
  - the agent's package request, previews and events files, which root's units read.
- **Not flushed: writes as another account** (`UserFS`: the agent's and admin's homes), as before this change. A lost one costs nothing until the next apply, which puts it back; a flush there makes every apply wait on whatever the agent is writing. The table above gives the measurements.
- **Except the admin's `~/.ssh/authorized_keys`, best effort.** Lost or emptied, it stops the admin's SSH login, and so the apply that would put it back. Once apply has written it, keelbox runs `sync -d` as the admin, never as root, on the file and then on `~/.ssh`. Each is waited for at most 5 seconds; one still going is left to finish on its own and the directory is not flushed after it. A failure is ignored. GNU coreutils 8.24 and later and uutils make one `fdatasync` of that path. coreutils 8.21 (Ubuntu 14.04) refuses `-d` and exits 1 without flushing anything. The step never fails for the flush. The agent's file is put back by the next apply, so it gets none.
- **The installer** flushes the binary and its directory with `sync -d PATH`, an `fdatasync` of that path in GNU coreutils 8.24 and later, uutils and BusyBox. Where that fails, as on macOS and the BSDs, whose `sync` ignores its arguments, it runs plain `sync`. `sync -f` (`syncfs`) was not used for the directory: on a box with one file system it waits for every dirty page, as `sync()` does. Each flush runs in the background and is waited for at most about 10 seconds, so 20 for the two, with one line printed past 3. A flush still going then carries on, and no flush fails the install.
- **Modes.** `durable.WriteFile` sets the mode it is given, whatever the umask. The callers whose files were created subject to the umask with a mode other than 0600 pass `durable.Umasked(perm)` to keep the mode they had.

## Consequences
- Once keelbox says a flushed file is in place, a power cut leaves the new file; one during the write leaves the old. In `TestDurableInstall`, with this change, 0 of 18 apply rounds and 0 of 16 installer rounds lost the binary.
- After a power cut, a file apply wrote in the agent's or admin's home can be missing or empty until the next apply. Doctor names each one as drift, and a plain apply puts it back: `TestAccountFilesLostToAPowerCutAreRepaired` checks every such file the sim writes (13 with both agents and Remote Control), each emptied and each removed, and the e2e test does so for four on a VM. In a file the account shares with keelbox (`authorized_keys`, `.bashrc`, `.tmux.conf`), only keelbox's block or line comes back; the account's own lines are lost.
- The admin's `~/.ssh/authorized_keys` is one of them, but is flushed once written, so a power cut after that step leaves the new keys (`TestDurableInstall`'s `admin keys` subtest). A cut before the flush has finished, or on a box whose `sync` lacks `-d`, can still leave it empty, and stop the admin's SSH login until they get in another way, such as the provider's console.
- A binary is streamed to its path, not read into memory (mise is about 217 MB).
- Stopping a VM hard drops its page cache but not the host's, so `TestDurableInstall` does not cover a drive's own write cache.
