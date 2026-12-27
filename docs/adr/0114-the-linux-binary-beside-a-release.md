# 0114: A release takes only its own Linux binary from beside it

Date: 2026-12-26. Status: accepted. Changes step 3 of ADR 0006; the rest of it stands.

## Context
keelbox uploads `keelbox-linux-<arch>` from beside itself before it looks in the cache or downloads (ADR 0006). That step was for a local `make build`, and looks at the file's name only.

A release candidate on a Mac needs that file: the stable channel does not list candidates, so there is nothing keelbox may download. When the final release then replaces the Mac's binary, the candidate's Linux binary stays beside it and goes to every box. Trying v0.6.0-rc.1 with an older file beside it showed this: `plan` proposed to install the older keelbox, with no warning. The downgrade guard stops only an older release manifest, not an older keelbox with the same one.

Options:
- Compare the version. A Linux binary does not run on a Mac to say it.
- Refuse a file of another build. The user would have to delete it before a release that can fetch its own works.
- Pass over a file of another build and go on to the cache and the download.
- Let keelbox download a candidate without the index. That drops one of the two checks of ADR 0016.

## Decision
- **A release takes the file beside it only if both were built from the same commit**, with no local changes. Go writes the commit into the binary, and keelbox reads it from the file. Otherwise it goes on to the cache and the verified download, as if the file were not there.
- **A development build takes the file as before.** It has no release to fall back on.
- **When the channel does not list the version**, the error names the file, the page to download it from, how to check it and where to save it.
- `--binary` takes any file, as before.

## Consequences
- A file left by a candidate does no harm after the next release, and can be deleted.
- This is not a check of who built the file. Whoever can write beside keelbox can replace keelbox.
- A release with a Linux binary of one's own beside it no longer uploads that; pass `--binary`.
