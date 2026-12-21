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
- apply installs the release's Node and pnpm by name (`mise install --yes node@PIN pnpm@PIN`), not by a bare `mise install`, which would install what the agent's `config.toml` selects and leave the pins missing. So a release that moves a pin still converges when the agent has chosen another version, and a tool of the agent's that fails to install does not fail apply. keelbox no longer installs the agent's own tools; `mise use -g` installs them when the agent runs it.
- `mise use -g` edits the global file that already declares a tool, so for Node and pnpm it edits `conf.d/keelbox.toml`, and the next apply puts the release's version back. To keep another version, the agent writes it to `config.toml` (`mise use --path ~/.config/mise/config.toml node@22`); the primer says so. The shims then run the agent's version, and doctor warns that it differs from the release's, naming the file and the command that removes the override, or fails when the version that file selects is not installed. The command is `mise unuse --path ~/.config/mise/config.toml node`: `mise unuse -g node` removes the tool from every global file, `keelbox.toml` included, which leaves no Node selected until the next apply. keelbox does not undo the override, as with any other tool the agent installs in its home.
- A rollback to a keelbox older than this change leaves `conf.d/keelbox.toml` in place and writes its whole `config.toml` again. mise then reads both, and `config.toml`'s pins win, which is how that keelbox works on its own.
- The migration matches keelbox's old lines exactly. A line the agent wrote that is identical to one of them, such as its own `node = "..."` in a file that still has keelbox's header, is also taken out. Before this change apply rewrote the whole file, so such a line would not have survived anyway.
- The migration is table-aware: the pins count as keelbox's only in `[tools]`, the setting and its comment only in `[settings]`. It removes a table only when all of its lines were keelbox's, so a table the agent left empty stays.
- Covered by sim tests: an agent's `config.toml` is left alone across applies; old files are migrated, untouched and with the agent's tools, settings and tables added; a pin bump converges with the agent's own Node in `config.toml`; and a `config.toml` the agent cannot read fails only the agent's steps. The e2e box test runs `mise use -g` as the agent and checks the tool survives an apply.
