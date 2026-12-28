package modules

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// Both sudo and sudo-rs can exit successfully for a denial. Only the
// complete denial for this account is evidence that it has no rules.
var sudoDenied = regexp.MustCompile(`^User (\S+) is not allowed to run sudo on [a-zA-Z0-9_.-]+\.$`)
var sudoAllowed = regexp.MustCompile(`(?ms)^User (\S+) may run the following commands on [a-zA-Z0-9_.-]+:\n([ \t]+\S.*)$`)
var sudoHostWarning = regexp.MustCompile(`(?m)^sudo: unable to resolve host [^\n]+\n?`)
var sudoLocation = regexp.MustCompile(`^(/etc/sudoers(?:-rs)?(?:\.d/[A-Za-z0-9._@+/-]+)?:\d+):\d+:`)

// Both doctor and apply need the account's current policy and the groups
// still held by processes that started before a membership change.
func verifyAgentSudo(ctx context.Context, e *engine.Env) engine.Finding {
	f := sudoPolicy(ctx, e)
	groups, complete := retainedGroups(ctx, e)
	if complete && len(groups) == 0 {
		return f
	}
	var details []string
	if f.Level == engine.LevelOK {
		f.Level = engine.LevelWarn
	} else {
		details = append(details, f.Detail)
	}
	if !complete {
		details = append(details, "Doctor could not check the groups of all the agent's running processes. Retry with keelbox doctor "+e.Cfg.Box)
	}
	if len(groups) > 0 {
		f.Level, f.Flaky = engine.LevelFail, false
		details = append(details, "Running processes for "+e.Cfg.Users.Agent.Name+" still hold the removed "+verb(len(groups), "group ", "groups ")+strings.Join(groups, ", ")+". Run keelbox reboot "+e.Cfg.Box)
	}
	f.Detail = strings.Join(details, ". ")
	return f
}

// Ubuntu can install both implementations. They can read different policies
// and disagree even on a rule in the same file (ADR 0118).
func sudoPolicy(ctx context.Context, e *engine.Env) engine.Finding {
	const mod, check = "permissions", "agent-sudo"
	user := e.Cfg.Users.Agent.Name
	seen := make(map[system.FileID]bool)
	var grants, problems, messages, checks []string
	checkPolicy := func(bin string) {
		cmd := "sudo visudo -c"
		if bin == "/usr/bin/sudo.ws" {
			cmd = "sudo visudo.ws -c"
		}
		if !contains(checks, cmd) {
			checks = append(checks, cmd)
		}
	}
	transient := true
	for _, bin := range []string{"/usr/bin/sudo", "/usr/bin/sudo.ws", "/usr/bin/sudo-rs", "/usr/lib/cargo/bin/sudo"} {
		st, err := system.FollowStat(e.X, bin)
		if err != nil || st.Exists && (st.Owner != "root" || st.Mode&0o022 != 0 || st.IsDir) {
			problems = append(problems, "could not verify "+bin+" as a root-owned program")
			checkPolicy(bin)
			transient = false
			continue
		}
		if !st.Exists || seen[st.ID] {
			continue
		}
		seen[st.ID] = true
		cmd := system.C(bin, "-n", "-l", "-U", user)
		cmd.Env = []string{"LC_ALL=C"}
		cmd.Timeout = 15 * time.Second
		r, err := e.X.Run(ctx, cmd)
		name := bin
		if bin == "/usr/bin/sudo" {
			name = "sudo"
		}
		out := strings.TrimSpace(r.Stdout)
		diag := strings.TrimSpace(sudoHostWarning.ReplaceAllString(r.Stderr, ""))
		if out == "" {
			out, diag = diag, ""
		}
		// A rule is conclusive even if its command syntax is unfamiliar.
		if m := sudoAllowed.FindStringSubmatch(out); m != nil && m[1] == user {
			detail := name + " lists a rule for " + user
			if commands := sudoCommands(m[2]); commands != "" {
				detail += " covering " + commands
			}
			grants = append(grants, detail)
			continue
		}
		if err != nil || r.ExitCode != 0 {
			problems = append(problems, name+" -l failed")
			checkPolicy(bin)
			// A timeout or a failure to start has no exit status.
			if r.ExitCode > 0 {
				transient = false
			}
			continue
		}
		if m := sudoDenied.FindStringSubmatch(out); m == nil || m[1] != user {
			problems = append(problems, "unrecognised "+name+" -l output")
			checkPolicy(bin)
			transient = false
			continue
		}
		// Diagnostics can quote the rejected line. Only report a
		// location from the first diagnostic.
		if diag == "" {
			continue
		}
		checkPolicy(bin)
		if loc := sudoLocation.FindStringSubmatch(diag); loc != nil {
			messages = append(messages, name+" skips a line at "+loc[1])
		} else {
			messages = append(messages, name+" printed a message")
		}
	}

	if len(seen) == 0 && len(problems) == 0 {
		return fail(mod, check, "could not check "+user+"'s sudo rights because no sudo program was found. Restore sudo on the box, then run keelbox doctor "+e.Cfg.Box)
	}
	if len(problems) > 0 {
		problem := "could not check " + user + "'s sudo rights (" + strings.Join(problems, ", ") + "). Check the policy with " + adminCommand(e, strings.Join(checks, " and "))
		if len(grants) == 0 {
			f := fail(mod, check, problem+", then run keelbox doctor "+e.Cfg.Box)
			if transient {
				return flaky(f)
			}
			return f
		}
		grants = append(grants, problem)
	}
	if len(grants) > 0 {
		return fail(mod, check, strings.Join(grants, ". ")+". "+sudoFix(ctx, e))
	}
	if len(messages) > 0 {
		return warn(mod, check, "every sudo doctor checked refuses the agent, but "+strings.Join(messages, " and ")+". Run "+adminCommand(e, strings.Join(checks, " and ")))
	}
	return ok(mod, check, "the agent has no sudo")
}

// Only name simple commands. Leave arguments, regular expressions and
// unfamiliar rule syntax out of the finding and any notification.
var sudoCommand = regexp.MustCompile(`^[ \t]*(?:\([^)]*\)[ \t]*)?` + // Run-as list.
	`(?:(?:(?:CWD|CHROOT|TIMEOUT|NOTBEFORE|NOTAFTER)=[^,\s]+|[A-Z_]+:)[ \t]*)*` + // Options and tags.
	`(?:sha(?:224|256|384|512):[^,\s]+[ \t]+)?` + // Digest.
	`(!?(?:ALL|sudoedit|list|/[a-zA-Z0-9_./@+-]+))(?:[ \t]|$)`)

func sudoCommands(rules string) string {
	var commands []string
	for i, line := range strings.Split(rules, "\n") {
		// A wrapped argument can itself be an absolute path. Only pick
		// up another line when it starts a new run-as list.
		if i > 0 && !strings.HasPrefix(strings.TrimSpace(line), "(") {
			continue
		}
		for part := range strings.SplitSeq(line, ",") {
			m := sudoCommand.FindStringSubmatch(part)
			if m == nil {
				break
			}
			if !contains(commands, m[1]) {
				commands = append(commands, m[1])
			}
			if strings.HasSuffix(part, `\`) {
				break // The comma is part of an argument.
			}
		}
	}
	if len(commands) == 1 && commands[0] == "ALL" {
		return "any command (ALL)"
	}
	return strings.Join(commands, ", ")
}

// Look only at user lists, not ALL in the host, run-as or command positions.
// These names guide the process check and the fix. Only sudo lists grants.
var sudoSubjects = regexp.MustCompile(`(?m)^[ \t]*([^#,\s]+(?:[ \t]*,[ \t]*[^,\s]+)*)[ \t]+[^=\n]+=`)
var sudoUserAlias = regexp.MustCompile(`(?m)^[ \t]*User_Alias[ \t]+\w+[ \t]*=[ \t]*([^#\n]+)`)
var simpleGroup = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

type sudoSubject struct{ name, path string }

func sudoersSubjects(x system.Executor) []sudoSubject {
	paths := []string{"/etc/sudoers", "/etc/sudoers-rs"}
	names, _ := x.ReadDir("/etc/sudoers.d")
	for _, name := range names {
		if !strings.Contains(name, ".") && !strings.HasSuffix(name, "~") {
			paths = append(paths, "/etc/sudoers.d/"+name)
		}
	}
	var subjects []sudoSubject
	for _, p := range paths {
		data, err := x.ReadFile(p)
		if err != nil {
			continue
		}
		body := strings.ReplaceAll(string(data), "\\\n", " ")
		lists := sudoSubjects.FindAllStringSubmatch(body, -1)
		for _, m := range append(lists, sudoUserAlias.FindAllStringSubmatch(body, -1)...) {
			for subject := range strings.SplitSeq(m[1], ",") {
				subjects = append(subjects, sudoSubject{strings.TrimSpace(subject), p})
			}
		}
	}
	return subjects
}

func sudoFix(ctx context.Context, e *engine.Env) string {
	user, box := e.Cfg.Users.Agent.Name, e.Cfg.Box
	subjects := map[string]bool{user: true, "ALL": true}
	groups, _ := UserGroups(ctx, e.X, user)
	for _, g := range groups {
		subjects["%"+g] = true
	}
	primary, err := system.Output(ctx, e.X, system.C("id", "-gn", user))
	var edits, managed, memberships []string
	var removeSudo bool
	for _, subject := range sudoersSubjects(e.X) {
		name, p := subject.name, subject.path
		if !subjects[name] {
			continue
		}
		// Never suggest deleting the system's %sudo rule.
		if name == "%sudo" || p == agentSudoers {
			removeSudo = removeSudo || name == "%sudo"
			if !contains(managed, p) {
				managed = append(managed, p)
			}
			continue
		}
		group, ok := strings.CutPrefix(name, "%")
		if ok && err == nil && primary != "" && group != primary && simpleGroup.MatchString(group) && !contains(memberships, group) {
			memberships = append(memberships, group)
		}
		if !contains(edits, p) {
			edits = append(edits, p)
		}
	}
	reboot := ""
	if removeSudo || len(memberships) > 0 {
		reboot = ". After removing the group membership, run keelbox reboot " + box
	}
	fix := "If you intend to grant unrestricted sudo, set users.agent.permissions: full and run keelbox apply " + box + ". "
	if len(managed) != 0 {
		fix += "For " + strings.Join(managed, ", ") + ", remove the agent's access with keelbox apply " + box
		if len(edits) == 0 {
			return fix + reboot
		}
		fix += ". "
	}
	if len(edits) == 0 {
		edits = []string{"/etc/sudoers"}
	}
	for i, p := range edits {
		edits[i] = "sudo visudo -f " + commandPath(p)
	}
	if len(memberships) > 0 {
		for i, group := range memberships {
			memberships[i] = "sudo gpasswd -d " + user + " " + group
		}
		return fix + "Remove the agent from the group with " + adminCommand(e, strings.Join(memberships, " or ")) + ", or edit the rule with " + strings.Join(edits, " or ") + reboot
	}
	return fix + "As owner, find and remove the grant with " + adminCommand(e, strings.Join(edits, " or ")) + reboot
}
