# Changelog

## [0.8.0-rc.1](https://github.com/keelbox/keelbox/compare/v0.7.2...v0.8.0-rc.1) (2026-12-31)

This is a test version. `keelbox self-update` does not offer it.

### Before you upgrade

* Upgrading from 0.7.0 brings two stricter checks that 0.7.1 introduced. A backup that skips files now counts as partial and exits 1. Apply stops if the agent could already become root through a sudo rule, a group such as `docker` or `lxd`, or the system Docker socket, unless `users.agent.permissions` is `full`. [Upgrading from 0.7.0](https://github.com/keelbox/keelbox/blob/v0.8.0-rc.1/docs/guides/upgrades.md#upgrading-from-070) has the steps for both.
* `keelbox plan BOX --json` now returns JSON. It used to print text.
* `keelbox up` for a new box without a terminal now needs `--outbound internet-only` or `--outbound open`, also with `--yes`. Without one it stops with exit 2 before any change. On a terminal it asks. Boxes you already have keep their setting.

### Features

* Limit a box to the internet. With `keelbox up NAME --outbound internet-only`, or `keelbox network BOX --internet-only` later, the box's non-root accounts and its containers on Docker's bridge networks cannot open connections to your home or office network. Add exceptions with `--allow`, and lift the limit with `--open`. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Copy a project to a box with `keelbox bring BOX`, including commits you have not pushed and work you have not committed. Before you confirm, it lists what it holds back, such as `.env` files. It checks file names, not their contents. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Copy your Claude Code and Codex settings to a box with `keelbox settings BOX`. You choose each item. In MCP server settings, values that could be credentials become placeholders. An instruction file that may contain one has to be chosen on its own. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Remove keelbox from a machine you keep with `keelbox uninstall BOX`. `--dry-run` lists what would change. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Choose "Just the basics" in `keelbox up` to leave out Docker, swap, developer tools and session recovery. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Install Antigravity and OpenCode alongside Claude Code and Codex. ([#84](https://github.com/keelbox/keelbox/pull/84))
* See in `keelbox status` whether each agent is working or waiting for you. ([#84](https://github.com/keelbox/keelbox/pull/84))

### Bug Fixes

* Let only root use the local SSH socket that Ubuntu 26.04 opens. The agent's account could reach the SSH server through it, although it still needed an accepted key. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Ask before turning on UFW would stop traffic the server routes for virtual machines, a VPN or another network. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Turn UFW on at boot, and fail `keelbox doctor` when it is not. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Report a firewall rule placed ahead of keelbox's Docker rules in `keelbox doctor`. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Stop `keelbox rollback` before any change when the older version does not know an agent in the config. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Keep the box's log readable after a damaged line. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Give the agent's services their memory slow-down mark on every first setup. `keelbox doctor` sometimes failed with `agent-limits` until a second apply. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Name the command that helps when a reinstall of the SSH server was cut off on Ubuntu 24.04. ([#84](https://github.com/keelbox/keelbox/pull/84))
* Say when an apply reopens SSH to the internet, before and after, and how to close it. For example, it happens when you change `public_ssh` from `lan` to `auto` and apply from outside your tailnet, and keelbox used to say that SSH "stays open". ([#84](https://github.com/keelbox/keelbox/pull/84))
* Stop before UFW closes a second SSH port, such as Dropbear on 2222, when keelbox cannot tell which computer you are on. ([#84](https://github.com/keelbox/keelbox/pull/84))

## [0.7.2](https://github.com/keelbox/keelbox/compare/v0.7.1...v0.7.2) (2026-12-31)

### Bug Fixes

* Stop a setup on the server itself from locking you out in more cases. In 0.7.1, `sudo keelbox apply --local FILE --adopt`, or `sudo keelbox up` with a yes at the review, could turn UFW on and refuse your next SSH login. It needed two things. One was saved UFW rules that would refuse you, such as one that admits SSH from another address only. The other was a session keelbox misread, such as one in zellij or dtach, one with an address left over from an earlier login, or `ssh localhost`. keelbox now treats you as local only at a text or serial console, or when a VM or container's host runs the command. Otherwise it stops before turning UFW on if it finds that UFW could refuse you. It cannot protect a second SSH port that it does not detect. ([#82](https://github.com/keelbox/keelbox/pull/82))
* Name a way forward at that stop for tmux, zellij, desktop and web terminals, `ssh localhost`, systemd, cron, Ansible and cloud-init. If SSH stays open to everyone on the same ports, over IPv4 and IPv6, none of them gets a new question. ([#82](https://github.com/keelbox/keelbox/pull/82))

## [0.7.1](https://github.com/keelbox/keelbox/compare/v0.7.0...v0.7.1) (2026-12-31)

### Features

* Use your boxes from another computer. `keelbox invite` shows a six-character code, and `keelbox join` on the other computer takes it, so there are no key files to copy. Both computers need the same Tailscale account. ([#79](https://github.com/keelbox/keelbox/pull/79))

### Bug Fixes

* Keep your way in when you set up a server that is already in use. keelbox reads the SSH ports, login lists and UFW rules it finds, for IPv4 and IPv6, and stops before any change if the result would refuse your connection. ([#81](https://github.com/keelbox/keelbox/pull/81))
* Keep your own UFW rules. A rule that admits one address stays that narrow, and `keelbox plan BOX --impact` lists who would lose SSH access. ([#81](https://github.com/keelbox/keelbox/pull/81))
* Ask before reusing an account that already exists. Every apply, including on a box you already have, now stops when the agent could become root through a sudo rule, a privileged group or the system Docker socket, unless `users.agent.permissions` is `full`. The error names the fix. ([#81](https://github.com/keelbox/keelbox/pull/81))
* Stop keelbox's Docker rules cutting off traffic a server routes for others. Since 0.1.0 they silently did this to VPN gateways, routers and virtual machines on the same server. To remove that block, run `keelbox self-update`, then `keelbox apply BOX`. If keelbox also turned UFW on, UFW's own default still refuses routed traffic: allow it with `sudo ufw route allow in on INTERFACE`, naming the interface it arrives on. A port forward keelbox cannot tell from Docker's is still blocked, and `keelbox plan BOX --impact` lists those it finds. ([#81](https://github.com/keelbox/keelbox/pull/81))
* Keep the published ports of the system's Docker containers closed while Docker starts. They could answer from outside for a moment at boot and when Docker restarted. ([#81](https://github.com/keelbox/keelbox/pull/81))
* Install GitHub CLI after GitHub's change of package signing key. ([#81](https://github.com/keelbox/keelbox/pull/81))
* Count stashes, ignored files such as `.env`, loose files and hidden directories before `keelbox destroy`, and stop when `~/projects` cannot be read. ([#81](https://github.com/keelbox/keelbox/pull/81))
* Report a backup that skipped files as partial, and keep the last complete one. Such a backup used to count as a success. It now exits 1 and sends the `backup-failed` alert. ([#81](https://github.com/keelbox/keelbox/pull/81))
* Finish `keelbox up` on a server that limits SSH connections with `ufw limit`. ([#81](https://github.com/keelbox/keelbox/pull/81))
* Bring sessions back after a reboot when one of their windows had already ended. ([#81](https://github.com/keelbox/keelbox/pull/81))
* Ask sudo what the agent may run in `keelbox doctor`, and end each finding with its fix. ([#78](https://github.com/keelbox/keelbox/pull/78))

## [0.7.0](https://github.com/keelbox/keelbox/compare/v0.6.0...v0.7.0) (2026-12-28)

### Features

* Run an Ubuntu 24.04 box in a VM on Linux with `keelbox up NAME --provider vm`, as on an Apple silicon Mac. It needs KVM, QEMU 7.2 or later and passt dated 2024-12-11 or later. ([#68](https://github.com/keelbox/keelbox/pull/68))
* Share memory between local VMs. `keelbox pool 8` sets a budget of 8 GiB, and keelbox refuses a start or resize beyond it. With a budget, `keelbox attach` starts a stopped VM. ([#69](https://github.com/keelbox/keelbox/pull/69))
* Let a local VM shut itself down when idle with `keelbox pool idle NAME 30`. It is off by default. Open agents, containers and background jobs keep the VM on. Cron jobs, timers and other system services can go unnoticed. ([#69](https://github.com/keelbox/keelbox/pull/69))

### Bug Fixes

* Show a stopped VM as stopped when another program answers on its port. ([#75](https://github.com/keelbox/keelbox/pull/75))
* Warn instead of failing when `keelbox doctor` finds an old watch run just after a box starts. ([#75](https://github.com/keelbox/keelbox/pull/75))
* Wait up to five minutes for a local VM that is starting or shutting down, and say what to do if SSH stays silent. ([#69](https://github.com/keelbox/keelbox/pull/69))
* Release the terminal a local VM was started from. ([#69](https://github.com/keelbox/keelbox/pull/69))

## [0.7.0-rc.1](https://github.com/keelbox/keelbox/compare/v0.6.0...v0.7.0-rc.1) (2026-12-28)

### Features

* Run an Ubuntu 24.04 box in a VM on Linux with `keelbox up NAME --provider vm`, as on an Apple silicon Mac. It needs KVM, QEMU 7.2 or later and passt dated 2024-12-11 or later. ([#68](https://github.com/keelbox/keelbox/pull/68))
* Share memory between local VMs. `keelbox pool 8` sets a budget of 8 GiB, and keelbox refuses a start or resize beyond it. With a budget, `keelbox attach` starts a stopped VM. ([#69](https://github.com/keelbox/keelbox/pull/69))
* Let a local VM shut itself down when idle with `keelbox pool idle NAME 30`. It is off by default. Open agents, containers and background jobs keep the VM on. Cron jobs, timers and other system services can go unnoticed. ([#69](https://github.com/keelbox/keelbox/pull/69))

### Bug Fixes

* Show a stopped VM as stopped when another program answers on its port. ([#75](https://github.com/keelbox/keelbox/pull/75))
* Warn instead of failing when `keelbox doctor` finds an old watch run just after a box starts. ([#75](https://github.com/keelbox/keelbox/pull/75))
* Wait up to five minutes for a local VM that is starting or shutting down, and say what to do if SSH stays silent. ([#69](https://github.com/keelbox/keelbox/pull/69))
* Release the terminal a local VM was started from. ([#69](https://github.com/keelbox/keelbox/pull/69))

## [0.6.0](https://github.com/keelbox/keelbox/compare/v0.5.1...v0.6.0) (2026-12-28)

### Features

* Run an Ubuntu 24.04 box on an Apple silicon Mac with `keelbox up NAME --provider vm`. Start, stop and resize it locally. The guest has its own disk and gets no shared Mac folders or forwarded SSH agent. ([#60](https://github.com/keelbox/keelbox/pull/60), [#66](https://github.com/keelbox/keelbox/pull/66))

### Bug Fixes

* Update the agent's memory and CPU limits when a box changes size outside keelbox. The box follows within a few minutes, waits while a lower ceiling could stop the agent's work, and leaves limits you set yourself alone. `keelbox apply` and `keelbox doctor` compare the limits in force. ([#72](https://github.com/keelbox/keelbox/pull/72))
* Check that a Linux binary beside keelbox is from the same build before uploading it, and say when it was skipped. `keelbox doctor` and `keelbox login` clear sign-ins that are already done. ([#65](https://github.com/keelbox/keelbox/pull/65), [#74](https://github.com/keelbox/keelbox/pull/74))
* Leave swap to the host in a container, where `keelbox apply` could stop with `swapon failed`. ([#73](https://github.com/keelbox/keelbox/pull/73))
* Connect when the temporary directory's path is 23 to 39 characters long. ([#70](https://github.com/keelbox/keelbox/pull/70))
* Avoid a blank `Error:` after the first Claude Code Remote Control setup. If the service stops, show the end of its log. ([#59](https://github.com/keelbox/keelbox/pull/59))
* Update mise to 2026.12.17 for two security fixes. ([#61](https://github.com/keelbox/keelbox/pull/61))

## [0.6.0-rc.2](https://github.com/keelbox/keelbox/compare/v0.6.0-rc.1...v0.6.0-rc.2) (2026-12-27)

### Bug Fixes

* Update the agent's memory and CPU limits when a box changes size outside keelbox. The box follows within a few minutes, waits while a lower ceiling could stop the agent's work, and leaves limits you set yourself alone. `keelbox apply` and `keelbox doctor` compare the limits in force. ([#72](https://github.com/keelbox/keelbox/pull/72))
* Check that a Linux binary beside keelbox is from the same build before uploading it, and say when it was skipped. `keelbox doctor` and `keelbox login` clear sign-ins that are already done. ([#65](https://github.com/keelbox/keelbox/pull/65), [#74](https://github.com/keelbox/keelbox/pull/74))
* Leave swap to the host in a container, where `keelbox apply` could stop with `swapon failed`. ([#73](https://github.com/keelbox/keelbox/pull/73))
* Connect when the temporary directory's path is 23 to 39 characters long. ([#70](https://github.com/keelbox/keelbox/pull/70))
* Update Lima, which runs the VM on a Mac, to 2.3.2. ([#66](https://github.com/keelbox/keelbox/pull/66))

## [0.6.0-rc.1](https://github.com/keelbox/keelbox/compare/v0.5.1...v0.6.0-rc.1) (2026-12-25)

### Features

* Run an Ubuntu 24.04 box on an Apple silicon Mac with `keelbox up NAME --provider vm`. Start, stop and resize it locally. The guest has its own disk and gets no shared Mac folders or forwarded SSH agent. ([#60](https://github.com/keelbox/keelbox/pull/60))

### Bug Fixes

* Avoid a blank `Error:` after the first Claude Code Remote Control setup. If the service stops, show the end of its log. ([#59](https://github.com/keelbox/keelbox/pull/59))
* Update mise to 2026.12.17 for two security fixes. ([#61](https://github.com/keelbox/keelbox/pull/61))

## [0.5.1](https://github.com/keelbox/keelbox/compare/v0.5.0...v0.5.1) (2026-12-22)


### Bug Fixes

* **cli:** keep $ and newlines in commands on a local box, and fix its API key sign-ins ([#51](https://github.com/keelbox/keelbox/issues/51)) ([c9d07c5](https://github.com/keelbox/keelbox/commit/c9d07c5d1087eecdbdf0681fd094775596cfd8b7))
* flush keelbox's binaries and root's files to the disk before relying on them ([#53](https://github.com/keelbox/keelbox/issues/53)) ([220dd25](https://github.com/keelbox/keelbox/commit/220dd25286c10a063dc97bc76d7e96750da010f0))
* **sessions:** restore the agent's tmux sessions whoever starts tmux ([#55](https://github.com/keelbox/keelbox/issues/55)) ([bbee7f1](https://github.com/keelbox/keelbox/commit/bbee7f1a17e359083cb73b5c9cd39787289a772c))

## [0.5.0](https://github.com/keelbox/keelbox/compare/v0.4.0...v0.5.0) (2026-12-21)


### Features

* **backup:** recognise an existing S3 repository, survive unreadable snapshots, move restic to 0.20.0 ([#50](https://github.com/keelbox/keelbox/issues/50)) ([ebff9a5](https://github.com/keelbox/keelbox/commit/ebff9a5a86bc75f78c259120a9a9df801de99d66))
* **doctor:** name untrusted repositories in Remote Control's folder ([#40](https://github.com/keelbox/keelbox/issues/40)) ([03607a5](https://github.com/keelbox/keelbox/commit/03607a59c95be197274f7821b91690cc00ce61d0))
* **doctor:** warn when Codex's override file displaces the primer ([#41](https://github.com/keelbox/keelbox/issues/41)) ([500a79e](https://github.com/keelbox/keelbox/commit/500a79eb6ec3ac164435ec1bb680e9827f6261f8))
* **host:** install vendor repository updates unattended, Docker held to its series ([#46](https://github.com/keelbox/keelbox/issues/46)) ([06108f7](https://github.com/keelbox/keelbox/commit/06108f74bdf8312aec77facf04014bae0a725848))


### Bug Fixes

* follow Claude Code's December changes to Remote Control and its sandbox ([#39](https://github.com/keelbox/keelbox/issues/39)) ([896a52a](https://github.com/keelbox/keelbox/commit/896a52af4a3c6a94c21d34879bf40753ddd9a76e))
* **manifest:** update Node, pnpm and mise for their security fixes ([#47](https://github.com/keelbox/keelbox/issues/47)) ([3f1b00e](https://github.com/keelbox/keelbox/commit/3f1b00ee6e378b7ad232f363fb1f49cf5576345a))
* name the real hooks file in the primer and Codex's device code setting at login ([#44](https://github.com/keelbox/keelbox/issues/44)) ([ceba1a3](https://github.com/keelbox/keelbox/commit/ceba1a30e554e54336cceff92fde0dfdb7edc64a))
* **park:** wait for a snapshot as long as its disk needs ([#37](https://github.com/keelbox/keelbox/issues/37)) ([687fe83](https://github.com/keelbox/keelbox/commit/687fe8351ce96f7badeca1b0f070c09edb639c2f))
* **runtime:** keep the agent's global mise tools across applies ([#49](https://github.com/keelbox/keelbox/issues/49)) ([0e5da1e](https://github.com/keelbox/keelbox/commit/0e5da1eec680a05c78ddaa8e49c496818e5bebf5))
* **watch:** leave Codex Cloud chats as they are after a reboot ([#42](https://github.com/keelbox/keelbox/issues/42)) ([57a7109](https://github.com/keelbox/keelbox/commit/57a71091ce2e2d40eaefacee70c006c694689fba))

## [0.4.0](https://github.com/keelbox/keelbox/compare/v0.3.0...v0.4.0) (2026-12-01)


### Features

* **cli:** offer to add the agent's packages to host.packages after apply ([#30](https://github.com/keelbox/keelbox/issues/30)) ([82c0c7f](https://github.com/keelbox/keelbox/commit/82c0c7f305fe3c618cfc49ee13e90f0b6bce0cc6))
* **up:** pin host keys your ssh or tailnet vouches for, and reach servers as ssh does ([#31](https://github.com/keelbox/keelbox/issues/31)) ([16495d8](https://github.com/keelbox/keelbox/commit/16495d812ae6769d27950622f7e31e025b78d5b9))

## [0.3.0](https://github.com/keelbox/keelbox/compare/v0.2.2...v0.3.0) (2026-11-28)


### Features

* **sessions:** tabs, key hints, pane titles and Ctrl-b g in tmux ([#27](https://github.com/keelbox/keelbox/issues/27)) ([0e88a61](https://github.com/keelbox/keelbox/commit/0e88a61f688c1caf5be5940ef47af55d5ccae3d6))

## [0.2.2](https://github.com/keelbox/keelbox/compare/v0.2.1...v0.2.2) (2026-11-28)


### Bug Fixes

* **up:** a Mac is not offered as the box ([#25](https://github.com/keelbox/keelbox/issues/25)) ([4412de1](https://github.com/keelbox/keelbox/commit/4412de1faf4cbdee80d855dd00533852a1447090))

## [0.2.1](https://github.com/keelbox/keelbox/compare/v0.2.0...v0.2.1) (2026-11-26)


### Bug Fixes

* **cli:** a refused host key names the config file and the command to run ([#21](https://github.com/keelbox/keelbox/issues/21)) ([7334c48](https://github.com/keelbox/keelbox/commit/7334c48141f1056783d738c4bcb151d493ba800e))
* **cli:** an apply from a second computer no longer takes the first one's key off ([#24](https://github.com/keelbox/keelbox/issues/24)) ([126079e](https://github.com/keelbox/keelbox/commit/126079ecbdafac693d5b9a1aa41470c8db7ab662))
* **doctor:** read sshd's config before the first SSH connection after a boot ([#20](https://github.com/keelbox/keelbox/issues/20)) ([7a27d77](https://github.com/keelbox/keelbox/commit/7a27d77504fddbedb8911a5e9790c841416007ea))
* **watch:** reopen conversations after any orderly reboot ([#19](https://github.com/keelbox/keelbox/issues/19)) ([16ec105](https://github.com/keelbox/keelbox/commit/16ec1059d2609840fcafc659ff0b6e9402b031c9))

## [0.2.0](https://github.com/keelbox/keelbox/compare/v0.1.1...v0.2.0) (2026-11-25)


### Features

* **host:** terminfo for Ghostty, cmux and kitty over ssh ([#13](https://github.com/keelbox/keelbox/issues/13)) ([150c0c5](https://github.com/keelbox/keelbox/commit/150c0c5e4266c0ea81557241b8cc52589947b0d6))
* **sessions:** click the box name to pick any session or window ([#11](https://github.com/keelbox/keelbox/issues/11)) ([34dc304](https://github.com/keelbox/keelbox/commit/34dc3048ec3f802b773eb2753e41067f130aedde))


### Bug Fixes

* check an LXC container's nesting and TUN device before apply and in doctor ([#14](https://github.com/keelbox/keelbox/issues/14)) ([0f1c7b5](https://github.com/keelbox/keelbox/commit/0f1c7b54b0a632a3c876131d2ac14aabe6f45256))
* **cli:** stop before any change on a box that reaches the internet over IPv6 only ([#17](https://github.com/keelbox/keelbox/issues/17)) ([2bbdb10](https://github.com/keelbox/keelbox/commit/2bbdb10b3d37f1b81acab467ad3cce277749dbaa))
* **hetzner:** say when Hetzner refuses a server and offer the ways on ([#18](https://github.com/keelbox/keelbox/issues/18)) ([3cc6846](https://github.com/keelbox/keelbox/commit/3cc684672f4e8210b59410727c2e4b06d4aa66fa))
* **provider:** list offered host keys fingerprint first, as host_key takes them ([#16](https://github.com/keelbox/keelbox/issues/16)) ([e603fc1](https://github.com/keelbox/keelbox/commit/e603fc1341db03f523a4e46cc4af46e6d79adb21))

## [0.1.1](https://github.com/keelbox/keelbox/compare/v0.1.0...v0.1.1) (2026-11-24)


### Features

* **installer:** clearer, shorter install output ([#3](https://github.com/keelbox/keelbox/issues/3)) ([b623ecf](https://github.com/keelbox/keelbox/commit/b623ecfb310eb0d71f128d7269df2dd806f04240))


### Bug Fixes

* **cli:** attach falls back to xterm-256color for a terminal the box does not know ([#5](https://github.com/keelbox/keelbox/issues/5)) ([dfe8e9d](https://github.com/keelbox/keelbox/commit/dfe8e9d24a8263803884cee7c0df62fb2fcddeb9))
* **cli:** self-update leaves a distribution package to its package manager ([#6](https://github.com/keelbox/keelbox/issues/6)) ([ef26656](https://github.com/keelbox/keelbox/commit/ef26656a5c2055ca592f8715bbde7c54018bf34e))
* **system:** set up unprivileged LXC, LXD and Proxmox containers ([#7](https://github.com/keelbox/keelbox/issues/7)) ([fba0a88](https://github.com/keelbox/keelbox/commit/fba0a888cad074d5450dacb124e51f98950a22eb))

## 0.1.0 (2026-11-22)

The first public release of keelbox. It turns an Ubuntu machine into a box for AI coding agents such as Claude Code and Codex: a machine at home, a VPS, or a server it creates for you on Hetzner, AWS, DigitalOcean or Google Cloud.

### Setting up a box

* `keelbox up` asks where the box runs, checks the machine, shows what it will change, then sets it up and runs each vendor's sign-in on your terminal. Run it again and it continues where it stopped. The config is one YAML file, and `keelbox apply` changes nothing on a second run.
* The agent works in its own account, without sudo and without the system Docker socket, and gets a rootless Docker daemon of its own. SSH takes keys only, UFW closes inbound ports apart from SSH, the tailnet and the LAN ports you choose, and keelbox pins every host key it connects to.
* Claude Code and Codex come from their vendors' installers and update themselves. keelbox never sees, stores or relays the agents' sign-ins.
* The agent gets Ubuntu packages with `keelbox install`. By default a root service installs them after checking each request against a deny-list. `users.agent.permissions` is `auto` (the default), `manual`, where you approve each request with `keelbox approve`, or `full`, which gives the agent passwordless sudo.

### Working on it

* The agent's tmux sessions survive a lost connection and a reboot. `keelbox attach` opens them again from your computer, and Tailscale and Remote Control reach them from a phone or the Claude app.
* `keelbox ssh BOX -- CMD`, `keelbox agent-skill install` and `keelbox skills` let an agent on your computer work with a box, and ask you before anything that changes it or costs money.
* Previews, backups with restic, notifications, and a primer at `/etc/keelbox/AGENTS.md` that tells the agents the box's rules.

### Looking after it

* Security updates install every day. A box reboots itself for one at night once it is idle, or weekly, or only when you run `keelbox reboot`, and the agents' conversations open again afterwards.
* `keelbox doctor` and `keelbox status` check the box, and a logbook records every apply. `keelbox update` moves your computer and a box to the current release in one command, and keelbox checks for a newer release once a day; `KEELBOX_NO_UPDATE_CHECK=1` turns that off.
* `keelbox park` and `resume` keep a cloud box's disk while it is off, `keelbox resize` changes its size, and `keelbox destroy` deletes it and lists what stays valid elsewhere.

### Known limits

* Laptops: macOS and Linux. Boxes: Ubuntu 24.04 and 26.04. Creating an Arm server on Hetzner has not been tested.
* The commands for agents on your computer were tried from Linux, not macOS.
* Resuming a Claude Code conversation after a reboot reads a file Claude Code keeps for each running process, which is not documented; without it the pane opens the directory's latest conversation.
