# 0136. Give notice before the first automatic update check

Date 2026-12-30. Status accepted. Amends [0089](0089-update-check.md).

A notice after the first request comes too late to opt out. The installer mentions the check. The first eligible command prints the notice and records that it did so. Only a later command can start the automatic request. A previous check time in an older cache counts as notice.

If the cache cannot be written, a first-time user sees the notice again and no automatic check starts. Explicit updates and downloads still need the release index.
