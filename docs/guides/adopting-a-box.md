# A server you already have

```sh
keelbox up
```

Two answers to the first question set up a server that keelbox does not create:

- **1, An existing server (SSH)**: a server you already log in to.
- **4, A server I create myself (cloud-config)**: a new server at any provider, started from a snippet keelbox prints.

The server must run Ubuntu 24.04 or 26.04 on amd64 or arm64, with internet access over IPv4. An IPv6-only server needs NAT64 with DNS64, because GitHub has no IPv6 address. Agents and access, and Sign in, work as for [your first box](../getting-started.md).

For an [LXC container](troubleshooting.md#an-lxc-container), enable nesting and the TUN device for Tailscale. Apply checks both first.

## A server you reach over SSH

At step 2, give the server address and the account you log in as, either `root` or one with sudo such as `ubuntu`. Include the port if you use one. For `ssh -p 2222 ubuntu@example.org`, run

```sh
keelbox up acme --host example.org:2222 --ssh-user ubuntu
```

Use the address itself. A jump host set with `ProxyJump` in `~/.ssh/config` works too.

At the first connection keelbox pins the server's host key without asking when your `~/.ssh/known_hosts` already has it, or when the address is a machine of yours on your tailnet, which Tailscale has already authenticated. Otherwise it shows the ed25519 fingerprint and asks `Does it match? Trust it from now on?`, with No preselected: run `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the server itself to compare. It refuses the server later if the key changes.

keelbox checks Ubuntu and sudo without changing anything. If your key fails, it offers `ssh-copy-id` or a line for the provider's console. If sudo needs a password, it asks at step 4 and at Set up. keelbox never reads it.

The hostname supplies the default box name. Renaming the machine requires confirmation.

At step 4 keelbox reads the server as root, still changing nothing. If it already runs other software, you get more questions: see [a machine already in use](machine-in-use.md).

keelbox checks SSH access from this computer. If `AllowUsers` excludes `admin`, setup stops. If it omits `agent` with configured keys, setup warns. Keep source limits when adding logins, for example `AllowUsers ubuntu@10.0.0.0/8 admin@10.0.0.0/8`. Run `sudo sshd -t && sudo systemctl reload ssh`. A required second factor stops setup.

At Review, type `plan` to see every step before answering.

- Password and root logins can still work on newly admitted ports until the admin connects with sudo.
- Review lists SSH ports. Fresh UFW admits them. Tailscale setup admits `tailscale0` unless an inbound rule names it. Existing limits, logging and outgoing rules stay.
- keelbox asks before [reusing an account](machine-in-use.md#existing-accounts). It creates missing accounts and installs the software you chose.
- After an admin login, keelbox locks the image account unless configured to keep it.

`n` stops before changes. `keelbox up acme` continues later. Setup applies as the named account, then as `admin`. If the second login fails, use the first to correct it. On later applies, a refused admin key delays any remaining SSH hardening. Check `ssh admin@example.org true`, set `target.ssh.user: admin` and run `keelbox apply acme`.

## Your SSH rules

With incoming denied, UFW keeps SSH limited to your source or `tailscale0`, even with `public_ssh: open` or `lan`. After an admin apply over Tailscale, `auto` and `closed` remove only keelbox's public rules and restrict sshd to the tailnet. `lan` also permits private sources. `open` lifts the sshd restriction.

`ufw limit 22/tcp` refuses the sixth new connection in 30 seconds. After earlier contact, `keelbox up` waits 35 seconds and retries a refused connection once.

Before moving, allow your next address with `sudo ufw prepend allow from 203.0.113.5 to any port 22 proto tcp`. Substitute your address and port. This exempts that address from the limit. For public access after closure, set `host.firewall.public_ssh: open` and run `keelbox apply acme`.

## A server you create yourself

Step 2 asks `Include the host key?` (Yes preselected), so keelbox recognises the server at the first connection. Without it, you compare fingerprints then.

A yes at Review creates nothing. keelbox prints a cloud-config, saves it in `~/.config/keelbox/boxes/acme.cloud-config`, and tells you to create an Ubuntu 24.04 or newer server with it in the provider's "Cloud config" or "User data" field, and no SSH key. The cloud-config creates `admin` with your key and turns off SSH passwords and root login.

Then type the address at `The server's IP address, once it is running`. Ctrl-C there keeps the box as `waiting for the server`; `keelbox up acme` asks again. At the first connection keelbox replaces the snippet's host key with keys made on the server and deletes the saved file.

## The image's default account

Most cloud images have a default account, usually `ubuntu`, with your SSH key and sudo without a password. keelbox locks it once `admin` has logged in with your key: SSH and sudo refuse it, and its files stay. Only accounts cloud-init gave passwordless sudo are locked, never `admin`, `agent`, `root` or one you made. The [security model](../security-model.md) says why.

If `target.ssh.user` names that login, keelbox keeps it for later commands. To retire it, set `target.ssh.user: admin` and run `keelbox apply acme` from another computer. Use your admin name if different.

To keep the account, set this in `~/.config/keelbox/boxes/acme.yaml` and run `keelbox apply acme`:

```yaml
users:
  lock_cloud_user: false
```

To undo a lock, set the key above, then:

```sh
keelbox ssh acme --admin
sudo usermod --unlock ubuntu && sudo chage -E -1 ubuntu
```

Without the key, the next apply locks it again. `usermod` warns that the account has no password; that is expected, as it logs in with keys.
