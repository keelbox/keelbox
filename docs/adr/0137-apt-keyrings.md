# 0137. Check every primary in an apt keyring

Date 2026-12-30. Status accepted. Amends [0004](0004-release-manifest.md) and [0014](0014-login-and-sessions.md).

[GitHub CLI publishes two primary keys](https://github.com/cli/cli/blob/trunk/docs/install_linux.md) during a change of signing key. Checking only the first allows an unrelated key to follow it. Pinning the first also breaks a fresh installation when that key is removed.

For both existing and downloaded keyrings, require the manifest's current primary and reject any unlisted primary in any position. Subkey fingerprints do not count as primary keys. The GitHub CLI entry alone can name a previous primary. The same manifest accepts the current key with or without that previous key.
