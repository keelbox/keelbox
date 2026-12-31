# 0135. Keep the logbook within 1 MiB

Date 2026-12-30. Status accepted. Amends [0031](0031-logbook-kinds.md).

Unattended actions can fill a disk over time. Keeping only the most recent actions could lose the last release or hide a failed apply. Older binaries also expect one chronological file when rolling back.

Writers lock `/run/keelbox-logbook.lock` while reading the release and appending. The lock has its own file because rotation replaces the logbook's inode. Ordinary writes still use `O_APPEND`.

When an append would exceed 1 MiB, atomically replace the file with up to 512 KiB of recent whole records, reserving space for the latest apply attempt and the last successful or partial apply. Preserve unknown fields and record order. If those two records and the new entry alone exceed the limit, report the error and leave the old file intact.

Every account can still read the file. Rotation discards older history without saving a second copy.
