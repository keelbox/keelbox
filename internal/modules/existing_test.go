package modules

import (
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
)

func TestExistingSSHPorts(t *testing.T) {
	for _, tt := range []struct{ name, config, socket string }{
		{"ports", "port 2222\nport 2022\n", ""},
		{"addresses", "port 22\nlistenaddress [::]:2222\nlistenaddress 0.0.0.0:2022\n", ""},
		{"socket", "port 22\n", "[::]:2222 (Stream) 0.0.0.0:2022 (Stream)\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSim(t)
			s.units["ssh.socket"] = tt.socket != ""
			s.OK("sshd -T", tt.config)
			if tt.socket != "" {
				s.OK("systemctl show -p Listen", "ActiveState=active\nListen="+tt.socket)
			}
			s.OK("ss -Hltunp", "tcp LISTEN 0 128 *:2222 *:*\ntcp LISTEN 0 128 *:2022 *:*\n")
			e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
			e.SSHConnection, e.Facts.InvokingUser = "203.0.113.5 50000 192.0.2.10 3022", "admin"
			inv := inventory.Collect(t.Context(), s)
			if len(inv.Listeners) != 0 {
				t.Errorf("SSH in listener review: %v", inv.Listeners)
			}
			st, err := firewallStep().Check(t.Context(), e)
			if err != nil || !strings.Contains(st.Detail, "2222/tcp") || !strings.Contains(st.Detail, "2022/tcp") || !strings.Contains(st.Detail, "3022/tcp") || strings.Contains(st.Detail, "allow 22/tcp") {
				t.Errorf("plan: %v %v", st, err)
			}
			if _, err := engine.Apply(t.Context(), e, All()); err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{"2022", "2222", "3022"} {
				if !s.Ran("ufw allow "+p+"/tcp") || !strings.Contains(s.content(agentNetRules), "dport "+p+" fib") || !strings.Contains(strings.Join(s.ufwAdded, " "), "port "+p+" proto tcp") {
					t.Errorf("missing SSH protection for %s", p)
				}
			}
		})
	}
}

func TestExistingUnreadableSSH(t *testing.T) {
	s := newSim(t)
	s.Fail("sshd -T")
	e := simEnv(t, s, testConfig(t, ""))
	_, err := engine.Apply(t.Context(), e, All())
	if err == nil || !strings.Contains(err.Error(), "sshd -T") || s.Ran("ufw allow") || s.Ran("ufw default") {
		t.Fatalf("applied with unknown SSH ports: %v", err)
	}
}

func TestExistingLoginPolicy(t *testing.T) {
	for _, rule := range []string{"allowusers root", "denyusers adm*", "allowgroups operators", "denygroups sudo", "allowusers admin@198.51.100.0/24"} {
		t.Run(rule, func(t *testing.T) {
			s := newSim(t)
			e := simEnv(t, s, testConfig(t, ""))
			e.SSHConnection, e.Facts.InvokingUser = overPublic, "root"
			s.OK("sshd -T -C user=admin", "port 22\n"+rule+"\n")
			before := s.Paths()
			_, err := engine.Apply(t.Context(), e, All())
			if err == nil || !strings.Contains(err.Error(), "admin") || !strings.Contains(err.Error(), "/etc/ssh/") || !slices.Equal(before, s.Paths()) || s.Ran("apt-get") {
				t.Errorf("policy %s: %v, sshd changed %t", rule, err, s.has(sshdDropIn))
			}
		})
	}
}

func TestExistingBootstrapAccess(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	s.AddFile(BootstrapSudoers[0], "ubuntu ALL=(ALL) NOPASSWD:ALL\n", 0440)
	for _, u := range []string{"root", "ubuntu", "root"} {
		applyVia(t, e, overPublic, u)
		if s.has(sshdDropIn) || s.Ran("usermod --lock") || !s.has(BootstrapSudoers[0]) {
			t.Errorf("%s apply removed first access before admin connected", u)
		}
	}
	applyVia(t, e, overPublic, "admin")
	if !s.has(sshdDropIn) || !s.Ran("usermod --lock") || s.has(BootstrapSudoers[0]) {
		t.Error("admin login did not finish hardening")
	}
	s.OK("sshd -T -C user=admin", "port 22\nallowusers admin@203.0.113.5\n")
	e.SSHConnection = "192.0.2.77 55443 192.0.2.10 22"
	if _, err := engine.Apply(t.Context(), e, All()); err == nil {
		t.Error("other computer bypassed policy on rerun")
	}
}

func TestExistingUFW(t *testing.T) {
	for _, rule := range []string{"limit 22/tcp", "deny 22/tcp", "allow from 203.0.113.5 to any port 22 proto tcp"} {
		t.Run(rule, func(t *testing.T) {
			s := newSim(t)
			s.OK("ufw status verbose", "Status: active\nLogging: on (high)\nDefault: deny (incoming), deny (outgoing), deny (routed)\n22/tcp LIMIT IN Anywhere\n")
			s.ufwAdded = []string{"ufw " + rule}
			e := simEnv(t, s, testConfig(t, ""))
			e.SSHConnection, e.Facts.InvokingUser = overPublic, "admin"
			_, err := engine.Apply(t.Context(), e, All())
			if err == nil || !strings.Contains(err.Error(), "ufw") || s.Ran("ufw allow") || s.Ran("ufw default") || s.Ran("ufw --force") || s.Ran("ufw logging") || s.Ran("apt-get") {
				t.Errorf("changed a tuned firewall or installed before checking it: %v", err)
			}
		})
	}
}

func TestExistingSecondFactorReview(t *testing.T) {
	s := newSim(t)
	s.OK("sshd -T", "port 22\nauthenticationmethods publickey,keyboard-interactive:pam\n")
	for _, it := range impactOf(t, s, "") {
		if it.Gate && strings.Contains(it.Detail, "second factor") && strings.Contains(it.Detail, "keyboard-interactive") {
			return
		}
	}
	t.Fatal("no marked warning for second factor")
}

func TestExistingLogDriver(t *testing.T) {
	for _, driver := range []string{"loki", "journald", "json-file"} {
		original := []byte(`{"log-driver":"` + driver + `","log-opts":{"tag":"owner"}}`)
		data, changed, err := mergeDaemonJSON(dockerDaemon, original)
		if err != nil || changed || string(data) != string(original) {
			t.Errorf("driver %s overwritten: %s %v", driver, data, err)
		}
	}
}

func TestExistingInboundUFW(t *testing.T) {
	for _, tc := range []struct {
		rule string
		stop bool
	}{
		{"limit 22/tcp", false},
		{"allow from 203.0.113.0/24 to any port 22 proto tcp", false},
		{"deny 22/tcp", true},
		{"allow from 198.51.100.0/24 to any port 22 proto tcp", true},
		{"deny in on eth0 to any port 22", true},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			s := newSim(t)
			s.OK("ufw status verbose", "Status: active\nLogging: on (high)\nDefault: deny (incoming), allow (outgoing), deny (routed)\n")
			s.ufwAdded = []string{"ufw " + tc.rule}
			e := simEnv(t, s, testConfig(t, "host: {firewall: {public_ssh: lan}}\n"))
			_, err := engine.Apply(t.Context(), e, All())
			if (err != nil) != tc.stop || (tc.stop && s.Ran("apt-get")) || s.Ran("ufw allow 22/") || s.Ran("ufw allow from") || s.Ran("ufw allow in on tailscale0") == tc.stop || s.Ran("ufw delete") || s.Ran("ufw default") || s.Ran("ufw --force") || s.Ran("ufw logging") {
				t.Fatalf("owner policy %q: %v, rules %v", tc.rule, err, s.ufwAdded)
			}
		})
	}
}

func TestExistingRequiredFactor(t *testing.T) {
	for _, user := range []string{"admin", "agent"} {
		s := newSim(t)
		e := simEnv(t, s, testConfig(t, ""))
		e.Cfg.Users.Agent.SSHAuthorizedKeys = []string{adminKey}
		e.Adopt = true
		s.OK("sshd -T -C user="+user, "authenticationmethods publickey,keyboard-interactive:pam\n")
		if _, err := engine.Apply(t.Context(), e, All()); err == nil || !strings.Contains(err.Error(), user) || s.Ran("apt-get") {
			t.Fatalf("required factor for %s: %v", user, err)
		}
	}
}

func TestExistingPortsCloseAndVerify(t *testing.T) {
	s := newSim(t)
	s.OK("systemctl show -p Listen", "ActiveState=active\nListen=[::]:2222 (Stream) [::]:2022 (Stream)\n")
	e := simEnv(t, s, testConfig(t, ""))
	applyVia(t, e, strings.Replace(overPublic, " 22", " 2222", 1), "admin")
	s.tailscale = "Running"
	applyVia(t, e, strings.Replace(overTailnet, " 22", " 2222", 1), "admin")
	st, _ := ReadPublicSSHStatus(s)
	if !slices.Equal(st.Ports, []int{2022, 2222}) || st.State != "closed" || !s.Ran("ufw delete allow 2222/tcp") || !s.Ran("ufw delete allow 2022/tcp") {
		t.Fatalf("close: %+v rules %v", st, s.ufwAdded)
	}
	s.ufwAdded = append(s.ufwAdded, "ufw allow 2022/tcp comment 'keelbox ssh'")
	if f := publicSSHFinding(e, "public-ssh-firewall"); !strings.Contains(f.Detail, "2022/tcp") {
		t.Fatalf("missed drift: %v", f)
	}
}

func TestExistingAllowUsersFix(t *testing.T) {
	s := newSim(t)
	const file = "/etc/ssh/sshd_config.d/00-owner.conf"
	s.AddFile(file, "Match Address 203.0.113.0/24\n AllowUsers ubuntu\n", 0644)
	s.OK("sshd -T -C user=admin,host=203.0.113.5,addr=203.0.113.5,laddr=192.0.2.10,lport=22", "allowusers ubuntu\n")
	e := simEnv(t, s, testConfig(t, ""))
	if err := CheckAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "AllowUsers ubuntu admin") {
		t.Errorf("missing correction: %v", err)
	}
}

func TestExistingAlternativeFactor(t *testing.T) {
	s := newSim(t)
	s.OK("sshd -T -C user=admin", "authenticationmethods publickey,keyboard-interactive:pam publickey\n")
	e := simEnv(t, s, testConfig(t, ""))
	if err := CheckAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "--adopt") {
		t.Fatalf("unmarked change: %v", err)
	}
	e.Adopt = true
	if err := CheckAccess(t.Context(), e); err != nil {
		t.Fatal(err)
	}
}

func TestExistingUnreadableSocket(t *testing.T) {
	for _, state := range []string{"", "ActiveState=active\nListen=garbage (Stream)", "ActiveState=activating"} {
		s := newSim(t)
		s.OK("systemctl show -p Listen", state)
		e := simEnv(t, s, testConfig(t, ""))
		if err := CheckAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "ssh.socket") {
			t.Errorf("state %q: %v", state, err)
		}
	}
}

func TestExistingInactiveOutboundDeny(t *testing.T) {
	s := newSim(t)
	s.AddFile("/etc/default/ufw", "DEFAULT_OUTPUT_POLICY=\"DROP\"\n", 0644)
	if err := CheckAccess(t.Context(), simEnv(t, s, testConfig(t, ""))); err == nil || !strings.Contains(err.Error(), "outgoing") {
		t.Fatalf("inactive firewall: %v", err)
	}
}

func TestExistingFailureBeforeAdminLogin(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	e.Facts.InvokingUser = "root"
	s.AddFile(BootstrapSudoers[0], "ubuntu ALL=(ALL) NOPASSWD:ALL\n", 0440)
	s.AddFile(dockerDaemon, "invalid json", 0644)
	_, err := engine.Apply(t.Context(), e, All())
	if err == nil || !strings.Contains(err.Error(), dockerDaemon) || s.has(sshdDropIn) || s.Ran("usermod --lock") || !s.has(BootstrapSudoers[0]) {
		t.Fatalf("bootstrap access on failure: %v", err)
	}
}

func TestExistingPortAfterListenerChange(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	applyVia(t, e, overPublic, "admin")
	s.OK("systemctl show -p Listen", "ActiveState=active\nListen=[::]:2222 (Stream)\n")
	if f := publicSSHFinding(e, "ssh-listening"); f.Level != engine.LevelFail || !strings.Contains(f.Detail, "2222/tcp") {
		t.Errorf("unmanaged listener: %+v", f)
	}
	applyVia(t, e, overPublic, "admin")
	if !s.ufw["ssh"] || !s.Ran("ufw allow 2222/tcp") {
		t.Fatal("lost the active session port during a change")
	}
}

func TestLoginWithoutSession(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	s.OK("sshd -T", "port 22\nallowusers admin@203.0.113.0/24\n")
	s.OK("sshd -T -C user=admin", "port 22\ndenyusers *\n")
	applyVia(t, e, "", "ubuntu")
	if f := publicSSHFinding(e, "access-check"); f.Level == engine.LevelWarn {
		t.Error(f)
	}
	s.OK("sshd -T", "port 22\nallowusers ubuntu@203.0.113.0/24\n")
	if err := CheckAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "admin@ADDRESS") {
		t.Errorf("An omitted admin needs a source-specific fix. Got %v.", err)
	}
	s.OK("sshd -T -C user=admin", "allowusers ubuntu@203.0.113.0/24\n")
	e.SSHConnection = overPublic
	if err := CheckAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "admin@203.0.113.5") {
		t.Errorf("Expected a source-specific fix. Got %v.", err)
	}
}

func TestApplyingAsAgent(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	e.Facts.InvokingUser = e.Cfg.Users.Agent.Name
	if err := CheckAccess(t.Context(), e); err == nil || !strings.Contains(err.Error(), "--ssh-user admin") || strings.Contains(err.Error(), "root") {
		t.Errorf("Expected an admin login hint. Got %v.", err)
	}
	e.Cfg.Users.Agent.Permissions = "full"
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	if s.has(sshdDropIn) {
		t.Error("The agent did not prove the admin login.")
	}
}

func TestAgentMissingFromAllowUsers(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	e.Cfg.Users.Agent.SSHAuthorizedKeys = []string{adminKey}
	s.OK("sshd -T -C user=agent", "allowusers admin@203.0.113.5\n")
	_, items := engine.Impact(t.Context(), e, All(), inventory.Collect(t.Context(), s))
	if !slices.ContainsFunc(items, func(i engine.ImpactItem) bool {
		return !i.Gate && i.Subject != "access check" && strings.Contains(i.Detail, "agent@203.0.113.5")
	}) {
		t.Errorf("Review omitted the agent login warning.")
	}
	applyVia(t, e, overPublic, "admin")
	for _, checks := range [][]engine.Finding{AfterApplyChecks(t.Context(), e), engine.Doctor(t.Context(), e, All())} {
		if !slices.ContainsFunc(checks, func(f engine.Finding) bool {
			return f.Level == engine.LevelWarn && strings.Contains(f.Detail, "agent@203.0.113.5")
		}) {
			t.Error("Expected a warning about agent access.")
		}
	}
	s.OK("sshd -T -C user=admin", "allowusers agent\n")
	if err := CheckAccess(t.Context(), e); err == nil {
		t.Error("An admin refusal must still stop apply.")
	}
}
