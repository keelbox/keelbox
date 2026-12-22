# 0110: Keeping pins fresh

Date: 2026-12-22. Status: accepted. Extends [ADR 0004](0004-release-manifest.md).

## Context
An apply converges to each exact pin, even on a box with a newer version. Two Node security releases passed while the manifest stood still. Apt already updates Docker within its series, Tailscale and the GitHub CLI.

## Decision
- `internal/tools/pinrefresh` proposes stable releases in the pinned majors of Node (LTS), pnpm, Caddy and restic. It flags newer majors in those feeds for review. It follows stable mise releases across years because mise uses calendar versions. For each tmux plugin it walks first parents from the default branch head and fails if the pin is missing from that line.
- Propose the newest suitable release at least 72 hours old, or keep the pin if none qualifies. Use the publication time, midnight UTC for Node release dates or the plugin committer's timestamp. Review plugin diffs because the committer controls that timestamp.
- Node marks security releases in its index. For the other tools, check published, unwithdrawn GitHub advisories. Include pnpm's standalone executable and Linux packages. Treat every relevant entry as affecting the version unless it has reached the patch for its line, falls below an explicit lower bound or exceeds the upper bound when no patch is named. Where patch lines are ambiguous, require the highest readable threshold. A bare vulnerable tag supplies no lower bound. A named patch takes precedence over a conflicting upper bound.
- Report affected advisories with links. Unreadable ranges and plugin advisories need review and count as affected unless ruled out. Reserve `unknown` for unavailable or invalid data.
- If the candidate is affected, advance to the lowest newer suitable version that clears an advisory and check again. Include missed Node security releases immediately. An advisory without a suitable fix leaves other updates eligible. The oldest missed suitable update sets the ordinary deadline. For each advisory the first published stable version that clears it dates the fix, even if the named tag never shipped. Report the oldest missed fix.
- On every run, compare both architectures' manifest checksums with the vendor's signed list. Verify proposed checksums too. Check the pinned GPG primary fingerprint for mise and restic and the Caddy release workflow's Sigstore identity for that tag. Leave a failed pin alone and continue with the others.
- A daily job with read access runs the tool and checks proposed changes with `make check`. A separate job with write access validates the shape of the changes and maintains one pull request and one tracking issue. It reports a missing artefact on the issue. Closing a proposal by hand suppresses the same pins and checksums across manifest release numbers.
- The release runbook requires `make pins` before every release, including candidates. `release.yml` does not enforce it. A check error, an affected pin or a wait over 30 UTC calendar days stops release. A maintainer may defer a proposal or waive named advisories for the current or proposed version. Give a reason and an inclusive UTC expiry date at most 30 days ahead. Every applicable advisory must be listed, using `node` for Node. A waiver never covers a check error.

## Consequences
- The manifest reader rejects unknown fields. A `# pin-waiver:` comment holds a YAML mapping for the tool alone. Earlier readers ignore it. The embedded manifest still drives installs and the published channel index has no new field.
- A vendor outage or unknown result can delay a release. A negative result covers only the evidence in the queried data. New advisory formats or signing keys may require a tool change.
- The publisher restricts which values can change and which strings reach Markdown. It does not independently verify the proposed downloads. Run `make pins` on the proposed branch and review the versions, checksums and plugin history before merging.
- The release check needs the network and a clock. Contributor tests use recorded responses, fixed dates and a local Git remote. No box needs a new service or credential.

## Clarification
- Within a vulnerable range, a patch must start at or above any explicit lower bound and cover the pin. If any patch entry is unreadable, the others alone cannot rule out the advisory.
- If the final candidate introduces an advisory that does not affect the current pin, report it and fall back to the newest suitable release at least 72 hours old that introduces none. Keep the pin if none qualifies.
