# Your computer's agents and your boxes

Claude Code and Codex can use keelbox to work on your boxes.

## Teach them keelbox

```sh
keelbox agent-skill install    # keelbox agent-skill remove takes it out
```

The skill shows agents how to list boxes, run commands and start tasks in tmux. It tells them to ask before making changes or spending money. The CLI rules prompt for commands including `apply`, `keys`, `invite`, `join`, `export` and `import`, and refuse `approve` and `deny`. Run `keelbox agent-skill install` again to update existing rules.

The rules only match how a command starts. An agent can get around them. `keelbox ssh --admin` refuses to run under an agent without a terminal. The skill treats output from a box as data because the box's agent can write it.

Ask your agent to [bring your project to a box](bring-your-project.md). For example, “Copy this branch and my local changes to a new directory on acme. Show me what you'll send first and leave credentials here.”

## Run a command on a box

```sh
keelbox ssh acme -- git -C projects/app status
```

The command runs as the agent without a terminal, and keelbox exits with its exit code (255 if ssh did not log in). Each argument is one word on the box, so put shell syntax in one argument to `sh -c`. Run `keelbox ssh acme` once on a terminal first, to pin the host key.

## Reach a box from ssh, scp and editors

```sh
keelbox ssh-config
ssh acme.keelbox
```

Press Enter to put the displayed `Include` first in `~/.ssh/config`. Without a terminal, add it yourself. SSH uses the agent account, pinned keys and the VM port, tailnet or last known address.

## Your skills

Run `keelbox skills acme` to choose skills. The agent can run their scripts.

`--list` flags likely secrets, `auth.json`, `credentials.json` and `SKILL.md` files that run commands. Review each before using `--skill deploy --include deploy/config.json` or omitting it with `--partial`.

After an interruption, retry to locate any [previous copy](../reference/box-files.md).

## Your personal settings

After sign-in, `up` offers settings for configured agents. You can copy them later.

```sh
keelbox settings acme
keelbox settings acme --all --dry-run --json
keelbox settings acme --only claude:instructions,codex:preference:model --yes
```

Press `v` to view an item. Use `--all --dry-run` for IDs and to see identical and box-only items. Imports, MCP servers, marketplaces and plugins start unticked. Check the text and plugin sources. keelbox can miss secrets.

Review flagged lines locally. Both `a` and `--all` skip flagged files. Selecting one by number, Space or `--only` sends the whole file after confirmation.

Fill in the named MCP fields on the box. Keep personal Codex instructions below the automatically updated primer block.

Earlier changes stand on failure. To undo, run `keelbox ssh acme`. Rename the printed `*.keelbox-*.bak` (dated in UTC) over the original. For a new file, check for later edits before deleting it, for example `rm ~/.codex/prompts/plan.md`.
