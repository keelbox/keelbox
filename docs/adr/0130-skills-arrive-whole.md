# 0130. Skills arrive whole or not at all without asking

Date 2026-12-30. Status accepted. Supersedes the omission rules in [0129](0129-skill-file-checks.md). Amends [0127](0127-agent-settings.md) and [0128](0128-review-personal-settings.md).

## Context

ADR 0129 used the checks for prose on skills. Skills are code and documentation. `key=lambda`, `token = os.environ['GH_TOKEN']` and `<li key={p.id}>` were read as credentials, as were `tokens.css` and any front matter keelbox did not know. In a real set of 40 skills, none could be copied whole. Files were left out and the copy still reported success, even when it replaced a complete skill.

## Decision

- Match skill files on known key formats, private keys with a body, logins in URLs, and assignments of a literal value that looks like a secret. Expressions, variables, calls, placeholders, counting runs and words are not values. Skip binary data. Do not scan prose for passwords here. `settings` still does, as people write those files for themselves.
- Hold a file for its name only when the name is a credential file by convention: `.env` and its variants except examples, `.envrc`, `.git-credentials`, `.pgpass`, `.netrc`, a kubeconfig, private keys and key stores.
- Accept all front matter, documented or not. Say in the picker when `allowed-tools` pre-approves tools, since the grant now travels. Hold a `SKILL.md` that has hooks or shell substitutions, because those run commands without the agent choosing to.
- A held file goes by explicit choice, a yes on a terminal or `--include NAME/FILE`. Links, special files and names that look like keys cannot be sent. The message says how to change them.
- A skill that would lack a file goes only after a yes or with `--partial`. Without either, and without a terminal, keelbox copies nothing, exits 2 and prints both commands. `--overwrite` does not cover an incomplete copy unless `--partial` is there too. The result line names what stayed. Folders such as `.git` and `node_modules` are named but do not count as missing.
- A box says whether a failed settings write left the file as it was, by comparing the file before and after. A lost connection stays unknown.
- In settings, count an `@` reference as an import only if it is a path from `~`, `.` or `/`, or has a slash and a document extension. An alias such as `@/components/Button` is not one. A bare `@notes.md` is no longer checked, as it cannot be told from a mention.
- The primer block in a personal Codex file starts with a line that says to write below it. The next `apply` adds it to existing blocks.

## Consequences

A password in a sentence, or a short word used as a password, passes in a skill. The reminder that keelbox cannot recognise every secret is printed beside the last question.

## Checks

Tables of ordinary code and of secrets built at run time, random binary data, and a skill with every documented field that must arrive byte for byte. On 2026-12-30 the same set arrived whole with nothing flagged. The front matter fields are those in Anthropic's [skills reference](https://code.claude.com/docs/en/skills) and the [Agent Skills specification](https://agentskills.io/specification), read on the same day.
