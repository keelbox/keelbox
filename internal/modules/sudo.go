package modules

import (
	"context"
	"errors"
	"io/fs"
	"regexp"
	"strconv"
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

// Doctor and apply compare the account's policy with the groups its
// running processes hold. A systemd unit can add groups at startup.
func verifyAgentSudo(ctx context.Context, e *engine.Env) engine.Finding {
	subjects, unreadable := sudoersSubjects(e.X)
	f := sudoPolicy(ctx, e, subjects)
	groups, complete := retainedGroups(ctx, e, subjects)
	if len(unreadable) == 0 && complete && len(groups) == 0 {
		return f
	}
	var details []string
	if f.Level == engine.LevelOK {
		f.Level, f.Flaky = engine.LevelWarn, true
	} else {
		details = append(details, f.Detail)
	}
	for _, p := range unreadable {
		path := commandPath(p)
		details = append(details, "Doctor could not read "+path+". Check the path with "+adminCommand(e, "sudo namei -l "+path))
	}
	if !complete {
		details = append(details, "Doctor could not check the groups of all the agent's running processes. Retry with keelbox doctor "+e.Cfg.Box)
	}
	if len(groups) > 0 {
		f.Level, f.Flaky = engine.LevelFail, false
		user := e.Cfg.Users.Agent.Name
		details = append(details, "Running processes for "+user+" hold the "+verb(len(groups), "group ", "groups ")+strings.Join(groups, ", ")+", which the account does not have. "+
			"If this persists after reboot, check Group= and SupplementaryGroups= in systemd units with User="+user+". Run keelbox reboot "+e.Cfg.Box)
	}
	f.Detail = strings.Join(details, ". ")
	return f
}

// Ubuntu can install both implementations. They can read different policies
// and disagree even on a rule in the same file (ADR 0118).
func sudoPolicy(ctx context.Context, e *engine.Env, subjects []sudoSubject) engine.Finding {
	const mod, check = "permissions", "agent-sudo"
	user := e.Cfg.Users.Agent.Name
	seen := make(map[system.FileID]bool)
	var grants, problems, messages, checks []string
	checkPolicy := func(bin string) {
		cmd := "sudo visudo -c"
		switch bin {
		case "/usr/bin/sudo.ws":
			cmd = "sudo visudo.ws -c"
		case "/usr/bin/sudo-rs", "/usr/lib/cargo/bin/sudo":
			if st, err := system.FollowStat(e.X, "/usr/bin/visudo-rs"); err == nil && st.Exists && !st.IsDir && st.Mode&0o111 != 0 {
				cmd = "sudo visudo-rs -c"
			}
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
		cmd.Env = []string{"LC_ALL=C.UTF-8", "LANGUAGE="}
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
		return fail(mod, check, strings.Join(grants, ". ")+". "+sudoFix(ctx, e, subjects))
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
var sudoSubjects = regexp.MustCompile(`(?m)^[ \t]*((?:#\d+|[^#,\s][^,\s]*)(?:[ \t]*,[ \t]*[^,\s]+)*)[ \t]+[^=\n]+=`)
var sudoUserAlias = regexp.MustCompile(`(?m)^[ \t]*User_Alias[ \t]+((?:#\d+|[^#\n])+)`)
var simpleGroup = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

type sudoSubject struct{ name, path string }

func sudoersSubjects(x system.Executor) (subjects []sudoSubject, unreadable []string) {
	const dir = "/etc/sudoers.d"
	paths := []string{"/etc/sudoers", "/etc/sudoers-rs"}
	names, err := x.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		unreadable = append(unreadable, dir)
	}
	for _, name := range names {
		if strings.Contains(name, ".") || strings.HasSuffix(name, "~") {
			continue
		}
		p := dir + "/" + name
		st, err := system.FollowStat(x, p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			unreadable = append(unreadable, p)
		} else if st.IsRegular {
			paths = append(paths, p)
		}
	}
	for _, p := range paths {
		data, err := x.ReadFile(p)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				unreadable = append(unreadable, p)
			}
			continue
		}
		body := strings.ReplaceAll(string(data), "\\\n", " ")
		add := func(list string) {
			for subject := range strings.SplitSeq(list, ",") {
				name := strings.Trim(strings.TrimSpace(subject), `"`)
				subjects = append(subjects, sudoSubject{name, p})
			}
		}
		for _, m := range sudoSubjects.FindAllStringSubmatch(body, -1) {
			add(m[1])
		}
		for _, m := range sudoUserAlias.FindAllStringSubmatch(body, -1) {
			for alias := range strings.SplitSeq(m[1], ":") {
				_, list, ok := strings.Cut(alias, "=")
				if ok {
					add(list)
				}
			}
		}
	}
	return subjects, unreadable
}

func sudoFix(ctx context.Context, e *engine.Env, policy []sudoSubject) string {
	user, box := e.Cfg.Users.Agent.Name, e.Cfg.Box
	subjects := map[string]bool{user: true, "ALL": true}
	if account, err := e.X.LookupUser(user); err == nil {
		subjects["#"+strconv.Itoa(account.UID)] = true
	}
	if ids, err := system.Output(ctx, e.X, system.C("id", "-G", user)); err == nil {
		for gid := range strings.FieldsSeq(ids) {
			subjects["%#"+gid] = true
		}
	}
	groups, _ := UserGroups(ctx, e.X, user)
	for _, g := range groups {
		subjects["%"+g] = true
	}
	primary, err := system.Output(ctx, e.X, system.C("id", "-gn", user))
	var edits, managed, memberships []string
	var sudoGroup string
	for _, subject := range policy {
		name, p := subject.name, subject.path
		if !subjects[name] {
			continue
		}
		// Never suggest deleting the system's %sudo rule.
		if name == "%sudo" {
			sudoGroup = p
			continue
		}
		if p == agentSudoers {
			if data, err := e.X.ReadFile(p); err == nil && managedRule(string(data), agentRuleHeader) {
				if !contains(managed, p) {
					managed = append(managed, p)
				}
				continue
			}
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
	if sudoGroup != "" || len(memberships) > 0 {
		reboot = ". After removing the group membership, run keelbox reboot " + box
	}
	fix := "If you intend to grant unrestricted sudo, set users.agent.permissions: full and run keelbox apply " + box + ". "
	if sudoGroup != "" {
		fix += "For %sudo in " + sudoGroup + ", remove the membership with " + adminCommand(e, groupRemoval(ctx, e, "sudo"))
		if len(edits) == 0 && len(managed) == 0 {
			return fix + reboot
		}
		fix += ". "
	}
	if len(managed) != 0 {
		fix += "For " + strings.Join(managed, ", ") + ", remove the agent's access with keelbox apply " + box
		if len(edits) == 0 {
			return fix + reboot
		}
		fix += ". "
	}
	if len(edits) == 0 {
		return fix + "Doctor could not identify the file. Search for the rule with " +
			adminCommand(e, "sudo grep -rnsE '=|^[@#]include' /etc/sudoers /etc/sudoers-rs /etc/sudoers.d") + ", then edit the file you find with sudo visudo -f FILE"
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
