package modules

import (
	"context"
	"strings"

	"github.com/keelbox/keelbox/internal/engine"
)

// A bootstrap sudoers file is a passwordless sudo rule a person added only
// so keelbox could set the machine up, at
// /etc/sudoers.d/90-keelbox-bootstrap. Once the admin account works it is a
// second way to root without a password, so apply removes it and doctor
// fails while it is there (docs/adr/0049-password-sudo-over-ssh.md).

// BootstrapSudoers are the bootstrap sudoers files keelbox knows.
var BootstrapSudoers = []string{"/etc/sudoers.d/90-keelbox-bootstrap"}

// BootstrapSudoersStep is the step that removes them.
const BootstrapSudoersStep = "bootstrap-sudoers"

// bootstrapPresent lists the bootstrap sudoers files there now, with the
// accounts each names.
func bootstrapPresent(e *engine.Env) (paths, users []string) {
	for _, p := range BootstrapSudoers {
		if st, err := e.X.Stat(p); err != nil || !st.Exists {
			continue
		}
		paths = append(paths, p)
		data, _ := e.X.ReadFile(p)
		for _, l := range strings.Split(string(data), "\n") {
			f := strings.Fields(l)
			if len(f) >= 2 && !strings.HasPrefix(f[0], "#") && !strings.HasPrefix(f[0], "Defaults") && !contains(users, f[0]) {
				users = append(users, f[0])
			}
		}
	}
	return paths, users
}

// bootstrapDetail is what the files do, in words.
func bootstrapDetail(paths, users []string) string {
	who := "an account"
	if len(users) > 0 {
		who = strings.Join(users, ", ")
	}
	return strings.Join(paths, ", ") + ", which gives " + who + " sudo without a password"
}

func needsBootstrap(e *engine.Env, users []string) bool {
	user := e.Cfg.Target.SSH.User
	return user != e.Cfg.Users.Admin.Name && contains(users, user)
}

// Only remove the bootstrap grant after the admin logs in and uses sudo.
func bootstrapSudoersStep() engine.Step {
	return engine.Step{
		Name: BootstrapSudoersStep, NeedsAdminSSH: true,
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			paths, users := bootstrapPresent(e)
			if len(paths) == 0 || needsBootstrap(e, users) {
				return engine.Converged(), nil
			}
			return engine.Pending("remove %s", bootstrapDetail(paths, users)), nil
		},
		Apply: func(ctx context.Context, e *engine.Env) error {
			paths, _ := bootstrapPresent(e)
			if err := requireAdmin(e); err != nil {
				return err
			}
			for _, p := range paths {
				if err := e.X.Remove(p); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// verifyBootstrapSudoers fails while a bootstrap sudoers file is there.
func verifyBootstrapSudoers(e *engine.Env) engine.Finding {
	paths, users := bootstrapPresent(e)
	if len(paths) == 0 {
		return ok("host", "bootstrap-sudo", "no passwordless sudo left from setting the box up")
	}
	fix := "To remove it, " + adminApply(e)
	if needsBootstrap(e, users) {
		fix = switchLogin(e)
	}
	return fail("host", "bootstrap-sudo", "bootstrap access remains in "+bootstrapDetail(paths, users)+". "+fix)
}
