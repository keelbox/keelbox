# 0100: Apply offers to add the agent's packages to the config

Date: 2026-12-01. Status: accepted. Extends ADR 0074 (agent permissions) and ADR 0079 (`keelbox add` edits the config in place).

## Context
Packages installed for the agent with `keelbox install` are on the box but not in its config, so a box rebuilt from the config lacks them. Apply said so once, as an unstyled paragraph followed by YAML for the user to copy into the right place by hand. The config is the record of what a box is (ADR 0079), so the fix belongs in the config, and the user is the one to decide it.

## Decision
- **Apply names the packages once and, at a terminal on the computer that holds the config, asks `Add them to BOX's config?`**, Yes preselected. A yes edits `host.packages` in place, as `keelbox add` edits a config: every other line and comment stays, the edited file must load and list every package it listed before and the new ones, and it replaces the old file in one rename, or the file is left as it was. A no leaves the config alone; `keelbox status` still lists them.
- **The packages reach the laptop as a `keep` record in the run's log** (ADR 0063), written by the apply itself, not parsed from its output, so nothing the agent prints can add to the list. The follower asks after the run ends, and a later apply that reports a run nobody saw end asks then.
- **Without a terminal, or on the box itself** (`provider: local`), apply prints the YAML as before. Only names that pass the package-name check are offered.

## Consequences
- Accepting is one keypress, and the next box built from the config installs those packages as root at apply, with no request to approve. That is the point, and the question names each package first.
- The box marks the list as told when it writes the record, so a follower that is stopped before it asks loses the question until another package is installed; `keelbox status` still lists them.
- Apply over SSH can end with a question. A run whose stdout is a file asks on stderr, as the follower does.
