# 0148. Retry the network edit and keep live exceptions

Date 2026-12-30. Status accepted. Amends [0134](0134-network-checks-and-bring.md) and [0141](0141-outbound-at-setup.md).

## Decision

The live table can change before keelbox saves the applied YAML. When the limit is already active, repair and exception edits start with the destinations and ports in the live rules. Restoring every saved exception could undo a removal or widen a port rule. Use this computer's reason on a match. Show the owner how to restore omitted entries and replaced reasons.

After a failed edit, keep any DNS recovery advice and give the original edit as the retry. A full apply can act on an older exception list. When an older box needs a full apply to open access, check the resulting mode because the command may have followed another computer's apply.
