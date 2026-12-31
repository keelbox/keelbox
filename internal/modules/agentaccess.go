package modules

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// Treat these memberships as privileged even when the corresponding
// daemon is stopped or its package is not managed by keelbox.
var privilegedGroups = []string{"sudo", "admin", "root", "docker", "lxd", "incus-admin", "disk", "libvirt", "wheel"}

func groupRemoval(ctx context.Context, e *engine.Env, group string) string {
	name := e.Cfg.Users.Agent.Name
	primary, err := system.Output(ctx, e.X, system.C("id", "-gn", name))
	fix := "sudo gpasswd -d " + name + " " + group
	if err != nil || primary == "" {
		fix = "id -gn " + name
	} else if primary == group {
		private := "kb-" + name[:min(len(name), 28)]
		fix = "sudo groupadd " + private + " && sudo usermod -g " + private + " " + name
	}
	return fix
}

func agentGroups(ctx context.Context, e *engine.Env) engine.Finding {
	const mod, check = "permissions", "agent-groups"
	name := e.Cfg.Users.Agent.Name
	groups, err := UserGroups(ctx, e.X, name)
	if err != nil || len(groups) == 0 {
		return fail(mod, check, "Cannot list groups for "+name+". Check "+adminCommand(e, "id -nG "+name))
	}
	var grants []string
	for _, group := range privilegedGroups {
		if !contains(groups, group) {
			continue
		}
		fix := groupRemoval(ctx, e, group)
		grants = append(grants, name+" is in the "+group+" group. Remove that access with "+adminCommand(e, fix))
	}
	if len(grants) > 0 {
		return fail(mod, check, strings.Join(grants, ". ")+". To clear running sessions, run keelbox reboot "+e.Cfg.Box)
	}
	return ok(mod, check, name+" has no privileged group membership checked by keelbox")
}

// Linux requires write permission to connect to a Unix stream socket.
// Check it with the agent's credentials, including ACLs, without relying
// on the Docker client, daemon status or the agent's Docker config.
func systemDockerAccess(ctx context.Context, e *engine.Env) engine.Finding {
	const mod, check, socket = "runtime", "docker-system-socket", "/var/run/docker.sock"
	name := e.Cfg.Users.Agent.Name
	cmd := system.As(name, "test", "-w", socket)
	cmd.Dir = "/"
	r, err := e.X.Run(ctx, cmd)
	if err == nil {
		fix := "sudo setfacl -m u:" + name + ":--- " + socket
		if st, err := system.FollowStat(e.X, socket); err == nil && st.Owner == name {
			fix = "sudo chown root " + socket + " && " + fix
		}
		return fail(mod, check, name+" can write "+socket+". Access to the system Docker socket gives root. Correct the socket policy and revoke access now with "+adminCommand(e, fix))
	}
	if r.ExitCode != 1 || r.Stderr != "" {
		return fail(mod, check, "Cannot check "+name+"'s access to "+socket+". Check "+adminCommand(e, "sudo -u "+name+" test -w "+socket))
	}
	return ok(mod, check, name+" has no write access to "+socket)
}

func agentAccess(ctx context.Context, e *engine.Env) []engine.Finding {
	if e.Cfg.AgentSudo() {
		return nil
	}
	return []engine.Finding{verifyAgentSudo(ctx, e), agentGroups(ctx, e), systemDockerAccess(ctx, e)}
}

// A root check, before the agent's keys and user manager and again after
// package installation, before any vendor CLI or Remote Control step.
func agentAccessStep() engine.Step {
	check := func(ctx context.Context, e *engine.Env) error {
		// The first plan can precede useradd.
		if _, err := e.X.LookupUser(e.Cfg.Users.Agent.Name); errors.Is(err, system.ErrNoUser) {
			return nil
		}
		var failures []string
		for _, f := range agentAccess(ctx, e) {
			if f.Level == engine.LevelFail {
				failures = append(failures, f.Detail)
			}
		}
		if len(failures) > 0 {
			return errors.New(strings.Join(failures, ". "))
		}
		return nil
	}
	return engine.Step{Name: "agent-access", VerifiedSeparately: true, Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
		if err := check(ctx, e); err != nil {
			return engine.Pending("apply stops: %s", err), nil
		}
		return engine.Converged(), nil
	}, Apply: check}
}

const adminRuleHeader = "# Managed by keelbox. The admin has passwordless sudo.\n"
const oldAdminRuleHeader = "# Managed by keelbox. The admin account has no password, so sudo cannot ask for one.\n"
const agentRuleHeader = "# Managed by keelbox: users.agent.permissions is full.\n"

func sudoRule(header, name string) string {
	return header + name + " ALL=(ALL:ALL) NOPASSWD:ALL\n"
}

// A familiar filename alone does not confer ownership. Preserve a local
// rule (including additions to a managed file) unless explicitly adopted.
func managedRule(data string, header string) bool {
	if header == adminRuleHeader && strings.HasPrefix(data, oldAdminRuleHeader) {
		header = oldAdminRuleHeader
	}
	name, _, ok := strings.Cut(strings.TrimPrefix(data, header), " ")
	return ok && simpleGroup.MatchString(name) && data == sudoRule(header, name)
}

func sudoersStep(step, path, header, user string, remove bool) engine.Step {
	s := engine.FileStep(step, engine.File{Path: path, Mode: 0440, Content: []byte(sudoRule(header, user)), Validate: visudo(path)})
	if remove {
		s = absentStep(step, path)
	}
	apply := s.Apply
	s.Apply = func(ctx context.Context, e *engine.Env) error {
		st, err := e.X.Stat(path)
		if err != nil {
			return fmt.Errorf("cannot check %s. Run sudo namei -l %s", path, path)
		}
		if st.Exists && !e.Adopt {
			data, err := e.X.ReadFile(path)
			if err != nil || !st.IsRegular || st.Owner != "root" || !managedRule(string(data), header) {
				return fmt.Errorf("%s contains a local sudo rule. Review and remove the grant with %s", path, adminCommand(e, "sudo visudo -f "+path))
			}
		}
		return apply(ctx, e)
	}
	return s
}
