package modules

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

func agentSudoersOurs(data []byte) bool {
	return bytes.HasPrefix(data, []byte("# Managed by keelbox"))
}

func removeAgentSudoers() engine.Step {
	return policyFileStep("agent-no-sudoers", agentSudoers, nil, agentSudoersOurs, nil)
}

// Both sudo and sudo-rs can exit successfully for a denial. Only the
// complete denial for this account is evidence that it has no rules.
var sudoDenied = regexp.MustCompile(`^User (\S+) is not allowed to run sudo on [a-zA-Z0-9_.-]+\.$`)
var sudoAllowed = regexp.MustCompile(`(?ms)^User (\S+) may run the following commands on [a-zA-Z0-9_.-]+:\n([ \t]+.+)$`)
var sudoLocation = regexp.MustCompile(`^(/etc/sudoers[A-Za-z0-9._@+/-]*:\d+):\d+:`)

func verifyAgentSudo(ctx context.Context, e *engine.Env) engine.Finding {
	const mod, check = "permissions", "agent-sudo"
	user := e.Cfg.Users.Agent.Name
	cmd := system.C("sudo", "-n", "-l", "-U", user)
	cmd.Env = []string{"LC_ALL=C"}
	cmd.Timeout = 15 * time.Second
	r, err := e.X.Run(ctx, cmd)
	unknown := func(why string) engine.Finding {
		return fail(mod, check, "could not check "+user+"'s sudo rights ("+why+"). Check the policy with "+adminCommand(e, "sudo visudo -c")+" and retry with sudo env LC_ALL=C "+cmd.String())
	}
	if err != nil || r.ExitCode != 0 {
		return unknown("sudo -l failed")
	}
	out, diag := strings.TrimSpace(r.Stdout), strings.TrimSpace(r.Stderr)
	if out == "" {
		out, diag = diag, ""
	}
	if m := sudoDenied.FindStringSubmatch(out); m != nil && m[1] == user {
		if diag != "" {
			// Diagnostics can include the rejected line. Show only its location.
			detail := "the agent has no sudo now, but sudo skips a line it cannot read"
			if loc := sudoLocation.FindStringSubmatch(diag); loc != nil {
				detail += " at " + loc[1]
			}
			return warn(mod, check, detail+". Run "+adminCommand(e, "sudo visudo -c"))
		}
		return ok(mod, check, "the agent has no sudo")
	}
	// Classic sudo can print matching Defaults before the list. Neither
	// Defaults nor command arguments belong in a notification.
	m := sudoAllowed.FindStringSubmatch(out)
	if m == nil || m[1] != user {
		return unknown("unrecognised sudo -l output")
	}
	commands := sudoCommands(m[2])
	if commands == "" {
		return unknown("unrecognised sudo command list")
	}
	return fail(mod, check, "sudo lists "+commands+" for "+user+". "+sudoFix(ctx, e))
}

// Show the first command word after a run-as list and tags, never its
// arguments. Even an unfamiliar rule is a failure.
var sudoCommand = regexp.MustCompile(`(?m)(?:^|,)[ \t]*(?:\([^)]*\)[ \t]*)?(?:[A-Z_]+:[ \t]*)*(!?(?:ALL\b|sudoedit\b|/[^,\s]+))`)

func sudoCommands(rules string) string {
	var commands []string
	for _, m := range sudoCommand.FindAllStringSubmatch(rules, -1) {
		if !contains(commands, m[1]) {
			commands = append(commands, m[1])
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

func sudoFix(ctx context.Context, e *engine.Env) string {
	user, box := e.Cfg.Users.Agent.Name, e.Cfg.Box
	subjects := map[string]bool{user: true, "ALL": true}
	groups, _ := UserGroups(ctx, e.X, user)
	for _, g := range groups {
		subjects["%"+g] = true
	}
	paths := []string{"/etc/sudoers"}
	names, _ := e.X.ReadDir("/etc/sudoers.d")
	for _, name := range names {
		if !strings.Contains(name, ".") && !strings.HasSuffix(name, "~") {
			paths = append(paths, "/etc/sudoers.d/"+name)
		}
	}
	var edits, managed []string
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
				if name == "%sudo" || p == agentSudoers && agentSudoersOurs(data) {
					if !contains(managed, p) {
						managed = append(managed, p)
					}
				} else if !contains(edits, p) {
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
	return fix + "As owner, find and remove the grant with " + adminCommand(e, strings.Join(edits, " or "))
}
