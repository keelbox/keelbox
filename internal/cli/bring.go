package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf16"

	"github.com/keelbox/keelbox/internal/agentcli"
	"github.com/keelbox/keelbox/internal/bring"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/system"
)

type bringResult struct {
	bring.Report
	Warning     string   `json:"warning"`
	Box         string   `json:"box"`
	Destination string   `json:"destination"`
	Copied      bool     `json:"copied"`
	Next        []string `json:"next,omitempty"`
}

const bringWarning = "The agent can read and send on every file and the full commit history."

func (r bringResult) review(w io.Writer, ref string, o options) {
	fmt.Fprintf(w, "Destination  %s on %s\n", r.Destination, r.Box)
	if r.GitDir != "" {
		fmt.Fprintf(w, "Git directory outside the project  %q\n", r.GitDir)
	}
	if r.Enclosing != "" {
		fmt.Fprintf(w, "This folder is below the repository at %q, which cannot be copied.\nOnly this folder goes, without that repository's history. Its ignore rules still apply.\n", r.Enclosing)
	}
	fmt.Fprintf(w, "\nSending %s", plural(r.Files, "file", "files"))
	if r.Branch != "" || r.Head != "" {
		fmt.Fprintf(w, ", %d with uncommitted changes", r.ChangedFiles)
		if n := len(r.Changes) + len(r.Untracked) - r.ChangedFiles; n > 0 {
			fmt.Fprintf(w, ", plus %s", plural(n, "other Git change", "other Git changes"))
		}
	}
	fmt.Fprintln(w)
	if r.Branch != "" || r.Head != "" {
		branch := plain.Line(r.Branch)
		if branch == "" {
			branch = "detached HEAD"
		}
		fmt.Fprintf(w, "  %s on %s  %s\n", plural(r.Commits, "commit", "commits"), branch, r.Head[:min(12, len(r.Head))])
	}
	for _, name := range r.History {
		fmt.Fprintf(w, "  %q (sensitive name, only in older commits)\n", name)
	}
	if len(r.CRLF) > 0 {
		fmt.Fprintf(w, "This checkout uses core.autocrlf=true. The copy keeps CRLF line endings, so files such as %q may look edited on the box.\n", r.CRLF[0])
	}
	for _, dir := range slices.Sorted(maps.Keys(r.CaseRenames)) {
		fmt.Fprintf(w, "With core.ignorecase=true, tracked files go under %q. New files under %q can create both folders on the box.\n", r.CaseRenames[dir], dir)
	}

	// Include warnings even when the list of ordinary edits is shortened.
	labels := map[string]string{}
	for _, name := range r.Sensitive {
		labels[name] = "sensitive name, tracked by Git"
	}
	for _, f := range r.Untracked {
		if labels[f.Path] != "" {
			labels[f.Path] = "sensitive name"
		}
	}
	for _, name := range r.Included {
		if labels[name] != "" {
			labels[name] += ", "
		}
		labels[name] += "explicitly included"
		if why := r.Overrides[name]; why != "" {
			labels[name] += ", working copy overrides " + plain.Line(why)
		}
	}
	for _, name := range r.GitExcludes {
		labels[name] += ", added to .git/info/exclude on the box"
	}
	shown := 0
	show := func(name, status string) {
		if label, ok := labels[name]; ok {
			status += ", " + label
			delete(labels, name)
		} else if shown >= 6 {
			return
		}
		fmt.Fprintf(w, "  %q (%s)\n", name, status)
		shown++
	}
	for _, c := range r.Changes {
		status := "unstaged"
		if c.Staged {
			status = "staged"
		}
		if c.Staged && c.Unstaged {
			status = "staged and unstaged"
		}
		show(c.Path, status)
	}
	if n := len(r.Changes) - shown; n > 0 {
		fmt.Fprintf(w, "  %s\n", plural(n, "more changed file", "more changed files"))
	}
	shown = 0
	for _, f := range r.Untracked {
		status := "untracked"
		if r.Head == "" && r.Branch == "" {
			status = "file"
		}
		show(f.Path, status)
	}
	if n := len(r.Untracked) - shown; n > 0 {
		fmt.Fprintf(w, "  %s\n", plural(n, "more file", "more files"))
	}
	for _, name := range r.Sensitive {
		if label, ok := labels[name]; ok {
			fmt.Fprintf(w, "  %q (%s)\n", name, label)
			delete(labels, name)
		}
	}
	for _, name := range r.Included {
		if label, ok := labels[name]; ok {
			fmt.Fprintf(w, "  %q (%s)\n", name, label)
		}
	}
	fmt.Fprintln(w, "\nNot sent")
	r.exclusions(w, ref, o)
	var refs []string
	count := func(n int, one, many string) {
		if n > 0 {
			refs = append(refs, plural(n, one, many))
		}
	}
	count(r.Tags, "tag", "tags")
	count(r.OtherBranches, "other branch", "other branches")
	count(r.RemoteRefs, "remote-tracking ref", "remote-tracking refs")
	count(r.Notes, "notes ref", "notes refs")
	count(r.OtherRefs, "other ref", "other refs")
	if len(refs) > 0 {
		fmt.Fprintf(w, "  %s\n", strings.Join(refs, ", "))
	} else if len(r.Left) == 0 && !r.LocalIdentity {
		fmt.Fprintln(w, "  Nothing excluded.")
	}
	if r.LocalIdentity {
		fmt.Fprintln(w, `  This repository has its own Git identity. In the project on the box, run git config user.name "Your Name" && git config user.email "you@example.org"`)
	}
	if len(r.Remotes) > 0 {
		fmt.Fprintln(w, "\nRemotes")
		for i, remote := range r.Remotes {
			if i == 3 {
				fmt.Fprintf(w, "  %s\n", plural(len(r.Remotes)-i, "more remote setting", "more remote settings"))
				break
			}
			fmt.Fprintf(w, "  %s (%s)\n", remote.Name, remote.Status)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "For all names, use --dry-run --json.")
	fmt.Fprintln(w, r.Warning)
}

func (r bringResult) exclusions(w io.Writer, ref string, o options) {
	var ordinary []bring.Exclusion
	dirs := map[string][]string{}
	filters := map[string][]bring.Exclusion{}
	hint := func(x bring.Exclusion) {
		if x.Include {
			fmt.Fprintln(w, "    To send it: "+bringCommand(ref+" --include "+shellWords([]string{x.Path}), o))
		}
	}
	for _, x := range r.Left {
		if x.Filter != "" {
			filters[x.Filter] = append(filters[x.Filter], x)
		} else if x.Sensitive {
			fmt.Fprintf(w, "  %q (%s)\n", x.Path, plain.Line(x.Reason))
			hint(x)
		} else if x.Group != "" {
			dirs[x.Group] = append(dirs[x.Group], x.Path)
		} else {
			ordinary = append(ordinary, x)
		}
	}
	for _, reason := range slices.Sorted(maps.Keys(filters)) {
		files := filters[reason]
		if len(files) == 1 {
			fmt.Fprintf(w, "  %q (%s)\n", files[0].Path, plain.Line(files[0].Reason))
			hint(files[0])
			continue
		}
		// Name every edited file. One of the others stands for the rest.
		example := ""
		if i := slices.IndexFunc(files, func(x bring.Exclusion) bool { return !x.Edited }); i >= 0 {
			example = fmt.Sprintf(", including %q", files[i].Path)
		}
		fmt.Fprintf(w, "  %d files%s (%s)\n", len(files), example, plain.Line(reason))
		for _, x := range files {
			if x.Edited {
				fmt.Fprintf(w, "    %q (edited, any edits stay here)\n", x.Path)
				hint(x)
			}
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		names := dirs[dir]
		if len(names) == 1 {
			fmt.Fprintf(w, "  %q (1 file, dependencies or build output)\n", names[0])
		} else {
			fmt.Fprintf(w, "  %q (%d files, including %q)\n", dir, len(names), names[0])
		}
	}
	n := 0
	for _, x := range ordinary {
		if strings.HasSuffix(x.Path, "/") {
			count := "1 directory"
			if x.Entries != nil {
				count = plural(*x.Entries, "entry", "entries")
			}
			fmt.Fprintf(w, "  %q (%s, %s)\n", x.Path, count, plain.Line(x.Reason))
			continue
		}
		n++
		if n <= 5 {
			fmt.Fprintf(w, "  %q (%s)\n", x.Path, plain.Line(x.Reason))
		}
	}
	if n > 5 {
		fmt.Fprintf(w, "  %s\n", plural(n-5, "more excluded file", "more excluded files"))
	}
}

// JSON escapes C0 already. Keep C1 and formatting controls out of
// terminal output too, without changing the names JSON readers receive.
func (r bringResult) writeJSON(w io.Writer) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var out strings.Builder
	for _, c := range string(b) {
		if unicode.IsPrint(c) {
			out.WriteRune(c)
			continue
		}
		for _, unit := range utf16.Encode([]rune{c}) {
			fmt.Fprintf(&out, `\u%04x`, unit)
		}
	}
	_, err = fmt.Fprintln(w, out.String())
	return err
}

func bringCommand(ref string, o options) string {
	var args []string
	if o.project != "" {
		args = append(args, o.project)
	}
	if o.name != "" {
		args = append(args, "--name", o.name)
	}
	if o.branch != "" {
		args = append(args, "--branch", o.branch)
	}
	for _, name := range o.include {
		args = append(args, "--include", name)
	}
	cmd := "keelbox bring " + ref
	if len(args) > 0 {
		cmd += " " + shellWords(args)
	}
	return plain.Line(cmd)
}

func cmdBring(ctx context.Context, cfg *config.Config, o options, p *prompt.Prompter, stdout, stderr io.Writer) int {
	ref := plain.Line(boxRef(cfg, o.configFile))
	retry := bringCommand(ref, o)
	if !o.json && stdoutIsTerminal(stderr) {
		fmt.Fprintln(stderr, "Packing the project for review...")
	}
	report, in, err := bring.Prepare(ctx, o.project, o.name, o.branch, o.include)
	if err != nil {
		if bringInterrupted(ctx, err) {
			return exitInterrupted
		}
		var sub *bring.SubdirectoryError
		if errors.As(err, &sub) {
			o.project = sub.Root
			failf(stderr, "This folder is inside a repository. Review its root with %s --dry-run", bringCommand(ref, o))
			return 1
		}
		failf(stderr, "%s. Check the source and retry with %s --dry-run", plain.Line(err.Error()), retry)
		return 1
	}
	defer func() { _ = in.Close() }()
	r := bringResult{Report: report, Warning: bringWarning, Box: cfg.Box, Destination: "~/" + cfg.ProjectsDir() + "/" + report.Name}
	if !o.dryRun && !o.yes && p.Interactive() {
		r.review(p.Out(), ref, o)
	} else if !o.json {
		r.review(stdout, ref, o)
	} else if !o.dryRun && !o.yes {
		r.review(stderr, ref, o)
	} else if !o.dryRun {
		fmt.Fprintln(stderr, r.Warning)
	}
	if !o.dryRun {
		if !o.yes {
			if !p.Interactive() {
				failf(stderr, "No terminal to confirm the copy. %s", orOwner("Review the files first, then run "+retry+" --yes", retry))
				return 2
			}
			ok, err := p.Confirm("Copy this project to "+cfg.Box+"?", false)
			if errors.Is(err, prompt.ErrInterrupted) {
				return exitInterrupted
			}
			if err != nil || !ok {
				fmt.Fprintln(stderr, "Nothing copied.")
				return 1
			}
		}
		sh, err := boxShell(ctx, cfg, o, cfg.Users.Admin.Name, stderr, stderr)
		if err != nil {
			fail(stderr, err)
			return 1
		}
		if err := sendProject(ctx, cfg, sh, in); err != nil {
			if bringInterrupted(ctx, err) {
				failf(stderr, "Copy interrupted. Check keelbox status %s", ref)
				return exitInterrupted
			}
			// A receiver that lost its connection may already have written
			// files. Keep its advice to check the destination.
			if !cutOff(err) {
				if problem := sh.connectionError(ctx, cfg, err); problem != nil {
					fail(stderr, problem)
					return 1
				}
			}
			return bringError(err, r, ref, o, stderr)
		}
		r.Copied = true
		r.Next = bringNext(ref, r.Destination, cfg.Agents)
		if !o.json {
			fmt.Fprintf(stdout, "Copied to %s on %s.\nNext:\n", r.Destination, r.Box)
			for _, cmd := range r.Next {
				fmt.Fprintln(stdout, plain.Line(cmd))
			}
		}
	}
	if o.json {
		if err := r.writeJSON(stdout); err != nil {
			failf(stderr, "Could not write JSON. Check keelbox status %s", ref)
			return 1
		}
	}
	return 0
}

func bringNext(ref, destination string, agents []string) []string {
	start := "cd " + destination
	for _, id := range agents {
		if a, ok := agentcli.Lookup(id); ok {
			start += " && " + a.Bin
			break
		}
	}
	return []string{"keelbox attach " + ref, start}
}

// The foreground child may receive Ctrl-C before the parent does.
func bringInterrupted(ctx context.Context, err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return ctx.Err() != nil
	}
	status, _ := exit.Sys().(syscall.WaitStatus)
	return ctx.Err() != nil || exit.ExitCode() == exitInterrupted || status.Signal() == syscall.SIGINT
}

func bringError(err error, r bringResult, ref string, o options, stderr io.Writer) int {
	if errors.Is(err, errLocalBringStart) {
		failf(stderr, "Nothing copied. Could not start the local receiver as root. As the admin, run sudo -v && %s", bringCommand(ref, o))
		return 1
	}
	var space *provider.StageSpaceError
	if errors.As(err, &space) {
		failf(stderr, "%s has %s. Free space on the disk shown by keelbox ssh %s -- df -h %s", r.Box, space, ref, space.Path)
		return 1
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		failf(stderr, "%s. Check keelbox doctor %s", plain.Line(err.Error()), ref)
		return 1
	}
	switch exit.ExitCode() {
	case bringBusy:
		failf(stderr, "There is another copy running on %s. Wait for it to finish, then retry with %s", r.Box, bringCommand(ref, o))
		return bringBusy
	case bringIdle:
		failf(stderr, "The receiver on %s timed out waiting for data. Check the connection and retry with %s", r.Box, bringCommand(ref, o))
	case bringMissing:
		failf(stderr, "The projects directory is missing on %s. Restore it with keelbox apply %s", r.Box, ref)
	case exitNoConnection:
		failf(stderr, "Lost the connection to %s. Check the destination with keelbox ssh %s", r.Box, ref)
	case bringExists:
		o.name = r.Name[:min(len(r.Name), 123)] + "-copy"
		failf(stderr, "%s already exists on %s. Choose a new directory with %s", r.Destination, r.Box, bringCommand(ref, o))
	case bringConfig:
		failf(stderr, "Nothing copied. The applied box, account or projects directory differs. Check keelbox doctor %s", ref)
	case bringStart:
		failf(stderr, "Nothing copied. Could not start the receiver as the agent. Check keelbox doctor %s", ref)
	case bringSpace:
		dir := filepath.Dir(r.Destination)
		failf(stderr, "Insufficient space on %s for the project in %s. Free space on the disk shown by keelbox ssh %s -- df -h -- %s", r.Box, dir, ref, shellWords([]string{strings.TrimPrefix(dir, "~/")}))
	case bringHistory:
		dir := o.project
		if dir == "" {
			dir = "."
		}
		o.project, o.branch = "COPY", ""
		failf(stderr, "Git on %s refused a malformed object in the project's history. Find it with git -C %s fsck. To send the files alone, make a copy of the folder without .git and review it with %s --dry-run", r.Box, plain.Line(shellWords([]string{dir})), bringCommand(ref, o))
	case bringFailed:
		failf(stderr, "Could not unpack and verify the project on %s. Check space with keelbox ssh %s -- df -h and permissions with keelbox doctor %s", r.Box, ref, ref)
	default:
		failf(stderr, "Could not confirm the copy on %s. Check the destination with keelbox ssh %s", r.Box, ref)
	}
	return 1
}

var errLocalBringStart = errors.New("local receiver did not start")

func sendProject(ctx context.Context, cfg *config.Config, sh *shell, in io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	agent := cfg.Users.Agent.Name
	if cfg.Target.Provider == config.ProviderLocal {
		self, err := os.Executable()
		if err != nil {
			return errLocalBringStart
		}
		cmd := exec.CommandContext(ctx, "sudo", "-n", "--", self, "__bring", cfg.Box, agent, cfg.ProjectsDir())
		cmd.Stdin = in
		err = cmd.Run()
		// These are sudo's launch failures. Once running, the receiver
		// reports its own exit codes, including failure to switch account.
		if cmd.Process == nil || slices.Contains([]int{1, 126, 127}, cmd.ProcessState.ExitCode()) {
			return errLocalBringStart
		}
		return err
	}
	return sh.ssh.RunBring(ctx, cfg.Box, agent, cfg.ProjectsDir(), in)
}

const (
	bringExists = 40 + iota
	bringConfig
	bringSpace
	bringFailed
	bringBusy
	bringMissing
	bringHistory
	bringIdle
	bringStart
)

// Root reads only its applied config. The child opens the home and reads
// the project stream with the agent's UID and groups. Return codes only.
func bringAsRoot(x system.Executor, box, agent, projects string) int {
	data, err := x.ReadFile(modules.ConfigPath)
	if err != nil {
		return bringConfig
	}
	cfg, err := config.Parse(data, modules.ConfigPath)
	if err != nil || cfg.Box != box || cfg.Users.Agent.Name != agent || cfg.ProjectsDir() != projects {
		return bringConfig
	}
	e := engine.Env{Cfg: cfg, X: x}
	err = system.RunAsOwner(context.Background(), e.FS(agent), os.Stdin, "__receive", projects)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if err != nil {
		return bringStart
	}
	return 0
}

func receiveProject(ctx context.Context, projects string, in io.Reader) int {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsLocal(projects) {
		return bringFailed
	}
	err = bring.Receive(ctx, filepath.Join(home, projects), in)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, syscall.EWOULDBLOCK):
		return bringBusy
	case errors.Is(err, os.ErrDeadlineExceeded):
		return bringIdle
	case errors.Is(err, bring.ErrNoProjects):
		return bringMissing
	case errors.Is(err, bring.ErrHistory):
		return bringHistory
	case errors.Is(err, os.ErrExist):
		return bringExists
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return bringSpace
	default:
		return bringFailed
	}
}
