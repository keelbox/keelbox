# 0129. Check skill files before offering a copy

Date 2026-12-30. Status accepted. Uses the checks in [0128](0128-review-personal-settings.md).

## Context

A skill directory can contain sign-in files, shell environment files and credentials in ordinary JSON. The previous name list missed common variants. Reading a description before checking the file could also print a credential.

## Decision

Check each relative name, file type and body before building the archive or displaying a description. Check decoded JSON keys and values as well as lines of text. Explain omissions in the listing and before copying. Exclude a whole skill if its `SKILL.md` fails the checks for active content, front matter or secrets. A skill is chosen as a directory, so there is no individual file confirmation to override a finding. Fix the file and run `keelbox skills BOX --list` again.

Keep support for a linked skill directory. Skip links and hard links within it and omit plugin metadata. The agent can run ordinary scripts that remain. The tests inspect the listing and the files actually copied between temporary homes. They cover credential filenames, JSON tokens, rejected commands, grants and descriptions.
