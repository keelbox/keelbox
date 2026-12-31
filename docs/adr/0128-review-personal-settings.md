# 0128. Review personal settings before copying

Date 2026-12-30. Status accepted. Amends [0127](0127-agent-settings.md) and [0104](0104-codex-override-displaces-the-primer.md).

## Context

Long words, commit IDs, documentation links and discussions of credentials kept ordinary instructions off the list. Short passwords and some executable commands still passed. Replacing the Codex link with a snapshot also left Codex reading stale box instructions.

## Decision

- Scan prose for assignments, key formats, PEM blocks, login URLs, webhook addresses and credential arguments to curl and MySQL. Report the file, line and category. Withhold the whole matching document from the inventory and preview. To send it, select it individually in the picker or with `--only`. The shortcut for all, `--all` and the offer in `up` exclude it. After consent, read it again and require the reviewed file version. Refuse unsupported structures, active content, links, credential files and marked blocks outright. Leave flagged files on the box alone.
- Show changes once, with a key to inspect each item. Keep IDs for scripts. `--all --dry-run` includes unchanged and box-only rows. Omit output styles, spinner tips and duration displays. Accept simple tool lists in Claude subagents. Continue refusing grants, hooks, permission modes and embedded servers.
- Tell the user that comparison sends command names and referenced paths for existence checks. Check plain home paths and imports in text and absolute arguments in server definitions. Offer a direct `@~/` document import separately. Only create missing text, Markdown or extensionless documents under ordinary home directories, or a Markdown file directly in `~/.claude`. Refuse traversal, linked components and other hidden paths. The checks are advisory. They do not implement a Markdown parser or resolve every nested import.
- Keep option names. Replace attached values, arguments following unknown options, mixed letter and digit URL segments and private fields with placeholders. Another flag starts a new option. Keep stricter checks for machine values than for prose. Report the server and field. Never expand a variable. Keep servers with existing private or unrecognised values locked. An empty environment carries no credential. Compare selected `~/.claude.json` servers against the preview so unrelated account activity can continue. Back up the latest bytes and recheck the entire file before publishing to avoid losing intervening edits.
- Explain the execution of programs and plugin hooks at confirmation. Reject `--yes` alone. Stop at the first failure and list untried writes and commands. Include a short, escaped vendor explanation up to the first suspected credential. Patterns can miss secrets. Review the source text, programs and destinations yourself.
- When replacing the standard Codex link, keep a backup symlink. Render the root primer as the first `engine.Block`, followed by the personal settings block. The existing agent step refreshes a complete primer block through the agent's file access on apply. Doctor checks drift and still warns on a personal file without the block and on a displacing override. The agent can edit or remove either block. The resize watch still writes only the root primer under [0115](0115-limits-follow-the-size.md). The next apply refreshes the personal copy.

## What can run on use

Checked the vendor documentation on 2026-12-30.

- Anthropic's [skills and custom commands](https://code.claude.com/docs/en/skills) describe two shell substitutions. An exclamation mark followed by a backtick command at the start of a line or after whitespace runs inline. A triple backtick fence with `!` runs a multiline command. The shell can be Bash or PowerShell. Reject both, including longer fences, tilde fences and info strings starting with `!` after whitespace. Argument and variable substitutions insert text. A script referenced by instructions can still run if the agent calls it.
- [Hooks](https://code.claude.com/docs/en/hooks) can invoke commands, HTTP endpoints, MCP tools, prompts or agents on supported events. Reject front matter hooks, including in [subagents](https://code.claude.com/docs/en/sub-agents). Reject `allowed-tools` pre-approval. A plugin can also bring hooks, servers and commands.
- [Claude memory imports](https://code.claude.com/docs/en/memory) load text relative to the importing document or the user's home. A user instruction can therefore expose another file to the model. Imported text can direct later tool calls.
- [Codex skills](https://learn.chatgpt.com/docs/build-skills) can include scripts alongside instructions. The agent can choose to run them. Copying the files does not run those scripts.

## Checks

Temporary homes cover flagged files, disabled plugins, pinned and local sources, both ends of MCP filtering, path checks, confirmation and partial failure. The write tests cover version changes, link and regular backups, hard links and size limits. The simulated box checks a read-only plan, a primer update, preserved personal text, doctor and a second apply.
