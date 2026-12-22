# 0110: Keeping pins fresh

Date: 2026-12-22. Status: accepted. Extends [ADR 0004](0004-release-manifest.md).

## Context
An apply converges to each exact pin, even on a box with a newer version. Two Node security releases passed while the manifest stood still. Apt already updates Docker within its series, Tailscale and the GitHub CLI.

## Decision
- `internal/tools/pinrefresh` proposes stable releases in the pinned majors of Node (LTS), pnpm, Caddy and restic. It flags newer majors in those feeds for review. It follows stable mise releases across years because mise uses calendar versions. For each tmux plugin it walks first parents from the default branch head and fails if the pin is missing from that line.
- Wait 72 hours after publication or the plugin committer's timestamp to give maintainers time to spot a broken or hijacked update. Review the plugin diff because the committer controls the timestamp. A security fix and later releases in the same line qualify immediately.
- Node's release index marks security releases. For the other tools, check the pin against published, unwithdrawn GitHub advisory ranges. For pnpm include the standalone executable and Linux packages. An open lower bound ends at the listed fix. An unreadable range gives an unknown result unless there is at least one readable patch threshold and the pin has reached them all.
- The first stable release meeting the patch threshold sets the date of a fix, even if the named tag never shipped. The oldest missed update and oldest missed fix set the deadlines. A later release cannot restart either clock. If a fix needs a new major or no published fix can be identified, block and leave the pin for review.
- Before proposing checksums for both architectures, verify the vendor's list against the pinned GPG primary fingerprint for mise or restic, or the Caddy release workflow's Sigstore identity for that tag. Leave a failed pin alone and continue with the others.
- A daily job with read access runs the tool and checks proposed changes with `make check`. A separate job with write access checks out the repository, validates the manifest and report as data and maintains one pull request and one tracking issue. A maintainer reviews the diff and CI before merging.
- The release runbook requires `make pins` before every release, including candidates. `release.yml` does not enforce it. A failed check, an affected pin or a wait over 30 UTC calendar days stops release. A maintainer may defer one proposed version per pin through a specified UTC date at most 30 days ahead, giving a reason. A security waiver must also name the applicable advisory or `node`.

## Consequences
- The manifest reader rejects unknown fields. A `# pin-waiver:` comment holds a YAML mapping for the tool alone. Earlier readers ignore it. The embedded manifest still drives installs and the published channel index has no new field.
- A vendor outage or unknown result can delay a release. A negative result covers only the evidence in the queried data. New advisory formats or signing keys may require a tool change.
- The publisher restricts which values can change and which strings reach Markdown. It does not independently verify the proposed downloads. Review the versions, checksums and plugin history before merging.
- The release check needs the network and a clock. Contributor tests use recorded responses, fixed dates and a local Git remote. No box needs a new service or credential.
