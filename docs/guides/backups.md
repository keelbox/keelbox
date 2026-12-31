# Back up and restore

```sh
keelbox backup acme           # back up now
keelbox backup acme --list    # list snapshots
keelbox restore acme          # restore the latest snapshot into a new directory
```

Set `backup.repository` to enable daily encrypted restic backups to S3-compatible storage.

## Set it up

1. At your storage provider, make a bucket and a key that can list, read, write and delete its objects.
2. On your computer, save the key and a new password in two mode 600 files:

   ```sh
   umask 077
   cat > ~/.config/keelbox/backup-s3.credentials <<'EOF'
   [default]
   aws_access_key_id = <key id>
   aws_secret_access_key = <secret>
   EOF
   openssl rand -base64 32 > ~/.config/keelbox/backup.password
   ```

3. Add this to the box's config. The repository is `s3:https://HOST/BUCKET/PREFIX`.

   ```yaml
   backup:
     repository: s3:https://s3.eu-central-003.backblazeb2.com/acme-backups/acme
     credentials_file: ~/.config/keelbox/backup-s3.credentials
     password_file: ~/.config/keelbox/backup.password
   ```

4. Run `keelbox apply acme`, then `keelbox backup acme` to make the first snapshot.

Keep another copy of the password off the box. You need it to restore.

## What is backed up

By default, keelbox backs up the agent's home, including projects, settings and CLI sign-ins. Backups omit package stores, caches, CLI releases and Docker storage, including volumes. See [paths and exclusions](../reference/config.md#backup).

Each path stays on one file system. Files can change or disappear during the read. Unreadable files and skipped mount points make the run **partial**. `keelbox backup acme` exits 1, counts skips and names a few. A missing snapshot ID fails the run.

After a partial run, `keelbox backup acme --list` shows sample names and the last complete snapshot IDs recorded on this box. Keep these IDs elsewhere too. Fix read permissions. For another file system, list both paths in `backup.paths` and exclude the mount from its parent with `backup.exclude`. Setting this list replaces the defaults. Copy the [default exclusions](../reference/config.md#backup) you want to keep.

Run `keelbox apply acme`, then `keelbox backup acme`. Only complete runs advance the success time and prune the paths backed up. Repeated partial runs use more storage.

## Restore

```sh
keelbox restore acme                             # the latest, into ~/keelbox-restore/SNAPSHOT
keelbox restore 4f3a9c1e acme                    # a given snapshot
keelbox restore acme --target /home/agent/old    # into a new or empty directory
keelbox restore acme --overwrite                 # over the original path
```

The latest snapshot can be partial. Name a complete snapshot to use it. `--overwrite` replaces archived files and leaves others alone. On a new box, apply the same `box`, repository and password. Restore before its first backup or name the snapshot.

## Health

`keelbox status acme` and `keelbox doctor acme` report partial backups. Doctor warns until a backup succeeds. The first failed or partial run raises `backup-failed`. A complete run resets the alert. Doctor warns about failed retention and fails when the timer stops, credentials fail ownership or mode checks, or the last success exceeds `backup.stale_after` (default 48 hours).

## A snapshot restic cannot read

A damaged snapshot from any box stops retention, listing and restoring the latest. Backups and named restores still work. The error identifies the file to remove.

```sh
keelbox backup acme --remove-unreadable 1d204771
```

This runs restic's `repair snapshots --forget` for that file. It refuses readable files and access errors. Repeat for each damaged file.

## Who can read a backup

The bucket holds only encrypted data. Anyone with the bucket's key but not the password can delete snapshots but not read them.

Root on the box holds both the key and the password, so root can read and delete backups. The agent cannot read either file. The agent's home is read as the agent, so a backup holds only files the agent could read.
