# 0125. Antigravity and OpenCode on a box

Accepted on 2026-12-30. Extends [ADR 0088](0088-vendor-agent-clis.md).

## Context

The two original agents had separate lists in config, prompts, installers, completion, sign-in and status. The [agent table](../../internal/agentcli/agentcli.go) now distinguishes supported commands from defaults. Existing boxes and unattended setup keep Claude Code and Codex. The owner can choose `antigravity` or `opencode` alone or in a combination.

## Installation and updates

Every download, check and install runs as the agent without sudo. A failed download leaves the other CLI installs available. Apply checks the command on the agent's PATH and runs `--version`. Doctor repeats those checks.

[Google's installer](https://antigravity.google/cli/install.sh) obtains the build, archive URL and SHA-512 from the [amd64](https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json) and [arm64](https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_arm64.json) manifests. We verified both archives for build `1.6.5-6320729260687360`. Pin that build and both digests for the first install. Extract `antigravity` as `~/.local/share/keelbox/antigravity/agy` so background updates and [`agy update`](https://antigravity.google/docs/cli/reference/) leave the launcher in place.

For [OpenCode 2.7.0](https://github.com/anomalyco/opencode/releases/tag/v2.7.0) we checked the Linux `x64-baseline` and `arm64` archives against the [published SHA-256 digests](https://api.github.com/repos/anomalyco/opencode/releases/tags/v2.7.0). The [installer](https://opencode.ai/v2/install) uses the baseline build on CPUs without AVX2. Pin both digests for the first install. Check before extracting the single executable. The [updater](https://github.com/anomalyco/opencode/blob/v2.7.0/packages/cli/src/services/updater.ts) recognises the real path `~/.opencode/bin/opencode`. Link it into `~/.local/bin`. Leave later compatible releases in place. Reject older versions and other majors because the permission hook depends on the version 2 API. When raising the minimum, verify both downloads again and test the plugin against that release. OpenCode [offers updates](https://opencode.ai/docs/config/) and the user can run [`opencode upgrade`](https://opencode.ai/docs/cli/commands/).

## Tool permissions and alerts

The [mode table](../guides/work-on-the-box.md#agent-permissions) keeps the Ubuntu package and sudo decisions of [ADR 0074](0074-agent-permissions.md). It also gives these two tools interactive defaults. Doctor compares the files and modes on disk. The agent can edit or bypass them. A running session may have older settings.

- The Antigravity launcher passes [session settings](https://antigravity.google/docs/settings/?tab=cli) for `agentMode` and `toolPermission`. That leaves personal settings alone. With channels enabled, [the global Stop hook](https://antigravity.google/docs/hooks/) reports an idle completion, a token budget stop or an error. A different hooks file stops setup for the account with a recovery command.
- OpenCode [discovers](https://opencode.ai/docs/plugins/) a file under `~/.config/opencode/plugins`. The [server plugin](https://opencode.ai/docs/build/plugins/server/) adjusts [permission decisions](https://opencode.ai/docs/permissions/) after [saved approvals](https://github.com/anomalyco/opencode/blob/v2.7.0/packages/core/src/permission.ts). Denials stand. In manual mode a saved allow still asks. With channels enabled it forwards only the event name and session ID from [execution outcomes](https://github.com/anomalyco/opencode/blob/v2.7.0/packages/schema/src/session-event.ts) and [permission requests](https://github.com/anomalyco/opencode/blob/v2.7.0/packages/schema/src/permission.ts). The event command hashes the ID. Neither integration forwards message text.

## Sign-in and sessions

Only the person signs in. The vendor takes the terminal. keelbox never reads credentials or parses login output.

- [Antigravity](https://antigravity.google/docs/cli/reference/) runs `agy login --no-browser`. The exit code of `agy login --status` reports whether it worked.
- [OpenCode](https://opencode.ai/docs/cli/providers/) opens its provider picker with `opencode auth login`. Only the [login command](https://github.com/anomalyco/opencode/blob/v2.7.0/packages/cli/src/commands/handlers/auth/login.ts) finishing with zero counts for that attempt. [Listing accounts](https://github.com/anomalyco/opencode/blob/v2.7.0/packages/cli/src/commands/handlers/auth/list.ts) also succeeds with none. Doctor gives the user the list command. A later login offers the picker again.

Link the primer at the global instruction paths for [Antigravity](https://antigravity.google/docs/rules/) and [OpenCode](https://opencode.ai/docs/instructions/). Preserve personal instructions and warn in doctor. Attach still opens tmux at a shell. After orderly shutdown, only plain local chats and their continuation commands qualify for `--continue` ([Antigravity conversations](https://antigravity.google/docs/cli/conversations/), [OpenCode CLI flags](https://github.com/anomalyco/opencode/blob/v2.7.0/packages/cli/src/commands/commands.ts)). The CLI chooses the latest conversation. Two panes can reopen the same one. Leave prompts, sign-ins, servers and unfamiliar flags alone.
