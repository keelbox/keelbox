# A server you already have

```sh
keelbox up
```

Choose **An existing server (SSH)** or **A server I create myself (cloud-config)**.

Use Ubuntu 24.04 or 26.04 on amd64 or arm64. GitHub needs IPv4 or NAT64 with DNS64. Follow [your first box](../getting-started.md) for agent choices and sign-in.

For an [LXC container](troubleshooting.md#an-lxc-container), enable nesting and the TUN device for Tailscale. Apply checks both first.

## Your tmux, dotfiles and agents

Your own account keeps its tmux sessions, dotfiles, projects and sign-ins. keelbox sets up tmux and the agents under `agent`.

Docker may restart and the [image account](#the-images-default-account) may be locked. Claude Code and Codex can inherit [system-wide settings](../security-model.md).

With a saved config, check interruptions with `keelbox plan acme --impact` and steps with `keelbox plan acme`.

After setup, copy selected [settings and skills](agents-here.md). Preview [your project](bring-your-project.md) with `keelbox bring acme ./shop --dry-run`. Omit `--dry-run` to copy it. Sign in as the agent.

## A server you reach over SSH

At step 2, give the address, port and login (`root` or a sudo account). For example, to use port 2222, run

```sh
keelbox up acme --host example.org:2222 --ssh-user ubuntu
```

Use the address itself. A jump host set with `ProxyJump` in `~/.ssh/config` works too.

keelbox pins a known host key or one authenticated by your tailnet. Otherwise compare the fingerprint with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the server before accepting. A changed key stops future connections.

keelbox checks Ubuntu, memory and sudo without changing anything. Review warns if memory is low. If your key fails, it offers `ssh-copy-id` or a line for the provider's console. If sudo needs a password, it asks at step 4 and at Set up. keelbox never reads it.

The hostname supplies the default box name. Renaming the machine requires confirmation.

Step 4 [checks existing services](machine-in-use.md) as root without changing anything.

keelbox checks SSH access from this computer. If `AllowUsers` excludes `admin`, setup stops. If it omits `agent` with configured keys, setup warns. Keep source limits when adding logins, for example `AllowUsers ubuntu@10.0.0.0/8 admin@10.0.0.0/8`. Run `sudo sshd -t && sudo systemctl reload ssh`. A required second factor stops setup.

At Review, type `plan` to see every step before answering.

- Existing servers can accept passwords on newly admitted ports. Password and root logins stop after an admin apply over SSH with sudo.
- Review lists SSH ports. Fresh UFW admits them. Tailscale setup admits `tailscale0` unless an inbound rule names it. Existing limits, logging and outgoing rules stay.
- keelbox asks before [reusing an account](machine-in-use.md#existing-accounts). It creates missing accounts and installs the software you chose.
- After an admin login, keelbox locks the image account unless configured to keep it.

`n` stops before changes. `keelbox up acme` continues later. Setup applies as the named account, then as `admin`. If the second login fails, use the first to correct it. On later applies, a refused admin key delays any remaining SSH hardening. Check `ssh admin@example.org true`, set `target.ssh.user: admin` and run `keelbox apply acme`.

## Your SSH rules

With incoming denied, UFW keeps SSH limited to your source or `tailscale0`, even with `public_ssh: open` or `lan`. After an admin apply over Tailscale, `auto` and `closed` remove keelbox's public and LAN SSH rules and restrict sshd to the tailnet. `lan` also permits private sources. `open` lifts the sshd restriction.

`ufw limit 22/tcp` refuses the sixth new connection in 30 seconds. If SSH refuses a connection before login, `up`, `apply`, `doctor` and single-box `status` wait 35 seconds and retry once if that host and port answered earlier in the command. For the last three, a successful apply from this computer within two minutes also counts, including one during `up`. Timeouts and rejected keys get no such retry.

Before moving, allow your next address with `sudo ufw prepend allow from 203.0.113.5 to any port 22 proto tcp`. Substitute your address and port. This exempts that address from the limit. For public access after closure, set `host.firewall.public_ssh: open` and run `keelbox apply acme`.

## A server you create yourself

Step 2 asks `Include the host key?` (Yes preselected), so keelbox recognises the server at the first connection. Without it, you compare fingerprints then.

At Review, keelbox saves `~/.config/keelbox/boxes/acme.cloud-config`. Create the server yourself. Paste the snippet into Cloud config or User data. Add no SSH key. The snippet creates `admin` with your key and disables SSH passwords and root login.

Enter the server address or press Ctrl-C and resume with `keelbox up acme`. At first contact, keelbox replaces the snippet’s host key and deletes the saved file.

## The image's default account

After the admin connects, keelbox locks [cloud-init accounts with passwordless sudo](../security-model.md), usually `ubuntu`. SSH and sudo refuse them. Files stay. This excludes `admin`, `agent` and `root`.

If `target.ssh.user` names that login, keelbox keeps it for later commands. To retire it, set `target.ssh.user: admin` and run `keelbox apply acme` from another computer. Use your admin name if different.

To keep the account, set this in `~/.config/keelbox/boxes/acme.yaml` and run `keelbox apply acme`:

```yaml
users:
  lock_cloud_user: false
```

Only undo a lock keelbox applied. Check the account exists with `getent passwd NAME`. Replace `NAME` with the image account throughout. To keep managing the box, set the key above first.

```sh
keelbox ssh acme --admin
sudo usermod --unlock NAME && sudo chage -E -1 NAME
```

Without the key, the next apply locks it again. `usermod` warns that the account has no password; that is expected, as it logs in with keys.
