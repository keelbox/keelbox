# 0107: The release's mise pins go in a conf.d fragment, and the agent's global mise config is its own

Date: 2026-12-21. Status: accepted. Changes where ADR 0004's Node and pnpm pins are written on the box.

## Context
keelbox wrote the agent's Node and pnpm pins, and mise's `not_found_auto_install = false`, to `~/.config/mise/config.toml` as a whole managed file. That file is also mise's global config, the one `mise use -g` writes to, and the primer tells the agent to add global tools that way (`mise use -g ripgrep`). The next apply found the file changed and rewrote it, so mise no longer selected the tool: its shim ran a system copy, or failed where there was none. On a kb-* VM, `mise use -g` added a line to the file, and the next `keelbox apply` reported a change to `mise-config` and removed the line.

mise reads `~/.config/mise/conf.d/*.toml` before `~/.config/mise/config.toml`, and `config.toml` overrides them. A marked block inside `config.toml` would not help: mise edits the `[tools]` table in place, so the agent's tools would land inside keelbox's block and be removed with it.

## Decision
- keelbox writes its part to `~/.config/mise/conf.d/keelbox.toml`, a whole managed file, as the agent through `Env.FS`.
- `~/.config/mise/config.toml` is the agent's. apply does not write it. The agent's global tools go there, and a version the agent sets there for Node or pnpm wins over the release's.
- A `config.toml` that starts with the header an older keelbox wrote loses keelbox's lines (the header, the `node` and `pnpm` pins, the `not_found_auto_install` setting and its comment, and the tables they leave empty). Anything else in it is kept. When nothing else is left, the file is removed. Otherwise its old pins would override the fragment.

## Consequences
- `mise use -g` survives an apply. The primer says where each file is and which one wins.
- If the agent pins another Node or pnpm in `config.toml`, doctor's existing check warns that the version differs from the release's. keelbox does not undo it, as with any other tool the agent installs in its home.
- The migration matches keelbox's old lines exactly. A line the agent wrote that is identical to one of them, such as its own `node = "..."` in a file that still has keelbox's header, is also taken out. Before this change apply rewrote the whole file, so such a line would not have survived anyway.
- Covered by sim tests: an agent's `config.toml` is left alone across applies, and old files are migrated, both untouched and with the agent's tools, settings and tables added.
