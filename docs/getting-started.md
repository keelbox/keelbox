# Your first box

Set up an AI coding agent on a new Hetzner server.

## Before you start

- A computer running macOS or Linux.
- A [Hetzner Cloud](https://console.hetzner.com) account. For AWS, DigitalOcean or Google Cloud, sign in to that cloud's CLI first: [cloud sign-ins](guides/credentials.md).
- An account for the agents you choose. See [signing in](guides/signing-in.md).
- A GitHub account, if the agent is to push code.
- Optionally, [Tailscale](https://tailscale.com) running on this computer.

The server is billed from the moment it exists until you delete it. Free instead: [a local VM](guides/mac-vm.md), or [a machine you have](guides/where-to-run.md).

## Install

```sh
curl -fsSL https://get.keelbox.dev | sh
```

The installer checks the release signature and puts keelbox in `~/.local/bin`, without sudo. If it offers to update `PATH`, accept and use `~/.local/bin/keelbox up` for the next step in this terminal. Open a new terminal for later commands. See [install keelbox](guides/installing.md).

## Run keelbox up

```sh
keelbox up
```

Enter takes the highlighted answer. Ctrl-C stops at any question. Run `keelbox up` again to continue. Hetzner creates the server only after you confirm at step 5.

### Step 1: Where the box runs

```text
? Where should the box run?
  › 1  An existing server (SSH)
       a home server, mini PC, VM or VPS you reach over SSH
    2  This machine
       set up the Ubuntu machine you are on, with sudo
    3  A new cloud server
       keelbox creates it at Hetzner, AWS (Lightsail), DigitalOcean or Google Cloud
    4  A server I create myself (cloud-config)
       any provider: paste a snippet keelbox prints, no token
  ↑↓ move · 1-4 pick · Enter choose
```

Choose A new cloud server, then Hetzner. The numbers vary by computer. Name the box `acme` for this example.

### Step 2: Hetzner token

Create a Hetzner project for boxes, generate a Read & Write API token and paste it at the prompt. It covers every server in that project. keelbox keeps it in your OS credential store. Run `keelbox forget-token` to remove it.

### Step 3: Server

Press Enter for the preselected location, `fsn1`, and size: the cheapest with 2 vCPU and 4 GB, enough for one or two agents.

If `~/.ssh` has no SSH key, keelbox offers to create one, and `ssh-keygen` asks for a passphrase.

### Step 4: Agents and access

| Question | Preselected |
|---|---|
| What should keelbox set up? | **Everything** adds Docker, Node, developer tools, session recovery and previews with Tailscale. |
| Which agents? | Claude Code and Codex. Antigravity and OpenCode are optional. |
| Install the GitHub CLI? | Yes with Everything. |
| Commit as your name and email? | Yes, from git on this computer |
| How much may the agent change this box? | Auto lets it install Ubuntu packages without asking. Install scripts run as root. Choose Manual to require approval. |
| Use Tailscale to reach the box? | Yes |
| What may agents reach from this box? | [The internet only](guides/limit-what-a-box-can-reach.md). Choose the local network too for direct access to other machines at home or work. |
| When should the box restart for an update? | Nightly once idle with Everything. |

**Just the basics** sets up both accounts, SSH keys, firewall, updates, agents, tmux and an hourly check. You handle restarts with `keelbox reboot acme`. The config explains how to add each extra.

Tailscale is a private network between your devices, your tailnet. With it, SSH from the internet closes at the end of setup, provided this computer is on the same tailnet. Otherwise SSH stays open, with keys only.

The box's Tailscale key expires after 180 days unless you turn key expiry off for it in the Tailscale admin console. If it expires, you [get back in](guides/public-ssh.md#getting-back-in) through Hetzner.

### Step 5: Review

Check the price, agents, permissions and network access. Enter confirms hourly billing. Press `n` to stop. Later, run `keelbox network acme --open` to allow local connections or `keelbox network acme --internet-only` to limit them.

### Step 6: Set up

keelbox creates the server with a cloud firewall in front of it and sets the box up. Setup runs on the server, so it carries on if this computer sleeps.

### Step 7: Sign in

keelbox runs each vendor's own sign-in on your terminal and never sees the credentials. For each, choose "Sign in now" or "Skip for now".

| Sign-in | What you do |
|---|---|
| Tailscale | Open the link and approve the machine. |
| Claude Code | Open the link, sign in, and paste the code it gives you into the terminal. |
| Codex | Turn on device code sign-in in ChatGPT's security settings first; for a workspace, see [sign in](guides/signing-in.md). Then open the link and type the code Codex shows into the browser. |
| GitHub | Paste a fine-grained token for the repositories you choose (keelbox says how to make one), or sign in in the browser. |

A skipped sign-in is listed at the end with its command, such as `keelbox login acme codex`.

With Everything, keelbox offers [Remote Control](guides/remote-control.md) after Claude Code sign-in. It lets anyone signed in to your Claude account start sessions on the box.

If the tailnet works, keelbox applies again over it and closes public SSH.

## Start working

To [copy a project](guides/bring-your-project.md), run `keelbox bring acme ./shop` on your laptop. Review the files and exclusions before confirming. Then open the agent's terminal.

```sh
keelbox attach acme
```

In the terminal, run `cd ~/projects/shop`, then `claude`, `codex`, `agy` or `opencode`. To leave, press `Ctrl-b`, let go, then press `d`: the agent keeps working on the box. `keelbox attach acme` takes you back.

## If it stops

`keelbox up acme` continues where it stopped. `keelbox doctor acme` checks the box and says what to fix: [troubleshooting](guides/troubleshooting.md).

## Stop paying for it

A switched-off server is still billed: [where a box can run](guides/where-to-run.md#a-new-cloud-server) says for what on each cloud. A parked box's snapshot is billed per GB stored.

```sh
keelbox park acme       # delete the server, keep its disk as a snapshot
keelbox resume acme     # bring a parked box back on a new server
keelbox destroy acme    # delete the server and its disk
```

More: [resize, park and resume](guides/resize-park-resume.md), [remove a box](guides/removing-a-box.md).

## Next

- [Attach, leave and come back](guides/sessions.md) from your computer.
- [Set up phone alerts or use the Claude app](guides/sessions.md#phone-alerts-and-the-claude-app).
- [Work on the box](guides/work-on-the-box.md).
- [Security model](security-model.md): read it before you give the agent credentials.
