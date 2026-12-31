# 0145. Removing keelbox from a machine the owner keeps

Date: 2026-12-30. Status: accepted. Extends ADRs 0015, 0017 and 0030.

## Decision

`uninstall` takes an SSH or local box. Destroying provisioned machines and forgetting local records remain separate operations. The staged binary reads the applied configuration on the box and checks the box name. It holds the apply lock from planning through confirmation and removal. A dry run skips the lock and stops after printing the plan.

File and block steps expose their definitions. An explicit table orders removals and records exceptions. A simulated apply checks the table against file steps and marked outputs of custom steps. When apply writes a marked file, it keeps a receipt in a root-only directory: the checksum, mode and group it installed. A hash of the path names the receipt. Only a module can supply the destination. Home operations still run as the owner.

**Nothing is restored.** Every file uninstall removes is at a path only keelbox writes, so whatever was there before came from an earlier keelbox, marked or not. A few paths can hold somebody else's file: the apt sources and the agent's `docker.service`. Apply keeps the version it found there. Uninstall leaves those files and names the copy.

Removal requires an exact match with the receipt. Without one, the module's rendered bytes can establish a match. A damaged receipt counts as none. Leave other files for review. An edited or unverified unit is stopped and disabled, and its file stays. A hook that stays keeps the binary it calls. Before removal, the plan can offer `keelbox apply` to update older files if all affected features are still enabled. While a unit, hook or the binary remains, the laptop keeps its config. The error asks the owner to check the remaining files, delete those no longer needed and repeat `keelbox uninstall`.

In shared files remove matching blocks, exact primer and tmux lines and the primer link. Recheck each planned edit before writing. Keep shared settings, packages, repositories, Docker, Tailscale, records and credentials, and name the credentials.

**Uninstall changes no UFW rule and never turns UFW off.** While UFW refuses what no rule allows, removing keelbox's rules would cut off the owner's services, SSH on another port among them. The plan lists the rules, says when Tailscale is the only way in over SSH, and gives the command to turn UFW off only where a record shows that keelbox turned it on. Apply writes that record, the accounts it created and the sleep targets masked before it, before it changes them. A box set up by an older keelbox has no record, and the plan says so.

The agent account and its data stay unless the owner types the account name. Its sessions end before its network rules go: stop the user manager and slice, then wait up to 30 seconds until nothing is left in the slice, and nothing under its user ID outside other containers. A container of the system Docker can use the same number for a user of its own. A failure names the process IDs. Deletion is the last step, after one more login check. The agent deletes its own home inside its user namespace, through rootlesskit, because containers write files there under subordinate user IDs. Docker's data goes first, so a failure there costs no project. Root removes only the empty home entry. A failure names what remains and the command for it, and a repeat finishes.

Keep the original session open. Check sudoers and sshd before the first change, because settings that already fail would fail again at the end. Check a fresh pinned SSH connection with connection sharing disabled and run sudo on it. Locally require another logged-in text console with administrative access. Stop triggers before services. Disable tmux startup without ending current sessions. Remove the network units and rules, then recheck access before changing SSH. Preserve the admin keys and sudo rule when that login is in use. Check sudoers and sshd, reload SSH and repeat the login test. On failure put back the access files changed in that phase and reload. Ctrl-C, a closed terminal or a dropped connection counts as a failure at the next check. The side on the box ignores the signals themselves, so nothing stops it halfway. It waits one minute for an answer, because a network that drops everything ends no connection for a quarter of an hour, and until then the access files would stay removed and the lock held.

keelbox's sshd setting for closed public SSH refuses logins whatever UFW allows. Removing it can open SSH to every network. The plan says when, and gives a command that keeps a copy under a name of the owner's.

Each retry inspects the remaining files. Only after success on the box may the laptop drop generated aliases, the last Include, unshared pins and its notes about the box. Archiving the registered YAML stops later alias regeneration. The intermediate suffix `.uninstalling` lets a retry finish locally even after pin removal. One left over from an earlier run is refused before the box is touched.

## Consequences

Removing network rules can expose services of the agent's and of system Docker. The owner should stop untrusted workloads first. A machine that loses power mid-operation can need console access. The manual checklist remains necessary for shared settings, unverified edits and credentials.

## Integration with 0.8.0

Use the listeners and UFW parser from [0140](0140-existing-server-access.md). Keep the account records from [0143](0143-existing-accounts.md) and refuse a mismatched identity. Without a record of the owner's sleep masks, leave them alone. Remove verified primer blocks separately from personal settings. Remove only the matching Antigravity hook from shared JSON.

A local receipt identifies a completed SSH uninstall by box name, address, port and host key file. This covers explicit config files, which stay in place. It stores no key or address. It lets a later apply explain why the public SSH port might still be closed. A missing pin alone proves nothing.
