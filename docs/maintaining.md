# Maintaining keelbox

<!-- site: exclude -->

Runbooks for releases, triage and repository settings. They are written so an agent can follow them step by step; the matching skills are `.agents/skills/release` and `.agents/skills/triage`. A human maintainer (@nickmartink) approves every merge, release and promotion.

## Release

**Run `make pins` first** on the revision to release, including before a manual release or candidate. This is a runbook step. `release.yml` does not enforce it. Install GPG and run `mise install` first. Stop on failure. Each run checks the current and proposed mise, Caddy, restic, Lima and Ubuntu image checksums against signed vendor lists. Resolve any fetch, signature or checksum error and rerun.

The initial Antigravity and OpenCode downloads are manual pins. For a change, check both Linux archives against the [vendor manifests](adr/0125-antigravity-and-opencode.md#installation-and-updates), update `internal/manifest/stable.yaml` with a release bump and check the CLI hooks on a fresh box.

The tool proposes the newest suitable stable release or first-parent plugin commit at least 72 hours old. Node gives only a date, so the wait starts at midnight UTC. The report shows when a held update qualifies. An ordinary update blocks once the oldest missed update in that line is over 30 UTC calendar days old.

A missed Node security release or an advisory affecting the current pin blocks immediately. Follow the links marked “needs a look”. This includes unreadable ranges and tmux plugin advisories. The tool advances a proposal early only to the first suitable release that clears an outstanding advisory or to include a Node security release. Other updates still qualify when a fix is missing or requires a new major. Review those cases by hand. Rerun the check after updating.

To defer a proposal, put one comment per pin in `internal/manifest/stable.yaml`. Use the proposed version, or the full commit for `tmux.resurrect` or `tmux.continuum`. To waive advisories, name the current or proposed version and list all applicable IDs. Use `advisories: [node]` for Node.

This example uses fictional advisory IDs.

```yaml
# pin-waiver: {pin: caddy, version: 2.11.2, advisories: [GHSA-fake-fake-0001, GHSA-fake-fake-0002], reason: "The integration test fails on arm64.", expires: 2026-12-31}
```

Omit `advisories` for an ordinary delay. A waiver for the current version covers only the listed advisories. To defer an overdue update as well, name the proposal. Expiry is inclusive in UTC and at most 30 days ahead. Remove expired or unused waivers. Checks, alerts and proposals continue during a waiver. No waiver covers a check error.

Pipeline (ADR 0013, verification ADR 0016): Conventional Commits on `main` -> release-please keeps a release PR open -> merging it tags `vX.Y.Z` and creates the GitHub release -> `release.yml` builds with goreleaser, signs `SHA256SUMS` with the release key (`KEELBOX_RELEASE_SIGNING_KEY`) and with cosign (keyless), attaches binaries, SBOMs, signatures and `stable.json` -> `scripts/publish.sh` promotes to `keelbox/releases` and `get.keelbox.dev`.

1. `main` is green: `gh run list --branch main --limit 5`.
2. Find the release PR: `gh pr list --label "autorelease: pending"`. Check the proposed version and the generated `CHANGELOG.md` entry. Edit the PR body or reword commits only through follow-up commits, never by editing `CHANGELOG.md` on `main`.
3. Release PRs opened by `GITHUB_TOKEN` do not trigger CI. CI already ran on the commits it contains; merge with `gh pr merge <n> --squash` (an admin bypass of the ruleset).
4. Watch the build: `gh run watch $(gh run list --workflow release.yml --limit 1 --json databaseId --jq '.[0].databaseId')`. The release `vX.Y.Z` on keelbox/keelbox must list `keelbox-{linux,darwin}-{amd64,arm64}`, `*.spdx.json`, `SHA256SUMS`, `SHA256SUMS.sig`, `SHA256SUMS.sshsig`, `SHA256SUMS.sigstore.json` and `stable.json`.
5. Promote: `KEELBOX_VERCEL_SCOPE=<team> scripts/publish.sh vX.Y.Z` (Linux, logged in to `gh` and `vercel`; the team is the maintainer's Vercel team, which owns the get.keelbox.dev project; `KEELBOX_VERCEL_PROJECT` overrides the project name). It refuses unless the signature and every checksum verify, unless the new `stable.json` passes `internal/tools/indexcheck`, and unless the release's `install.sh` is the tag's `get/install.sh`; it serves that file with `SHA256SUMS` and its signatures, points `Formula/keelbox.rb` in `keelbox/homebrew-tap` at the release through the same `gh` login in a commit GitHub signs (ADR 0029, ADR 0037), and exits 0 only once `https://get.keelbox.dev/stable.json` names the version.
6. Verify as a user, in a scratch home: `HOME=$(mktemp -d) sh -c 'curl -fsSL https://get.keelbox.dev | sh && ~/.local/bin/keelbox version'`. From the previous version: `keelbox self-update`.
7. Update keelbox.dev for the stable release: it names the version the installer delivers and serves that version's docs. Then `scripts/site-check.sh vX.Y.Z` must exit 0, which it does only once keelbox.dev names the version and its changelog page has the release.

Versions: pre-1.0, `feat` bumps the minor and `fix` the patch. After an `-rc.N`, release-please proposes the final version (`X.Y.Z`); for another candidate use the manual path below with `X.Y.Z-rc.N+1`. To enter a prerelease or force a version, set `"release-as": "0.1.1"` (or `"0.1.1-rc.1"`) under `packages["."]` in `release-please-config.json`, merge the release PR, then remove it.

Without the release PR, run `make pins` first and stop if it fails. For a candidate or a maintainer-signed release, commit the new version to `.release-please-manifest.json` and its `CHANGELOG.md` section as `chore(main): release X.Y.Z`. In the same commit, set `bootstrap-sha` in `release-please-config.json` to the commit of the previous final release (`git rev-parse 'vA.B.C^{commit}'`). Then `git tag -a vX.Y.Z -m "keelbox vX.Y.Z" && git push --atomic origin main vX.Y.Z`, `gh release create vX.Y.Z --verify-tag --notes-file <section>` (add `--prerelease` for `-rc`), `gh workflow run release.yml -f tag=vX.Y.Z`, and check the assets in step 4. Push the commit and the tag together: release-please finds the release by its tag. If the tag is missing, it reads the commits back to `bootstrap-sha`. Without that it reads the whole history, where an old `Release-As: 0.1.1` footer sets the version.

For a candidate, stop after step 4. Leave it as a prerelease on keelbox/keelbox. Testers [verify the downloads by hand](reference/release.md#verifying-a-download-by-hand). Only stable releases continue through steps 5 to 7, which update the channel, Homebrew and the site.

After a candidate, release-please proposes the final version once a later `feat` or `fix` lands, and lists only the changes since the candidate. If none lands, make the final release by hand as above, and repeat the candidate's entries in its `CHANGELOG.md` section. Until then, release-please does not update or close a release PR left open from before the candidate, so close it.

Security notices: a fixed security problem goes in `get/security.json` with the fix, as `{"since": "vA.B.C", "fixed": "vX.Y.Z", "summary": "one line", "url": "https://keelbox.dev/security/..."}` (`since` optional; format in `docs/reference/release.md`). `scripts/channel-index.sh` puts the file in `stable.json`, so the notice reaches users with the next publish, normally the fixed release's; `TestPublishedNotices` fails on a notice clients would not show. Keep the notice while affected releases are in use. Publish the advisory page before the notice links to it.

Rebuild an existing tag (failed build, new signature): `gh workflow run release.yml -f tag=vX.Y.Z`, then repeat step 4. For a stable release, publish again.

Roll the stable channel back: `scripts/publish.sh <previous tag>`. The channel is authoritative, so `keelbox self-update` moves users back too.

## Triage

New issues arrive with `needs-triage` from the issue forms. For each: `gh issue list --label needs-triage`.

1. Security content in public: hide it (`gh issue edit` or close as spam), ask the reporter to use a private advisory (SECURITY.md), and open a draft advisory.
2. Duplicate: comment with the original, label `duplicate`, close.
3. Missing version, provider or output: ask once, label `needs-info`. Close after 14 days without a reply.
4. Reproduce bugs on a VM (`make e2e` or an LXD VM named `kb-*`, deleted after), never on a workstation. Note the result in a comment.
5. Label the area (`area: cli`, `area: modules`, `area: providers`, `area: release`) and, where it fits, `good first issue` or `help wanted`. Out of scope per `CONTEXT.md`: explain, label `wontfix`, close.
6. Remove `needs-triage`.

Pull requests: `pull-request.yml` checks the title and labels areas on pull requests from this repository; label fork and Dependabot pull requests by hand, and approve a first-time contributor's workflow runs so the title check can start. Review against CONTRIBUTING.md (tests, disclosure of AI assistance, one logical change, and for an agent-written PR a filled Review section from a separate agent, per AGENTS.md), then squash-merge. Dependabot PRs (`dependencies`): merge when CI is green; major action bumps need a look at the changelog.

Labels are defined in `scripts/labels.sh`; rerun it after changing them.

## Automation

- The `check` job in `ci.yml`, the first job in `pins.yml` and the build in `release.yml` install the mise version in main's manifest, checked against its checksum there, rather than the newest one. The last two use no cache, so mise downloads and checks every tool.
- `e2e.yml`, on demand (`gh workflow run e2e.yml`): runs `make e2e` in an LXD VM, with the vendors' current Claude Code and Codex.
- `pins.yml` runs daily and on demand with `gh workflow run pins.yml` on `main`. A read-only job runs the tool and `make check` on proposed changes. The publisher takes only the report and manifest from the artefact. It checks allowed scalar changes against its own checkout and validates the fields used in Markdown.
- Keep edits off `automation/pins`. The publisher maintains one pull request and closes it with a comment when no changes qualify or the latest proposal fails `make check`. Closing a proposal by hand suppresses the same pins and checksums while its marker remains in the pull request body, even if the manifest release number changes. Run `make pins` on the branch before merging because the publisher checks only the shape of the changes. Review the diff and check CI. Approve pending workflows or close and reopen the pull request if needed.
- One issue tracks failures (including a missing report), newer majors, fixes needing manual review and fixes waiting over seven days. Review newer majors by hand, including Node LTS. The tool follows stable mise releases across years. Docker's series remains a manual decision. For a local update run `make pins-write`, inspect the diff and rerun `make pins` and `make check`.
- Dependabot: Go modules and actions, weekly.

## Repository settings

Settings belong to the GitHub repository, so a new or recreated `keelbox/keelbox` has none of them. Set them in this order:

1. Before the first push, while the repository is empty:
   - the release key, from the maintainer's offline copy of the private key whose public half is `internal/release/keys/keelbox-release-1.pem`: `gh secret set KEELBOX_RELEASE_SIGNING_KEY --repo keelbox/keelbox < key.pem`. GitHub cannot export a secret, and `releasesign` refuses any other key, so without that copy the release build fails at its signing step. Keep the private key in two places off the build machine, for example a password manager and an encrypted drive, and check a copy without printing it: `openssl pkey -in COPY -pubout | diff - internal/release/keys/keelbox-release-1.pem`;
   - squash merge only, PR title and body as the commit, branches deleted on merge, "update branch" offered;
   - Actions must be pinned to a full SHA; workflow tokens default to read-only;
   - GitHub Actions may create pull requests, which release-please needs (security-sensitive, so a maintainer sets it by hand):

     ```sh
     gh api -X PUT repos/keelbox/keelbox/actions/permissions/workflow \
       -f default_workflow_permissions=read -F can_approve_pull_request_reviews=true
     ```

   - labels: `scripts/labels.sh`;
   - description, homepage and topics; Dependabot alerts and security updates.
2. Push `main` and the release tag together (`git push --atomic origin main vX.Y.Z`), so release-please finds the release at once and does not propose one for the whole history. Push no other tags or branches.
3. Once the repository is public (the organisation's plan offers these on public repositories only), rulesets, private vulnerability reporting and secret scanning. `SECURITY.md` and the issue chooser link to the advisory form, so do this at once:

```sh
gh api -X POST repos/keelbox/keelbox/rulesets --input .github/rulesets/main.json  # PR, checks, linear history, no force push or deletion
gh api -X POST repos/keelbox/keelbox/rulesets --input .github/rulesets/tags.json  # release tags immutable
gh api -X PUT repos/keelbox/keelbox/private-vulnerability-reporting
gh api -X PATCH repos/keelbox/keelbox \
  -f 'security_and_analysis[secret_scanning][status]=enabled' \
  -f 'security_and_analysis[secret_scanning_push_protection][status]=enabled'
```

Admins bypass both rulesets, so the maintainer can still push release commits and tags.

`scripts/publish.sh` needs `keelbox/releases` and `keelbox/homebrew-tap` to exist, public, each with a first commit on `main` (`gh repo create keelbox/releases --public --add-readme`). To start `stable.json` without the checksums of earlier releases, as after recreating the releases, run that one publish with `KEELBOX_FRESH_INDEX=1`.

## Workflows that do not run on every change

- The macOS smoke test in `ci.yml` (about 10 minutes) runs only when a change can affect the darwin binary or the installer.
- `e2e.yml` (up to about 3 hours, the suite one test at a time in an LXD VM) runs by hand: `gh workflow run e2e.yml`. It has no schedule.
