# Bring your project to a box

Save your edits and pause writes. If local sudo needs authentication, run `sudo -v`. From your project folder, run `keelbox bring acme` with your box name. Check the destination and files before confirming.

`keelbox bring acme ./shop` copies `shop` to `~/projects/shop`. Choose the repository root. keelbox refuses your home directory and every folder above it.

If your home directory is in Git, plain folders inherit its ignore rules. History stays here. If Git ignores everything, run `git init` in the project.

## Review the copy

The agent can share every file and the full history. Check both for credentials. keelbox checks names and sizes without scanning contents.

Preview locally with `keelbox bring acme --dry-run`. Add `--json` for all changes and exclusions. If space runs out, point `TMPDIR` at another disk.

- Git sends the current commit and its ancestors, including unpushed work and deleted files. Staged and unstaged changes stay separate. Repositories without commits keep their index.
- keelbox follows Git ignore rules and attributes. In plain folders it also skips common dependencies, build output and local databases. It lists empty folders under **Not sent**.
- **Not sent** lists sensitive files first. Untracked `.env`, `.claude/settings.local.json` and `secrets/prod.yaml` stay here. Examples like `.env.example` can go. The review flags sensitive paths in history. Source and documentation like `secrets.sh` and `src/credentials/index.ts` go with a warning. Ignored folders appear once unless they contain tracked or explicitly included files.
- For Git LFS, `skip-worktree`, `assume-unchanged` and configured filters such as git-crypt, the box gets the index version or LFS pointer. The review names possible edits. Stage untracked filtered files to send the filtered version. **Using `--include` can send plaintext** because keelbox never runs filters.
- Other branches, tags, notes, stashes, other refs, nested repositories and worktrees stay here. Each submodule keeps its pointer. Remotes keep one recognised fetch URL, including the SSH user, without passwords, queries or fragments. [Sign in yourself](signing-in.md). The review shows how to recreate a repository's Git identity.

With `core.autocrlf=true`, copied CRLF endings can make unchanged files look edited. With `core.ignorecase=true`, changing a folder's capitalisation can split tracked and new files between folders. The review names both spellings.

## Choose what to send

Give the exact relative path, as in `keelbox bring acme --include .env`. Repeat `--include` for more. For ignored files you include, keelbox adds their paths to the repository's `.git/info/exclude` on the box. Prefer development values. Use migrations and test data for databases. Git LFS objects and files over 50 MiB stay here. Oversized blobs in history or the index stop the copy.

Finish merges, rebases and bisects first. For shallow clones run `git fetch --unshallow`. Replace partial clones with full clones containing your edits. For sparse checkouts run `git sparse-checkout disable`.

Use `--name trial` for a new directory or `--branch review` to name the branch at the current commit. The projects directory follows `sessions.remote_control.directory`.

## Start work

The box verifies the commit, index and file hashes before moving the project into place. Its umask applies to source and tracked files like `tokens/colors.json`. Sensitive files and untracked files sent with `--include` get owner-only permissions. Files keep their executable bit. With `core.filemode=false`, tracked files use the index bit.

After 75 seconds without input, the receiver removes its partial copy and releases the lock. After a disconnect, check `keelbox status acme`. Retry if the project is missing. Keep the original.

Read the project's [agent settings](../security-model.md) first. Run `keelbox attach acme`, then the command shown for your first configured agent, such as `cd ~/projects/shop && codex`. The transfer installs and runs nothing from the project. You can [ask your laptop's agent](agents-here.md) for help.
