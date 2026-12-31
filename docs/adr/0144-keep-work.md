# 0144: Report incomplete project scans and partial backups

Date: 2026-12-30. Status: accepted. Amends [ADR 0064](0064-work-on-the-box.md) and [ADR 0020](0020-backups.md).

## Context

In 0.7.0 a failed `cd` or directory listing could report zero projects. An unattended destroy could then delete the only copy. GNU tar could also skip unreadable files and still give restic a valid stream. Doctor reported a fresh backup and retention could delete a complete one.

## Project scans

The probe still runs as the agent under the same time and entry limits. Python's `lstat` distinguishes a missing directory from an access error. Only a missing directory or a completed `scandir` produces a total. An unsuccessful probe omits `projects`, which older readers already treat as unknown. A new reader requires `projects.checked` because older answers cannot distinguish an empty directory from a failed read. Other status sections keep their existing schema.

Count hidden entries and loose files for status and destroy. Omit them from doctor’s project warning. A non-repository parent already covers nested projects. Git reports ignored paths and stashes in the same status call. Skip ignored directories that a package manager or build writes again, by name (`node_modules`, `.venv`, `dist` and similar), because nearly every project has one. Any other ignored path counts: it may be the only copy of a `.env` file. Doctor does not warn about ignored paths alone, since that warning would never clear. Status lists them and destroy stops for them. Flag a linked worktree only if the scan did not check it separately and Git has not marked it prunable. Above 50 entries doctor reports the limit as information. Destroy still requires a decision. Include ignored paths and stashes in the uncommitted count so older readers stop too. A local remote or stale remote-tracking ref can still look pushed. The check skips symlinks, the rest of the home, Docker volumes and databases.

Cloud and VM destroy use the same check. Unknown results require an explicit answer or `--discard-work`. A parked disk already requires that choice. Park and resize preserve the disk or confirm its snapshot before replacement. Forget removes local records. None needs a new deletion prompt.

## Backups

Keep the archive even when the account running tar cannot read everything. GNU tar reports filesystem boundaries only in verbose mode. Send its listing to `/dev/null`, keep diagnostics and quote names on one line. Suppress ordinary live changes, including files removed during the read, sockets and deliberate cache exclusions. Count the remaining tar diagnostics that restic 0.20 forwards on stderr, including unreadable files and skipped mounts. A skipped directory counts once. This depends on the pinned restic output and GNU tar's C locale diagnostics.

The root-only status keeps a bounded sample for `backup` and `backup --list`. Doctor, public status and alerts use counts. Require a snapshot ID for every source. A partial run exits 1, preserves the last complete time and IDs, and skips retention. A complete run still counts if retention subsequently fails. The existing `backup-failed` event was defined but unused. Queue it once per sequence of failed or partial attempts. A complete run resets it.

Serialise scheduled and manual backups on the box through retention. Limit forget to path groups with a complete replacement in this run. Otherwise a later config change could leave a removed path with a partial snapshot as its newest. Repeated partial runs grow storage. Restore still defaults to the latest snapshot, which may be partial. The skipped paths and last complete IDs are local records, so keep the IDs off the box for recovery elsewhere.

## Checks

Unit tests exercise real Git and GNU tar, mixed status versions, fake cloud deletion, partial runs, alerts and missing IDs. The LXD tests `TestProjectScan` and `TestPartialBackup` run independently. The existing `TestBox` compares restored files and ownership and checks an overwrite restore. No scheduled restore runs on a user's box.
