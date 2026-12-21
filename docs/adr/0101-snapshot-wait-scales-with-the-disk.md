# 0101: The wait for a snapshot scales with the disk, and Lightsail's unfinished snapshots stay

Date: 2026-12-21. Status: accepted. Amends ADR 0071 (resize, park and resume).

## Context
Park waits until the cloud reports the snapshot complete, or starts the server again (ADR 0071). The wait had a fixed bound per cloud, whatever the disk: 45 minutes on AWS (Lightsail), 2 hours on DigitalOcean, 60 minutes on Google Cloud, none for Hetzner's snapshot action.

A Lightsail snapshot of a 320 GB disk was still pending after 45 minutes. Park started the instance again, but Lightsail refuses to delete a pending snapshot, so it stayed and was billed once complete. The card had said parking takes 2 minutes.

Only Hetzner reports how far a server snapshot has got. DigitalOcean says one takes up to a minute per GB.

## Decision
- The wait is half an hour plus a minute per GB of the disk's size, at most 12 hours, and never less than each cloud's old bound. On Hetzner it covers the action too. `provider.SnapshotWait` holds the formula.
- The park card, the AWS resize card and the snapshot step give the disk's size and the wait. Ctrl-C ends the wait of a park, or of a resize on AWS, and starts the server again.
- A Lightsail snapshot still pending when the wait ends is left at once and named with the command that deletes it. One found complete by the last read is kept; one whose state cannot be read then is left, not deleted, as it may be complete. One found without keelbox's tags for the box, or of another instance, is left too. The next park replaces a park's; resize says to try again once it is complete.
- On Lightsail, park and resize first list the box's pending snapshots and change nothing while there is one: it may be another computer's park.
- Destroy does the same: while one is pending it changes nothing, exit 1, and names it with the command that prints its state. Once it is complete, destroy deletes the box and every snapshot of it. One that starts between that check and the sweep is named in a warning with its delete command.
- Elsewhere the unfinished snapshot is deleted. Hetzner answers `locked` while an action runs on a resource; keelbox makes a locked power-on or image delete again for up to 10 minutes.

## Rejected
- **Following progress, unbounded.** Three clouds report none.
- **Keeping the server off on Lightsail until the snapshot completes.** The bound gives the owner the box back when a snapshot hangs.
- **Untagging a pending snapshot.** It would hide it from every path that deletes it later.
- **Destroying beside a pending snapshot and finishing later.** It spread state through every command; destroy, as park and resize, changes nothing while one is pending.
- **A bound from the space used.** It needs SSH before the shutdown, so a box that no longer answers could not be parked.

## Consequences
- A park of a large, full disk can keep the server off for hours. The card says how long.
- On Lightsail an abandoned snapshot is billed from when it completes until a park, a destroy or the owner deletes it.
- A wait of hours can outlast a network blip or an `aws login` or SSO session. On every cloud a failed read during the wait is tried again; ten in a row end it (`provider.Reads`). On Hetzner and DigitalOcean this covers every action wait, not only a snapshot's, and a read the API refuses itself (a 4xx such as 401, 403 or 404, not 429) ends the wait at once. If a Lightsail instance then cannot start because the AWS CLI is signed out, park and resize print the sign-in commands and `keelbox resume`.
- Checked live on 21 December 2026, deleting a snapshot while it was being made, on the smallest server of each cloud:
  - Hetzner (40 GB): while `create_image` ran, `poweron` (201) and deleting the image (204) were both accepted. The action then succeeded and no image was left. No `locked` answer was seen; the retry covers one.
  - DigitalOcean (10 GB): `doctl compute image delete` was accepted while the snapshot action was in progress. The action then completed and no snapshot was left.
  - Google Cloud (10 GB): `gcloud compute snapshots delete` on a snapshot in `CREATING` was accepted and waited; the create operation ended `OPERATION_CANCELED_BY_USER` and no snapshot was left.
- A Lightsail snapshot stuck pending blocks park, resize and destroy of the box. Check its state with the command they print; if it stays pending, ask AWS support, or delete it in the Lightsail console once Lightsail allows.
- After a park, every complete parked snapshot of the box older than the new one is deleted, so repeated parks that stopped waiting leave nothing billed unnoticed.
- Not checked live: whether Lightsail returns a pending snapshot's tags in `get-instance-snapshots`. If not, the check before park, resize and destroy misses it; park's own message still names it.
- Not checked live: Lightsail's wording when it refuses to delete a pending snapshot. keelbox matches `OperationFailureException` with "pending state" in the message, and also takes a failed delete of a snapshot that then reads as pending as that refusal.
- The rates rest on one measurement, the 320 GB disk; the end-to-end test parks small disks only.
