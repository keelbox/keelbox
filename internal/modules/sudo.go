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

// Ubuntu can install both implementations. They can read different policies
// and disagree even on a rule in the same file (ADR 0118).
func verifyAgentSudo(ctx context.Context, e *engine.Env) engine.Finding {
	const mod, check = "permissions", "agent-sudo"
	user := e.Cfg.Users.Agent.Name
	seen := make(map[system.FileID]bool)
	var grants, problems, messages []string
	transient := true
	for _, bin := range []string{"/usr/bin/sudo", "/usr/bin/sudo.ws", "/usr/bin/sudo-rs", "/usr/lib/cargo/bin/sudo"} {
		st, err := system.FollowStat(e.X, bin)
		if err != nil || st.Exists && (st.Owner != "root" || st.Mode&0o022 != 0 || st.IsDir) {
			problems = append(problems, "could not verify "+bin+" as a root-owned program")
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
			// A timeout or a failure to start has no exit status.
			if r.ExitCode > 0 {
				transient = false
			}
			continue
		}
		if m := sudoDenied.FindStringSubmatch(out); m == nil || m[1] != user {
			problems = append(problems, "unrecognised "+name+" -l output")
			transient = false
			continue
		}
		// Diagnostics can quote the rejected line. Only report a
		// location from the first diagnostic.
		if loc := sudoLocation.FindStringSubmatch(diag); loc != nil {
			messages = append(messages, name+" skips a line at "+loc[1])
		} else if diag != "" {
			messages = append(messages, name+" printed a message")
		}
	}

	if len(seen) == 0 && len(problems) == 0 {
		return fail(mod, check, "could not check "+user+"'s sudo rights because no sudo program was found. Restore sudo on the box, then run keelbox doctor "+e.Cfg.Box)
	}
	if len(problems) > 0 {
		problem := "could not check " + user + "'s sudo rights (" + strings.Join(problems, ", ") + ")"
		if len(grants) == 0 {
			f := fail(mod, check, problem+". Check the policy with "+adminCommand(e, "sudo visudo -c")+", then run keelbox doctor "+e.Cfg.Box)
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
		return warn(mod, check, "every sudo on the box refuses the agent, but "+strings.Join(messages, " and ")+". Run "+adminCommand(e, "sudo visudo -c"))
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

// This is a hint for the owner, never the test of access. Look only at
// simple user lists, not ALL in the host, run-as or command positions.
var sudoSubjects = regexp.MustCompile(`(?m)^[ \t]*([^#,\s]+(?:[ \t]*,[ \t]*[^,\s]+)*)[ \t]+[^=\n]+=`)
var simpleGroup = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func sudoFix(ctx context.Context, e *engine.Env) string {
	user, box := e.Cfg.Users.Agent.Name, e.Cfg.Box
	subjects := map[string]bool{user: true, "ALL": true}
	groups, _ := UserGroups(ctx, e.X, user)
	for _, g := range groups {
		subjects["%"+g] = true
	}
	paths := []string{"/etc/sudoers", "/etc/sudoers-rs"}
	names, _ := e.X.ReadDir("/etc/sudoers.d")
	for _, name := range names {
		if !strings.Contains(name, ".") && !strings.HasSuffix(name, "~") {
			paths = append(paths, "/etc/sudoers.d/"+name)
		}
	}
	var edits, managed, memberships []string
	for _, p := range paths {
		data, err := e.X.ReadFile(p)
		if err != nil {
			continue
		}
		for _, m := range sudoSubjects.FindAllSubmatch(data, -1) {
			for subject := range strings.SplitSeq(string(m[1]), ",") {
				name := strings.TrimSpace(subject)
				if !subjects[name] {
					continue
				}
				// Never suggest deleting the system's %sudo rule.
				if name == "%sudo" || p == agentSudoers {
					if !contains(managed, p) {
						managed = append(managed, p)
					}
					continue
				}
				if group, ok := strings.CutPrefix(name, "%"); ok && simpleGroup.MatchString(group) && !contains(memberships, group) {
					memberships = append(memberships, group)
				}
				if !contains(edits, p) {
					edits = append(edits, p)
				}
			}
		}
	}
	fix := "If you intend to grant unrestricted sudo, set users.agent.permissions: full and run keelbox apply " + box + ". "
	if len(managed) != 0 {
		fix += "For " + strings.Join(managed, ", ") + ", remove the agent's access with keelbox apply " + box
		if len(edits) == 0 {
			return fix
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
		return fix + "Remove the agent from the group with " + adminCommand(e, strings.Join(memberships, " or ")) + ", or edit the rule with " + strings.Join(edits, " or ")
	}
	return fix + "As owner, find and remove the grant with " + adminCommand(e, strings.Join(edits, " or "))
}
