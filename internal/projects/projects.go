// Package projects reads the state of the agent's projects: each entry
// directly under its projects directory, and whether the work in it exists
// anywhere but on the box (docs/adr/0064-work-on-the-box.md). keelbox
// status, doctor, the status snapshot and keelbox destroy's check all read
// it here.
package projects

import (
	"context"
	"encoding/hex"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
)

const (
	// Scanned is how many entries one probe reads with git; the rest
	// are counted only.
	Scanned = 50
	// budget is how long one probe may spend in git before it reports the
	// directories left as not checked, and each the limit for one git
	// command, in seconds: the watch run calls this every two minutes.
	budget, each = 8, 3
	// Timeout bounds the whole probe.
	Timeout = 30 * time.Second
	// nameMax is how much of an entry's name is kept.
	nameMax = 40
)

// script runs as the agent. A glob cannot distinguish an empty directory
// from a failed read. scandir raises on a failed open or iteration, so only
// a missing directory or a completed scan can produce a total.
const script = `export GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0 LC_ALL=C.UTF-8 LANGUAGE=
one='
remotes=$(git remote) || exit 1
git worktree list --porcelain -z || exit 1
head=
git rev-parse -q --verify HEAD >/dev/null 2>&1 && head=HEAD
ahead=$(git rev-list --count $head --branches --not --remotes) || exit 1
echo "$ahead $(printf %s "$remotes" | grep -c .)"
git status --porcelain=v2 --show-stash --untracked-files=normal --ignored=matching
'
exec /usr/bin/python3 -I - "$@" "$one" <<'PY'
import os, subprocess, sys, time
_, root, limit, budget, each, one = sys.argv
limit = int(limit)
# Directories a package manager or build writes again. Any other ignored
# path counts: it may be the only copy of a .env file or a database.
rebuilt = set(b"""node_modules .next .nuxt .svelte-kit .turbo .vite .parcel-cache .cache
.venv venv __pycache__ .pytest_cache .mypy_cache .ruff_cache .tox .gradle target dist build coverage""".split())
try:
    os.lstat(root)
except FileNotFoundError:
    print("T 0")
    sys.exit()
os.chdir(root)
end = time.monotonic() + int(budget)
n = 0
# Only a completed probe covers a worktree. Use the actual paths before
# shortening or quoting names, including names with newlines.
repos = {}
with os.scandir(b".") as entries:
    for d in entries:
        if d.is_symlink():
            continue
        n += 1
        if n > limit:
            continue
        prefix = "P " + d.name.hex()
        if not d.is_dir():
            print(prefix, "file 0 0 0")
        elif not os.path.lexists(d.path + b"/.git"):
            print(prefix, "norepo 0 0 0")
        elif time.monotonic() >= end:
            print(prefix, "unknown 0 0 0")
        else:
            # One timeout for the whole repository, including git's hooks.
            r = subprocess.run(["timeout", "-k", "1", each, "sh", "-c", one],
                               cwd=d.path, capture_output=True)
            if r.returncode or r.stderr:
                print(prefix, "unknown 0 0 0")
                continue
            listing, _, status = r.stdout.rpartition(b"\0")
            trees = set()
            for record in listing.split(b"\0\0"):
                tree, *attrs = record.split(b"\0")
                if tree.startswith(b"worktree ") and not any(a.split(b" ", 1)[0] == b"prunable" for a in attrs):
                    trees.add(tree[9:])
            counts, *changes = status.splitlines()
            ahead, remotes = map(int, counts.split())
            stashes = ignored = dirty = 0
            for line in changes:
                if line.startswith(b"# stash "):
                    stashes = int(line.split()[2])
                elif line.startswith(b"! "):
                    path = line[2:].strip(b'"')
                    if not (path.endswith(b"/") and os.path.basename(path[:-1]) in rebuilt):
                        ignored += 1
                else:
                    dirty += 1
            repos[os.path.abspath(d.path)] = (prefix, dirty, ahead, remotes, ignored, stashes, trees)
for prefix, dirty, ahead, remotes, ignored, stashes, trees in repos.values():
    print(prefix, "repo", dirty, ahead, remotes, ignored, stashes, len(trees - repos.keys()))
print("T", n)
PY
`

// Probe reads the projects of the config's agent. It runs one shell
// script as the agent, bounded in time, and returns nil when that could
// not run at all (no agent account yet, say).
func Probe(ctx context.Context, x system.Executor, c *config.Config) *snapshot.Projects {
	u, err := x.LookupUser(c.Users.Agent.Name)
	if err != nil || u.Home == "" {
		return nil
	}
	dir := path.Join(u.Home, c.ProjectsDir())
	cmd := system.As(u.Name, "sh", "-s", "--", dir, strconv.Itoa(Scanned), strconv.Itoa(budget), strconv.Itoa(each))
	cmd.Stdin = []byte(script)
	cmd.Timeout = Timeout
	out, err := system.Output(ctx, x, cmd)
	if err != nil {
		return nil
	}
	p, ok := Parse(out)
	if !ok {
		return nil
	}
	p.Dir = "~/" + c.ProjectsDir()
	return p
}

// Parse reads the script's output. Every name in it was written by the
// agent: it is decoded, made one plain line and cut to nameMax. The list
// has work that is only on the box first, then by name.
func Parse(out string) (*snapshot.Projects, bool) {
	p := &snapshot.Projects{Checked: true}
	total := -1
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		switch {
		case len(f) == 2 && f[0] == "T":
			n, err := strconv.Atoi(f[1])
			if err != nil || n < 0 || total != -1 {
				return nil, false
			}
			total = n
		case (len(f) == 6 || len(f) == 9) && f[0] == "P":
			raw, err := hex.DecodeString(f[1])
			if err != nil || len(p.List) >= Scanned {
				continue
			}
			pr := snapshot.Project{Name: cut(plain.Line(string(raw)))}
			switch f[2] {
			case "repo":
				pr.Repo = true
				var counts [6]int
				for i, field := range f[3:] {
					n, err := strconv.Atoi(field)
					if err != nil || n < 0 {
						return nil, false
					}
					counts[i] = n
				}
				pr.Unpushed, pr.NoRemote = counts[1], counts[2] == 0
				pr.Ignored, pr.Stashes, pr.OtherWorktrees = counts[3], counts[4], counts[5]
				// Older readers stop on Uncommitted or Unchecked too.
				pr.Uncommitted = counts[0] + pr.Ignored + pr.Stashes
				pr.Unchecked = pr.OtherWorktrees > 0
			case "file":
				pr.File = true
			case "norepo":
			default:
				pr.Repo, pr.Unchecked = true, true
			}
			p.List = append(p.List, pr)
		}
	}
	if total < len(p.List) {
		return nil, false
	}
	p.Total = total
	sort.SliceStable(p.List, func(i, j int) bool {
		a, b := p.List[i], p.List[j]
		if a.OnlyHere() != b.OnlyHere() {
			return a.OnlyHere()
		}
		return a.Name < b.Name
	})
	return p, true
}

func cut(s string) string {
	if r := []rune(s); len(r) > nameMax {
		return string(r[:nameMax-1]) + "…"
	}
	return s
}
