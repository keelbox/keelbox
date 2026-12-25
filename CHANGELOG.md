# Changelog

## [0.1.1](https://github.com/keelbox/keelbox/compare/v0.6.0-rc.1...v0.1.1) (2026-12-25)


### Features

* **backup:** recognise an existing S3 repository, survive unreadable snapshots, move restic to 0.20.0 ([#50](https://github.com/keelbox/keelbox/issues/50)) ([ebff9a5](https://github.com/keelbox/keelbox/commit/ebff9a5a86bc75f78c259120a9a9df801de99d66))
* **cli:** offer to add the agent's packages to host.packages after apply ([#30](https://github.com/keelbox/keelbox/issues/30)) ([82c0c7f](https://github.com/keelbox/keelbox/commit/82c0c7f305fe3c618cfc49ee13e90f0b6bce0cc6))
* **doctor:** name untrusted repositories in Remote Control's folder ([#40](https://github.com/keelbox/keelbox/issues/40)) ([03607a5](https://github.com/keelbox/keelbox/commit/03607a59c95be197274f7821b91690cc00ce61d0))
* **doctor:** warn when Codex's override file displaces the primer ([#41](https://github.com/keelbox/keelbox/issues/41)) ([500a79e](https://github.com/keelbox/keelbox/commit/500a79eb6ec3ac164435ec1bb680e9827f6261f8))
* **host:** install vendor repository updates unattended, Docker held to its series ([#46](https://github.com/keelbox/keelbox/issues/46)) ([06108f7](https://github.com/keelbox/keelbox/commit/06108f74bdf8312aec77facf04014bae0a725848))
* **host:** terminfo for Ghostty, cmux and kitty over ssh ([#13](https://github.com/keelbox/keelbox/issues/13)) ([150c0c5](https://github.com/keelbox/keelbox/commit/150c0c5e4266c0ea81557241b8cc52589947b0d6))
* **installer:** clearer, shorter install output ([#3](https://github.com/keelbox/keelbox/issues/3)) ([b623ecf](https://github.com/keelbox/keelbox/commit/b623ecfb310eb0d71f128d7269df2dd806f04240))
* keelbox 0.1.0 ([49ae303](https://github.com/keelbox/keelbox/commit/49ae303d3cd51f6f238356af9e88b3f68a67beaa))
* **provider:** run Ubuntu boxes on Apple silicon Macs ([#60](https://github.com/keelbox/keelbox/issues/60)) ([f731040](https://github.com/keelbox/keelbox/commit/f73104052092eb92ea5996d2e5234cf70dfca9fa))
* **sessions:** click the box name to pick any session or window ([#11](https://github.com/keelbox/keelbox/issues/11)) ([34dc304](https://github.com/keelbox/keelbox/commit/34dc3048ec3f802b773eb2753e41067f130aedde))
* **sessions:** tabs, key hints, pane titles and Ctrl-b g in tmux ([#27](https://github.com/keelbox/keelbox/issues/27)) ([0e88a61](https://github.com/keelbox/keelbox/commit/0e88a61f688c1caf5be5940ef47af55d5ccae3d6))
* **up:** pin host keys your ssh or tailnet vouches for, and reach servers as ssh does ([#31](https://github.com/keelbox/keelbox/issues/31)) ([16495d8](https://github.com/keelbox/keelbox/commit/16495d812ae6769d27950622f7e31e025b78d5b9))


### Bug Fixes

* check an LXC container's nesting and TUN device before apply and in doctor ([#14](https://github.com/keelbox/keelbox/issues/14)) ([0f1c7b5](https://github.com/keelbox/keelbox/commit/0f1c7b54b0a632a3c876131d2ac14aabe6f45256))
* **cli:** a refused host key names the config file and the command to run ([#21](https://github.com/keelbox/keelbox/issues/21)) ([7334c48](https://github.com/keelbox/keelbox/commit/7334c48141f1056783d738c4bcb151d493ba800e))
* **cli:** an apply from a second computer no longer takes the first one's key off ([#24](https://github.com/keelbox/keelbox/issues/24)) ([126079e](https://github.com/keelbox/keelbox/commit/126079ecbdafac693d5b9a1aa41470c8db7ab662))
* **cli:** attach falls back to xterm-256color for a terminal the box does not know ([#5](https://github.com/keelbox/keelbox/issues/5)) ([dfe8e9d](https://github.com/keelbox/keelbox/commit/dfe8e9d24a8263803884cee7c0df62fb2fcddeb9))
* **cli:** avoid a blank error after Claude Code Remote Control setup ([#59](https://github.com/keelbox/keelbox/issues/59)) ([7b0dd4f](https://github.com/keelbox/keelbox/commit/7b0dd4fc04ad630b99c7c66c0ca2798564f08074))
* **cli:** keep $ and newlines in commands on a local box, and fix its API key sign-ins ([#51](https://github.com/keelbox/keelbox/issues/51)) ([c9d07c5](https://github.com/keelbox/keelbox/commit/c9d07c5d1087eecdbdf0681fd094775596cfd8b7))
* **cli:** self-update leaves a distribution package to its package manager ([#6](https://github.com/keelbox/keelbox/issues/6)) ([ef26656](https://github.com/keelbox/keelbox/commit/ef26656a5c2055ca592f8715bbde7c54018bf34e))
* **cli:** stop before any change on a box that reaches the internet over IPv6 only ([#17](https://github.com/keelbox/keelbox/issues/17)) ([2bbdb10](https://github.com/keelbox/keelbox/commit/2bbdb10b3d37f1b81acab467ad3cce277749dbaa))
* **doctor:** read sshd's config before the first SSH connection after a boot ([#20](https://github.com/keelbox/keelbox/issues/20)) ([7a27d77](https://github.com/keelbox/keelbox/commit/7a27d77504fddbedb8911a5e9790c841416007ea))
* flush keelbox's binaries and root's files to the disk before relying on them ([#53](https://github.com/keelbox/keelbox/issues/53)) ([220dd25](https://github.com/keelbox/keelbox/commit/220dd25286c10a063dc97bc76d7e96750da010f0))
* follow Claude Code's December changes to Remote Control and its sandbox ([#39](https://github.com/keelbox/keelbox/issues/39)) ([896a52a](https://github.com/keelbox/keelbox/commit/896a52af4a3c6a94c21d34879bf40753ddd9a76e))
* **hetzner:** say when Hetzner refuses a server and offer the ways on ([#18](https://github.com/keelbox/keelbox/issues/18)) ([3cc6846](https://github.com/keelbox/keelbox/commit/3cc684672f4e8210b59410727c2e4b06d4aa66fa))
* **manifest:** update mise to 2026.12.17 for two security fixes ([#61](https://github.com/keelbox/keelbox/issues/61)) ([b682a0f](https://github.com/keelbox/keelbox/commit/b682a0f202143ec9e4d132a58a353a3caf879363))
* **manifest:** update Node, pnpm and mise for their security fixes ([#47](https://github.com/keelbox/keelbox/issues/47)) ([3f1b00e](https://github.com/keelbox/keelbox/commit/3f1b00ee6e378b7ad232f363fb1f49cf5576345a))
* name the real hooks file in the primer and Codex's device code setting at login ([#44](https://github.com/keelbox/keelbox/issues/44)) ([ceba1a3](https://github.com/keelbox/keelbox/commit/ceba1a30e554e54336cceff92fde0dfdb7edc64a))
* **park:** wait for a snapshot as long as its disk needs ([#37](https://github.com/keelbox/keelbox/issues/37)) ([687fe83](https://github.com/keelbox/keelbox/commit/687fe8351ce96f7badeca1b0f070c09edb639c2f))
* **provider:** list offered host keys fingerprint first, as host_key takes them ([#16](https://github.com/keelbox/keelbox/issues/16)) ([e603fc1](https://github.com/keelbox/keelbox/commit/e603fc1341db03f523a4e46cc4af46e6d79adb21))
* **runtime:** keep the agent's global mise tools across applies ([#49](https://github.com/keelbox/keelbox/issues/49)) ([0e5da1e](https://github.com/keelbox/keelbox/commit/0e5da1eec680a05c78ddaa8e49c496818e5bebf5))
* **sessions:** restore the agent's tmux sessions whoever starts tmux ([#55](https://github.com/keelbox/keelbox/issues/55)) ([bbee7f1](https://github.com/keelbox/keelbox/commit/bbee7f1a17e359083cb73b5c9cd39787289a772c))
* **system:** set up unprivileged LXC, LXD and Proxmox containers ([#7](https://github.com/keelbox/keelbox/issues/7)) ([fba0a88](https://github.com/keelbox/keelbox/commit/fba0a888cad074d5450dacb124e51f98950a22eb))
* **up:** a Mac is not offered as the box ([#25](https://github.com/keelbox/keelbox/issues/25)) ([4412de1](https://github.com/keelbox/keelbox/commit/4412de1faf4cbdee80d855dd00533852a1447090))
* **watch:** leave Codex Cloud chats as they are after a reboot ([#42](https://github.com/keelbox/keelbox/issues/42)) ([57a7109](https://github.com/keelbox/keelbox/commit/57a71091ce2e2d40eaefacee70c006c694689fba))
* **watch:** reopen conversations after any orderly reboot ([#19](https://github.com/keelbox/keelbox/issues/19)) ([16ec105](https://github.com/keelbox/keelbox/commit/16ec1059d2609840fcafc659ff0b6e9402b031c9))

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
