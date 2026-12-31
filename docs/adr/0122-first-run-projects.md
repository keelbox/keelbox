# 0122. Bringing a project to a fresh directory

Date: 2026-12-29. Status: accepted. Extends ADRs 0017, 0019, 0038 and 0064.

## Decision

Apply creates the agent's projects directory even when Remote Control is off. It checks links as the agent. An entry that does not resolve to a directory fails that account's step. Apply skips the account's later steps, including the live tmux environment update, which depends on the agent's environment file. Doctor checks write and search access as the agent. It warns because the owner may have chosen a read-only mount or a shared directory. Apply leaves existing permissions and links alone.

A failed paste could leave later commands writing into the wrong directory. `keelbox bring` makes the review and transfer one operation. It freezes the files in an unlinked temporary file before asking. A dry run stops locally. With piped input the sender requires `--yes`. The branch option names the destination at the current commit so the edits always have their original base.

Git reads the index and staged changes with NUL delimiters and distinguishes intent to add. A disposable repository borrows the source objects and packs only the current history and staged blobs. Working files travel as bytes with modes and hashes. Applying patches or checking out files would let filters, external commands or line ending settings change them. The sender rejects incomplete clones and unfinished operations. It checks history and the index too because dropping a blob would change the commit or staged state. Only a reviewed exact path can override a sensitive name. The limit is 50 MiB per file.

Walk the filesystem without following links. Stop at any nested `.git`, including a stale worktree file, or the structure of a bare repository. Keep gitlinks, omit submodule contents and use index pointers for LFS files. Only recognised remote URLs travel, stripped of user information, queries and fragments. Names and URL patterns cannot identify every secret.

The pinned SSH connection stages the matching binary separately from apply. Root checks the applied box and account and hands standard input to the agent account through UserFS. The receiver creates a private attempt beside the destination. It imports the pack, rebuilds and compares HEAD and the index, writes files exclusively, creates links last and reads the files back for SHA-256 checks. Linux `renameat2` with `RENAME_NOREPLACE` publishes the verified directory even if another process races to create the target. A directory lock excludes concurrent receivers. Only an attempt bearing its own marker is reclaimed on retry. These checks prevent accidents. The agent owns the directory and can change it.

## Related first-run checks

The watch snapshot reports when Tailscale is off or previews are disabled on a box with Tailscale. The agent can read that snapshot without reading root's configuration. A later preview sync supersedes an older snapshot. Without current evidence on a box, `expose` gives both fixes. On a laptop it directs the user to the box.

Without `--impact`, `plan --json` previously printed text. It now returns all steps as JSON. The impact report is unchanged.

Transfer tests run against local Git repositories. The removal checklist leaves /run/sshd/ in place because sshd needs it. A full simulated apply checks the files, directories and units against the reference that the removal checklist follows.

## Correction, 2026-12-30

This supersedes the selection, review, remote and permission details above. A directory inside a checkout could bypass its parent's ignore rules. Stop and offer the repository root. Refuse the home directory and `/`. A bare repository needs a HEAD file and both objects and refs directories. Skip ignored trees unless a tracked or explicitly selected path needs them. Report unreadable untracked paths. Only plain folders use the extra exclusions for dependencies, build output and databases.

Report all sensitive tracked names together and count distinct names found only in older commits. Keeping the commit and index requires sending those blobs. The single confirmation covers them. Match base names and a short list of credential directories, allowing examples, source and documentation names. Untracked sensitive files need an exact inclusion. The review always explains what the agent can read and send on. JSON lists every change and exclusion, with controls escaped.

Read filter attributes from both the index and the working tree. A filtered file can be plaintext on disk. Send the index version by default, also for skip-worktree and assume-unchanged paths. An exact inclusion selects the working version except for Git LFS. Match index paths using the checkout's case and Unicode settings. Show an external Git directory. Keep plain SSH users and scp syntax. Strip passwords, HTTP user information, queries and fragments. Report remote settings separately without printing URLs.

Only the receiver reads the project stream. Bound SSH replies, preserve connection diagnostics and distinguish a busy receiver from a missing projects directory. Keep strict pack checks on trees and .gitmodules while tolerating old commit identity and date formats. The attempt stays private. Ordinary project files and directories use clone permissions under the receiver's umask. Sensitive files use 0600. Tests exercise local Git round trips, concurrent receivers, file replacement, changes during reading, SSH arguments and the applied account check.

## Second correction, 2026-12-30

This supersedes the filter, commit format and permission details above, and the refusal of every folder inside a repository.

**A repository at home.** People keep dotfiles in a repository at `$HOME`. The first correction sent them to its root, which is refused. When the enclosing root is one that cannot be copied, copy the folder alone and say so. It goes as a plain folder. The enclosing repository still decides what is ignored, tracked and filtered. A file it filters stays unless named, because there is no index to send instead. If its rules ignore the whole folder, stop and suggest `git init` there. Sending the folder anyway would hide which files had been ignored.

**Filters.** An attribute without a configured command changes nothing: Git stores the file as it is. Hold a file back only when `filter.<name>.clean` or `.process` is set at any level Git reads, system configuration included. Git LFS files are always held, because a downloaded object can outlast the tool. Only the filter could say for certain whether a file was edited, and running it would run the project's code. Compare the size and time in Git's index, and the executable bit. A file changed as late as the index counts as edited. A file that was only touched can be reported too, so the review says "any edits stay here".

**Old commits.** A clone checks none of this, so people have such history without knowing. Accept every fault in a commit's author, committer, dates and message, and zero-padded modes in trees. Git only displays the first group and reads the second as the same mode. Tree names, `.gitmodules`, object format and connectivity stay strict, because Git acts on those when it checks out files or fetches submodules. A refusal has its own exit code from the receiver, and the message names `git fsck` and the way to send the files without history.

**Permissions.** A sensitive name gives 0600, or 0700 when the file is executable. The receiver compares the executable bit it reads back with the one that was sent.
