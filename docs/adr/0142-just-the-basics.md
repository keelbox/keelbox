# 0142. Offer a smaller setup for new boxes

Date 2026-12-30. Status accepted. Extends [0025](0025-keelbox-up.md) and [0141](0141-outbound-at-setup.md).

## Decision

Ask once before choosing agents. **Everything** keeps the existing starting point. It comes first and is the unattended default. **Just the basics** sets up the admin and agent accounts, key-only SSH, the firewall, unattended updates, the chosen agents, tmux and the hourly doctor run. Tailscale and outbound access are separate choices for either setup. Scripts can pass `--setup everything` or `--setup basics`.

Write ordinary config values with comments explaining how to enable each extra later. There is no ongoing setup mode to reconcile with later edits or `keelbox add`. Existing boxes keep their choices. Neither setup removes software already on a machine.

## What the smaller setup changes

Leave Docker, Node and pnpm, GitHub CLI, previews, Remote Control, the primer, reports and extra swap off. Leave backups and notification channels unconfigured as usual. Start tmux on demand without welcome text, recovery or a watchdog. With recovery off, leave restarts to the owner unless explicitly requested. Keep security updates running.

Group compilers, development utilities and higher file watch limits under `runtime.dev_tools`, on when omitted. The four agent CLIs have standalone installers or binaries. They can use the system shell, download and archive tools without a Node toolchain. Keep Git, terminal support, agent process controls and the signing key tools needed by any selected package repository. Explicit `host.packages` additions still apply.

Keep the logbook, event queue, boot marker and watch timer. They support status, doctor and changes to network rules as addresses change. Skip the shutdown recorder when session recovery is off. Only install the agent event reader for reports or notification hooks. Omit service memory policy files when neither tmux at boot nor Remote Control is enabled. Keep the service that checks agent package requests. Review warns that automatic approval lets an agent install Ubuntu packages without asking and that package scripts run as root.

## Checks

Render the smaller config in the simulator. Check the plan, the four agent installations, a second apply and doctor, with and without Tailscale. Separate VM cases exercise both setups, run all four binaries and count connection attempts at a private peer for both network answers.
