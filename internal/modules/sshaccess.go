package modules

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/system"
)

func sshPorts(ctx context.Context, e *engine.Env) ([]int, error) {
	_, ports, err := system.SSHSettings(ctx, e.X, e.SSHConnection)
	return ports, err
}

func sshPortList(ports []int) string {
	var list []string
	for _, p := range ports {
		list = append(list, strconv.Itoa(p)+"/tcp")
	}
	return strings.Join(list, ", ")
}

func adminApply(e *engine.Env) string {
	return "from another computer as " + e.Cfg.Users.Admin.Name + ", run keelbox apply " + e.Cfg.Box
}

func switchLogin(e *engine.Env) string {
	return "Set target.ssh.user: " + e.Cfg.Users.Admin.Name + ". Then " + adminApply(e)
}

// Proof belongs to this run, never the logbook or a previous laptop.
func requireAdmin(e *engine.Env) error {
	_, _, ok := parseSSHConnection(e.SSHConnection)
	if ok && e.Facts.InvokingUser == e.Cfg.Users.Admin.Name {
		return nil
	}
	return engine.Defer("confirm a new SSH login as %s from another computer with keelbox apply %s", e.Cfg.Users.Admin.Name, e.Cfg.Box)
}

// CheckAccess checks the current login independently of the owner's
// decision about restricting other networks.
func CheckAccess(ctx context.Context, e *engine.Env) error {
	_, err := checkAccess(ctx, e)
	return err
}

// CheckApplyAccess also requires consent before staging a detached apply
// and again before the host module makes changes.
func CheckApplyAccess(ctx context.Context, e *engine.Env) error {
	plan, err := checkAccess(ctx, e)
	if err != nil {
		return err
	}
	return plan.consent(ctx, e)
}

func checkAccess(ctx context.Context, e *engine.Env) (ufwPlan, error) {
	eff, ports, err := system.SSHSettings(ctx, e.X, e.SSHConnection)
	if err != nil {
		return ufwPlan{}, err
	}
	if e.Facts.InvokingUser == e.Cfg.Users.Agent.Name && !e.Cfg.AgentSudo() {
		return ufwPlan{}, fmt.Errorf("%s would lose its own sudo access. Run keelbox apply %s --ssh-user %s", e.Facts.InvokingUser, e.Cfg.Box, e.Cfg.Users.Admin.Name)
	}
	// An optional second factor and a new UFW restriction need separate
	// entries in the same review. Still stop for any hard refusal.
	var loginErr error
	if eff != "" {
		loginErr = checkLogins(ctx, e, eff)
		var consent *AccessConsent
		if loginErr != nil && !errors.As(loginErr, &consent) {
			return ufwPlan{}, loginErr
		}
	}
	if e.Cfg.FirewallEnabled() {
		persistent := []string{"iptables-persistent", "netfilter-persistent"}
		for _, name := range persistent {
			if slices.Contains(e.Cfg.Host.Packages, name) {
				return ufwPlan{}, fmt.Errorf("%s in host.packages conflicts with ufw. Remove that entry or set host.firewall.enabled: false and remove host.firewall.allow. Then run keelbox apply %s", name, e.Cfg.Box)
			}
		}
		have, err := engine.InstalledPackages(ctx, e, persistent)
		if err != nil {
			return ufwPlan{}, err
		}
		installed := slices.DeleteFunc(persistent, func(name string) bool { return !have[name] })
		if len(installed) > 0 {
			names := strings.Join(installed, " ")
			return ufwPlan{}, fmt.Errorf("installing ufw would remove %s and stop loading your saved firewall rules. To keep them, set host.firewall.enabled: false and remove host.firewall.allow. Otherwise back up the rules and run sudo apt remove %s yourself. Then run keelbox apply %s", names, names, e.Cfg.Box)
		}
		plan, err := firewallPlan(ctx, e, ports)
		if err != nil {
			plan.reported = true
			return plan, err
		}
		return plan, loginErr
	}
	return ufwPlan{}, loginErr
}

// AccessConsent marks a change the owner can accept at the impact review.
// A refusal to admit the connecting client always stops apply.
type AccessConsent struct{ message string }

func (c *AccessConsent) Error() string { return c.message }

func accessReview(e *engine.Env) string {
	if e.SSHConnection != "" {
		return ""
	}
	return " Review all changes with keelbox plan " + e.Cfg.Box + " --impact."
}

func hasSecondFactor(methods string) bool {
	return strings.Contains(methods, ",") || strings.Contains(methods, "keyboard-interactive")
}

func checkLogins(ctx context.Context, e *engine.Env, global string) error {
	review, err := loginPolicy(ctx, e, global)
	if err != nil {
		return err
	}
	if !e.Adopt && !e.AcceptImpact {
		factor := review.factor
		if methods := inventory.ParseSSHD(global).AuthenticationMethods; hasSecondFactor(methods) {
			factor = methods
		}
		if factor != "" {
			if st, err := sshdStep(e.Cfg.Users.Agent.Name).Check(ctx, e); err != nil || !st.OK {
				return &AccessConsent{fmt.Sprintf("key-only SSH would switch off a second factor (AuthenticationMethods %s).%s To accept this change, run keelbox apply %s --adopt", factor, accessReview(e), e.Cfg.Box)}
			}
		}
	}
	return nil
}

func accessCheckStep() engine.Step {
	return engine.Step{
		Name: "access-check",
		Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
			p, err := checkAccess(ctx, e)
			// Doctor names the firewall fault once. A login fault has no
			// other report.
			reported := p.reported || err == nil && p.cut != ""
			return engine.Status{OK: p.cut == "" || e.Adopt || e.AcceptImpact, Detail: p.cut, ReportedByVerify: reported}, err
		},
		Apply: CheckApplyAccess,
	}
}

type loginReview struct {
	factor, agentWarning string
}

// Only a real SSH session supplies the addresses for Match. At the console
// and in scheduled checks, consider just the global settings.
func loginPolicy(ctx context.Context, e *engine.Env, global string) (loginReview, error) {
	var review loginReview
	client, server, remote := parseSSHConnection(e.SSHConnection)
	if !remote && e.SSHConnection != "" {
		return review, fmt.Errorf("invalid SSH session addresses. Reconnect with keelbox apply %s", e.Cfg.Box)
	}
	admin, agent := e.Cfg.Users.Admin, e.Cfg.Users.Agent
	users := []string{admin.Name}
	if len(agent.SSHAuthorizedKeys)+len(agent.SSHAuthorizedKeyFiles) > 0 {
		users = append(users, agent.Name)
	}
	for _, user := range users {
		out, login := global, user
		if remote {
			login += " from " + client
			spec := fmt.Sprintf("user=%s,host=%s,addr=%s,laddr=%s,lport=%s", user, client, client, server, strings.Fields(e.SSHConnection)[3])
			var err error
			out, err = system.SSHDConfig(ctx, e.X, "-C", spec)
			if err != nil || strings.TrimSpace(out) == "" {
				return review, fmt.Errorf("cannot check login for %s. Check sudo sshd -T -C %s", user, spec)
			}
		}
		d := inventory.ParseSSHD(out)
		if hasSecondFactor(d.AuthenticationMethods) {
			review.factor = d.AuthenticationMethods
		}
		if err := review.checkLoginLists(ctx, e, user, client, out); err != nil {
			return review, err
		}
		if !d.PubkeyAuth || (d.AuthenticationMethods != "" && d.AuthenticationMethods != "any" && !contains(strings.Fields(d.AuthenticationMethods), "publickey")) {
			return review, fmt.Errorf("SSH for %s requires more than a public key or disables it. keelbox uses batch SSH. In /etc/ssh/sshd_config or its matching include, set PubkeyAuthentication yes and AuthenticationMethods publickey for that login, then sudo sshd -t && sudo systemctl reload ssh", login)
		}
	}
	return review, nil
}

func (review *loginReview) checkLoginLists(ctx context.Context, e *engine.Env, user, client, out string) error {
	lists := map[string][]string{}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 1 {
			lists[f[0]] = append(lists[f[0]], f[1:]...)
		}
	}
	groups := []string{user}
	if len(lists["allowgroups"])+len(lists["denygroups"]) > 0 {
		_, err := e.X.LookupUser(user)
		if err == nil {
			groups, err = UserGroups(ctx, e.X, user)
		}
		if err != nil && !errors.Is(err, system.ErrNoUser) {
			return fmt.Errorf("cannot read groups for %s. Check id -nG %s", user, user)
		}
		if user == e.Cfg.Users.Admin.Name {
			groups = append(groups, "sudo")
		} else if e.Adopt && !e.Cfg.AgentSudo() {
			groups = slices.DeleteFunc(groups, func(g string) bool { return g == "sudo" || g == "docker" })
		}
	}
	login := user
	if client != "" {
		login += " from " + client
	}
	for _, key := range []string{"DenyUsers", "AllowUsers", "DenyGroups", "AllowGroups"} {
		patterns := lists[strings.ToLower(key)]
		if len(patterns) == 0 {
			continue
		}
		byGroup := strings.HasSuffix(key, "Groups")
		scoped := !byGroup && slices.ContainsFunc(patterns, func(p string) bool { return strings.Contains(p, "@") })
		matched := ""
		for _, pattern := range patterns {
			if client == "" && key == "AllowUsers" {
				// A listed user might be admitted from a different source.
				pattern, _, _ = strings.Cut(pattern, "@")
			}
			if byGroup {
				for _, g := range groups {
					if sshPattern(pattern, g) {
						matched = pattern
					}
				}
			} else if sshUserPattern(pattern, user, client) {
				matched = pattern
			}
		}

		if strings.HasPrefix(key, "Deny") {
			if matched != "" && len(patterns) == 1 {
				return fmt.Errorf("SSH refuses %s. Remove the line %s %s in %s if that login should work, then sudo sshd -t && sudo systemctl reload ssh", login, key, matched, loginFile(e, key, matched))
			}
			if matched != "" {
				return fmt.Errorf("SSH refuses %s. Remove %q from %s in %s, then sudo sshd -t && sudo systemctl reload ssh", login, matched, key, loginFile(e, key, matched))
			}
		} else if matched == "" {
			add := user
			if byGroup && len(groups) > 0 {
				add = groups[0]
			}
			if scoped && client == "" {
				add += "@ADDRESS (replace ADDRESS with the permitted source)"
			} else if scoped {
				add += "@" + client
			}
			msg := fmt.Sprintf("SSH refuses %s. To allow that login, extend the line in %s to %s %s %s, then run sudo sshd -t && sudo systemctl reload ssh", login, loginFile(e, key, patterns[0]), key, strings.Join(patterns, " "), add)
			if key == "AllowUsers" && user == e.Cfg.Users.Agent.Name {
				review.agentWarning = msg
				continue
			}
			return errors.New(msg)
		}
	}
	return nil
}

// sshd -T reports effective values, without filenames. Name the source
// only for an unambiguous match in Ubuntu's main file and usual includes.
func loginFile(e *engine.Env, key, pattern string) string {
	const main = "/etc/ssh/sshd_config"
	const fallback = main + " or its matching include"
	files := []string{main}
	dir := main + ".d"
	names, _ := e.X.ReadDir(dir)
	for _, name := range names {
		if strings.HasSuffix(name, ".conf") {
			files = append(files, dir+"/"+name)
		}
	}
	var found string
	for _, file := range files {
		data, _ := e.X.ReadFile(file)
		for line := range strings.SplitSeq(string(data), "\n") {
			line, _, _ = strings.Cut(line, "#")
			fields := strings.Fields(strings.ReplaceAll(line, "=", " "))
			if len(fields) > 1 && strings.EqualFold(fields[0], key) && slices.Contains(fields[1:], pattern) {
				if found != "" {
					return fallback
				}
				found = file
			}
		}
	}
	if found == "" {
		return fallback
	}
	return found
}

// OpenSSH's wildcards are * and ? (no shell character classes).
func sshPattern(pattern, value string) bool {
	pattern = strings.NewReplacer(`\`, `\\`, "[", `\[`).Replace(pattern)
	ok, _ := path.Match(pattern, value)
	return ok
}

func sshUserPattern(pattern, user, client string) bool {
	name, hosts, scoped := strings.Cut(pattern, "@")
	if !sshPattern(name, user) {
		return false
	}
	if !scoped {
		return true
	}
	if client == "" {
		return false
	}
	addr, _ := netip.ParseAddr(client)
	found := false
	for h := range strings.SplitSeq(hosts, ",") {
		host, neg := strings.CutPrefix(h, "!")
		prefix, _ := netip.ParsePrefix(host)
		if sshPattern(host, client) || prefix.Contains(addr) {
			if neg {
				return false
			}
			found = true
		}
	}
	return found
}
