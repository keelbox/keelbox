# Remove a box

```sh
keelbox destroy acme    # delete a cloud server or local VM and its disk
keelbox forget acme     # any other machine: stop managing it from this computer
```

`destroy` deletes the server or VM and its disk without taking a backup. You cannot undo it. `forget` changes only this computer. To stop paying for a server and keep its disk, [park the box](resize-park-resume.md#park) instead.

## Delete a cloud server

Push your work or copy it off before deletion. Check for overlooked files even when destroy finds nothing. Keep secrets out of Git.

```text
~/projects on acme may hold work that exists nowhere else:
  shop   not a git repository
  api    3 uncommitted changes, 2 commits not pushed
  notes  no remote
? Delete this work with the server? [y/N]
```

The check covers up to 50 entries in `~/projects`, including hidden directories, loose files and parents of nested repositories. Git reports changes, ignored paths such as `.env`, stashes, missing remotes and unpushed commits. Ignored build output and `node_modules` do not count. Remote-tracking refs may be stale or point back to the box. It flags unscanned worktrees unless Git marks them prunable. Doctor omits hidden entries and loose files from warnings. Destroy asks about unchecked work. Check symlinks, other files, Docker volumes and databases yourself.

A missing directory counts as empty. Unreadable, incomplete or older scans count as unknown. Unknown results or detected work prompt for confirmation (default No) and stop unattended deletion. `--yes` skips typing the name. `--discard-work` skips the check.

For a [local VM](mac-vm.md), start it first with `keelbox start acme`. The same check asks `Delete this work with the VM?`.

| Cloud | What destroy deletes |
|---|---|
| Hetzner | the server and the firewall `keelbox-acme` |
| AWS | the Lightsail instance, the static IP `keelbox-acme` and every snapshot keelbox made of the box |
| DigitalOcean | the Droplet, the firewall `keelbox-acme` and the tags keelbox made |
| Google Cloud | the VM and its disk, the firewall rules `keelbox-acme-allow` and `keelbox-acme-deny`, and the address `keelbox-acme` |

Only resources marked for this box are deleted. Unmarked namesakes stop deletion. For a parked box, destroy asks `Delete it without knowing?` before deleting the snapshot. On AWS, destroy stops while Lightsail is making a snapshot. Run it again once the snapshot finishes.

The config stays. `keelbox ls` shows `server destroyed` or `VM destroyed`. `keelbox up acme` creates an empty replacement.

## Forget a box

`keelbox forget acme` removes the box's config, what keelbox noted beside it, and its pinned host keys, after asking (`--yes` skips the question). It does not contact the machine. For a machine keelbox did not create, delete or wipe it at its provider yourself. A [local VM](mac-vm.md) stays with its disk and its config, and forget prints the `keelbox up` command that takes it up again.

For a cloud box, run `keelbox destroy acme` first if the server is to go. forget removes what destroy needs to find it, and afterwards only the cloud's console can delete it. forget says what stays billed and preselects keeping the box.

## What stays elsewhere

Before deletion, keelbox asks a reachable box to sign out of Tailscale. Afterwards, `destroy` lists the access to revoke. A line that starts with "if" is for a sign-in keelbox has no record of, such as one you made on the box yourself. Check accounts you added yourself too.

- The machine in the Tailscale admin console, and any auth key made for it.
- The agent's sign-ins: revoke its GitHub token and its Claude and OpenAI sessions in those accounts.
- Deploy keys and API tokens you gave the agent.
- The Hetzner token. `keelbox forget-token` removes keelbox's copy; delete the token itself in the Hetzner Console.
- `hetzner.token` and `tailscale.authkey` in `~/.config/keelbox`, if you made them.
- The keelbox binary and completions: [install keelbox](installing.md) lists them.

## Keep the machine, undo keelbox

A forgotten box keeps working as it was set up, and keelbox's timers on it keep running ([what a box does unattended](../concepts/how-it-works.md#what-a-box-does-unattended)). keelbox has no undo command. As the admin on the box, these do most of it:

```sh
# stop the agent's services: its tmux server and Remote Control
sudo loginctl disable-linger agent

# remove keelbox's timers, path units and services, before the binary they run
cd /etc/systemd/system
units=$(ls keelbox-*.timer keelbox-*.path keelbox-*.service 2>/dev/null)
sudo systemctl disable --now $units
sudo rm -f $units
sudo systemctl daemon-reload

# Removing the Docker guard can expose published ports. Close them first.
# Remove both jumps, both guard chains and the bridge cache. Drop only
# empty, unreferenced DOCKER-USER chains created by keelbox this boot.
guard=/usr/local/lib/keelbox/docker-user-guard.sh
if [ -x "$guard" ]; then sudo "$guard" remove; fi

# remove keelbox's files and state
sudo rm -rf /etc/keelbox /var/lib/keelbox /var/lib/keelbox-preview /var/cache/keelbox \
  /usr/local/lib/keelbox/docker-user-guard.sh /usr/local/bin/keelbox

# unlock the image's default account, if keelbox locked it
sudo usermod --unlock ubuntu && sudo chage -E -1 ubuntu
```

`usermod` warns that the account has no password: see [the image's default account](adopting-a-box.md#the-images-default-account).

These stay; remove each only if you want the effect listed:

| What | Removing it |
|---|---|
| `/etc/ssh/sshd_config.d/01-keelbox.conf` | lets sshd take password and root logins again, as far as its other settings allow |
| UFW | removes the inbound firewall |
| `/etc/sudoers.d/90-keelbox-admin` | removes the admin's sudo; do it from another account with sudo |
| `~/.local/bin/claude`, `~/.local/share/claude`, `~/.local/bin/codex` in the agent's home | removes the agent's `claude` and `codex` |
| `/etc/claude-code/managed-settings.d/51-keelbox-hooks.json`, `/etc/codex/requirements.toml` | removes keelbox's notification hooks |
| Docker, Tailscale, gh and the base packages | remove them with `apt`; mise is the single file `/usr/local/bin/mise` |
| `/etc/apt/apt.conf.d/52keelbox-unattended-upgrades`, `/etc/apt/preferences.d/keelbox-docker` | stops unattended updates from Tailscale's, Docker's and GitHub CLI's repositories, and lets Docker Engine leave its series |
| The accounts | `sudo userdel -r agent`, and `sudo userdel -r admin` from another account with sudo |

Every path keelbox writes is in [files on the box](../reference/box-files.md).
