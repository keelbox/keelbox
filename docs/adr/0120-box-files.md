# 0120: Take a box to another computer in one file

Date: 2026-12-28. Status: accepted.

## Context

After [0119](0119-box-ssh-keys.md) grants a second computer access, it needs the updated public keys, the settings and the pins. Copying the YAML alone leaves paths that only work on the first computer.

## Decision

- Export works offline. Version 1 is one YAML document, limited to 512 KiB. It carries the box name, addresses, public host keys, tailnet record, parked mark and selected config fields. Resolve public keys before filtering. Never copy a provider sign-in, SSH identity or known-hosts path, join key or setup answers. A schema test requires a classification for each new field.
- A VM or local machine needs a tailnet address. Its entry on the second computer uses SSH. The host retains control of the VM. VM login and apply remember the guest's address so export needs no connection.
- Export writes a flushed mode 600 file without replacing an existing name. It also supports standard output. The settings disclose addresses, labels and public keys. Transfer the file directly between computers you trust.
- Import uses the same field list and normal config validation. Reject aliases, extra documents, control characters, paths and SSH options. Check the address syntax and the public keys before showing the provider, addresses and fingerprints. The file supplies both the addresses and their pins. Confirmation or `--yes` accepts that association. It gives no independent proof of origin. Review the settings before applying.
- Derive pin names from the displayed endpoints. A conflict shows both sets of fingerprints and stops even with `--yes`. Check again under the pins lock. Under the box lock, flush the existing forms of state, then the pins, then publish the config with a hard link that fails if the name exists. As in [0109](0109-durable-writes.md), flush the parent directories too. An interruption can leave state and accepted pins but no registered box. Repeating the import can finish it.
- The ready record lets SSH commands use the saved address. Server operations still check the provider and its labels. Import compares the local public key with the agent's list. It suggests the quoted add command or attach. Neither transfer command changes the box.
- Where paths on the box or free-form primer notes were set, `keep_on_box` takes omitted values from root's applied config. A transfer cannot choose backup paths, exclusions or a working directory, or add instructions to the primer.
- A backup or notification secret becomes `on-box`. Skip staging it. Before apply and again under the apply lock, require the corresponding non-empty, root-owned mode 600 copy. Keep that copy and let notification tests read it. Equivalent settings leave the applied config alone. A replacement requires a path to the original file. Check destinations against the applied config where available so an edited file cannot redirect an installed token.
- An older keelbox treats `on-box` as a filename. With no such file it stops before uploading, as the staging test checks. Two identical backup paths or an unknown `keep_on_box` also stop older versions at validation. Use a current binary on both computers. An old binary could read a real file named `on-box` in its working directory.
