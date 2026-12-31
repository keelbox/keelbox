# 0133. Keep personal primer blocks current

Date 2026-12-30. Status accepted. Amends [0128](0128-review-personal-settings.md) and [0115](0115-limits-follow-the-size.md).

After `keelbox settings`, a personal primer block could lag behind the shared file until the next apply.
Network edits and confirmed resizes now render the primer once and run the configured CLIs' link steps as the agent through `Env.FS`. The resize deadline covers those operations.
Only complete blocks and missing links need work. Claude Code imports the shared file directly.
