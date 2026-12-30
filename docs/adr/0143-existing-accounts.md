# 0143. Review existing accounts and stop on privileged agent access

Date 2026-12-30. Status accepted.

## Context

On a machine in use, an account named `admin` can already admit other people. Adding passwordless sudo gives each of them root. An existing agent account can also have local sudo rules, privileged groups or access to the system Docker socket. In 0.7.0 a warning after installing agents left the run marked successful.

## Decision

Extend the review in ADR 0038. Before changes, ask separately for each unfamiliar account. Show SSH fingerprints and comments, the effect of granting sudo and the agent's groups and access. When copying the login's keys, identify the login and each fingerprint. Offer another name and repeat the review for that name. Neither general acceptance nor `--adopt` answers an account question.

A config can set `reuse_existing` for each role. Bind that answer to the box, role, account name, UID, GID, home and contents of both default authorised key files, including key options. Read them as the account. Withhold the answer on an unreadable file or unknown key line. A marker in a user's home proves nothing about who put the keys there.

Record the name and UID under `/etc/keelbox` as root on creation or acceptance, before adding grants or keys. Recognise the bootstrap admin from cloud or VM provisioning. For upgrades without records, use the same role and box in root's applied config. If an interrupted 0.7.0 setup left neither record nor config, accept an exact root-owned keelbox sudoers rule for the account or the SSH drop-in naming the agent.

Before package operations, local setup checks the SSH service, socket and listening processes. With none active, it writes the key-only drop-in even if the server is unpacked, half-configured or configured but idle. Package repair can then start SSH. An existing listener keeps its login policy until an outside admin login. The initial drop-in has a distinct comment that identifies it on retries. It can predate account creation and proves no approval. Without evidence, repeat the account questions on resume. Recheck before applying, including after a detached run starts.

Local plan and apply preserve the shell's `SSH_CONNECTION` through sudo for UFW admission. This value never proves an outside admin login or a tailnet connection. Only the remote script supplies that evidence. If sudo already dropped the value, check the process ancestry for a root SSH monitor. An SSH session without a known client or an incomplete check requires review before enabling UFW or tightening the incoming default. A console has no client to check. The review of lost access still applies (ADR 0140).

An agent with `permissions: full` may run apply. Otherwise direct that account to the named admin before removing privileges. If `AllowUsers` omits an agent with configured keys, warn and let the owner decide whether to enable that login. The admin still needs access.

Extend ADR 0118. In `auto` and `manual`, check sudo policy, privileged groups held by the account or its processes and write access to the system Docker socket, even when Docker setup is off. Exclude processes in system container cgroups that share a numeric UID with the agent. Keep checking processes under delegated user slices. Check before agent keys and linger, again before agent installers and Remote Control, and at the end. Failures stop apply, enter the logbook and give a non-zero exit. Doctor reports the same failures. Remove keelbox's own sudo rule when leaving `full`. Changing local rules in keelbox's drop-ins or removing local group membership requires `--adopt`.

## Consequences

Ordinary retries and upgrades need no new answer. Older config copies have no UID. Even with a record, a replacement with the same name and UID is indistinguishable. Other SSH key sources, arbitrary local privilege mechanisms and grants made after the checks need separate review. A failed apply can leave earlier changes in place. Correct the named grant, clear retained groups and rerun apply.

## Local firewall review in 0.7.1

This narrows the ancestry rule above. A recorded parent of zero ends the chain at a console. A missing process leaves the client unknown. The ancestry check cannot see through tmux, screen or mosh.

Check a local shell before tightening UFW or removing a managed rule. An unknown client stops setup only if the resulting rules restrict a network, public SSH closes or IPv6 clients lose access. Neither the review nor `--adopt` accepts that, because one answer locked a tester out. When tightening UFW on a box with a global IPv6 address and IPv6 disabled in UFW, report that loss even at the console. UFW still admits loopback.

Stop immediately if the proposed rules would refuse the client. Otherwise show SSH changes alongside other changes needing consent on the first local apply. On later applies, point to the impact report before offering `--adopt`.

## Local terminals and address families in 0.7.1

With a tmux server, screen, mosh-server or an editor's Node.js process as an ancestor, treat the client as unknown, even with `SSH_CONNECTION` set. The terminal can outlive the SSH login, so that address may be an old one. Ask for a fresh SSH shell outside the terminal or editor, without sudo. At a console, leave tmux first. Open SSH still needs no answer.

When tightening UFW locally, ignore local virtual interfaces when looking for global IPv6. With global IPv6, check the saved IPv4 and IPv6 rules separately for each SSH port. `ufw show added` can print the same line for one family or both. Restore a missing half of keelbox's open rule only if neither family has an owner policy. Otherwise report the loss and tell the owner how to re-add their rule.
