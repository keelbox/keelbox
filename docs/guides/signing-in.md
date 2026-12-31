# Sign in

```sh
keelbox login acme          # the configured sign-ins
keelbox login acme codex    # just Codex
```

`keelbox up` ends with sign-in. Each vendor takes the terminal and keelbox never sees your credentials. Skip to sign in later. "I have signed in" checks again where the vendor has a status command.

## What each sign-in asks

| Sign-in | What you do |
|---|---|
| Tailscale | Open the link and approve the machine. |
| Claude Code | Open the link, sign in, and paste the code it gives you into the terminal. |
| Codex | Turn on device code sign-in first: in ChatGPT's security settings for a personal account; for a workspace, its admin turns it on in the workspace's permissions ([OpenAI's guide](https://learn.chatgpt.com/docs/auth)). Then open the link and type the code Codex shows into the browser. A code from an earlier attempt fails. |
| Antigravity | Follow the link from `agy login --no-browser`. keelbox checks `agy login --status`. |
| OpenCode | Choose a provider in `opencode auth login` unless already connected. Only the login exit code counts. Scripts continue without checking. Check connections with `opencode auth list` on the box. |
| GitHub | Paste a fine-grained token (preselected), or sign in in the browser with the code gh shows. |

Tailscale signs in as the admin, your account with sudo; the others sign in as the agent.

With `access.tailscale.auth_key_file` in the config there is no Tailscale sign-in: [a Tailscale auth key file](automation.md#a-tailscale-auth-key-file). Once the box is on the tailnet, `keelbox apply acme` from a computer on the same tailnet [closes public SSH](public-ssh.md).

## With an API key

```sh
keelbox login acme codex --api         # an OpenAI API key
keelbox login acme claude-code --api   # an Anthropic Console account
```

Both bill by use, with no plan. For Codex, paste the key; Codex keeps it in `~/.codex/auth.json`, which the agent can read. For Claude Code, sign in to the Console in the browser. [The Claude app](remote-control.md) needs a Claude plan.

## Skipping and coming back

A skipped sign-in does not stop `keelbox up`: it is listed under "Left to do" with its command, such as `keelbox login acme gh`.

A sign-in that fails is reported, the rest go on, and keelbox exits 1. `--force` runs every sign-in again. Only the vendor shows which account you used.

## What to give the agent

The agent can read every token it is signed in with, and so can any code it runs. keelbox does not limit the agent's connections to the internet, so anything it can read can leave the box: [security model](../security-model.md).

For GitHub, use a fine-grained token, made at `https://github.com/settings/personal-access-tokens/new` for only the repositories the agent needs, with Contents, Pull requests and Workflows set to read and write. The browser sign-in reaches every repository your account can.

The agent pushes over HTTPS through gh. sshd refuses SSH agent forwarding for the agent account.

## Changing account

Sign the CLI out on the box, then sign in again with the other account:

```sh
keelbox ssh acme
claude auth logout                 # or: codex logout, gh auth logout
exit
keelbox login acme claude-code     # or: codex, gh
```

With [the Claude app](remote-control.md) on, stop it first, in the same `keelbox ssh` session: `systemctl --user stop keelbox-claude-remote-control.service`. The sign-in then asks again whether to enable Remote Control, and hands over to the service as the new account.

## Signing out

For an agent CLI or GitHub, run `keelbox ssh acme`, then `claude auth logout`, `codex logout`, `agy logout`, `opencode auth logout` or `gh auth logout`.

For Tailscale, run `keelbox ssh acme --admin`, then `sudo tailscale logout`, and remove the machine in the Tailscale admin console.
