package modules

import (
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/provider"
)

func TestExistingAccountNeedsSeparateConsent(t *testing.T) {
	for _, name := range []string{"admin", "agent"} {
		t.Run(name, func(t *testing.T) {
			s := newSim(t)
			s.AddUser(name, 1001)
			s.groups[name] = nil
			if name == "agent" {
				s.groups["lxd"] = []string{name}
				s.AddFile("/etc/sudoers.d/80-local", "agent ALL=(root) NOPASSWD: ALL\n", 0440)
				s.OK("(as agent) test -w /var/run/docker.sock", "")
			}
			file := "/home/" + name + "/.ssh/authorized_keys"
			s.AddFile(file, "command=\"private argument\" ssh-ed25519 YWJj previous owner\n", 0600)
			s.AddFile(file+"2", "ssh-ed25519 YWJj other computer\n", 0600)
			for _, p := range []string{file, file + "2"} {
				s.Files[p].Owner, s.Files[p].Group = name, name
			}
			e := simEnv(t, s, testConfig(t, ""))
			e.Adopt = true
			before := s.Paths()
			_, err := engine.Apply(t.Context(), e, []engine.Module{Host{}})
			if err == nil || s.Ran("apt-get") || !slices.Equal(before, s.Paths()) {
				t.Fatalf("reused %s or changed the box before consent: %v", name, err)
			}
			details := []string{"users." + name + ".reuse_existing:", "users." + name + ".name:", "SHA256:ungWv48Bz+pBQUDeXa4iI7ADYaOWF3qctBD/YfIAFa0", "previous owner", "other computer"}
			if name == "agent" {
				details = append(details, "lxd", "root access", "/etc/sudoers.d/80-local", "/var/run/docker.sock")
			} else {
				details = append(details, "passwordless sudo")
			}
			for _, want := range details {
				if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private argument") {
					t.Errorf("need %q without key options: %v", want, err)
				}
			}
		})
	}
}

func TestInheritedGrantStopsApply(t *testing.T) {
	const policy = "/etc/sudoers.d/80-build"
	for _, tc := range []struct{ grant, fix string }{
		{"sudoers", "sudo visudo -f " + policy},
		{"sudo", "sudo gpasswd -d agent sudo"},
		{"docker", "sudo gpasswd -d agent docker"},
		{"lxd", "sudo gpasswd -d agent lxd"},
		{"disk", "sudo gpasswd -d agent disk"},
		{"incus-admin", "sudo gpasswd -d agent incus-admin"},
		{"socket", "/var/run/docker.sock"},
	} {
		t.Run(tc.grant, func(t *testing.T) {
			s := newSim(t)
			e := applied(t, s, "manual")
			e.Cfg = testConfig(t, permissionsYAML("manual")+"runtime: {docker: false}\n")
			switch tc.grant {
			case "sudoers":
				s.AddFile(policy, "agent ALL=(root) NOPASSWD: ALL\n", 0440)
			case "socket":
				s.OK("(as agent) test -w /var/run/docker.sock", "")
			default:
				s.groups[tc.grant] = []string{"agent"}
			}
			s.Calls = nil
			_, err := engine.Apply(t.Context(), e, All())
			if err == nil || !strings.Contains(err.Error(), tc.fix) || s.Ran("gpasswd") || s.Ran("(as agent) /home/agent/.local/bin/claude") {
				t.Fatalf("apply did not stop before agents with %q: %v", tc.fix, err)
			}
			for _, f := range engine.Doctor(t.Context(), e, All()) {
				if f.Level == engine.LevelFail && strings.Contains(f.Detail, tc.fix) {
					return
				}
			}
			t.Errorf("doctor missed %s", tc.grant)
		})
	}
}

func TestAccountConsentIsSpecificAndSurvivesRetry(t *testing.T) {
	s := newSim(t)
	s.AddUser("admin", 1001)
	s.AddUser("agent", 1002)
	s.groups["agent"] = nil
	e := simEnv(t, s, testConfig(t, ""))
	review := accountReviews(t.Context(), e)
	if len(review) != 2 || review[0].Reuse == review[1].Reuse || !strings.Contains(review[0].Detail, "passwordless sudo") {
		t.Fatalf("review %+v", review)
	}
	e.Cfg.Users.Admin.ReuseExisting = review[0].Reuse
	e.Cfg.Users.Agent.ReuseExisting = review[0].Reuse
	if err := CheckAccounts(t.Context(), e); err == nil || !strings.Contains(err.Error(), "users.agent.name") || strings.Contains(err.Error(), "users.admin.name") {
		t.Fatalf("shared approval: %v", err)
	}
	e.Cfg.Users.Agent.ReuseExisting = review[1].Reuse
	if err := CheckAccounts(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	file := "/home/admin/.ssh/authorized_keys"
	s.AddFile(file, "# >>> keelbox keys >>>\nssh-ed25519 YWJj new-owner\x1b[31m\n# <<< keelbox keys <<<\n", 0644)
	if err := CheckAccounts(t.Context(), e); err == nil || !strings.Contains(err.Error(), `new-owner\x1b[31m`) || strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("missed key change: %v", err)
	}
	s.Files[file].Target = "/etc/shadow"
	if it := accountReviews(t.Context(), e)[0]; !it.Gate || it.Reuse != "" || !strings.Contains(it.Detail, "Cannot read") {
		t.Fatalf("followed link: %+v", it)
	}
	delete(s.Files, file)
	if _, err := engine.Apply(t.Context(), e, []engine.Module{Host{}}); err != nil {
		t.Fatal(err)
	}
	// No logbook or config copy yet. A retry uses root's account records.
	e.Cfg = testConfig(t, "")
	if err := CheckAccounts(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	s.AddUser("admin", 1031)
	if err := CheckAccounts(t.Context(), e); err == nil {
		t.Fatal("another UID inherited consent")
	}
}

func TestLegacyAccountNamesAndBootstrap(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	for _, role := range []string{"admin", "agent"} {
		delete(s.Files, accountPath(role))
	}
	if err := CheckAccounts(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	original := s.content(ConfigPath)
	s.AddFile(ConfigPath, strings.TrimPrefix(original, appliedHeader), 0600)
	if err := CheckAccounts(t.Context(), e); err == nil {
		t.Fatal("an ordinary config was treated as an earlier apply")
	}
	s.AddFile(ConfigPath, original, 0600)
	e.Cfg.Users.Admin.Name = "ubuntu"
	if err := CheckAccounts(t.Context(), e); err == nil {
		t.Fatal("old config accepted another account")
	}
	s.AddFile(accountPath("admin"), provider.BootstrapAdmin("ubuntu"), 0600)
	if err := CheckAccounts(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	s.Files[accountPath("admin")].Owner = "ubuntu"
	if err := CheckAccounts(t.Context(), e); err == nil {
		t.Fatal("accepted a user-written account record")
	}
}

func TestLegacyAccountsWithDisabledRemoteControl(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	for _, role := range []string{"admin", "agent"} {
		delete(s.Files, accountPath(role))
	}
	// 0.7.0 did not check the directory when Remote Control was off.
	old := *e.Cfg
	old.Sessions.RemoteControl = config.RemoteControl{Enabled: new(false), Directory: "../work"}
	save := func() {
		t.Helper()
		data, err := old.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		s.AddFile(ConfigPath, appliedHeader+string(data), 0600)
	}
	save()
	if _, err := config.Parse(s.Files[ConfigPath].Data, ConfigPath); err == nil || !strings.Contains(err.Error(), "sessions.remote_control.directory") {
		t.Fatalf("expected the new directory check, got %v", err)
	}
	if err := CheckOutbound(t.Context(), e); err != nil {
		t.Error(err)
	}
	if err := CheckAccounts(t.Context(), e); err != nil {
		t.Error(err)
	}
	old.Host.Firewall.Outbound = config.InternetOnly
	save()
	if err := CheckOutbound(t.Context(), e); err == nil || !strings.Contains(err.Error(), "keelbox network testbox --open") {
		t.Errorf("lost the applied limit: %v", err)
	}
	s.Files[ConfigPath].Owner = "agent"
	if err := CheckAccounts(t.Context(), e); err == nil {
		t.Error("accepted a user-written config")
	}
	save()
	s.Files[ConfigPath].Data = append(s.Files[ConfigPath].Data, "broken: [\n"...)
	if err := CheckAccounts(t.Context(), e); err == nil {
		t.Error("accepted malformed YAML")
	}
}

func TestGrantOnFirstApplyStopsBeforeAgentLogin(t *testing.T) {
	s := newSim(t)
	s.AddFile("/etc/sudoers.d/ci", "agent ALL=(root) NOPASSWD: ALL\n", 0440)
	e := simEnv(t, s, testConfig(t, ""))
	e.Cfg.Users.Agent.SSHAuthorizedKeys = []string{adminKey}
	e.Adopt = true
	if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), "sudo visudo -f /etc/sudoers.d/ci") ||
		s.has("/home/agent/.ssh/authorized_keys") || s.Ran("loginctl enable-linger agent") || s.Ran("(as agent) curl") || !s.has("/etc/sudoers.d/ci") {
		t.Fatalf("grant missed or removed: %v", err)
	}
	delete(s.Files, "/etc/sudoers.d/ci")
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatalf("retry after owner fixed the rule: %v", err)
	}
}

func TestGrantAddedAfterHostSetupStopsAgents(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(t.Context(), e, []engine.Module{Host{}}); err != nil {
		t.Fatal(err)
	}
	s.OK("(as agent) test -w /var/run/docker.sock", "")
	s.Calls = nil
	if _, err := engine.Apply(t.Context(), e, []engine.Module{Agents{}}); err == nil || !strings.Contains(err.Error(), "sudo setfacl") || s.Ran("(as agent) curl") {
		t.Fatalf("agent install proceeded: %v", err)
	}
}

func TestPrivilegedAgentBinariesStayStoppedDuringChecks(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "manual")
	s.groups["lxd"] = []string{"agent"}
	e.AcceptImpact = true
	s.Calls = nil
	engine.Plan(t.Context(), e, All())
	engine.Doctor(t.Context(), e, All())
	if s.Ran("(as agent) /home/agent/.local/bin/claude") || s.Ran("(as agent) /home/agent/.local/bin/codex") {
		t.Fatal("ran an agent binary to check its version despite privileged access")
	}
}

func TestImpactConsentPreservesLocalGrants(t *testing.T) {
	s := newSim(t)
	e := applied(t, s, "auto")
	e.AcceptImpact = true
	s.groups["docker"] = []string{"agent"}
	s.Calls = nil
	if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), "sudo gpasswd -d agent docker") || s.Ran("gpasswd") {
		t.Fatalf("impact consent changed a local grant: %v", err)
	}
}

func TestUnfinishedLegacyAccounts(t *testing.T) {
	s := newSim(t)
	s.AddUser("admin", 1001)
	s.AddUser("agent", 1002)
	e := simEnv(t, s, testConfig(t, ""))
	s.AddFile(adminSudoers, sudoRule(oldAdminRuleHeader, "admin"), 0440)
	s.AddFile(sshdDropIn, sshdConfig("agent"), 0644)
	if err := CheckAccounts(t.Context(), e); err != nil {
		t.Errorf("legacy evidence refused: %v", err)
	}
	for _, path := range []string{adminSudoers, sshdDropIn} {
		s.Files[path].Owner = "agent"
		err := CheckAccounts(t.Context(), e)
		if err == nil || !strings.Contains(err.Error(), "unfinished setup") || !strings.Contains(err.Error(), "keelbox up testbox") {
			t.Errorf("user-written %s: %v", path, err)
		}
		s.Files[path].Owner = "root"
	}
	s.AddFile(sshdDropIn, sshdConfig("another"), 0644)
	if err := CheckAccounts(t.Context(), e); err == nil || !strings.Contains(err.Error(), "users.agent") || strings.Contains(err.Error(), "users.admin") {
		t.Errorf("wrong role: %v", err)
	}
}

func TestConfiguredSSHUserKeepsAccess(t *testing.T) {
	s := newSim(t)
	cfg := testConfig(t, "target: {provider: ssh, ssh: {host: example.org, user: ubuntu}}\n")
	shipped, _, err := provider.ShipConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e := simEnv(t, s, shipped)
	s.AddFile(BootstrapSudoers[0], "ubuntu ALL=(ALL) NOPASSWD:ALL\n", 0440)
	applyVia(t, e, overPublic, "ubuntu")
	applyVia(t, e, overPublic, "admin")
	if s.Ran("usermod --lock") || !s.has(BootstrapSudoers[0]) || !s.has(sshdDropIn) {
		t.Errorf("lost the configured login or skipped hardening")
	}
	var detail string
	for _, f := range engine.Doctor(t.Context(), e, All()) {
		detail += " " + f.Detail
	}
	if !strings.Contains(detail, "target.ssh.user: admin") {
		t.Errorf("no instructions for switching the login")
	}
	e.Cfg.Target.SSH.User = "admin"
	applyVia(t, e, overPublic, "admin")
	if !s.Ran("usermod --lock --expiredate 1 ubuntu") || s.has(BootstrapSudoers[0]) {
		t.Error("bootstrap login still enabled after switching")
	}
}

func TestLocalSSHDoctor(t *testing.T) {
	s := newSim(t)
	s.AddFile(BootstrapSudoers[0], "ubuntu ALL=(ALL) NOPASSWD:ALL\n", 0440)
	e := simEnv(t, s, testConfig(t, ""))
	applyVia(t, e, "", "ubuntu")
	for _, check := range []string{"ssh-password-auth", "ssh-root-login", "bootstrap-sudo", "cloud-user-locked", "sshd-hardening", "bootstrap-sudoers"} {
		f := publicSSHFinding(e, check)
		if !strings.Contains(f.Detail, "another computer") || !strings.Contains(f.Detail, "keelbox apply testbox") {
			t.Errorf("%s: %s", check, f.Detail)
		}
	}
}

func TestStagedSSHPort(t *testing.T) {
	cfg := testConfig(t, "target: {provider: ssh, ssh: {host: example.org, user: ubuntu, port: 2222}}\nhost: {firewall: {allow: [{port: 22}]}}\n")
	shipped, _, err := provider.ShipConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	data, err := shipped.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	local, err := config.Parse(data, "staged.yaml")
	if err != nil || local.Target.SSH.User != "ubuntu" || local.Target.SSH.Port != 2222 {
		t.Fatalf("staged login or port lost: %v", err)
	}
}
