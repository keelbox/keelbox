# 0102: Claude Code and Codex changes of December 2026

Date: 2026-12-21. Status: accepted. Amends ADR 0061 and ADR 0073 (Remote Control's first run) where they say to answer `y`; the rest of both stands.

## Context
Claude Code 2.1.332 to 2.1.353 and Codex 0.174.0 to 0.179.0 (24 November to 18 December 2026) changed several things keelbox runs or names. Each was checked against the vendors' changelogs and, where it needs no sign-in, against Claude Code 2.1.353 and Codex 0.179.0 installed with the vendors' installers on Ubuntu 26.04.

Changes that touch keelbox:
- **The trust question of `claude remote-control` starts on No** (2.1.352: "a menu that starts on No"; the Remote Control docs still show `Trust <directory>? [y/N]`). keelbox told the user to answer `y` to both first-run questions. A menu invites Enter, and Enter alone declines trust; the server then exits.
- **New sessions at claude.ai/code start by picking a computer, then a folder** (2.1.341), which may be a folder inside the one `claude remote-control` runs in (2.1.339, for 2.1.334 or later). The guide said only "pick the box". A session started in a repository there does not ask for trust.
- **Sandboxed commands no longer read saved SSH, cloud and similar logins by default** (2.1.341); `sandbox.filesystem.allowRead` allows one. keelbox leaves Claude Code's sandbox settings to the user (ADR 0059), and its primer tells the agent that Git over SSH needs a key of its own.

Changes checked and found not to touch keelbox:
- **`claude remote-control` under systemd** (2.1.333): it no longer crashes when its output goes away, and no longer writes its status every second to the journal. The unit keeps `StandardOutput=null` (ADR 0061), which still holds for older versions and costs nothing.
- **Remote Control stops when the computer signs in to a different account** (2.1.340). The unit restarts the server on any exit (`Restart=always`), and `keelbox login` restarts it after a sign-in, so it comes back as the new account. The guide already says to stop it before changing account.
- **Remote Control asks in the terminal before it turns on by default** (2.1.339), and `disableRemoteControl` is read differently. Both are about Remote Control inside interactive sessions; keelbox sets neither `remoteControlAtStartup` nor `disableRemoteControl`.
- **Background sessions ask for folder trust** (2.1.341). keelbox starts no background session. The same entry names `projects["<path>"].hasTrustDialogAccepted` in `~/.claude.json`, the key ADR 0073 reads, so that key is now the vendor's own, not only observed.
- **`claude login` and `claude logout` point to `claude auth login` and `claude auth logout`** (2.1.345). keelbox already runs `claude auth login` and `claude auth status`, and the docs name `claude auth logout`.
- **`CLAUDE_CODE_OAUTH_TOKEN` may start `sk-ant-oat02-`** (the self-hosted runner entry in 2.1.332), and `--hide-token-from-sandbox` (2.1.353) is a self-hosted runner flag. keelbox never handles the token; the report redaction (ADR 0062) matches any `sk-` key, and a test now covers both prefixes.
- **`codex cloud` and `codex apply` were removed** (0.175.0: "Use `codex exec --cloud` for non-interactive Cloud runs"). keelbox names them only among the Codex subcommands whose panes it does not reopen after a reboot. `codex login --device-auth`, `codex login --with-api-key`, `codex login status` (exit 1 when signed out), and `codex resume --last` are unchanged in 0.179.0, and `codex update` still updates the CLI; 0.179.0 also updates its background server. `-c` is deprecated but still takes `sandbox_mode`, which the end-to-end test uses.
- **Codex removed its unused Landlock filesystem enforcement** (0.179.0). With Ubuntu's `bubblewrap` installed, as keelbox does, `codex sandbox` in workspace-write mode runs and refuses writes outside the workspace on 26.04.
- keelbox's `requirements.toml` (hooks, `features.hooks`, `check_for_update_on_startup`) loads in Codex 0.179.0 (`codex doctor`: config loaded), and keelbox's managed Claude Code hooks file starts no question in `claude -p`.

## Decision
- **Say yes, and say the trust question starts on No.** Before the terminal run `keelbox login` says "Answer yes to both", and for the trust question "It starts on No: answer yes". The retry message, the ready card's "Left to do" line and the guide say the same. Whether it is a menu or a `[y/N]` prompt, the words fit; keelbox names the questions instead of quoting them, as Claude Code changes their text between versions.
- **The guide describes the picker**: pick the box as the computer, then the folder Remote Control runs in or one inside it.
- **The primer adds one line**: Claude Code's sandbox hides saved SSH and cloud logins from the commands it runs, unless the human allows one with `sandbox.filesystem.allowRead`.

## Consequences
- The flow of ADR 0073 is unchanged: keelbox reads the two flags by exit code, answers nothing, and ends the terminal run once both are true. Only the words before the run change.
- What needs a signed-in account is still not in the end-to-end test (ADR 0023). After this change the maintainer checks by hand, on a box with a claude.ai plan: the two first-run questions and their order, that `remoteDialogSeen` and `hasTrustDialogAccepted` still become true on yes, that the server stays up as a service, that the box and its folders show in the picker, and what the server does when the account changes.
- `codex login status` with two saved ChatGPT logins (0.178.0) is not checked without an account; keelbox uses only its exit code.
