# Config file

```sh
keelbox init acme.yaml --box acme --provider ssh
```

`keelbox up` writes your answers to `~/.config/keelbox/boxes/<box>.yaml`. **Just the basics** writes individual settings. To add features, edit the file and run `keelbox apply acme`.

## Rules for the whole file

- `version: 1` is required. Only a change that breaks old files bumps it.
- Errors, unknown keys included, are reported together with their key paths (exit 2).
- Omitted keys take their defaults.
- `~/` resolves where keelbox runs. Under `sudo`, that is the home of the user who ran sudo.
- Key files are read where keelbox runs and inlined before the config goes to the box.
- Name secrets only by file path. Files others can read are refused: `chmod 600 FILE`.
- Root keeps the applied config in `/etc/keelbox/keelbox.yaml` (mode 600) with keys inlined and `target.provider: local`.
- An older keelbox rejects keys it does not know. Remove them before `keelbox rollback` to it.

## Top level

| Key | Type | Default | Rules |
|---|---|---|---|
| `version` | int | none | Required. Must be `1`. |
| `box` | string | none | Required. Lowercase letters, digits and hyphens, starting and ending with a letter or digit, at most 63 characters. Names the cloud server, the tmux status label and, unless `host.hostname` is set, the host. On AWS at least 2 characters; on Google Cloud it starts with a letter and has at most 49. |
| `keep_on_box` | bool | `false` | Import sets it to `true`. Keeps omitted backup paths, exclusions, primer notes and the enabled Remote Control's directory from the applied config. |
| `channel` | string | `stable` | Only `stable` exists. |
| `agents` | list | `[claude-code, codex]` | Choose any of `claude-code`, `codex`, `antigravity` and `opencode` once each. `[]` installs none. See [agent permissions](../guides/work-on-the-box.md#agent-permissions) and [updates](../guides/upgrades.md#the-agent-clis). |

## target

Where the box runs and how keelbox reaches it.

| Key | Type | Default | Rules |
|---|---|---|---|
| `target.provider` | string | `local` | `local`: keelbox runs on the box. `ssh`: a machine you have. `hetzner`, `aws`, `digitalocean` or `gcp`: keelbox creates the server. `vm`: keelbox creates an Ubuntu VM on Linux with KVM or an Apple silicon Mac. |
| `target.ssh.host` | string | none | Required for `ssh`. An address or DNS name, not an `~/.ssh/config` alias. Optional for a cloud provider: commands after `create` connect to this name, trusting only the host keys already pinned for the server's IP. |
| `target.ssh.port` | int | `22` | Connection port, 1 to 65535. Set by e.g. `--host example.org:2222`. Does not configure sshd. |
| `target.ssh.user` | string | `users.admin.name` | keelbox keeps this login. A refused admin login defers any pending SSH hardening. An explicit `--ssh-user` overrides the login once and requires the handover to succeed. |
| `target.ssh.identity_file` | path | none | The private key for ssh. Unset: your ssh agent and default keys. |
| `target.ssh.known_hosts` | path | `~/.config/keelbox/known_hosts` | keelbox's own known_hosts, checked strictly. For Linux VM login startup, use an absolute path or one starting with `~/`. `~/.ssh/known_hosts` is not read. |
| `target.ssh.tailnet_host` | string | none | Where to reach the box on the tailnet: `host` or `host:port`. Unset: the Tailscale IPv4 the box reports. Commands try it first, then the public address (the host reaches its own VM at the VM's port), and it inherits the public address's pinned host keys. Needs `access.tailscale`. |
| `target.ssh.host_key` | string | none | `SHA256:` and 43 base64 characters, as `ssh-keygen -l` prints. keelbox pins only the offered key with this fingerprint. Unset: at a terminal keelbox pins a key your `known_hosts` or your tailnet vouches for, or shows the fingerprint and asks; without one it refuses. |
| `target.hetzner.server_type` | string | none | Required for `hetzner`. A server type such as `cpx22`; the architecture follows it. Editing it does not change an existing server: [resize](../guides/resize-park-resume.md) does, and rewrites this value. |
| `target.hetzner.location` | string | none | Required for `hetzner`. A location such as `fsn1`. |
| `target.hetzner.image` | string | `ubuntu-24.04` | A Hetzner system image for the type's architecture. `ubuntu-26.04` also works. |
| `target.hetzner.ssh_keys` | list | none | Names of SSH keys in the Hetzner project. `create` and `resume` need one. `create` installs them for `root` for the first connection, and `resume` names the same keys. |
| `target.hetzner.credential` | string | `hetzner` | The token's name in your OS credential store. Lowercase letters, digits, `.`, `_` and `-`. More in [the Hetzner token](../guides/credentials.md#hetzner-an-api-token). |
| `target.hetzner.token_file` | path | none | A mode 600 file holding the API token, instead of the credential store. Lookup order: `HCLOUD_TOKEN`, this file, `hcloud_context`, the credential store, then `~/.config/keelbox/hetzner.token`. |
| `target.hetzner.hcloud_context` | string | none | A context of Hetzner's `hcloud` CLI, 1.44.0 or newer. keelbox asks hcloud for the token each time and keeps no copy. Not with `token_file`. More in [the hcloud CLI's token](../guides/credentials.md#using-the-hcloud-clis-token). |
| `target.hetzner.labels` | map | none | Extra server labels, in Hetzner's syntax. keelbox always adds `keelbox=true` and `keelbox-box=<box>`, and deletes only servers with both. |
| `target.aws.region` | string | none | Required for `aws`. A region with Lightsail, such as `eu-central-1`. |
| `target.aws.profile` | string | none | The AWS CLI profile whose sign-in keelbox uses. Unset: the CLI's default. More in [AWS sign-in](../guides/credentials.md#aws-nothing-kept). |
| `target.aws.bundle` | string | none | Required for `aws`. An active Linux Lightsail bundle id with a public IPv4 address, such as `medium_3_0`. Editing it does not change an existing instance. `resize` moves to a larger plan only, and rewrites this value. `resume` needs a plan at least as large as the one the box was parked on. |
| `target.aws.blueprint` | string | `ubuntu_24_04` | An active Lightsail OS blueprint id: Ubuntu 24.04 or newer. |
| `target.aws.availability_zone` | string | none | Such as `eu-central-1a`. Unset: the region's first available zone. |
| `target.aws.tags` | map | none | Extra instance tags. Letters, digits and `+ - = . _ : / @`; no key starting `aws:`. keelbox always adds `keelbox=true` and `keelbox-box=<box>`, and deletes only instances with both. |
| `target.digitalocean.region` | string | none | Required for `digitalocean`. A region slug such as `fra1`. A parked box resumes only in its snapshot's region. |
| `target.digitalocean.size` | string | none | Required for `digitalocean`. A Droplet size slug such as `s-2vcpu-4gb`. Editing it does not change an existing Droplet; `resize` does, and rewrites this value. At `resume` its disk must be at least the box's. |
| `target.digitalocean.image` | string | `ubuntu-24-04-x64` | An image slug or id: Ubuntu 24.04 or newer. |
| `target.digitalocean.context` | string | none | The doctl context whose sign-in keelbox uses. Unset: doctl's current one. Letters, digits, `.`, `_` and `-`. More in [DigitalOcean sign-in](../guides/credentials.md#digitalocean-nothing-kept). |
| `target.digitalocean.tags` | list | none | Extra Droplet tags. Letters, digits, `:`, `_` and `-`. keelbox always adds `keelbox` and `keelbox-box-<box>`, which this list cannot name, and deletes only a Droplet with both. |
| `target.gcp.project` | string | none | The Google Cloud project id. Unset: gcloud's configured project. `keelbox up` always writes it. More in [Google Cloud sign-in](../guides/credentials.md#google-cloud-nothing-kept). |
| `target.gcp.zone` | string | none | Required for `gcp`. A Compute Engine zone such as `europe-west3-a`. |
| `target.gcp.machine_type` | string | none | Required for `gcp`. An x86 machine type of the zone, such as `e2-medium`; the image is Ubuntu 24.04. Editing it does not change an existing VM; `resize` does, and rewrites this value. |
| `target.gcp.disk_gb` | int | `50` | Boot disk size in GB, 10 to 65536, deleted with the VM. Used only at create: `resize` keeps the disk, and `resume` restores the size it had. |
| `target.gcp.labels` | map | none | Extra VM labels. Lowercase letters, digits, `_` and `-`, the key starting with a letter. keelbox always adds `keelbox=true` and `keelbox-box=<box>`, which this map cannot name, and deletes only a VM with both. |
| `target.vm.cpus` | int | `2` | At least 2. `resize` changes this, the memory and the disk of an existing VM. Editing them here does not. |
| `target.vm.memory_gib` | int | `4` | At least 4. The host keeps 4 GB. |
| `target.vm.disk_gib` | int | `64` | At least 20. The most the disk grows to. |
| `target.vm.autostart` | string | `off` | `login` starts the VM at macOS login or when the Linux systemd user manager starts. `keelbox start` puts a change in force. On Linux it also refreshes the service to use the stable Homebrew link when it points to this installation. |

With `vm`, `target.ssh.host`, `port` and `host_key` are errors, `public_ssh` defaults to `lan`, and `auto` and `closed` are errors: the host reaches its VM from a private address.

`create` checks the region, size and image with the cloud before creating anything, and lists the values it accepts.

## host

| Key | Type | Default | Rules |
|---|---|---|---|
| `host.hostname` | string | `box` | Same rule as `box`. Added to `/etc/hosts` if unresolved. `up` keeps the machine's hostname. |
| `host.timezone` | string | `UTC` | A zone name in `/usr/share/zoneinfo`, such as `Europe/London`. |
| `host.locale` | string | `C.UTF-8` | A UTF-8 locale such as `en_GB.UTF-8`, generated if needed and set as `LANG`. |
| `host.swap` | size | `2G` | Use a size such as `512M` or `2G`. `0`, `off` or `none` leaves swap alone. `/swapfile` is created only on a machine without swap. A container uses its host's swap. |
| `host.packages` | list | none | Extra apt packages. Omission never uninstalls them. Only `host.firewall.enabled` installs `ufw`. |
| `host.unattended_upgrades` | bool | `true` | Unattended security updates, and [updates](release.md#updates-between-applies) from the Tailscale, Docker and GitHub CLI repositories keelbox added. `false` turns them off. |
| `host.auto_reboot` | string | `nightly` | The basics use [`never`](#auto_reboot). |
| `host.firewall.enabled` | bool | `true` | Fresh UFW admits SSH, `tailscale0` and allowed ports. Existing rules and logging stay. Restricted outbound defaults or persistent firewall packages stop apply. `false` skips UFW. |
| `host.firewall.public_ssh` | string | `auto` | [Public access](#public_ssh) to all SSH ports. Disabling Tailscale opens SSH or fails with `closed`. `true` and `false` mean `open` and `closed`. |
| `host.firewall.allow` | list | `[]` | Non-SSH ports for the LAN or a named network. [Fields below](#allow). `up` offers listening services. |
| `host.firewall.outbound` | string | `open` | `up` highlights [`internet-only`](../guides/limit-what-a-box-can-reach.md). It limits direct private and on-link connections, broadcast and multicast even without UFW. Root services can still connect. Only `keelbox network acme --open` lifts a live or applied limit. |
| `host.firewall.outbound_allow` | list | `[]` | Exceptions for every account in `internet-only` mode. Give an IP address or CIDR in `to`, an optional `port` (1 to 65535, TCP and UDP) and `why` (one printable line up to 256 bytes). Omitting the port admits every protocol. |
| `host.firewall.link_local_accounts` | list | `[]` | Accounts besides root that keep link-local addresses, a cloud's metadata service among them, on every port: [below](#link_local_accounts). |
| `host.power.sleep` | string | `allow` | `never` masks the sleep, suspend and hibernate targets and has logind ignore the lid and idle; with a display manager running, the logind part takes effect at the next boot. Reboots and shutdowns still work. `allow` undoes only what `never` did. For [a laptop or desktop used as a box](../guides/machine-in-use.md). |
| `host.disk.warn_percent` | int | `85` | 1 to 99, below `fail_percent`. Raises `disk-warn` when `/`, `/home` or `/var/lib/docker` is this full, and daily while it stays over. |
| `host.disk.fail_percent` | int | `95` | At most 99. Raises `disk-full`. |

### auto_reboot

| Value | Effect |
|---|---|
| `auto_reboot: nightly` | Reboots between 01:00 and 06:00 in `host.timezone`, once idle for 30 minutes, and raises `rebooting`. |
| `auto_reboot: weekly` | The same on Sunday night. If the box is busy all night, it reboots on the next idle night. |
| `auto_reboot: never` | Only `keelbox reboot` reboots it. |
| `auto_reboot: "04:00"` | unattended-upgrades reboots at that time, whatever is running. |

A desktop session, recent typing or a connection without a terminal (such as VS Code's) holds off the reboot. So does a backup, a busy Claude Code process or the agent using over 10% of the CPUs. The box reboots at most once in 20 hours.

The watch run also checks for tmux output or conversation writes in the last five minutes. It checks Claude Code projects, Codex sessions and, when selected, Antigravity's `~/.gemini/antigravity-cli/brain` and OpenCode's `~/.local/share/opencode/opencode.db` and `opencode.db-wal`. Any database write counts. A quiet task using another storage path can look idle.

After an orderly reboot, `sessions.recovery` reopens local chats in their tmux panes. Claude Code uses `claude --resume ID` where possible and Codex uses `codex resume --last`. Both keep flags such as `--model`. A plain `agy` or `opencode` session reopens with `--continue`. This selects the latest conversation, so two panes can open the same one. Antigravity reopens with the current permission mode even if it started under another. Other arguments except `-c` and `--continue` leave these panes at a shell. Sign-ins, servers and Codex Cloud chats do not reopen. Recovery requires an orderly shutdown.

### public_ssh

| Value | Effect |
|---|---|
| `public_ssh: auto` | An admin apply over Tailscale closes public SSH. An apply from outside the tailnet or with lapsed proof reopens SSH to the internet, even after switching from `lan`. |
| `public_ssh: lan` | As `auto`, but private addresses keep SSH where UFW permits it (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` and `fc00::/7`). `keelbox up` offers this on a LAN. |
| `public_ssh: open` | Apply opens SSH. |
| `public_ssh: closed` | After proof, stays closed through outages and public sessions. Doctor fails until closed. |

Closure removes keelbox's public UFW and cloud SSH rules. sshd restricts logins by address. Your UFW restrictions apply in every mode. See [closing public SSH](../guides/public-ssh.md).

### allow

| Entry | Field | Rules |
|---|---|---|
| port | `port` | One port, 1 to 65535, or a range such as `8000-8010`. Never SSH or a range that includes it. |
| port | `proto` | `tcp` (default) or `udp`. |
| service | `service` | A preset from [known services](services.md). Opens every port the vendor lists, TCP and UDP; takes no `port` or `proto`. |
| both | `from` | `lan` (default): the private ranges under `public_ssh`. Or a CIDR such as `192.168.1.0/24`, never `0.0.0.0/0`. |
| both | `name` | Optional rule name: lowercase letters, digits and hyphens, at most 32. A service's rules are named after it. |

```yaml
host:
  firewall:
    allow:
      - {service: unifi}
      - {name: games, port: 27015-27030, proto: udp}
```

Each source and port gets a UFW rule marked `keelbox allow NAME` and a [Docker guard exception](../security-model.md#unintended-public-ports). DNAT exceptions match the original port. Other forwarding rules still apply. Matching owner rules stay. Removing entries removes managed rules. Requires `host.firewall.enabled: true`.

### link_local_accounts

To give a service access beyond the [link-local exceptions for DNS, time and DHCP](../security-model.md#the-agents-network-rule), name its account.

```yaml
host:
  firewall:
    link_local_accounts: [do-agent]
```

| Rule | Detail |
|---|---|
| Names | Use up to 16 names from `/etc/passwd`. Exclude root and the agent. |
| What a name opens | The agent can relay through any named service it controls. |
| An account the box lacks | Gets no rule. `keelbox doctor` warns until the account exists or the name is removed. |
| What stays refused | The box's own SSH port. |
| UFW | Applies even with `host.firewall.enabled: false`. |

## users

| Key | Type | Default | Rules |
|---|---|---|---|
| `users.lock_cloud_user` | bool | `true` | Lock [the image login](../guides/adopting-a-box.md#the-images-default-account) after admin confirmation unless named by `target.ssh.user`. Local `up` from that login writes `false`. |
| `users.admin.name` | string | `admin` | Lowercase Linux name, up to 31 characters, starting with a letter or `_`. Not `root`, `daemon`, `bin`, `sys`, `nobody`, `syslog`, `docker` or the agent's name. |
| `users.admin.reuse_existing` | string | none | Approve this account and its keys with the value from `keelbox plan acme --impact`. All logins get passwordless sudo. |
| `users.admin.ssh_authorized_keys` | list | none | OpenSSH public key lines: `ssh-ed25519`, `ssh-rsa`, `ecdsa-sha2-nistp*`, `sk-ssh-ed25519@openssh.com` or `sk-ecdsa-sha2-nistp256@openssh.com`. |
| `users.admin.ssh_authorized_key_files` | list | none | Local `.pub` files, one or more keys each. Paths can resolve to different keys on different computers. `keelbox up` writes keys under `ssh_authorized_keys`. The admin needs at least one key across both lists for key-only SSH. |
| `users.admin.sudo` | bool | `true` | The admin always has passwordless sudo. `false` is an error; leave the key out. |
| `users.agent.name` | string | `agent` | As `users.admin.name`. |
| `users.agent.reuse_existing` | string | none | Separate approval at [review](../guides/machine-in-use.md). |
| `users.agent.ssh_authorized_keys` | list | none | As for the admin. `login`, `attach`, `sessions` and `ssh` log in as the agent with one of these. |
| `users.agent.ssh_authorized_key_files` | list | none | As for the admin. |
| `users.agent.permissions` | string | `auto` | `auto` checks Ubuntu packages through a root service. `manual` needs `keelbox approve`. `full` grants passwordless sudo. See [agent permissions](../guides/work-on-the-box.md#agent-permissions) for Antigravity and OpenCode prompts. |
| `users.agent.sudo` | bool | `false` | Alias of `users.agent.permissions: full`. A value that disagrees with `permissions` is an error naming the key to remove. |
| `users.agent.limits.cpu` | string | none | Total agent CPU share, `5%` to `100%`, as `CPUQuota` on the agent's `user-UID.slice` (75% of 4 CPUs is `CPUQuota=300%`). At 100% keelbox omits the quota. `keelbox up` proposes 75% for CPU and memory on [a machine that runs other services](../guides/machine-in-use.md). |
| `users.agent.limits.memory` | string | `90%` | A share of RAM, `10%` to `95%`; a size of at least 256M such as `8G`; or `none`. At this ceiling (`MemoryMax`) the kernel stops the agent's largest process and the rest keep running; the same share of swap applies. The remaining RAM keeps SSH, Tailscale and the admin responsive. A ceiling you set also slows the agent's services from 90% of it (`MemoryHigh`); the default does not. `none` lifts keelbox's ceiling. `limits: {memory: none}` alone removes all keelbox limits. CPU and memory shares [follow the box's size](../guides/resize-park-resume.md#when-you-resize-the-machine-yourself). A fixed size stays fixed. |
| `users.agent.limits.cpu_weight` | int | `50` | `CPUWeight` on `user.slice` and the agent's slice, 1 to 10000. System services have 100, so they get two thirds of contended CPU. |
| `users.agent.limits.io_weight` | int | `50` | As `cpu_weight`, for disk (`IOWeight`). Works only on disks using the `bfq` scheduler; doctor says which do. |
| `users.agent.git.name` | string | none | The name on the agent's commits: one line, at most 100 characters, no `<` or `>`. With `email`, apply sets `user.name`, `user.email` and, when unset, `init.defaultBranch main` in the agent's global git config. Without both, git on the box refuses to commit and doctor warns. |
| `users.agent.git.email` | string | none | The email on the agent's commits. Needs `name`. |

Container memory shares use bytes based on the smaller of `MemTotal` and `/sys/fs/cgroup/memory.max`.

On the agent's slice the last drop-in to set each property wins. To override `50-keelbox-limits.conf`, use a file that sorts after it, such as `90-mine.conf`. For `MemoryMax`, `systemctl set-property` writes `50-MemoryMax.conf`, which sorts before it. keelbox leaves your files alone. Doctor warns if one overrides a keelbox setting.

Keys in keelbox's managed block of `authorized_keys` are replaced on each apply. Keys you add outside the block are kept.

## runtime

| Key | Type | Default | Rules |
|---|---|---|---|
| `runtime.dev_tools` | bool | `true` | [Compilers and utilities](box-files.md#packages-and-services) and higher inotify limits. |
| `runtime.docker` | bool | `true` | Docker Engine, Compose and Buildx. The agent uses rootless Docker. With `false`, Docker keeps running without keelbox updates. Apply updates an enabled [guard](../security-model.md#unintended-public-ports) and doctor checks it. Both check system socket access outside `full`. |
| `runtime.node` | bool | `true` | mise in `/usr/local/bin`, with the release's Node and pnpm for the agent. |
| `runtime.gh` | bool | `true` | GitHub CLI from GitHub's apt repository. |

Disabled tools stay installed.

## sessions

| Key | Type | Default | Rules |
|---|---|---|---|
| `sessions.tmux` | bool | `true` | The managed tmux config and the sessions module. `false` also turns off `recovery`, `start_on_boot` and `welcome`. |
| `sessions.recovery` | bool | `true` | Only the server at `/tmp/tmux-UID/default` [restores sessions](../guides/sessions.md#after-a-reboot) at startup. Saves run every 15 minutes and pause if a failed layout cannot be copied. Recovery requires `tmux`. |
| `sessions.start_on_boot` | bool | `true` | `keelbox-tmux.service` starts tmux at boot. With `false`, apply disables the unit without stopping tmux. Manual starts still honour `recovery`. |
| `sessions.watchdog` | bool | `true` | Every two minutes, restarts the agent's tmux server if it is gone and a stopped Remote Control. At most 3 restarts an hour per unit, then one alert and hourly tries. Needs `start_on_boot`. More in [after a reboot](../guides/sessions.md#after-a-reboot). |
| `sessions.welcome` | bool | `true` | A new tmux session opens with [the welcome](../guides/sessions.md#the-welcome), once. `false` removes it; the status line stays. |
| `sessions.remote_control.enabled` | bool | `false` | Runs `claude remote-control` as the agent's user service `keelbox-claude-remote-control.service`, for [the Claude app](../guides/remote-control.md). Needs `claude-code` in `agents`; `directory` or `spawn` without it is an error. Starts once you have signed in with `keelbox login`. |
| `sessions.remote_control.directory` | path | `projects` | Projects directory under the agent's home. Letters, digits, `.`, `_`, `-` and `/`. Created even with Remote Control off. Sessions start here. `status`, `doctor` and `destroy` check it. |
| `sessions.remote_control.spawn` | string | `same-dir` | `same-dir`: every session in the directory. `worktree`: each in its own git worktree; the directory must be a git repository. |

## access

| Key | Type | Default | Rules |
|---|---|---|---|
| `access.tailscale.enabled` | bool | `true` | Install Tailscale from its signed repository and run `tailscaled`. `false` skips the access module. |
| `access.tailscale.auth_key_file` | path | none | A mode 600 file holding a Tailscale auth key. apply joins the tailnet with it and deletes the box's copy after the run. Unset: `keelbox login` joins. An error with Tailscale off. More in [an auth key file](../guides/automation.md#a-tailscale-auth-key-file). |
| `access.tailscale.hostname` | string | `host.hostname` | The name on the tailnet. Same rule as `box`. |

## primer

| Key | Type | Default | Rules |
|---|---|---|---|
| `primer.enabled` | bool | `true` | Write the primer, `/etc/keelbox/AGENTS.md`, which tells the agents what the box is. Claude Code reads it through `~/.claude/CLAUDE.md`, Codex through `~/.codex/AGENTS.md`, Antigravity through `~/.gemini/AGENTS.md` and OpenCode through `~/.config/opencode/AGENTS.md`. |
| `primer.notes` | string | none | Text appended to the primer under "Box notes". Use a YAML block scalar. |

## previews

Previews publish the agent's dev servers on the tailnet with `keelbox expose`: [preview a dev server](../guides/previews.md).

| Key | Type | Default | Rules |
|---|---|---|---|
| `previews.enabled` | bool | `true` when Tailscale is enabled | Install Caddy, its system user `keelbox-preview` and the previews service. `true` with Tailscale off is an error. `false` skips the module and leaves what an earlier apply installed. |
| `previews.ports` | range | `8401-8499` | The HTTPS ports previews use, on the box's tailnet addresses only. At most 1000 ports, between 1024 and 65535. TCP ports `host.firewall.allow` opens are skipped; a range left with none is an error. |

## backup

Backups are off until `backup.repository` is set; any other backup key without it is an error. Setting one up: [back up and restore](../guides/backups.md).

| Key | Type | Default | Rules |
|---|---|---|---|
| `backup.repository` | string | none | A restic S3 repository on Backblaze B2, Cloudflare R2, AWS S3 or MinIO: `s3:https://HOST[:PORT]/BUCKET[/PREFIX]`, such as `s3:https://s3.eu-central-003.backblazeb2.com/my-bucket/acme` on B2. `s3:http://` is accepted. No credentials in the URL. The first backup creates the bucket if it can. |
| `backup.credentials_file` | path | none | Required. A mode 600 AWS-style credentials file with a `[default]` profile holding `aws_access_key_id` and `aws_secret_access_key`. Copied root-only to `/etc/keelbox/backup/s3.credentials`. With provider `local` it must be in a directory only root can change. |
| `backup.password_file` | path | none | Required. The restic repository password, mode 600, copied to `/etc/keelbox/backup/restic.password`. Without it no snapshot can be read: keep a copy off the box. Must differ from `credentials_file`. The same directory rule holds with provider `local`. |
| `backup.schedule` | string | `daily` | A systemd `OnCalendar` expression for `keelbox-backup.timer`, such as `hourly` or `*-*-* 03:00`. A run missed while the box was off happens at the next boot. |
| `backup.keep.daily` | int | `7` | `restic forget --keep-daily`, per path. `0` leaves the rule out. |
| `backup.keep.weekly` | int | `4` | `--keep-weekly`. |
| `backup.keep.monthly` | int | `6` | `--keep-monthly`. One rule must exceed 0. Only complete runs prune the paths backed up. |
| `backup.paths` | list | the agent's home | Absolute, clean paths, not `/`, no commas. A path in the agent's or admin's home is read and restored as that account; any other as root. |
| `backup.exclude` | list | `node_modules`, `.cache`, `.npm`, `.pnpm-store`, `.local/share/pnpm`, `.local/share/mise`, `.local/share/claude/versions`, `.codex/packages`, `.local/share/keelbox/antigravity`, `.opencode/bin`, `.local/share/docker`, `.local/share/containers`, `.rustup`, `.cargo/registry`, `go/pkg/mod`, `keelbox-restore` | tar `--exclude` patterns, matched against any part of a path. The defaults leave out what apply reinstalls. Setting the list replaces the defaults. To include a CLI, copy the list and omit its installation directory. A pattern cannot start with `-`. Directories with a `CACHEDIR.TAG` are always left out. |
| `backup.stale_after` | duration | `48h` | doctor fails when the last successful backup is older. At least `1h`. |

### Secrets already on the box

[`keelbox export`](cli.md#export) sets both backup file fields and each configured channel `*_file` to `on-box`. Apply keeps each non-empty, root-owned mode 600 copy. The box name and destinations must match the applied config. To replace secrets or change destinations, give local paths. Export omits `access.tailscale.auth_key_file`.

With an imported config, backups use the box's applied `backup.keep` until you run `keelbox apply`.

## Notifications and scheduled doctor

Nothing is sent until a channel is listed. Setting one up: [notifications](../guides/notifications.md).

### notify

| Key | Type | Default | Rules |
|---|---|---|---|
| `notify.channels` | list | `[]` | At most 8. Fields under [channels](#channels). |
| `notify.mute` | list | `[]` | Event kinds never sent, such as `agent-done`. Kinds under [events](#events). |
| `notify.quiet_hours` | string | none | `HH:MM-HH:MM` in the box's timezone; may cross midnight. Events below urgent wait and arrive as one digest when quiet hours end. |
| `notify.quiet_hours_urgent` | bool | `true` | Urgent events go through quiet hours. |
| `notify.agent_text` | bool | `false` | Add the agent CLI's own notification text, at most 200 characters, which can name commands and files. Without it an agent event carries the box name, the CLI, the kind, the reason, the project directory's name and the time. |

### Channels

With [`on-box`](#secrets-already-on-the-box), `keelbox notify test` uses the installed copy.

| Type | Field | Required | Rules |
|---|---|---|---|
| every type | `name` | yes | Unique. Lowercase letters, digits and hyphens, at most 32 characters. |
| every type | `type` | yes | `ntfy`, `pushover`, `telegram` or `webhook`. |
| every type | `level` | no | The lowest level sent: `info` (default), `warn` or `urgent`. |
| ntfy | `topic_file` | yes | A file holding the topic. On ntfy.sh anyone who knows the topic can read and post to it. |
| ntfy | `server` | no | Default `https://ntfy.sh`. A server URL without credentials or a path. |
| ntfy | `token_file` | no | A file holding an access token, sent as `Authorization: Bearer`. |
| Pushover | `token_file` | yes | A file holding the application's API token. |
| Pushover | `user_file` | yes | A file holding your user key or a group key. |
| Telegram | `chat_id` | yes | A numeric chat id, or `@name` for a channel the bot posts to. Not a secret, so it goes in the config. |
| Telegram | `bot_token_file` | yes | A file holding the bot's token. |
| webhook | `format` | yes | `json` or `text`. |
| webhook | `url_file` | yes | A file holding the URL, without credentials. |
| webhook | `header_file` | no | A file holding one `Name: value` line, sent as a request header. |

A field of another type is an error.

- Each `*_file` is a mode 600 file with the value on one line. apply copies it root-only to `/etc/keelbox/notify/` on the box.
- The ntfy server and webhook URL must be `https://`, except `http://` to loopback, a tailnet address or a `*.ts.net` name. To an address on the box itself, keelbox sends only when root, a system account or the admin owns the listening socket.
- `format: json` posts an object with `text`, `title`, `message`, `level`, `kind`, `box`, `source`, `time`, `key` and `fields`; Slack and Mattermost show `text`. `format: text` posts one line as `text/plain`.
- A failed send is retried after 2, 4, 8 minutes and so on, at most an hour apart, and dropped after 24 hours. Errors give the HTTP status or network problem, never the URL, header or token.
- `keelbox notify test acme` tests every channel, reading the files the config names, so it works before an apply.

| Level | ntfy priority | Pushover priority | Telegram |
|---|---|---|---|
| info | 3 | -1 | silent |
| warn | 4 | 0 | with a notification |
| urgent | 5 | 1 | with a notification |

Pushover's priority 2, which repeats until acknowledged, is not used.

### Events

| From | Kind | Level | Raised when |
|---|---|---|---|
| agent CLIs | `agent-done` | info | An agent finished a turn. Antigravity must also report that it is idle. Antigravity and OpenCode report only the main conversation's outcome. |
| agent CLIs | `agent-needs-input` | warn | Claude Code asks permission, asks a question or has waited about a minute for you. Codex or OpenCode asks for approval. |
| agent CLIs | `agent-limit` | warn | Claude Code reports a rate limit, billing, sign-in or account error. Antigravity exhausted its token budget. |
| agent CLIs | `agent-error` | info | Claude Code, Antigravity or OpenCode stopped on an error. |
| doctor | `doctor-failed` | urgent | A scheduled doctor check started failing. Raised once, however long it fails. |
| doctor | `doctor-warning` | warn | A check started warning, with `doctor.notify_warnings`. |
| doctor | `doctor-cleared` | info | A failing check passes again. |
| watchdog | `watch-recovered` | info | The watchdog brought back the tmux server or Remote Control. |
| watchdog | `watch-gave-up` | urgent | The watchdog used up its restarts for the hour. |
| disk | `disk-warn` | warn | A disk reached `host.disk.warn_percent`. |
| disk | `disk-full` | urgent | A disk reached `host.disk.fail_percent`. |
| watch | `box-resized` | warn | The box changed size. The message gives both sizes, the ceiling if known and any delay lowering it. |
| memory | `out-of-memory` | warn | The kernel stopped agent processes for lack of memory. Names them, with what each held, where the kernel log has them. |
| power | `power-back` | warn | The box is back after [an unclean shutdown](../guides/machine-in-use.md#after-a-power-cut-or-crash), three minutes after boot. |
| updates | `updates-pending` | warn | Security updates wait, or a reboot is needed. Again weekly while either stays. |
| updates | `rebooting` | info | The box reboots for an update, with `host.auto_reboot` nightly or weekly. |
| apply | `apply-finished` | info | An apply ended while no computer followed it. |
| apply | `apply-failed` | urgent | Such an apply failed. |
| installs | `install-request` | warn | With `users.agent.permissions: manual`, a package request waits for `keelbox approve`. Names the packages, not the agent's reason. |
| keelbox | `test` | info | `keelbox notify test`. |
| keelbox | `notify-throttled` | warn | Agent events went over their budget and were dropped. |
| backup | `backup-failed` | warn | First failed or partial run after a complete backup or setup. |
| backup | `backup-stale` | urgent | Accepted in `notify.mute`; never raised. |

Codex has no hook for usage limits, so a Codex limit raises no event.

Agent events have a budget: one per session and kind every 2 minutes, 30 an hour, 100 a day. An `agent-done` within 30 seconds of an `agent-needs-input` for the same session is dropped. Over budget, one `notify-throttled` an hour says how many were dropped. keelbox's own events have no budget.

### doctor

| Key | Type | Default | Rules |
|---|---|---|---|
| `doctor.schedule` | string | `hourly` | Set a systemd `OnCalendar` expression or `off`. When enabled, doctor also runs five minutes after boot. A check that may have failed because of a network outage, a timeout or another temporary problem must fail twice in a row to count. |
| `doctor.notify_warnings` | bool | `false` | Also raise `doctor-warning` when a check starts warning. |

Only this scheduled run records its result and raises events; `keelbox doctor` from your computer does neither. doctor warns when a channel's last send failed, and when an event has waited over an hour.

## reports

Problems with keelbox that the agent writes up, after asking you, for you to review and send: [reports](../guides/reports.md).

| Key | Type | Default | Rules |
|---|---|---|---|
| `reports.enabled` | bool | `true` | The agent may save keelbox reports to the box's inbox with `keelbox report`, and the primer tells it how. `false` drops that from the primer, and the box discards reports the agent files. |

## Minimal configs

A machine you have, over SSH:

```yaml
version: 1
box: acme
target:
  provider: ssh
  ssh:
    host: 203.0.113.10
users:
  admin:
    ssh_authorized_key_files: [~/.ssh/id_ed25519.pub]
  agent:
    ssh_authorized_key_files: [~/.ssh/id_ed25519.pub]
```

A new cloud server differs in the `target` block only. Hetzner:

```yaml
target:
  provider: hetzner
  hetzner:
    server_type: cpx22
    location: fsn1
    ssh_keys: [laptop]
```

AWS, a Lightsail instance:

```yaml
target:
  provider: aws
  aws:
    region: eu-central-1
    bundle: medium_3_0
    profile: keelbox
```

DigitalOcean, a Droplet:

```yaml
target:
  provider: digitalocean
  digitalocean:
    region: fra1
    size: s-2vcpu-4gb
    context: keelbox
```

Google Cloud, a Compute Engine VM:

```yaml
target:
  provider: gcp
  gcp:
    project: my-project
    zone: europe-west3-a
    machine_type: e2-medium
```
