# 0131. Git settings and the bring review

Date: 2026-12-30. Status: accepted. Corrects ADR 0122.

Git can define a filter in one configuration file and point to its attributes in another. Missing either can send plaintext. The sender reads configuration, attributes and ignore rules with the same system, global, repository and environment settings. It disables hooks and filesystem monitors and never runs a filter. Packing and receiving still use isolated Git settings.

With `core.filemode=false`, use the index executable bit for tracked regular files, both when identifying possible edits and when copying. Keep file type changes and the modes of untracked files.

Without an index version to send, hold back each file with a configured clean or process filter. Name it and warn that an exact `--include` can send plaintext. Git LFS objects remain excluded. List every sensitive name the review finds, including names found only in older commits. A count alone gives no way to recognise a credential before confirming.

After a copy, suggest the first recognised agent in configuration order. If there is none, show how to enter the project directory.
