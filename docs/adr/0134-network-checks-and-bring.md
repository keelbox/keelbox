# 0134. Recover from incomplete DNS checks and interrupted project copies

Date 2026-12-30. Status accepted. Amends [0124](0124-internet-only-recovery.md), [0031](0031-logbook-kinds.md) and [0122](0122-first-run-projects.md).

## Network changes

On Ubuntu 24.04 and 26.04 a forwarder in system Docker took ten seconds to report a lost upstream. Two six-second attempts never saw the result. Give each lookup 15 seconds and retry an incomplete check once. Without a qualifying account or a completed first check, stop before loading the table. If the second check cannot finish, restore the earlier rules and fail. The same recovery applies when a working lookup starts failing. Two completed lookups returning exit 2 still mean DNS already failed. Keep the rules and warn.

A cached mirror answer let doctor pass immediately after a failure. Doctor now asks the box's resolver for a fresh random label under `archive.ubuntu.com.` before requiring `archive.ubuntu.com.` itself to resolve. Both names are absolute. This uses the same system account and Ubuntu domain as the first check above. It sends no box identifier, flushes no cache and makes no connection to the answer.

`getent` exits 2 for both a negative answer and a resolver timeout. Give the fresh name eight seconds, enough for a retry after five seconds but short of the ten seconds measured with a silent forwarder. Accept a positive answer or a quick exit 2 for this part only. Retry an incomplete check once with a new label. Give the mirror two attempts of up to 15 seconds each. A quick refusal, a shorter resolver timeout or a locally generated reply combined with a cached mirror can hide an outage. A slow working resolver can trigger a warning. This timing test never decides which rules to load.

Warn about private upstreams before loading the rules. If keelbox restores the previous rules, end the error with the exception command for a single detected DNS upstream. With no clear candidate, give `keelbox network BOX --open`. Repeating apply would retry the same change.

Before rollback writes the SSH key record or stages a replacement config, check the applied YAML for `host.firewall.outbound` and `host.firewall.outbound_allow`. A previous binary without the `network` command predates both keys. Stop and list the edits needed on the owner's computer. Opening removes the mode key and keeps exceptions. Removing the last exception removes the list key. Old decoders reject even explicit defaults.

Record a network edit as a `network` action against the last converged release. Keep diagnostics and exception reasons out of the public record. A successful edit says nothing about unrelated steps left unfinished by a failed apply. Doctor continues to report that apply.

## Project copies

Packing and reading the working tree finish locally before review and before the receiver starts. Print one line on a terminal during preparation, except with JSON. Allow 75 seconds per wait for input, including a slow read of the frozen file. There is no overall transfer deadline. Interrupt a blocked read on the first SIGTERM too, including the copy into Git. The receiver unwinds through its usual attempt removal and lock release. SSH settings stay unchanged.

Install the exit trap before the first staging command so a full staging disk releases the temporary upload too. A failed upload needs a separate cleanup over SSH. Check space at the failing path because `/tmp` and `/var/lib/keelbox/stage` can be on different filesystems.
