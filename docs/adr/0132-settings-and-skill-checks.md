# 0132. Check for known keys before classifying skill files

Date 2026-12-30. Status accepted. Amends [0130](0130-skills-arrive-whole.md).

## Context

A single control byte could make keelbox treat a log as binary and skip a key in the next line. Personal instructions also missed some key formats recognised in skills.

## Decision

Use the same check for known key formats in settings and skills. Check the raw bytes of every skill file, then apply the additional checks for assignments and logins to text. Keep the extra checks for passwords in personal prose. A match still needs an individual choice. The check does not unpack archives.

## Checks

Run the same invented credentials through both filters. Test a log with a leading control byte, binary files with and without keys and a UTF-16 password assignment.
