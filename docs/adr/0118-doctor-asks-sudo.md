# 0118: Doctor asks sudo what the agent may run

Date: 2026-12-28. Status: accepted. Extends ADRs 0042 and 0074.

## Context

An agent with no keelbox sudoers file can still have a grant elsewhere. On Ubuntu 26.04, sudo-rs can skip a rule with a command digest while sudo.ws honours it. With a separate `/etc/sudoers-rs`, sudo-rs can refuse the agent without a diagnostic while sudo.ws reads a grant in `/etc/sudoers`.

## Decision

In `auto` and `manual`, ask each installed sudo as root with `-n -l -U` and the configured agent name, in the C locale. Check `/usr/bin/sudo`, `/usr/bin/sudo.ws`, `/usr/bin/sudo-rs` and `/usr/lib/cargo/bin/sudo` once per distinct file. Never run a listed command.

Any listed rule fails doctor, even if the command syntax is unfamiliar. Doctor also fails if it finds no sudo, a program fails to run or an answer is unreadable. Require a complete denial for this account from every program. A diagnostic alongside those denials gives a warning, except for the host name lookup message. Report a skipped line only with a sudoers location. Keep arguments and diagnostic text out of notifications.

A pending step can set `Status.Failure` to make doctor fail on drift that apply can correct. Use it for membership of the `sudo` group, even if the group currently grants nothing.

keelbox owns `/etc/sudoers.d/91-keelbox-agent` by name. Apply removes it in both modes, even without a marker, and removes the agent from `sudo`. Leave other grants to the owner. The search for likely files and groups only supplies a fix.

## Consequences

Apply repeats the access check and prints failures and warnings without changing its exit code. A failed start or timeout must recur before scheduled doctor alerts. A listed rule or an unrecognised answer warrants an immediate alert. A new sudo implementation, path or output format needs a corresponding check and fixture.

## Running processes

Removing a supplementary group changes the account, but running processes keep their group IDs. Even when every sudo doctor checked refuses the account with `-l -U`, classic sudo can honour a group held by an older process. This applies to `sudo` on Ubuntu 24.04 and `sudo.ws` on 26.04. In the same test sudo-rs refused the process.

In `auto` and `manual`, compare `ps` supplementary group IDs for the agent's processes with `id -G` for the account. Fail `agent-sudo` on a retained `sudo` group, `docker` where keelbox manages Docker, or a named group in a sudoers user list. This extends the use of the file search above. It identifies groups to check, without deciding which commands sudo allows. Ignore unrelated IDs because rootless containers can share the agent's UID with different group mappings.

Warn if the process check is incomplete. Apply reports the same findings as warnings. Name retained groups and recommend `keelbox reboot BOX` to end the old processes. Offer group removal only for supplementary memberships. For a primary group, suggest editing the rule.
