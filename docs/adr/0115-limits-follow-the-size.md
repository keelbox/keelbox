# 0115: The agent's limits follow the size of the box

Date: 2026-12-27. Status: accepted. Widens ADR 0030 and amends ADRs 0048, 0052, 0082 and 0083.

## Context
systemd resolves `MemoryMax=90%` when it loads the slice. After a live shrink from 4 GB to 2 GB the ceiling stayed at 3458 MB until a reload set it to 1614 MB. The drop-in was unchanged.

## Decision
- For each property the last `[Slice]` assignment in systemd's `DropInPaths` wins. Apply leaves other files alone. Doctor names the winning file if it overrides a keelbox setting. It checks `MemoryHigh` on `app.slice`. The account mark belongs to the owner. A stale file is drift. Unexplained live drift is a failure.
- Apply reloads systemd after a write or for live drift. It skips missing controls. A failed write or reload stops apply. If a limit still differs after a successful reload, apply warns and counts the change. The watch run updates the primer and records the size without retrying the reload.
- In containers use the smaller of `MemTotal` and the cgroup root's `memory.max` throughout. Write `MemoryMax` in bytes because systemd can use host RAM for percentages. Keep percentages elsewhere.
- Where root refuses the cgroup tree (ADR 0091), read the slice from the system manager. An active slice with `MemoryCurrent=[not set]` lacks memory control. Only the courtesy check may read `memory.stat` as the agent. If neither source answers, reload on a confirmed resize and omit the live figure.
- After apply, record RAM and CPU count outside the steps. Without a record the first watch run sets a baseline. Any CPU change counts. A RAM change must reach both 5% and 64 MiB. Use the same rule to match consecutive readings. Allow half that margin for a live percentage while RAM is moving, the full margin within the recorded size, and page rounding for bytes.
- ADR 0030 allows reporting and unit restarts. After two matching readings the watch run may also repeat just the agent slice, work-slice marks and root-owned primer file steps, including systemd reloads. The locks and config stay unchanged.
- The watch run subtracts reclaimable file cache from `memory.current`, counting shmem as used. It waits for 10% free only when keelbox controls `MemoryMax` and the live ceiling exceeds the target by more than the allowed margin. Doctor warns for limits awaiting the resize but fails if the watch heartbeat is stale. Doctor and the `box-resized` event flag a fixed ceiling at or above RAM.
- The logbook records the delay, first failure and completion once each. Later failures go to the journal. The watch run queues one event per change, even if delayed. A queue error does not repeat the change.

## Consequences
Waiting is a courtesy. Allocations can race the check. Apply can lower the ceiling and stop work. A reload, including a package upgrade, can do the same for a percentage. In containers the byte limit can stay stale across a reboot until keelbox updates it.
