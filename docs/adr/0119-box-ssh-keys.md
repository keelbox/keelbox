# 0119: Add and remove SSH keys without an apply

Date: 2026-12-28. Status: accepted.

## Context

Moving between computers used to require editing two key lists and applying the whole box. A stale config could also put a retired key back. [0097](0097-apply-keeps-ssh-keys.md) already protects additions against an apply from another computer.

## Decision

- `keys --mine` uses the public key selection from `up`. With a box name it honours the configured identity. For a live connection an identified sshd login takes precedence over that choice.
- The admin runs the uploaded binary in a separate temporary file under `/var/lib/keelbox/stage/`. The request carries public data only. It leaves apply's stage alone and takes the apply lock without waiting or following a run. Locally the same operation runs under sudo.
- Root reads the managed keys as in 0097, falling back to the applied copy on older boxes. Only those keys are selectable. The listing also reads each `authorized_keys` as its owner, up to 256 KiB. It shows up to 64 extra keys per file with printable comments. No line from a home directory supplies a managed key or a removal target.
- Add grants access to admin and agent. With `--agent-only` it adds only for the agent. It refuses that choice where the agent has sudo or the key already opens the admin. Removal matches a full or displayed fingerprint or one exact comment, counting the same key once across both users. It also deletes duplicates of that key outside the blocks, since an image can put the first admin key there.
- Root records removals in `/etc/keelbox/removed-ssh-keys.yaml` before editing the key lists. Keeping the public line lets an interrupted removal be retried by comment. A confirmed add clears the mark. Both checks on apply and the check before rollback refuse marked keys even with `--remove-keys`. That flag still handles deliberate omissions under 0097.
- Root writes the key record with the current copy's hash, replaces the blocks as their owners, then writes the config copy. Until the hash changes, the record also identifies the new grants from an interrupted add. Applying the old copy finishes those grants. Once the copy changes an apply missing a managed key stops as usual. Repeating the key command checks both files even if the record already changed.
- Writes follow [0109](0109-durable-writes.md). Root's files and the source config use flushed replacements. Home files on the box use the same rename as apply. The command reads back the files before reporting success. The source config changes last, with legacy file references resolved on the computer that holds the files. A lost reply or failed local edit needs a retry. Other computers still need a copy of the edited config.
- Removal checks this boot's journal for public key acceptances from root's sshd processes. It checks the live privileged monitor's user and start time before signalling it. It skips ancestors of the command and its own SSH peer. Missing records leave connections open, with a notice. It never targets a tmux server or an entire session scope. A user able to write their own file can grant access again.

## Compatibility

A current rollback checks the incoming config and the applied copy before handing the previous binary its config with the retained keys. A previous binary on the box leaves the separate removal list in place. A current computer uploads its own binary, so its checks work even there. An older computer uploads its older binary too. A version with 0097 still guards against losing managed keys and ignores the extra record field. It ignores the removal list and can restore a retired key. Versions before 0097 can also drop keys. Use a current keelbox on every computer. A newer command cannot enforce these checks on an older program running as root.

## Review amendment, 2026-12-28

These points supersede the corresponding parts of the decision above.

- Listing waits up to two seconds for a shared lock. Changes wait up to 30 seconds for the exclusive lock. The next remote staging run clears temporary `keys.XXXXXXXX` files over an hour old.
- The two default files are `~/.ssh/authorized_keys` and `~/.ssh/authorized_keys2`. Only the former gets a managed block. The listing compares its contents with root's record, flags missing and unchecked keys and includes unrecorded keys inside the block. It reports unreadable lines and every removed key it finds, even past the display limit. Agent-only grants check both admin files. No sshd setting changes.
- Removal writes the mark, record, admin files and config copy, then asks sshd to close matching connections before cleaning each agent file independently. A failed agent edit still lets the client update its config and exits 1 with a retry command. A config edit that cannot be made automatically prints the lines to change. Marks normalise unprintable comments. Retry by fingerprint.
- Local sudo preserves the SSH peer. A public key found on the box cannot identify a remote client. After suspend the journal timestamp can predate the process start time, so the connection stays open. Apply names grants it recovers from an interrupted add. Rollback checks the incoming config under the apply lock.
