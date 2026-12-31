# Files keelbox manages on a box

```sh
keelbox plan acme
```

Everything `keelbox apply` creates or changes on a box. `keelbox plan` shows the same steps with what would change.

A file keelbox owns outright starts with a "Managed by keelbox" comment and is rewritten on every apply: change the config instead. A file you also edit gets a marked block, from `# >>> keelbox ID >>>` to `# <<< keelbox ID <<<`, and text outside it is left alone.

Paths use the default account names, `admin` and `agent`. The root services that run between applies are called [unattended runs](../concepts/how-it-works.md#what-a-box-does-unattended) here.

## keelbox's own state

| Path | Mode and owner | What |
|---|---|---|
| `/usr/local/bin/keelbox` | 0755 root | The keelbox that last applied the box. Only `apply` installs it. |
| `/var/lib/keelbox/keelbox.previous` | 0755 root | The keelbox it replaced, for `keelbox rollback`. |
| `/var/lib/keelbox/logbook.jsonl` | 0644 root | The [logbook](#logbook). |
| `/var/lib/keelbox/stage/keelbox` | 0755 root, dir 0700 | The binary uploaded for the current or last remote command (`/run` is `noexec`). |
| `/var/lib/keelbox/stage/keys.XXXXXXXX` | 0755 root, dir 0700 | Temporary `keys` binary. Removed on exit. Remote `keys` runs clear leftovers over an hour old. |
| `/var/lib/keelbox/install.XXXXXXXX/` | dir 0700 root | While apply installs mise, restic, Caddy or an apt signing key: the download, checked against the release manifest, then removed. One left by an apply that was stopped is removed when the next starts. |
| `/usr/local/bin/.mise.new-*`, `/usr/local/bin/.restic.new-*`, `/usr/local/bin/.caddy.new-*` | file 0755 root | While apply installs that tool: the copy being written, renamed over the tool once it is on the disk. One left by an apply that was stopped is removed when the next starts. |
| `/var/lib/keelbox/stage/rollback.yaml` | 0600 root | The config a rollback applies when the SSH keys of the one applied before are not those on the box: that config with the box's keys. Kept until the next rollback. |
| `/etc/keelbox/keelbox.yaml` | 0600 root | The applied config, keys inlined, provider `local`. Commands on the box read it when no config is named. |
| `/etc/keelbox/ssh-keys.yaml` | 0600 root | Managed SSH keys, pending additions and the hash of the previous config copy. |
| `/etc/keelbox/removed-ssh-keys.yaml` | 0600 root | Public keys removed with `keys remove`. Apply and rollback check these before changing the box. |
| `/etc/keelbox/AGENTS.md` | 0644 root | The primer: what keelbox tells the agent CLIs about the box. It includes the size and memory allowance when written. |
| `/run/keelbox/` | tmpfs, dir 0700, files 0600 | During a remote run only: the shipped config (`run-<id>.yaml` for a detached apply) and the secrets the run needs: Tailscale auth key, backup credentials and password, and channel secrets as `notify.<channel>.<key>`. Deleted when the run ends (secrets once no apply runs), and gone at reboot. |
| `/tmp/tmp.XXXXXXXXXX/` | dir 0700, the login account | At the start of a remote command only: scp uploads the binary, config and secrets here, and root moves them to the two places above before the command runs. Left behind if the upload or install fails. When sudo asks for a password, the output waits beside it in `tmp.XXXXXXXXXX.out`, 0600. Where `/tmp` is on disk, these files touch the disk. |
| `/var/lib/keelbox/runs/` | 0640 root:sudo, dir 0750 | One log per apply started from another computer, `<id>.jsonl`, and `current`, the newest run's id. At most 4 MiB each; the ten newest are kept. Readable by the `sudo` group, not by the agent. |
| `keelbox-apply-<id>.service` | transient | An apply started over SSH, run with `systemd-run` so it outlives the connection. Output: `journalctl -u 'keelbox-apply-*'`. |
| `/run/keelbox-start.lock` | 0600 root | Held while an apply starts, so two commands cannot start two runs. |
| `/var/lib/keelbox/previews/caddy.json` | 0640 root:keelbox-preview, dir 0755 root | The rendered Caddy config for previews. |
| `/var/lib/keelbox/previews/status.json` | 0644 root | What is published and any problems, read by `keelbox expose`. |
| `/var/lib/keelbox/previews/tls/` | 0750 root:keelbox-preview | The box's Tailscale certificate, `cert.pem` 0644, and key, `key.pem` 0640. |
| `/var/lib/keelbox-preview/` | 0700 keelbox-preview | Caddy's state directory. |
| `/etc/keelbox/outside-addresses` | 0644 root | Addresses the box's sshd is reached at from outside that none of its interfaces carries (a cloud's public address, a forwarded port), one `ADDRESS:PORT` or `[IPV6]:PORT` a line. apply adds those keelbox commands report, keeping the 16 newest. You may edit it: remove an address the box is no longer reached at, or add one, then run `keelbox apply`. |
| `/etc/keelbox/backup/` | 0700 root | `s3.credentials` and `restic.password`, 0600 copies of `backup.credentials_file` and `backup.password_file`. |
| `/var/lib/keelbox/public-ssh.json` | 0644 root | SSH ports, state (`open`, `restricted` by UFW or `closed`), reason and tailnet proof. Your computer reads it to set the cloud firewall's SSH rule. |
| `/var/lib/keelbox/backup/status.json` | 0600 root, dir 0700 | Latest attempt, last complete backup, retention result and alert state. Partial runs include a count and sample of skipped paths and mount points. |
| `/var/cache/keelbox/restic/` | 0700 root | restic's cache. Deleting it only slows the next run. |
| `/var/lib/keelbox/restore/` | root | The default restore target for paths outside the agent's and admin's homes. |
| `/run/keelbox.lock` | 0600 root | Held exclusively by `apply`. Unattended runs hold it shared and skip while an apply holds it. |
| `/run/keelbox-daytwo.lock` | 0600 root | Held by one unattended run at a time. |
| `/run/keelbox-backup.lock` | 0600 root | Serialises scheduled and manual backups through retention. |
| `/run/keelbox-installs.lock` | 0600 root | Held by the install service, `keelbox approve` and `keelbox deny`, the only writers of `requests.json`. |
| `/run/keelbox-vm` | root | The local VM's instance ID, written at boot. |
| `/var/lib/keelbox/watch/vm-idle` | 0600 root | Optional idle shutdown interval and instance ID. |
| `/var/lib/keelbox/watch/state.json` | 0644 root, dir 0755 | Watch heartbeat, boot ID, watchdog restarts and give-ups, disk alerts sent, last session save, pending update count, size used for limits and any pending resize. With idle shutdown, the VM instance ID, interval, check times and last reason for staying awake, which can include a process name and PID. A heartbeat over 10 minutes old fails doctor. For two minutes after boot, a heartbeat from an earlier boot only warns. |
| `/var/lib/keelbox/watch/resume.json` | 0600 root | Written before keelbox reboots the box and at every orderly shutdown: each tmux pane that ran Claude Code or Codex and the command that reopens its conversation. Removed once replayed after boot, or 20 minutes after the boot if a pane did not come back. |
| `/var/lib/keelbox/power/state.json` | 0644 root, dir 0755 | The current boot and the last unclean shutdown found, and when it was reported. |
| `/var/lib/keelbox/power/clean-shutdown` | 0644 root | Touched at every orderly shutdown and removed at boot. A boot without it followed a power loss, crash or hard reset. |
| `/var/lib/keelbox/reports/<id>.json` | 0600 root, dir 0700 | A report the agent filed with `keelbox report`, plus box facts root added: keelbox version and release, Ubuntu version, architecture, size and failing doctor checks. Read and sent only by you, with [`keelbox reports`](../guides/reports.md). |
| `/var/lib/keelbox/status.json` | 0644 root | The [status snapshot](#the-status-snapshot), rewritten by every watch run. |
| `/var/lib/keelbox/notify/queue/` | 0700 root, files 0600 | One file per event waiting to be sent, dropped after 24 hours. |
| `/var/lib/keelbox/notify/cursor.json` | 0600 root | How far the agent's events file has been read. |
| `/var/lib/keelbox/notify/ratelimit.json` | 0600 root | Agent events let through, for the budgets. |
| `/var/lib/keelbox/notify/last.json` | 0600 root | Each channel's last send and error, without secrets. |
| `/var/lib/keelbox/notify/events-run` | 0600 root | When the events service last started (at most every 5 seconds). |
| `/etc/keelbox/notify/` | 0700 root | With `notify.channels`: 0600 copies of each channel's secret files, `<channel>.<key>`. Unused copies are removed, and the directory with the last channel. |
| `/var/lib/keelbox/doctor/last.json` | 0644 root, dir 0755 | The last scheduled doctor run: time, counts, findings that are not ok, and alerts out. |
| `/var/lib/keelbox/installs/mode.json` | 0644 root, dir 0755 | The box name, agent account and `users.agent.permissions`, read by the agent's `keelbox install`. The install service reads the applied config instead. |
| `/var/lib/keelbox/installs/requests.json` | 0644 root | Root's record of package requests: at most 20 waiting and the last 50 decided. Each has root's ID (which `keelbox approve` takes), the agent's ID, time, account, checked package names, the agent's stated reason, and a state with root's reason: `pending`, `approved`, `installing`, `installed`, `refused`, `failed` or `denied`. |
| `/var/lib/keelbox/installs/installed.json` | 0644 root | Packages installed for the agent: name, when, and which request. `keelbox status` lists them and flags those `host.packages` does not name. `apply` never removes them. |
| `/var/lib/keelbox/installs/told.json` | 0644 root | Packages apply last reported missing from `host.packages`, so it reports them once. |
| `/var/lib/keelbox/installs/run`, `apt-update` | 0600 root | When the install service last started (at most every 2 seconds) and last refreshed the package lists (at most hourly). |

## The status snapshot

`/var/lib/keelbox/status.json` holds, as of the last watch run:

- the release, the keelbox version, the agent account's name and whether keelbox reports are off;
- CPUs, memory, and disk use per mount;
- pending security updates and a needed reboot, counted hourly;
- the last apply, backup (including the number skipped, without names) and boot, and whether that boot followed an unclean shutdown;
- the last scheduled doctor run's counts and failing checks;
- the agent CLIs' active, previous and blocked versions;
- the agent's CPU and memory use against its limits;
- the agent's tmux sessions and Remote Control's state;
- up to 50 names in the agent's projects directory including hidden entries and loose files, with Git state, ignored path, stash and linked worktree counts. A completed scan sets `projects.checked`. A failed scan omits `projects`;
- how many package requests wait for `keelbox approve`.

It holds no secrets, and every account reads it without sudo: that is how `keelbox status --all` and the agent's `keelbox status` read it. The agent's command also reads memory use and the ceiling from the running slice.

## Logbook

`/var/lib/keelbox/logbook.jsonl` gets one record per apply, failed ones included, and one per action an unattended run takes. It holds what keelbox changed, never command output or secrets. Records are only appended.

```json
{"time":"2026-11-21T15:05:25.490349411Z","box":"acme","keelbox":"v0.1.0","release":"2026.11.4","config_hash":"a52f0a6337de","result":"ok","checked":74,"changes":[{"module":"logbook","step":"keelbox-binary","detail":"install this keelbox (v0.1.0) as /usr/local/bin/keelbox"}],"seconds":0.275171381}
```

Read it on the box with `sudo tail -n 3 /var/lib/keelbox/logbook.jsonl | jq .`.

| Field | Meaning |
|---|---|
| `time`, `box`, `keelbox`, `release` | When, which box, which binary and which release manifest. An unattended run's record carries the release of the last converged apply. |
| `kind` | Absent for an apply. `watch`, `doctor` or `power` for an unattended run's action, with `result` `ok` or `failed` and `changes` saying what it did. `install` for a package request. |
| `from_release` | Set when the apply moved the box to another release. |
| `config_hash` | The first 12 hex characters of the SHA-256 of the effective config. |
| `result` | `ok`, `partial`, `failed` or `interrupted`, as below. |
| `checked`, `changes`, `deferred`, `failed` | The number of steps checked, and the steps changed, deferred and failed, each with module, step and detail. |
| `seconds` | The run time. |

| `result` | Meaning |
|---|---|
| `ok` | Every step applied. |
| `partial` | A soft step or one account's step failed. That account's later steps are in `failed` as skipped; the rest applied. |
| `failed` | A box step failed and the run stopped; `error` says where. |
| `interrupted` | The run was stopped between two steps, by Ctrl-C or from the computer that started it. `error` names the next step. |

A rewritten drop-in counts as a change even if apply defers a live limit that still differs after reload. The watch run records a resize, any delay and the first failed attempt. Later failures go to the journal.

An `install` record is written when a request is installed, refused or denied, or starts waiting for approval. Its step is the request ID, such as `request-3f2a9c1e`, and it carries the account, the checked package names and, for a refusal, the reason in fixed words. Its `result` is `failed` only when apt-get did not install the packages. It never holds the agent's stated reason or apt's output.

The downgrade guard reads the newest apply record whose result is `ok` or `partial`.

## System files

| Path | Module | Notes |
|---|---|---|
| `/etc/ssh/sshd_config.d/50-keelbox-vm.conf` | none | Only on a local VM, written at each start and not by apply: `UnusedConnectionTimeout`, so that the connection Lima starts the VM over does not count as a login for good. It can hold back idle shutdown for the first five minutes. By this file keelbox also knows that there is no public SSH to close. |
| `/etc/ssh/sshd_config.d/02-keelbox-tailnet-only.conf` | host | Only while public SSH is closed: `DenyUsers *` on non-tailnet, non-loopback addresses. |
| `/etc/ssh/sshd_config.d/01-keelbox.conf` | host | Local setup writes this before package installation or repair if SSH is idle. An existing listener waits for an outside admin login with sudo. Key-only SSH, no root login, no X11 forwarding, no agent forwarding for the agent. sshd keeps the first value it reads. Changes on a running server use `sshd -t`, rollback on failure and a reload. |
| `/etc/cloud/cloud.cfg.d/99-keelbox.cfg` | host | Only where cloud-init identifies AWS: `ssh_deletekeys: false`, `preserve_hostname: true`, `users: []`, so a disk booted on a new instance (after `resize` or `resume`) keeps its host keys, hostname and accounts. Also written for `provider: ssh` machines on AWS. See [AWS](clouds.md#aws-lightsail). |
| `/etc/keelbox/admin.account` | host | Root, 0600. Admin name and UID. Cloud and VM setup record the bootstrap name until apply adds the UID. |
| `/etc/keelbox/agent.account` | host | Root, 0600. Agent name and UID after creation or approval. |
| `/etc/sudoers.d/90-keelbox-admin` | host | `admin ALL=(ALL:ALL) NOPASSWD:ALL`, validated with `visudo`. |
| `/etc/sudoers.d/91-keelbox-agent` | host | Only with `users.agent.permissions: full` (or `users.agent.sudo: true`). In `auto` and `manual`, apply removes its own rule. A local edit needs `--adopt`. |
| `/etc/sudoers.d/90-keelbox-bootstrap` | host | Never written. apply removes it once the admin logs in and the configured login no longer needs it. Doctor fails while it remains. |
| `/etc/sysctl.d/60-keelbox.conf` | host | inotify limits for file watchers. |
| `/etc/terminfo/x/xterm-ghostty` | host | Compiled with `tic` as a copy of the release's `ghostty` entry, so a shell reached over `ssh` from Ghostty or cmux edits lines and draws `vim`, `less` and tmux correctly; kitty's `xterm-kitty` comes from the `kitty-terminfo` package. Where the release has no `ghostty` entry (Ubuntu 24.04), it copies `xterm-256color`. apply copies it again when the release's entry changes, makes it readable by every account (0644, its directory 0755), and removes it once a package installs `xterm-ghostty`, such as Ubuntu's `ghostty`. Its description reads `keelbox alias of` the entry copied; an entry of that name keelbox did not compile is left alone. |
| `/etc/apparmor.d/keelbox-bwrap` | host | Only where `kernel.apparmor_restrict_unprivileged_userns` is 1 and Ubuntu ships no `bwrap-userns-restrict` (Ubuntu 24.04). Ubuntu's own profile for `/usr/bin/bwrap`, taken from its `apparmor-profiles` package, so the agent CLIs' sandboxes can use a user namespace. Loaded with `apparmor_parser`, rolled back if refused, and removed once Ubuntu's file is in `/etc/apparmor.d`. |
| `/etc/cron.deny`, `/etc/at.deny` | host | A line naming the agent, when cron or at is installed. apply also removes the agent's crontab and at jobs. An `/etc/cron.allow` or `/etc/at.allow` naming the agent is left to you, and that step fails with the fix. |
| `/etc/apt/apt.conf.d/21keelbox-auto-upgrades` | host | Unattended upgrades on or off. |
| `/etc/apt/apt.conf.d/52keelbox-unattended-upgrades` | host | unattended-upgrades reboots at the time in `host.auto_reboot`, or never; with `nightly` or `weekly` the watch run reboots instead. An `Origins-Pattern` entry per vendor repository keelbox added (`site=pkgs.tailscale.com`, `site=download.docker.com`, `site=cli.github.com`), added to Ubuntu's origins in `50unattended-upgrades`, so their updates install daily too ([updates between applies](release.md#updates-between-applies)). |
| `/etc/hostname`, `/etc/hosts` | host | Set with `hostnamectl`. A `127.0.1.1 NAME # keelbox` line is added only if the name does not resolve. |
| `/etc/default/locale`, timezone | host | Through `update-locale` and `timedatectl`. |
| `/etc/systemd/system/user-UID.slice.d/50-keelbox-limits.conf` | host | `CPUWeight`, `IOWeight` and any `MemoryMax`, `MemorySwapMax` and `CPUQuota` for the agent account. In containers keelbox writes memory shares in bytes. It removes this file with `limits: {memory: none}` alone. Other drop-ins stay. The [last file to set each property](config.md#users) wins. |
| `/etc/systemd/system/user@UID.service.d/50-keelbox-limits.conf` | host | With an explicit ceiling, points the agent's user manager at `/etc/keelbox/agent-user`. |
| `/etc/keelbox/agent-user/systemd/user/{app,background,user}.slice.d/50-keelbox-limits.conf` | host | With an explicit ceiling, sets `MemoryHigh` at 90% of it on the agent's work slices. A running user manager gets it at runtime until it restarts. |
| `/etc/systemd/system/user.slice.d/50-keelbox-limits.conf` | host | `CPUWeight` and `IOWeight` for logins against system services. Removed with `limits: {memory: none}` and no other limit. |
| `/etc/systemd/user.conf.d/50-keelbox-oom.conf` | sessions | `DefaultOOMPolicy=continue`: when the kernel stops a process for memory, only that process ends, not the whole tmux pane with the agent CLI in it. |
| `/etc/systemd/user/keelbox-tmux.service.d/50-keelbox-oom.conf`, `/etc/systemd/user/keelbox-claude-remote-control.service.d/50-keelbox-oom.conf` | host | Unless there are no limits: `OOMPolicy=continue`, so the unit keeps running when one of its processes is stopped at the memory ceiling. |
| `/swapfile`, a line in `/etc/fstab` | host | Only with a size in `host.swap`, on a machine without swap. A container uses its host's swap. |
| `/etc/subuid`, `/etc/subgid` | runtime | A 65536-ID range for the agent, appended if missing. |
| UFW rules | host | Fresh defaults deny in and allow out. `keelbox tailnet` admits `tailscale0` unless an inbound rule already names it. `keelbox ssh` admits SSH until closure. `keelbox allow NAME` covers configured sources and ports, including `ssh-lan` for private ranges. Existing SSH restrictions take precedence over both public and LAN rules. |
| `/etc/keelbox/agent-net.nft`, `/etc/systemd/system/keelbox-agent-net.service` | host | The `inet keelbox_agent` nftables table, matched on the socket owner's uid. To every account but root it refuses all SSH ports on the box's own addresses, each address in `/etc/keelbox/outside-addresses`, and link-local and metadata addresses. At link-local addresses the agent's uids are refused first; then `systemd-resolve` (port 53), `systemd-timesync` and `_chrony` (UDP 123), `systemd-network` (UDP 67 and 547, ICMPv6) and the accounts in `host.firewall.link_local_accounts` pass. Loaded before the network comes up. Doctor's `host resolver` flags an `/etc/resolv.conf` naming only link-local resolvers, and `host link-local-accounts` a named account without a rule. |
| `/usr/share/keyrings/tailscale-archive-keyring.gpg`, `/etc/apt/sources.list.d/tailscale.list` | access | Key fingerprint checked against the release manifest. |
| `/etc/apt/keyrings/docker.asc`, `/etc/apt/sources.list.d/docker.sources` | runtime | Fingerprint checked. |
| `/etc/apt/preferences.d/keelbox-docker` | runtime | An apt pin holding `docker-ce`, `docker-ce-cli` and `docker-ce-rootless-extras` to the release manifest's series (`5:SERIES.*` at priority 990, every other version at -1), so apt and unattended-upgrades take the newest version in the series and none outside it. Rewritten when a release changes the series; removed with `runtime.docker: false`. |
| `/etc/docker/daemon.json` | runtime | Adds json-file logging (10m x 3) only if `log-driver` is absent. Keeps an existing driver and options. A change restarts Docker. |
| `/usr/local/lib/keelbox/docker-user-guard.sh`, `/etc/systemd/system/keelbox-docker-guard-early.service`, `/etc/systemd/system/keelbox-docker-guard.service` | runtime | Install `KEELBOX-DOCKER` first in IPv4 and available IPv6 `DOCKER-USER` before Docker starts and refresh it afterwards. [Bridge drops and DNAT exceptions](../security-model.md#unintended-public-ports). |
| `/var/lib/keelbox/docker-bridges` | runtime | Custom bridge names from the last successful discovery, root only (0600). |
| `/run/keelbox-iptables-docker-user`, `/run/keelbox-ip6tables-docker-user` | runtime | Mark `DOCKER-USER` chains keelbox created this boot for [removal](../guides/removing-a-box.md#keep-the-machine-undo-keelbox). |
| `/etc/apt/keyrings/githubcli-archive-keyring.gpg`, `/etc/apt/sources.list.d/github-cli.list` | runtime | Fingerprint checked. |
| `/usr/local/bin/mise` | runtime | From the GitHub release tarball, checked against the manifest's checksum. |
| `/usr/local/bin/caddy` | previews | From Caddy's GitHub release, checked against the manifest's SHA-512. |
| `/etc/systemd/system/keelbox-preview-caddy.service` | previews | Caddy as `keelbox-preview`: admin API off, no capabilities, IP traffic only to loopback and the tailnet ranges. Started only while there is something to serve. |
| `/etc/systemd/system/keelbox-previews.service`, `.path`, `.timer` | previews | `keelbox previews-sync` as root: when the agent's previews file changes, a minute after boot and every 10 minutes. |
| `/usr/local/bin/restic` | backup | From restic's GitHub release, checked against the manifest's SHA-256. |
| `/etc/systemd/system/keelbox-backup.service`, `keelbox-backup.timer` | backup | `keelbox backup` as root on `backup.schedule`, persistent, with up to 15 minutes' random delay. |
| `/etc/claude-code/managed-settings.d/50-keelbox.json` | agent-policy | Only when a feature needs a Claude Code setting the agent cannot change. |
| `/etc/claude-code/managed-settings.d/51-keelbox-hooks.json` | agent-policy | With `notify.channels`: hooks running `keelbox event --from claude-code` on `Stop`, `StopFailure` and `Notification`, async, 10-second limit. Other files there are left alone; doctor fails if one is not valid JSON. |
| `/etc/codex/requirements.toml` | agent-policy | Only when a feature needs a Codex requirement, and the file is absent or starts with `# Managed by keelbox.`; another file is left alone and doctor warns. With `notify.channels`: `[[hooks.Stop]]` and `[[hooks.PermissionRequest]]` running `keelbox event --from codex`. |
| `/etc/systemd/system/keelbox-watch.service`, `keelbox-watch.timer` | watch | `keelbox watch-run` as root, 90 seconds after boot and every 2 minutes: heartbeat, status snapshot, session watchdog, tmux session saves every 15 minutes, disk alerts, the power-back report and queued events. It [updates limits and the primer after a resize](../guides/resize-park-resume.md#when-you-resize-the-machine-yourself). |
| `/etc/systemd/system/keelbox-boot.service` | watch | Active from boot to shutdown, to detect an unclean shutdown. |
| `/etc/systemd/system/keelbox-conversations.service`, `/etc/systemd/system/user@.service.d/50-keelbox-conversations.conf` | watch | Active from boot to shutdown. Its stop runs `keelbox note-conversations`, which, when the box is shutting down, writes `resume.json` and saves sessions unless a restore holds saves. The drop-in has every user manager stop after it, so the agent's tmux still runs then. |
| `/run/keelbox-tmux-saved` | watch | Root's, 0644. Written at shutdown once the sessions are saved, so the tmux unit's own save at its stop is skipped; removed at each boot. |
| `/etc/systemd/logind.conf.d/60-keelbox.conf` | host | Only with `host.power.sleep: never`: lid switch and idle action ignored, and `sleep.target`, `suspend.target`, `hibernate.target` and `hybrid-sleep.target` masked in `/etc/systemd/system/`. |
| `/etc/systemd/system/keelbox-events.service`, `keelbox-events.path` | watch | `keelbox events-sync` as root when the agent's events file changes: reads it as the agent, queues valid agent events within budget, and sends what is due. |
| `/etc/systemd/system/keelbox-install.service`, `keelbox-install.path` | permissions | `keelbox install-run` as root when the agent's request file changes or `keelbox approve` starts it: [the install service](#the-install-service). |
| `/etc/systemd/system/keelbox-doctor.service`, `keelbox-doctor.timer` | doctor | `keelbox doctor-run` as root on `doctor.schedule` and five minutes after boot, raising an event when a check starts or stops failing. The service omits `NoNewPrivileges=yes` because sudo-rs on Ubuntu 26.04 refuses to list permissions under it, even as root. Removed with `doctor.schedule: off`. |
| `/var/lib/systemd/linger/agent` | host | Lingering, so the agent's user services run without a login. |

### The install service

`keelbox-install.service` reads the agent's package request as the agent and checks it. Depending on `users.agent.permissions` it then runs `apt-get install -y --no-remove` or keeps the request for approval. The units exist in every mode, `full` included.

One run at a time, at most an hour each, at CPU and I/O weight 50 and nice 10. `NoNewPrivileges` is not set, because packages' maintainer scripts need what apt normally has. The modes: [what the agent may change](../guides/work-on-the-box.md#what-the-agent-may-change).

### Packages and services

| Set | Packages |
|---|---|
| Base | `ca-certificates curl gnupg jq git openssh-server build-essential pkg-config unzip zip xz-utils zstd tmux ncurses-term kitty-terminfo htop ripgrep fd-find ncdu bubblewrap socat file python3-pil unattended-upgrades nftables locales acl` |
| `host.firewall.enabled: true` | `ufw` |
| Yours | `host.packages` |
| Tailscale | `tailscale` |
| Docker | `docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin docker-ce-rootless-extras uidmap slirp4netns dbus-user-session` |
| GitHub CLI | `gh` |
| Backups | `bzip2` |

With `--adopt`, conflicting packages are removed: `docker.io`, `docker-compose`, `docker-compose-v2`, `podman-docker`, `containerd` and `runc`. This stops their containers.

Services enabled: `unattended-upgrades`, `tailscaled`, `docker`, `keelbox-docker-guard-early`, `keelbox-docker-guard` and `keelbox-agent-net`. `ssh.socket` is left as Ubuntu configures it.

## Accounts

| Account | Created as | Changes keelbox makes |
|---|---|---|
| `admin` | `useradd --create-home --shell /bin/bash`, no password | In group `sudo`. A managed block `keys` in `~/.ssh/authorized_keys`, 0600. |
| `agent` | the same | Outside `full`, `sudo` and `docker` membership stop apply unless removed with `--adopt`. A managed block in `~/.ssh/authorized_keys`, and the files below. |
| the image's default account, such as `ubuntu` | by the image | [Locked](../guides/adopting-a-box.md#the-images-default-account) with `usermod --lock --expiredate 1` unless still configured as the login or locking is off. |
| `keelbox-preview` | `useradd --system --user-group --no-create-home`, shell `nologin` | Runs Caddy for previews. |

## The agent's home

| Path | Notes |
|---|---|
| `~/.bashrc`, block `path` | At the top, before Ubuntu's interactive guard, so `ssh box cmd` sees it: mise shims, `~/.local/bin` and pnpm first on the PATH, and `DOCKER_HOST`. |
| `~/.bashrc`, block `sessions` | At the end, for interactive shells: lists the tmux sessions on an SSH login outside tmux, and prints [the welcome](#the-welcome). |
| `~/.config/environment.d/99-keelbox.conf` | The same PATH and `DOCKER_HOST` for systemd user services, after Ubuntu's `99-environment.conf`. apply refreshes the user manager and a running tmux server without ending any session. |
| `user.name`, `user.email`, `init.defaultBranch` in `~/.gitconfig` | Only with `users.agent.git`, set with `git config --global` so other settings stay. `init.defaultBranch` becomes `main` only when unset. |
| `~/.config/docker/daemon.json` | Rootless log limits only if no driver is set. Other keys stay. |
| `~/.config/systemd/user/docker.service` | The agent's rootless Docker daemon, enabled. |
| `~/.config/mise/conf.d/keelbox.toml` | The release's Node and pnpm, installed under `~/.local/share/mise`. The agent's own `~/.config/mise/config.toml`, where `mise use -g` writes, overrides it and apply leaves it alone, apart from taking out the lines an older keelbox wrote there. keelbox's own mise commands skip that file, so one mise cannot parse does not stop the release's Node and pnpm installing; doctor names it. A repository's own `mise.toml` pins versions per project. |
| `~/.config/tmux/keelbox.conf`, a `source-file` line in `~/.tmux.conf` | The tmux config: the status line (the box name, the windows as tabs, `Ctrl-b d` to leave, the keys after `Ctrl-b`), pane titles in a split window and `Ctrl-b g` for the box's status. Your overrides go in `~/.tmux.conf` after that line. |
| `~/.tmux/plugins/tmux-resurrect` | keelbox uses the pinned scripts directly. It no longer loads Continuum. |
| `~/.config/systemd/user/keelbox-tmux.service` | The unit starts tmux at boot or on a watchdog restart. With recovery on, it saves at stop unless saves are held or shutdown already saved. |
| `~/.config/tmux/keelbox-restore` | This helper saves and restores the server at `/tmp/tmux-UID/default`. It checks for work before replacing a lone pane. |
| `~/.local/share/tmux/resurrect/keelbox-kept-*` | The five newest failed layouts stay beside Resurrect's `last` until restored on retry or discarded. Resurrect also honours `@resurrect-dir`, `~/.tmux/resurrect` and `XDG_DATA_HOME`. |
| `~/.config/systemd/user/keelbox-claude-remote-control.service` | With `sessions.remote_control.enabled`: Claude Code Remote Control in server mode, in `~/projects` or the configured directory. Skipped until Claude Code is signed in. |
| `~/.claude/CLAUDE.md` | An `@/etc/keelbox/AGENTS.md` line, appended if missing. |
| `~/.codex/AGENTS.md` | A symlink to the primer, unless you have your own file there; doctor then warns. Doctor also warns when `~/.codex/AGENTS.override.md`, which Codex reads instead, does not hold the primer. |
| `~/.local/state/keelbox/events.jsonl` | Lines the agent CLIs' hooks append through `keelbox event`. Only lines naming an agent event kind with checked fields become events; a `keelbox report` line becomes a report draft. Directory 0700, file 0600, both the agent's. |
| `~/.local/state/keelbox/install-request.json` | The agent's newest package request from `keelbox install`, 0600. The install service reads it as the agent, follows no link and reads nothing over 16 KiB. `install.lock` beside it keeps two `keelbox install` commands apart. |
| `~/.config/keelbox/previews.json` | The agent's previews, written by `keelbox expose`. |
| `~/keelbox-restore/` | Where `keelbox restore` puts snapshots by default. Left out of backups. |
| `~/.claude/skills/`, `~/.agents/skills/`, `~/.codex/skills/` | Only the skills you copy with `keelbox skills`. keelbox removes none. |
| `~/.local/bin/claude`, `codex` and their data | Whatever the vendors' installers write. keelbox checks only that each command is on the agent's PATH. |

The CLIs write the agent's sign-ins when you sign in: `~/.claude`, `~/.codex/auth.json` and `~/.config/gh`. keelbox writes none of them.

### The welcome

Unless `sessions.welcome` is `false`, a new session's first pane prints [the welcome](../guides/sessions.md#the-welcome). The tmux hook `session-created[90]` marks the pane in the session option `@keelbox-welcome`, and the `sessions` block runs `keelbox welcome` there and clears the mark. If the command could not run, `client-attached[90]` restarts the pane's shell, but only while it is bash at its first prompt. Every other interactive shell in tmux pays one `tmux display-message` for it.

## Not managed

- Your projects, and anything in the agent's home not listed above, including agent CLIs the agent installs itself.
- Containers and images.
- Tailscale's state and ACLs.
- The agent CLIs' versions after install: they update themselves.

What stays behind when you remove a box: [remove a box](../guides/removing-a-box.md).
