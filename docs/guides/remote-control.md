# The Claude app

Claude Code's Remote Control lets the Claude app, or claude.ai/code, start and continue Claude Code sessions on the box. keelbox runs it as a service of the agent account. It is off until you turn it on, and needs a claude.ai plan (not an API key) and `claude-code` in the config's `agents`.

When you turn it on, anyone signed in to your Claude account can run commands on the box as the agent. Claude Code connects out over HTTPS. Session content passes through Anthropic, which [stores the transcript](https://code.claude.com/docs/en/remote-control) while connected, including tool activity.

A session in an untrusted [repository inside the folder](#repositories-in-the-folder) runs its hooks and `.mcp.json` servers without asking.

## Turn it on

`keelbox up` offers it after the Claude Code sign-in. On a box that is already set up, add this to its config:

```yaml
sessions:
  remote_control:
    enabled: true
```

```sh
keelbox apply acme
keelbox login acme claude-code
```

Claude Code asks whether to trust `~/projects` and enable Remote Control. Answer yes to both. The trust question starts on No, so Enter alone declines it.

After both answers, keelbox hands over to a background service. If the terminal stays at `Connected`, press `Ctrl-C`. If the service fails to stay up after both answers are recorded, keelbox shows the last lines of its log.

If you decline, Remote Control stays off and `keelbox login` exits 1. Run the login again to retry.

Sessions start in `~/projects`; `directory` and `spawn` change that: [config](../reference/config.md#sessions).

## Use it

Open the Code tab in the Claude app or go to claude.ai/code. Pick the box as the computer, then the folder Remote Control runs in (`~/projects` unless `directory` says otherwise) or one inside it.

The app starts its own Claude Code sessions. It does not show your terminal session.

## Repositories in the folder

Claude Code asks before it trusts a repository you open in a terminal, but not before a Remote Control session started in one inside `~/projects`. Such a session runs the repository's hooks and other settings and connects its `.mcp.json` servers without asking: [a repository with hostile instructions](../security-model.md#a-repository-with-hostile-instructions) lists what runs. Doctor warns (`remote-control-trust`) about each repository there that has such files and that Claude Code was not told to trust. Read its `.claude/` folders and `.mcp.json` files, subfolders included, then open Claude Code in it once and answer yes:

```sh
keelbox ssh acme
cd ~/projects/shop-api && claude
```

Folders in `~/projects` that are not repositories are covered by its trust, and doctor does not check them: [a repository with hostile instructions](../security-model.md#a-repository-with-hostile-instructions).

## Check it

`keelbox status acme` says whether the service runs. Claude Code's errors are in the agent's journal:

```sh
keelbox ssh acme
journalctl --user -u keelbox-claude-remote-control.service
```

systemd restarts the service up to six times an hour, and the box resets it up to four times a day after that. Then it stays stopped until the next `keelbox apply` or `keelbox login`.

## Turn it off

`enabled: false` only makes keelbox stop managing the service: it keeps running. Stop it on the box:

```sh
keelbox ssh acme
systemctl --user disable --now keelbox-claude-remote-control.service
```
