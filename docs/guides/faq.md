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
- **Choice of tools.** Claude Code, Codex, Antigravity and OpenCode can share a project.
- **State that stays.** Files, containers and dev servers stay between sessions, and tmux can restore sessions after a reboot.
- **The machine.** You choose its size, region and packages, what the agent may install, and which ports open to whom. [Previews](previews.md) put a dev server on your tailnet.

In return you run and pay for the machine, and the [security model](../security-model.md) says what stays your job. With [the Claude app](remote-control.md) you can start Claude Code sessions on the box from your phone.

## How is a box different from a VM or a container?

A box can be a cloud server, local VM, home server or LXC container with nesting and the TUN device. keelbox configures Ubuntu inside it.

- You get an admin account. By default, apply checks the agent for sudo grants, privileged groups and system Docker socket access.
- Existing servers switch to keys only after an admin applies over SSH. Over Tailscale, this closes public SSH by default. UFW restrictions stay.
- **Everything** adds rootless Docker, Node and build tools. It can reopen tmux sessions and [local chats](sessions.md#after-a-reboot) after a reboot and serve previews over Tailscale.
- Ubuntu installs security updates automatically. You can configure backups and notifications separately.
- keelbox uses tested tool versions. Each CLI handles its own [updates](upgrades.md#the-agent-clis). `keelbox doctor` checks the running box.

On the four clouds it also creates, resizes, parks and deletes the server. [How keelbox works](../concepts/how-it-works.md) has the whole picture.

## Can I skip Docker and Node?

Choose **Just the basics**. You get two accounts, SSH keys, a firewall, updates, the agents you choose, tmux and an hourly check. Tailscale is a separate choice. To add Docker later, run `keelbox add acme docker`. Your [config](../reference/config.md) explains the other switches.

## Can an agent reach my home network?

Press Enter for **The internet only** to limit direct access, including to Tailscale peers. Root services can still relay connections. You can [allow a database](limit-what-a-box-can-reach.md) without opening the whole network.

## What can the agent change, and what needs me?

The agent controls its home, projects and sign-ins. By default, `keelbox install` installs Ubuntu packages that pass its checks without asking you. Their install scripts run as root. Set `users.agent.permissions: manual` to require approval.

You handle sign-ins, config, system services, reports and billing. With `full`, the agent has sudo and none of keelbox's limits on it hold. See [agent permissions](work-on-the-box.md#agent-permissions).

## Can I put two clients on one box?

Projects share one agent account. An agent working on one project can read and change the others. Use a separate box for each client. Each can be a [local VM](mac-vm.md).

## Does keelbox see my code, keys or tokens?

keelbox has no telemetry. The update check sends no code, keys or tokens. Requests for the release file can be counted by version and platform. You can [turn off the update check](../security-model.md#what-keelboxs-hosts-learn). Review [report drafts](reports.md) before opening a prefilled GitHub issue. Submitting it makes it public. Security reports use a private advisory form.

Your code and agent sign-ins live in the agent's home. A backup can include them, [encrypted by restic](https://restic.readthedocs.io/en/stable/100_references.html). A parked snapshot includes the whole disk. keelbox does not encrypt it. Your computer keeps [box configs, pinned host keys](../reference/cli.md#files-on-this-computer) and any Hetzner token you give keelbox.

Agents can send code and prompts to model providers or anywhere else. [Notification channels](../security-model.md#what-channels-learn) can see project names, failed checks, disk paths and package names. With `notify.agent_text`, alerts can include up to 200 characters of the agent's message. A JSON webhook gets every field of an individual event.

Tailscale knows the box as a device and receives client connection logs unless you [turn logging off](../security-model.md#what-installed-tools-send). Preview certificates publish the [tailnet name](https://tailscale.com/docs/how-to/set-up-https-certificates). Remote Control sends session content through Anthropic, which [stores the transcript](https://code.claude.com/docs/en/remote-control).

## What does it cost?

keelbox is free and open source, under the Apache License 2.0. You pay for the machine, or use one you already have. The agents bill through your Claude or ChatGPT plan, or your API key.

One or two agents need 2 vCPU and 4 GB of memory, and `keelbox up` preselects the cheapest size with that. It shows the price before creating a server, except on Google Cloud. A switched-off server is still billed; [where a box can run](where-to-run.md#a-new-cloud-server) says for what on each cloud. `keelbox park` deletes the server and keeps its disk as a snapshot, billed per GB, and `keelbox resume` brings the box back: [resize, park and resume](resize-park-resume.md).

## Which clouds and machines are supported?

keelbox creates and manages servers on Hetzner, AWS Lightsail, DigitalOcean and Google Cloud. For your own server or VM, use Ubuntu 24.04 or 26.04 on amd64 or arm64. WSL cannot be the box. It needs internet access over IPv4, or NAT64 with DNS64.

keelbox itself runs on macOS and Linux. A Mac manages boxes but cannot be one; [an Ubuntu VM on it](mac-vm.md) can, and keelbox makes VMs on Apple silicon and Linux with KVM. [Where a box can run](where-to-run.md) and [the four clouds](../reference/clouds.md) have the detail.
