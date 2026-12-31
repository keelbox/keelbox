package modules

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/system"
	"go.yaml.in/yaml/v3"
)

func accountPath(role string) string { return "/etc/keelbox/" + role + ".account" }

func accountRecord(u system.User) string {
	return fmt.Sprintf("# Managed by keelbox. Account name and UID.\n%s %d\n", u.Name, u.UID)
}

// Only root's records count. In particular neither a marked block in a
// user's home nor a failed apply for some other login proves ownership.
func readAccountRecord(e *engine.Env, role string) (record string, present bool) {
	return rootRecord(e, accountPath(role))
}

func rootRecord(e *engine.Env, p string) (record string, present bool) {
	st, err := e.X.Stat(p)
	if err != nil || !st.Exists {
		return "", err != nil // an unreadable record must not trigger the legacy fallback
	}
	if st.Owner != "root" || !st.IsRegular || st.Mode&0022 != 0 {
		return "", true
	}
	data, err := e.X.ReadFile(p)
	if err != nil {
		return "", true
	}
	return string(data), true
}

func managedAccount(e *engine.Env, role string, u system.User) bool {
	if record, present := readAccountRecord(e, role); present {
		return record == accountRecord(u) || role == "admin" && record == provider.BootstrapAdmin(u.Name)
	}
	// Older releases kept the names in root's applied config.
	raw, present := rootRecord(e, ConfigPath)
	if !present {
		// 0.7.0 wrote these exact files as root before the logbook step.
		// Never fall back from a conflicting or unreadable record.
		if role == "admin" {
			data, _ := rootRecord(e, adminSudoers)
			return data == sudoRule(oldAdminRuleHeader, u.Name)
		}
		sshd, _ := rootRecord(e, sshdDropIn)
		sudoers, _ := rootRecord(e, agentSudoers)
		return sshd == sshdConfig(u.Name) || sudoers == sudoRule(agentRuleHeader, u.Name)
	}
	if !strings.HasPrefix(raw, appliedHeader) {
		return false
	}
	// A later release can reject unrelated settings in an older copy.
	var old struct {
		Box   string
		Users struct {
			Admin, Agent struct{ Name string }
		}
	}
	if yaml.Unmarshal([]byte(raw), &old) != nil || old.Box != e.Cfg.Box {
		return false
	}
	return role == "admin" && old.Users.Admin.Name == u.Name || role == "agent" && old.Users.Agent.Name == u.Name
}

// Account approval covers the identity and both complete files (including
// key restrictions). Only fingerprints and printable comments leave the box.
func reviewKeys(e *engine.Env, role string, u system.User) (detail, approval string) {
	h := sha256.New()
	fmt.Fprintf(h, "%q %s %q %d %d %q\n", e.Cfg.Box, role, u.Name, u.UID, u.GID, u.Home)
	var labels, problems []string
	for _, file := range []string{"authorized_keys", "authorized_keys2"} {
		path := u.Home + "/.ssh/" + file
		data, err := system.ReadData(e.FS(u.Name), path, 256<<10)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			problems = append(problems, "Cannot read "+plain.Line(path)+" as "+u.Name+". Check it with sudo namei -l ~"+u.Name+"/.ssh/"+file)
			continue
		}
		fmt.Fprintf(h, "%s %d\n", file, len(data))
		h.Write(data)
		invalid := false
		for line := range strings.SplitSeq(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(provider.AuthorizedLine(line))
			if len(fields) < 2 {
				invalid = true
				continue
			}
			fp := (provider.HostKey{Type: fields[0], Blob: fields[1]}).Fingerprint()
			if fp == "invalid key" {
				invalid = true
				continue
			}
			labels = append(labels, strings.TrimSpace(file+" "+fp+" "+plain.Line(strings.Join(fields[2:], " "))))
		}
		if invalid {
			problems = append(problems, "Unrecognised key line. Review it with sudo -u "+u.Name+" ssh-keygen -lf ~"+u.Name+"/.ssh/"+file)
		}
	}
	if len(problems) > 0 {
		return strings.Join(append(labels, problems...), ". "), ""
	}
	if len(labels) == 0 {
		labels = append(labels, "none in authorized_keys or authorized_keys2")
	}
	return "Existing SSH keys: " + strings.Join(labels, ", "), "SHA256:" + base64.RawStdEncoding.EncodeToString(h.Sum(nil))
}

func accountReview(ctx context.Context, e *engine.Env, role string, a config.Account) *engine.ImpactItem {
	u, err := e.X.LookupUser(a.Name)
	if errors.Is(err, system.ErrNoUser) {
		return nil
	}
	field := "users." + role
	alternative := "kb-" + role
	for alternative == e.Cfg.Users.Admin.Name || alternative == e.Cfg.Users.Agent.Name {
		alternative += "2"
	}
	it := &engine.ImpactItem{Group: engine.ImpactChanges, Module: "host", Subject: a.Name, Account: role, Gate: true,
		Hint: "Choose another name with " + field + ".name: " + alternative}
	if err != nil {
		it.Detail = "Cannot check this account. Run getent passwd " + a.Name
		return it
	}
	if u.UID == 0 || role == "agent" && u.UID == e.AdminUser().UID {
		it.Detail = "Account " + a.Name + " shares the root or admin UID."
		return it
	}
	if managedAccount(e, role, u) {
		return nil
	}
	keys, approval := reviewKeys(e, role, u)
	it.Reuse = approval
	it.Detail = fmt.Sprintf("Existing %s account %s (UID %d). keelbox has no record of creating or approving it. Keys outside the managed block stay. ", role, u.Name, u.UID)
	if role == "admin" || e.Cfg.AgentSudo() {
		it.Detail += "Everyone with access gets passwordless sudo for every command. "
	}
	if role == "agent" {
		it.Detail += "Agents get this account's access. "
		if groups, err := UserGroups(ctx, e.X, u.Name); err == nil && len(groups) > 0 {
			it.Detail += "Groups: " + plain.Line(strings.Join(groups, ", ")) + ". "
			var privileged []string
			for _, g := range privilegedGroups {
				if contains(groups, g) {
					privileged = append(privileged, g)
				}
			}
			if len(privileged) > 0 {
				it.Detail += "These groups can give root access: " + strings.Join(privileged, ", ") + ". "
			}
		} else {
			it.Detail += "Cannot list groups. Check id -nG " + u.Name + ". "
		}
		it.Detail += "Current sudo check: " + verifyAgentSudo(ctx, e).Detail + ". "
		if f := systemDockerAccess(ctx, e); f.Level != engine.LevelOK {
			it.Detail += f.Detail + ". "
		}
	}
	it.Detail += keys
	if approval != "" {
		it.Gate = a.ReuseExisting != approval
		it.Hint = "To accept, set " + field + ".reuse_existing: " + approval + ". " + it.Hint
	}
	return it
}

func accountReviews(ctx context.Context, e *engine.Env) []engine.ImpactItem {
	var items []engine.ImpactItem
	if it := accountReview(ctx, e, "admin", e.Cfg.Users.Admin); it != nil {
		items = append(items, *it)
	}
	if it := accountReview(ctx, e, "agent", e.Cfg.Users.Agent.Account); it != nil {
		items = append(items, *it)
	}
	return items
}

// CheckAccounts precedes even a detached run and the SSH key record.
func CheckAccounts(ctx context.Context, e *engine.Env) error {
	var reasons []string
	for _, it := range accountReviews(ctx, e) {
		if it.Gate {
			reasons = append(reasons, it.Detail+". "+it.Hint)
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	return fmt.Errorf("%s\nA missing account record is expected after an unfinished setup. Review each login on a terminal with keelbox up %s", strings.Join(reasons, "\n"), e.Cfg.Box)
}

func accountCheckStep() engine.Step {
	return engine.Step{Name: "account-review", Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
		if err := CheckAccounts(ctx, e); err != nil {
			return engine.Pending("%s", err), nil
		}
		return engine.Converged(), nil
	}, Apply: CheckAccounts}
}
