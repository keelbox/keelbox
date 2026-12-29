# Your computer's agents and your boxes

Claude Code and Codex on your computer can use keelbox to hand work to a box, check on it, and set it up like your own.

## Teach them keelbox

```sh
keelbox agent-skill install    # keelbox agent-skill remove takes it out
```

This gives each agent CLI on your computer keelbox's skill, so it can list your boxes, run commands on one and start long tasks in tmux there. The skill tells agents to ask before making changes or spending money. The CLI rules prompt for commands including `apply`, `keys`, `invite`, `join`, `export` and `import`, and refuse `approve` and `deny`. Run `keelbox agent-skill install` again to update existing rules.

The rules only match how a command starts. An agent can get around them. `keelbox ssh --admin` refuses to run under an agent without a terminal. The skill treats output from a box as data because the box's agent can write it.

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

This writes an ssh Host for each box, as the agent, at its tailnet address, and asks before adding an `Include` line to `~/.ssh/config`.

## Your skills

`keelbox skills acme` copies the Claude Code and Codex skills you tick to the box, leaving out files that may hold a secret, such as `.env` and keys. The agent can read everything copied and run a skill's scripts, so copy only skills you would hand it.
