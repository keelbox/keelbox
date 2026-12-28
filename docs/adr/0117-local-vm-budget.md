# 0117: A memory budget for local VMs

Date: 2026-12-27. Status: accepted. Extends ADRs 0112 and 0116.

## Context

Several boxes can each fit on a host but exceed its memory together. A stopped box keeps its disk. An idle agent may still be waiting for input.

## Decision

Keep a budget in the user's local registry. Count the RAM configured in Lima, including a VM with a pending start or a login job. Download and wait for the network before locking. Hold an exclusive lock across the budget check and start, including a restart for resize. Without a budget, take it shared so starts can overlap while a new budget waits for them. Refuse a start that would exceed the budget. Leave CPU scheduling to the host.

Setting a budget opts the user into starting a stopped VM on attach. During shutdown, wait up to five minutes for Lima to report the VM stopped. Status checks and SSH leave it off. The budget does not cover other users, other hypervisors or process overhead.

Idle shutdown is a separate opt-in per VM. Only the pinned admin connection sets the interval, against an instance mark written at boot. The guest watch checks open sessions and logind’s journal, user processes, tmux, agents, containers, backups, package services and dpkg locks. It checks again before requesting poweroff and records the request in the logbook. Activity, failed checks, gaps and reboots reset the interval. No service on the host chooses a VM to evict.

## Consequences

A stopped login VM reserves memory because macOS can start it outside keelbox. An unrecognised process may hold a box open. The idle check cannot prove work has finished. Disable it for unattended work. Shutdown ends the VM's processes and releases its reservation unless it starts at login.

## Clarification, 2026-12-28

A login start or a reboot can interrupt SSH just like an idle shutdown. Unless keelbox requested shutdown, wait up to five minutes for SSH to return or for Lima to confirm shutdown. After that, accept a listening port without a greeting, and let ssh's own timeout decide. Without a budget, attach can wait for a reboot but leaves a stopped VM off. Listing the pool takes no lock and can show a pending start.

The idle check looks at real and effective user IDs and both accounts' systemd slices, including jobs that switched to root. A detached pane shell is quiet only without children. Known session and rootless Docker helpers can remain. A failed conversation search resets the idle interval. Update reboots still use any evidence the search returned and ignore search errors, so an unreadable directory cannot block patching indefinitely.
