# 0115: A memory budget for local VMs

Date: 2026-12-27. Status: proposed. Extends ADRs 0112 and 0114.

## Context

Several boxes can each fit on a host but exceed its memory together. A stopped box keeps its disk. An idle agent may still be waiting for input.

## Decision

Keep a budget in the user's local registry. Count the RAM configured in Lima, including a VM with a pending start or a login job. Hold a file lock across the check and start, including a restart for resize. Refuse a start that would exceed the budget. Leave CPU scheduling to the host.

Setting a budget opts the user into starting a stopped VM on attach. Status checks leave it off. The budget does not cover other users, other hypervisors or process overhead.

Idle shutdown is a separate opt-in per VM. Only the pinned admin connection sets the interval, against an instance mark written at boot. The existing guest watch checks for activity. Gaps and reboots reset the interval. No service on the host chooses a VM to evict.

## Consequences

A stopped login VM reserves memory because macOS can start it outside keelbox. An unrecognised process may hold a box open. The idle check cannot prove work has finished. Disable it for unattended work. Shutdown releases the VM's allocation and ends its processes.
