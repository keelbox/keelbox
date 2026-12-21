# 0108: An existing repository found by exit code, and a snapshot restic cannot read removed by name

Date: 2026-12-21. Status: accepted. Amends [ADR 0020](0020-backups.md) (backups with restic) where it finds an existing repository, and records how keelbox handles a snapshot file restic cannot load, for restic 0.20.0.

## Context
Two problems, both read in restic's source at v0.19.1 and v0.20.0 and reproduced against MinIO.

**An existing repository on S3.** ADR 0020 has a run that has not yet seen the repository try `restic init`, and treat the error as success when it says "config file already exists". Only restic's local, sftp and rest backends return that string, from their `Create`. On S3, `Create` succeeds on an existing bucket, and `repository.Init` then fails with `create key in repository at ... failed: repository master key and config already initialized`. So a box without `/var/lib/keelbox/backup/status.json` (a new box that will restore, or a lost status file) failed every backup. Probing first with `restic cat config` is not a way round: it exits 10 when the bucket exists without a repository, but on a missing bucket restic's backend retries `Stat` for 15 minutes, as ADR 0020 says (`retry.New(be, 15*time.Minute, ...)`, with `backend-error-redesign` on by default; MinIO answers `NoSuchBucket`, which restic does not treat as permanent).

**A snapshot file restic cannot load.** restic 0.20.0 replaced `FindFilteredSnapshots` with `SnapshotFilter.FindAll` in `snapshots`, `forget` and other commands (restic PR #21912; not in its changelog). 0.19.1 printed `Ignoring "ID": failed to load snapshot ...` and went on; 0.20.0 returns the error and exits 1. `FindAll` loads every snapshot before the host and tag filter, so one broken file of any box in the repository stops them all. Reproduced with a snapshot file overwritten in MinIO, on both versions:

| Command | 0.19.1 | 0.20.0 |
|---|---|---|
| `snapshots --host BOX --tag keelbox` | skips it, exit 0 | exit 1 |
| `snapshots ID` (another, readable) | exit 0 | exit 0 |
| `snapshots --host BOX ID` | warns that filters are ignored, exit 0 | exit 1, "explicit snapshot ids are given" |
| `forget --prune` | forget skips it, prune fails: exit 1 | exit 1 |
| `backup` (keelbox's, finding a parent) | exit 1 | exit 1 |
| `forget ID` of the broken file | skips it | exit 1 |
| `repair snapshots --forget ID` | skips it | deletes the file |

So with an unreadable snapshot keelbox's backups, retention, `backup --list` and every `restore` failed, on 0.19.1 as on 0.20.0, and no message said what to do. The backup failed too, because restic looks for a parent snapshot, which loads them all, even for `--stdin-from-command`.

restic 0.20.0's own fix is `restic repair snapshots --forget ID` (restic PR #21907): given the ID of a file it cannot load, it deletes it; given a readable snapshot, it rewrites only damaged trees, and changes nothing in a healthy one; given no ID, it stops and names the command. `restic forget ID` cannot remove the file, since it loads it first. Deleting the object at the provider works, but needs the bucket's own tools and the snapshot's full path.

## Decision
- **Finding an existing repository.** A run that has not seen the repository runs `restic init`, as before, which creates a missing bucket. If init fails, `restic cat config --no-lock`, bounded to 90 seconds, decides: exit 0 is an existing repository, so the run goes on; exit 12 is an existing repository the password file does not open, and the error says to put its password in `backup.password_file` and run `keelbox apply BOX`; anything else returns init's error. No message text is matched.
- **Backups without a parent.** `keelbox backup` passes `--force`. The source is a tar stream whose modification time is the backup's, so restic reads it whole with or without a parent and deduplicates by chunk either way; without a parent, restic loads no other snapshot, and backups go on landing while one is unreadable.
- **Retention apart from the backup.** A run that saved a snapshot of every path advances `last_success`, even when `forget --prune` then fails. The failure goes in `retention_error` and the last good retention run in `last_retention`, in `status.json`. `keelbox backup` still exits 1 and says the snapshots are saved. Doctor's `last-backup` stays on the age of the last saved snapshot, and a separate `retention` finding warns while the policy fails: old snapshots stay and the bucket grows, but nothing is lost. `keelbox status` says "retention policy failed".
- **A named restore loads one snapshot.** `keelbox restore ID` lists the snapshot files (`restic list snapshots`, which reads none), resolves the prefix itself, then loads only that one (`restic snapshots --json FULLID`, with no filter, since 0.20.0 refuses filters with an ID). It must carry this box's host name and the `keelbox` tag. Listing and restoring the latest still need every snapshot.
- **The fix is a keelbox command.** When restic's error says `failed to load snapshot ID`, keelbox's error ends with `keelbox backup BOX --remove-unreadable ID`. That command resolves the ID among the snapshot files, refuses a snapshot restic can load (the retention policy decides how long those stay), runs `restic repair snapshots --forget FULLID` as root with keelbox's environment, and checks the file is gone. It is a flag on `backup`, which already holds the repository's environment and runs as root over the usual SSH path, rather than a documented root command, which would need the repository, password and credential file paths typed by hand.

## Consequences
- A box restoring from an existing repository, or one whose status file was lost, backs up again on its first run. Such a run costs one failed `init` and one `cat config`. Where init fails for another reason (a wrong key, a mistyped endpoint, a bucket the key cannot create), `cat config` would retry for 15 minutes, so it runs with `--no-lock` under a 90-second deadline, after which init's error stands: such a run fails about 90 seconds later than it would without the probe.
- Snapshots carry no parent, so restic's `backup` summary counts every run's archive as a new file. The data added, which keelbox reports, is unchanged.
- An unreadable snapshot no longer stops backups. Retention, `--list` and restoring the latest stop until it is removed, and each says how. The snapshot file may be another box's, where boxes share a repository: no box can read it, and the command says which file it removed.
- restic caches snapshot files it has loaded (`/var/cache/keelbox/restic`), so a file damaged in the bucket after this box read it is read from the cache, and this box does not notice; a new box, or one whose cache was cleared, does. The e2e check therefore makes the other box's snapshot without the cache.
- keelbox finds the snapshot's ID in restic's message. If restic changes that wording, the error is restic's own, without the fix; the unit test holds the three forms restic 0.20.0 prints.
- `--remove-unreadable` relies on restic 0.20.0's `repair snapshots --forget`; with an older restic the file stays, and keelbox says restic left it.
- Covered by the sim tests (an S3 repository without a status file, a wrong password, `cat config` running out its deadline, an unreadable snapshot through backup, doctor, list, restore and removal), a unit test of restic's messages, and the backup e2e checks, which delete `status.json` and back up again, then overwrite another box's snapshot file in MinIO and check each command and the fix.
