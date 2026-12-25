# Common questions

## Can I use my Claude or ChatGPT subscription on a box?

keelbox runs each agent CLI's own sign-in on your terminal: `claude auth login` for Claude Code and `codex login --device-auth` for Codex. The vendor gives the credentials to the CLI on the box, which keeps them in the agent's home. keelbox does not collect, store or relay them, and reads nothing that passes through the sign-in. Either CLI can use an API key instead: [sign in](signing-in.md).

Whether your plan covers this use is a matter between you and the vendor, and keelbox makes no promise about it. Read the vendors' own pages:

- Anthropic: [legal and compliance for Claude Code](https://code.claude.com/docs/en/legal-and-compliance) names the terms for each plan. As of December 2026 it says that sign-in with a Claude account "is intended exclusively for purchasers of Claude Free, Pro, Max, Ultra, Team, and Enterprise subscription plans", and that its limits on credential use do not "prevent an end user from signing in to the unmodified Claude Code binary with their own Claude subscription". It adds that "advertised usage limits for Pro, Max, and Ultra plans assume ordinary, individual usage of Claude Code and the Agent SDK".
- OpenAI: [Codex authentication](https://learn.chatgpt.com/docs/auth) covers signing in with ChatGPT and on a headless machine, [Codex pricing](https://learn.chatgpt.com/docs/pricing) lists the plans that include the CLI, and OpenAI's [terms and policies](https://openai.com/policies/) apply.

## How is a box different from the vendors' cloud sessions?

Claude Code on the web and Codex cloud run tasks on machines the vendor manages. They need no server of your own, keep working while your computer sleeps, and come with the vendor's environment, network limits and clean-up. For a task on a hosted repository, they are the quickest way to start. As of December 2026, Anthropic documents which of your [settings reach a cloud session](https://code.claude.com/docs/en/settings#settings-in-cloud-sessions), and that it [reclaims a session's VM](https://code.claude.com/docs/en/claude-code-on-the-web#environment-expired) after a period of inactivity.

A box is a machine of your own, and that gives you:

- **Your own setup.** Your settings, instructions, skills, MCP servers and tools stay on the box between sessions.
- **Both vendors.** Claude Code and Codex run on one machine and work on the same projects.
- **State that stays.** Files, containers and dev servers stay between sessions, and tmux sessions come back after a reboot.
- **The machine.** You choose its size, region and packages, what the agent may install, and which ports open to whom. [Previews](previews.md) put a dev server on your tailnet.

In return you run and pay for the machine, and the [security model](../security-model.md) says what stays your job. With [the Claude app](remote-control.md) you can still start sessions on a box from your phone.

## How is a box different from a VM or a container?

keelbox works on either. A box can be a cloud server, a VM on your own computer, a home server, or an LXC container with nesting and the TUN device. The VM or container keeps the agent off your own computer, and keelbox sets up what goes inside it:

- the agent in its own account without sudo, with its own rootless Docker, apart from your admin account;
- key-only SSH, a firewall and Tailscale, with public SSH closed once the tailnet works;
- tmux sessions that come back after a reboot, with Claude Code and Codex conversations reopened;
- previews, backups, notifications, and unattended security updates, also from the vendor repositories keelbox adds, with a reboot at night when one needs it;
- tool versions from a tested release manifest, apart from Claude Code and Codex, which update themselves;
- `keelbox doctor`, which checks each of these on the running box.

On the four clouds it also creates, resizes, parks and deletes the server. [How keelbox works](../concepts/how-it-works.md) has the whole picture.

## What can the agent change, and what needs me?

The agent changes what it likes in its own home: its projects, settings and sign-ins, and tools it installs there with mise. It runs containers in its own rootless Docker and publishes dev servers on the tailnet with `keelbox expose`. For an Ubuntu package it runs `keelbox install`. With `users.agent.permissions: auto`, the default, root's install service installs names that pass its checks. With `manual`, nothing installs until you approve it.

These need you: changing the config and running `keelbox apply` (ports, sizes, permissions), sign-ins, sudo and system services, approving package requests with `manual`, sending a report, and parking or deleting the box. With `full`, the agent has sudo and none of keelbox's limits on it hold. [What the agent may change](work-on-the-box.md#what-the-agent-may-change) and the [security model](../security-model.md) have the detail.

## Does keelbox see my code, keys or tokens?

keelbox's maintainers and hosts receive none of your code, keys or tokens, unless you put them in a report you send, which becomes a public GitHub issue, or a private advisory for a security report. keelbox collects no usage data, and your computer's daily update check can be turned off: [what keelbox's hosts learn](../security-model.md#what-keelboxs-hosts-learn). A report the agent drafts leaves the box only when you send it.

On the box, your code and the agent's sign-ins live in the agent's home. Copies sit in your backup repository if you set one up, encrypted by restic, and in a parked box's snapshot in your cloud account, which keelbox does not encrypt. On your computer keelbox keeps the box configs, pinned host keys and, for Hetzner, the API token: [files on this computer](../reference/cli.md#files-on-this-computer). It never reads your cloud CLIs' credential files.

Claude Code and Codex send your prompts, and the code they read, to Anthropic and OpenAI. A notification channel sees the box name, a project's directory name, the event and the time, and with `notify.agent_text` up to 200 characters of the agent's message. Tailscale's coordination server knows the box as a device on your tailnet, and a preview's certificate puts the box's tailnet name in Certificate Transparency logs. With Remote Control, session content passes through Anthropic. And the agent can send anything it can read anywhere: [security model](../security-model.md#what-is-not-stopped).

## What does it cost?

keelbox is free and open source, under the Apache License 2.0. You pay for the machine, or use one you already have. The agents bill through your Claude or ChatGPT plan, or your API key.

One or two agents need 2 vCPU and 4 GB of memory, and `keelbox up` preselects the cheapest size with that. It shows the price before creating a server, except on Google Cloud. A switched-off server is still billed; [where a box can run](where-to-run.md#a-new-cloud-server) says for what on each cloud. `keelbox park` deletes the server and keeps its disk as a snapshot, billed per GB, and `keelbox resume` brings the box back: [resize, park and resume](resize-park-resume.md).

## Which clouds and machines are supported?

keelbox creates and manages servers on Hetzner, AWS Lightsail, DigitalOcean and Google Cloud. Any other machine running Ubuntu 24.04 or 26.04 on amd64 or arm64 works over SSH, or with the cloud-config keelbox prints for a provider's form: a server at another provider, a VM, a home server, or the Linux machine you run keelbox on. It needs internet access over IPv4, or NAT64 with DNS64.

keelbox itself runs on macOS and Linux. A Mac manages boxes but cannot be one; [an Ubuntu VM on it](mac-vm.md) can, and keelbox makes VMs on Apple silicon and Linux with KVM. [Where a box can run](where-to-run.md) and [the four clouds](../reference/clouds.md) have the detail.
