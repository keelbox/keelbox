# 0115: The agent's limits follow the size of the box

Date: 2026-12-27. Status: accepted. Widens ADR 0030 and amends ADRs 0048, 0052, 0082 and 0083.

## Context
systemd resolves `MemoryMax=90%` when it loads the slice. After a live shrink from 4 GB to 2 GB the ceiling stayed at 3458 MB until a reload set it to 1614 MB. The drop-in was unchanged.

## Decision
- Apply checks the running slice's CPU, memory and swap limits and reloads systemd for drift. It skips missing controls and properties set later in `DropInPaths`. Doctor fails for a missing memory ceiling and warns about overrides, naming the file.
- Apply records RAM and CPU count. Without a record the first watch run sets a baseline. Any CPU change counts. The record, byte limits, primer and live percentage comparison ignore RAM changes below either 5% or 64 MiB. Allow for page rounding.
- ADR 0030 allows reporting and unit restarts. After two matching readings the watch run may also repeat just the agent slice, work-slice marks and root-owned primer file steps, including systemd reloads. The locks and config stay unchanged.
- The watch run subtracts reclaimable file cache from `memory.current`, counting shmem as used. It delays a lower ceiling until a tenth would remain free. Doctor warns for limits awaiting the resize but fails if the watch heartbeat is stale. Doctor and the `box-resized` event flag a fixed ceiling at or above RAM.
- The logbook records the delay, first failure and completion once each. Later failures go to the journal. The watch run queues one event per change, even if delayed. A queue error does not repeat the change.

## Consequences
Waiting is a courtesy. Allocations can race the check. Apply or another reload, including a package upgrade, can lower the ceiling and stop work. Writing it in bytes would leave it stale across a reboot without keelbox.
