# keelbox

[![docs](https://img.shields.io/badge/docs-keelbox.dev-blue)](https://keelbox.dev/docs)
[![release](https://img.shields.io/github/v/release/keelbox/releases?include_prereleases&label=release)](https://github.com/keelbox/releases/releases)
[![licence](https://img.shields.io/badge/licence-Apache--2.0-blue)](LICENSE)

keelbox is a command-line tool that turns an Ubuntu machine into a workstation for AI coding agents such as Claude Code and Codex. It can be a new cloud server, a VPS or a machine at home. You can set the machine up from your laptop. You then attach to the agent's terminal from your computer, or start Claude Code sessions on the box from [the Claude app](docs/guides/remote-control.md). The box can also [message your phone](docs/guides/notifications.md) when an agent finishes or needs you.

The agents run as their own account, without sudo by default, in tmux sessions that keep running when you disconnect. You sign in to each agent yourself: keelbox never sees, stores or relays those sign-ins. It holds only what you give it: a Hetzner token in your OS credential store, and root-only copies on the box of the backup and notification secrets you configure ([credentials](docs/guides/credentials.md)).

keelbox is pre-1.0. It runs on macOS and Linux, and sets up Ubuntu 24.04 and 26.04 on amd64 or arm64. It creates servers on Hetzner, AWS (Lightsail), DigitalOcean and Google Cloud, makes an Ubuntu VM on Linux with KVM or an Apple silicon Mac, or sets up a machine you already have.

## If you already use SSH and tmux

Those two will keep an agent running after you disconnect, and keelbox uses both. It sets up the rest of the machine as well:

- The agent works in its own account, without sudo by default. The full setup gives it its own Docker too.
- The firewall, SSH settings, security updates and tool versions are set up together and checked every hour. A failed check names the command that fixes it.
- Sessions reopen after a reboot, and the box can message you when an agent is waiting.
- One YAML file describes the machine, so the next one takes the same command.

`keelbox plan acme` lists every change before keelbox makes any.

## Install

```sh
curl -fsSL https://get.keelbox.dev | sh
```

This puts a signed release binary in `~/.local/bin`, without sudo. You can also read the script first, or use `brew install keelbox/tap/keelbox`: [install keelbox](docs/guides/installing.md).

## Quick start

Run `keelbox up` on your laptop. If the installer just added the directory to your shell settings, run `~/.local/bin/keelbox up` here and open a new terminal for later commands.

The wizard has seven steps. Allow a few minutes for the questions, then time for downloads, installation and sign-ins.

1. Choose where to run the box and name it. You can [use a spare laptop](docs/guides/spare-laptop.md). For an [existing server](docs/guides/adopting-a-box.md#your-tmux-dotfiles-and-agents), give its SSH address and login. For a local VM, choose its size and when it starts. For a new cloud server, sign in to your provider and choose the server size and location.
2. Choose **Everything** or **Just the basics**, your agents, their Git identity and permissions, whether to use Tailscale and which networks the agents may reach.
3. For a machine already in use, check which services and accounts would change. Review the changes and confirm. After setup, sign in to the tools you chose or skip each sign-in until later.
4. Setup creates `~/projects` for the agent. It does not copy your code. On your laptop, run `keelbox bring acme ./shop --dry-run` to review the files, then `keelbox bring acme ./shop` to [copy the project and your uncommitted work](docs/guides/bring-your-project.md).
5. Attach to the box, here named `acme`, and start an agent in your project directory.

   ```sh
   keelbox attach acme
   cd ~/projects/shop     # On the box, use your project name.
   claude                 # Or run codex, agy or opencode if installed.
   ```

To set up the Ubuntu machine you are on, install and start in one line: `curl -fsSL https://get.keelbox.dev | sh -s -- up`.

[Your first box](docs/getting-started.md) walks through every question.

## What a box gets

- An `admin` account with passwordless sudo and a separate `agent` account. You review each existing login before reusing it. Unless you choose `full`, apply stops if it finds agent sudo grants, privileged groups or access to the system Docker socket.
- A UFW firewall and optional Tailscale. On an existing server, keelbox waits for an admin apply over SSH before enforcing key-only login. By default, an admin apply over your tailnet closes public SSH. Your UFW restrictions stay in place.
- Both choices include your agents, tmux and an hourly health check. **Everything** adds Docker with a rootless daemon for the agent, Node, pnpm and other development tools. It offers the GitHub CLI and enables previews with Tailscale.
- With **Everything**, keelbox restores the saved tmux layout after a reboot, including windows, panes and directories on the default tmux server. After an orderly reboot, it tries for up to 20 minutes to reopen local chats with Claude Code, Codex, Antigravity or OpenCode in those panes. Other running programs in the panes stop. [Session recovery](docs/guides/sessions.md#after-a-reboot) explains what to do after a crash.
- Unattended security updates, tested tool versions from a release manifest, and `keelbox rollback` to the previous release.

The whole box is described in one YAML file, and `keelbox apply` changes nothing on a second run: see [how keelbox works](docs/concepts/how-it-works.md).

## What it does not protect against

Projects on one box share one agent account. An agent can read and change your other projects. **Use a separate box for each client.**

By default, agents can install Ubuntu packages without asking you. The package's install scripts run as root. Set `permissions: manual` under `users.agent` to [require approval](docs/guides/work-on-the-box.md#agent-permissions).

An agent can send anything it can read, including tokens and source code, over the internet. For a new box, `keelbox up` asks whether to allow local network access too. Press Enter for [the internet only](docs/guides/limit-what-a-box-can-reach.md). Existing configs keep their settings.

keelbox does not inspect prompts or agent actions, protect against kernel bugs or a compromised laptop or admin key, or govern your tailnet. Read the [security model](docs/security-model.md) before you give an agent credentials.

## What keelbox sends, and where

keelbox has no account or telemetry. The first eligible terminal command explains the update check without making one. On later commands, your computer reads [the release file](https://get.keelbox.dev/stable.json) at most once a day. The request gives the keelbox version, operating system and processor architecture. [Vercel](https://vercel.com/docs/headers/request-headers#x-forwarded-for) sees your IP address. Requests can be counted by version and platform. Set `KEELBOX_NO_UPDATE_CHECK=1` or `DO_NOT_TRACK=1` to [turn off the check](docs/guides/upgrades.md#the-update-check).

The box makes no unattended requests to keelbox's hosts. Setup downloads software from Ubuntu, GitHub and, depending on your choices, Docker, Tailscale, Node.js and the agent vendors. Daily package updates use Ubuntu and the enabled Docker, Tailscale and GitHub CLI repositories.

Notifications go only to channels you add. Backups go to the repository you configure, [encrypted by restic](https://restic.readthedocs.io/en/stable/100_references.html). Bug reports start as drafts on the box. You review the text before [opening a prefilled form on GitHub](docs/guides/reports.md#send-one).

With their usual settings, Tailscale, GitHub CLI, Claude Code and Codex send logs or usage data to their makers. See [what each sends and how to turn it off](docs/security-model.md#what-installed-tools-send).

## Documentation

Start with [the docs index](docs/README.md), also at [keelbox.dev/docs](https://keelbox.dev/docs). `keelbox help` lists every command, and `keelbox COMMAND --help` shows one with examples.

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md), including the rules for AI-assisted contributions, then the [architecture tour](docs/contributing/architecture.md). Coding agents start at [AGENTS.md](AGENTS.md).

- [Security policy](SECURITY.md): report vulnerabilities privately.
- [Code of conduct](CODE_OF_CONDUCT.md)
- [Changelog](CHANGELOG.md)

## Licence

Apache-2.0. See [LICENSE](LICENSE). Copyright 2026 Nick Martin-Kruck; see [NOTICE](NOTICE), which also lists third-party material.
