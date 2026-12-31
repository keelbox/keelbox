package modules

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/inventory"
	"github.com/keelbox/keelbox/internal/system"
)

func installedBox(t *testing.T) (*sim, *engine.Env) {
	t.Helper()
	s := newSim(t)
	s.AddFile("/proc/self/mountinfo", "1 2 3 / / rw", 0444)
	s.AddFile("/usr/bin/rootlesskit", "", 0755)
	s.AddFile(simSelf, "ELF Managed by keelbox", 0o755)
	stageNotify(s)
	s.AddFile("/run/keelbox/backup.credentials", credsSecret, 0600)
	s.AddFile("/run/keelbox/backup.password", passSecret, 0600)
	e := simEnv(t, s, testConfig(t, gitYAML+`    limits: {cpu: 75%, memory: 70%}
host:
  power: {sleep: never}
  firewall:
    allow: [{port: 8080, from: lan}]
sessions: {remote_control: {enabled: true}}
`+backupYAML+notifyConfig))
	if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
		t.Fatalf("apply: %v %+v", err, res.Failed)
	}
	return s, e
}

// Cover both direct file steps (even unmarked files) and files inside
// custom steps. A new managed path needs an explicit remove or keep rule.
func TestUninstallRulesCoverApply(t *testing.T) {
	s, e := installedBox(t)
	rules := removalRules(e)
	check := func(file string) {
		if _, ok := rules[file]; !ok {
			t.Errorf("no uninstall rule for %s", file)
		}
	}
	for _, m := range All() {
		for _, step := range m.Steps(e) {
			if f := step.File; f != nil {
				check(f.Path)
			}
			if b := step.Block; b != nil && b.ID != "keys" && b.ID != "sessions" && b.ID != "path" {
				t.Errorf("new block %s needs an uninstall test", b.ID)
			}
		}
	}
	for file, f := range s.Files {
		if strings.Contains(string(f.Data), "Managed by keelbox") && file != simSelf && !strings.HasPrefix(file, engine.Originals+"/") {
			check(file)
		}
	}
}

func TestUninstallResumesAndKeepsEdits(t *testing.T) {
	s, e := installedBox(t)
	s.units["ssh.service"] = true
	rc := "/home/agent/.bashrc"
	s.Files[rc].Data = append(s.Files[rc].Data, "my line\n"...)
	s.Files[uuLocalFile].Data = append(s.Files[uuLocalFile].Data, "// mine\n"...)
	s.AddFile("/home/agent/projects/app/work", "precious", 0600)
	s.AddFile("/etc/systemd/system/keelbox-extra.service", "# Managed by keelbox\n", 0644)
	s.AddFile("/etc/ssh/sshd_config.d/other.conf", "other", 0644)
	s.ufwAdded = append(s.ufwAdded, "ufw allow from 10.0.0.0/8 to any port 443 proto tcp comment 'mine'")
	plan := func() *RemovalPlan {
		t.Helper()
		p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	before, ufw := maps.Clone(s.Files), slices.Clone(s.ufwAdded)
	p := plan()
	for _, want := range []string{uuLocalFile + " (edited", sshdDropIn, "keelbox-watch.timer", "allow from 192.168.0.0/16 to any port 8080 proto tcp", "Leave\n"} {
		if !strings.Contains(p.String(), want) {
			t.Errorf("missing %s in %s", want, p)
		}
	}
	refused := errors.New("no second login")
	if err := p.Run(t.Context(), e, func() error { return refused }); !errors.Is(err, refused) || !maps.Equal(before, s.Files) {
		t.Fatal("plan or refused proof made changes", err)
	}
	calls := 0
	err := p.Run(t.Context(), e, func() error {
		calls++
		if calls == 2 {
			if !s.has(sshdDropIn) || s.has(unitDir+"keelbox-watch.timer") || s.has(agentNetRules) {
				t.Fatal("wrong order")
			}
			return refused
		}
		return nil
	})
	if !errors.Is(err, refused) {
		t.Fatalf("stopped early: %v", err)
	}
	for range 2 {
		if err := plan().Run(t.Context(), e, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{BinaryPath, sshdDropIn, agentNetUnit, dockerGuardUnit, claudeHooksFile, CodexRequirements, PrimerPath, "/home/agent/.codex/AGENTS.md", "/home/agent/.config/tmux/keelbox.conf"} {
		if s.has(file) {
			t.Errorf("%s remains", file)
		}
	}
	for _, file := range []string{"/etc/systemd/system/keelbox-extra.service", "/etc/ssh/sshd_config.d/other.conf", adminSudoers, uuLocalFile, dockerDaemon, "/home/agent/projects/app/work", "/home/agent/.config/systemd/user/docker.service"} {
		if !s.has(file) {
			t.Errorf("lost %s", file)
		}
	}
	if s.has(sysctlFile) || s.content(rc) != "my line\n" || !strings.Contains(s.content("/home/admin/.ssh/authorized_keys"), adminKey) {
		t.Errorf("wrong contents %q", s.content(rc))
	}
	if !s.units["docker.service"] || !s.units["tailscaled.service"] || s.units[agentNetName] || s.units["keelbox-watch.timer"] || !s.ufw["ssh"] || !s.ufw["enable"] || !slices.Equal(s.ufwAdded, ufw) || s.units["masked:sleep.target"] {
		t.Fatalf("units or UFW: %v %v", s.units, s.ufwAdded)
	}
	if !s.Ran("systemctl reload ssh.service") || s.Ran("systemctl restart ssh.service") {
		t.Fatal("SSH must reload, not restart")
	}
}

// Each case fails at its own step only, with every other step working.
func TestUninstallRollsBackAccess(t *testing.T) {
	keys := "/home/admin/.ssh/authorized_keys"
	for _, tc := range []struct {
		fail, cmd string
		proofs    int
	}{
		{"sudoers", "visudo -c", 2},
		{"sshd config", "sshd -t", 2},
		{"reload", "systemctl reload ssh.service", 2},
		{"login", "", 3},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			s, e := installedBox(t)
			s.units["ssh.service"] = true
			p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "rescue", RemoveAgent: true})
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{sshdDropIn: s.content(sshdDropIn), adminSudoers: s.content(adminSudoers), keys: s.content(keys)}
			reloads, removed := 0, false
			s.OnFunc("systemctl reload ssh.service", func(c system.Cmd) (system.Result, error) {
				reloads++
				removed = removed || !s.has(sshdDropIn) && !s.has(adminSudoers)
				if tc.fail == "reload" && reloads == 1 {
					return failed(c)
				}
				return res("")
			})
			if tc.cmd != "" && tc.fail != "reload" {
				s.OnFunc(tc.cmd, func(c system.Cmd) (system.Result, error) {
					if s.has(sshdDropIn) {
						return res("") // the settings pass until keelbox's own go
					}
					removed = removed || !s.has(adminSudoers)
					return failed(c)
				})
			}
			proofs := 0
			err = p.Run(t.Context(), e, func() error {
				proofs++
				if proofs == 3 {
					if !s.Ran("visudo -c") || !s.Ran("sshd -t") || reloads != 1 {
						t.Error("the last login check came before the new settings were live")
					}
					return errors.New("lost login")
				}
				return nil
			})
			if err == nil || proofs != tc.proofs || !removed {
				t.Fatalf("err %v, proofs %d, removed %v", err, proofs, removed)
			}
			for file, data := range want {
				if s.content(file) != data {
					t.Errorf("%s not put back: %q", file, s.content(file))
				}
			}
			// The files put back count only once sshd reads them.
			if last := map[bool]int{true: 2, false: 1}[tc.cmd == "" || tc.fail == "reload"]; reloads != last {
				t.Errorf("%d reloads, want %d", reloads, last)
			}
			if _, ok := s.Users["agent"]; !ok || s.Ran("userdel") {
				t.Error("deleted the account although SSH failed")
			}
		})
	}
}

// deletions answers the two commands that delete, in the agent's name.
func deletions(s *sim, home string, find func(string) bool) *[]string {
	var ran []string
	s.OnFunc("(as agent) rootlesskit ", func(c system.Cmd) (system.Result, error) {
		ran = append(ran, c.Args[0])
		stuck := false
		for file := range s.Files {
			in := strings.HasPrefix(file, home+"/")
			if c.Args[0] == "rm" {
				in = file == c.Args[len(c.Args)-1] || strings.HasPrefix(file, c.Args[len(c.Args)-1]+"/")
			}
			switch {
			case !in:
			case find != nil && find(file):
				stuck = true
			default:
				delete(s.Files, file)
			}
		}
		if stuck {
			return failed(c)
		}
		return res("")
	})
	return &ran
}

func TestUninstallAgent(t *testing.T) {
	for _, home := range []bool{false, true} {
		s, e := installedBox(t)
		s.units["ssh.service"] = true
		u := e.AgentUser()
		s.AddFile(u.Home+"/projects/work", "precious", 0600)
		s.AddFile(u.Home+"/.local/share/docker/volumes/db", "db", 0600)
		s.agentProcs = []string{"tmux", "claude"}
		s.OnFunc("systemctl disable --now keelbox-agent-net.service", func(c system.Cmd) (system.Result, error) {
			if len(s.agentProcs) > 0 {
				t.Error("network limits went while the agent ran")
			}
			return s.run(c)
		})
		s.OnFunc("userdel agent", func(c system.Cmd) (system.Result, error) {
			if s.has(agentNetRules) || s.has(sshdDropIn) {
				t.Error("the account went before the network rules and SSH")
			}
			return s.run(c)
		})
		ran := deletions(s, u.Home, nil)
		for range 2 {
			p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin", RemoveAgent: true, RemoveHome: home})
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := s.Users["agent"]; ok {
				if got := strings.Contains(p.String(), "belong to user ID "+strconv.Itoa(u.UID)); got == home {
					t.Errorf("warning about the bare user ID, remove-home=%v: %s", home, p)
				}
				if strings.Contains(p.String(), "no record of creating") {
					t.Error("keelbox created this account")
				}
			} else if !home && !strings.Contains(p.String(), "/home/agent (its account is gone)") {
				t.Errorf("did not name the home left behind: %s", p)
			}
			if err = p.Run(t.Context(), e, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
		}
		if _, ok := s.Users["agent"]; ok || s.has(u.Home) == home || s.has(u.Home+"/projects/work") == home {
			t.Errorf("account or home wrong, remove-home=%v", home)
		}
		if home && !slices.Equal(*ran, []string{"rm", "find"}) || !home && len(*ran) > 0 {
			t.Errorf("deleted with %v", *ran)
		}
	}
}

// Rootless Docker's data goes first, so a failure there costs no project,
// and a retry after the owner's fix finishes.
func TestUninstallHomeRetries(t *testing.T) {
	for _, stuck := range []string{"/.local/share/docker/volumes/db", "/pgdata/base"} {
		s, e := installedBox(t)
		home := e.AgentUser().Home
		s.AddFile(home+"/projects/work", "precious", 0600)
		s.AddFile(home+stuck, "db", 0600)
		s.OnFunc("(as agent) find /home/agent -xdev -mindepth 1 -maxdepth 1", func(system.Cmd) (system.Result, error) {
			return res("pgdata\nx\x1b[2J\n")
		})
		fail := true
		deletions(s, home, func(f string) bool { return fail && f == home+stuck })
		run := func() error {
			p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin", RemoveAgent: true, RemoveHome: true})
			if err != nil {
				t.Fatal(err)
			}
			return p.Run(t.Context(), e, func() error { return nil })
		}
		docker := strings.Contains(stuck, "docker")
		for range 2 {
			err := run()
			if err == nil || !strings.Contains(err.Error(), "remain") || !strings.Contains(err.Error(), "with sudo ") || strings.Contains(err.Error(), "\x1b") {
				t.Fatalf("%s: %v", stuck, err)
			}
			if !docker && !strings.Contains(err.Error(), "pgdata") {
				t.Errorf("did not name what remains: %v", err)
			}
			if _, ok := s.Users["agent"]; !ok || s.has(home+"/projects/work") != docker {
				t.Fatalf("%s: account %v", stuck, ok)
			}
			if s.has(sshdDropIn) || s.has(agentNetRules) {
				t.Fatal("deletion must come last")
			}
		}
		fail = false
		if err := run(); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.Users["agent"]; ok || s.has(home) {
			t.Fatal("retry did not finish")
		}
	}
}

func TestUninstallWaitsForAgent(t *testing.T) {
	wait, poll := agentStopWait, agentStopPoll
	defer func() { agentStopWait, agentStopPoll = wait, poll }()
	agentStopWait, agentStopPoll = 200*time.Millisecond, time.Millisecond
	for _, tc := range []struct {
		name  string
		after int // how many looks still find a process; -1 is for ever
		boom  bool
		want  string
	}{
		{"ends late", 3, false, ""},
		{"never ends", -1, false, "claude (501), redis (502), cron job (640)"},
		{"cannot tell", 0, true, "could not list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, e := installedBox(t)
			looks := 0
			s.OnFunc("ps -ww -e ", func(c system.Cmd) (system.Result, error) {
				if !s.Ran("systemctl stop user@1002.service user-1002.slice") || !s.Ran("loginctl disable-linger agent") {
					t.Fatal("looked before stopping the slice")
				}
				if tc.boom {
					r := system.Result{ExitCode: 1, Stderr: "boom"}
					return r, &system.ExitError{Cmd: c, Result: r}
				}
				// PID 77 is a system container's, with the agent's number.
				out := "  1    0 40 0::/init.scope systemd\n 77 1002 99 0::/system.slice/docker-1f.scope postgres\n 80 1003 40 0::/user.slice/user-1003.slice/x bash\n"
				if looks++; tc.after < 0 || looks <= tc.after {
					out += "501 1002 40 0::/user.slice/user-1002.slice/user@1002.service/app.slice/x.service claude\n" +
						"502 101001 98 0::/user.slice/user-1002.slice/user@1002.service/docker.scope redis\n" +
						"640 1002 40 0::/system.slice/cron.service cron job\n"
				}
				return res(out)
			})
			p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin", RemoveAgent: true})
			if err != nil {
				t.Fatal(err)
			}
			err = p.Run(t.Context(), e, func() error { return nil })
			if _, ok := s.Users["agent"]; (tc.want == "") != (err == nil) || ok != (err != nil) {
				t.Fatalf("%v, account %v", err, ok)
			}
			if err != nil && (!strings.Contains(err.Error(), tc.want) || !s.has(agentNetRules) || strings.Contains(err.Error(), "pkill") || strings.Contains(err.Error(), "postgres")) {
				t.Fatal(err)
			}
			// A service that had to be killed must not stay listed as failed.
			if s.Ran("systemctl reset-failed user@1002.service user-1002.slice") != (err == nil) {
				t.Fatal("reset-failed, after", err)
			}
			if tc.after < 0 && !strings.Contains(err.Error(), "sudo kill -KILL 501 502 640") {
				t.Fatal(err)
			}
		})
	}
}

func TestUninstallRefusesWrongAccountOrHome(t *testing.T) {
	o := UninstallOptions{Login: "admin", RemoveAgent: true, RemoveHome: true}
	for name, change := range map[string]func(s *sim, u *system.User){
		"system account":   func(_ *sim, u *system.User) { u.UID = 998 },
		"the admin's ID":   func(s *sim, u *system.User) { u.UID = s.Users["admin"].UID },
		"a home elsewhere": func(_ *sim, u *system.User) { u.Home = "/srv/agent" },
	} {
		s, e := installedBox(t)
		u := s.Users["agent"]
		change(s, &u)
		s.Users["agent"] = u
		if _, err := PlanRemoval(t.Context(), e, o); err == nil || !strings.Contains(err.Error(), "getent passwd agent") {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, e := installedBox(t)
	for _, o := range []UninstallOptions{{}, {Login: "agent"}, {Login: "admin", RemoveHome: true}} {
		if _, err := PlanRemoval(t.Context(), e, o); err == nil {
			t.Errorf("accepted %+v", o)
		}
	}
	// What changes between the plan and the deletion.
	for name, tc := range map[string]struct {
		change func(s *sim)
		want   string
	}{
		"account": {func(s *sim) { u := s.Users["agent"]; u.UID = 1500; s.Users["agent"] = u }, "changed during uninstall"},
		"owner":   {func(s *sim) { s.Files["/home/agent"].Owner = "admin" }, "is not a directory agent owns"},
		"link":    {func(s *sim) { s.Files["/home/agent"] = &system.FakeFile{Target: "/srv", Owner: "agent"} }, "is not a directory agent owns"},
		"mount":   {func(s *sim) { s.AddFile("/proc/self/mountinfo", "1 2 3 /src /home/agent/projects rw", 0444) }, "a mount remains"},
	} {
		s, e := installedBox(t)
		p, err := PlanRemoval(t.Context(), e, o)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		err = p.Run(t.Context(), e, func() error {
			if n++; n == 3 {
				tc.change(s)
			}
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), tc.want) || s.Ran("(as agent) rootlesskit") || s.Ran("userdel") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Nothing is written over an edit made while the owner read the plan.
func TestUninstallRechecksFiles(t *testing.T) {
	s, e := installedBox(t)
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	s.Files[sysctlFile].Data = []byte("mine")
	if err := p.Run(t.Context(), e, func() error { return nil }); err == nil || !strings.Contains(err.Error(), "changed during uninstall") || s.content(sysctlFile) != "mine" {
		t.Fatal(err)
	}
}

func TestUninstallUFW(t *testing.T) {
	closed := func(change func(s *sim)) func(s *sim) {
		return func(s *sim) {
			s.ufw["ssh"] = false
			s.AddFile(sshdTailnetOnly, sshdTailnetOnlyConfig, 0644)
			change(s)
		}
	}
	opens := []string{"SSH opens to every network (port 22)", "sudo cp " + sshdTailnetOnly + " " + sshdOwnClosed}
	for _, tc := range []struct {
		name   string
		change func(s *sim)
		want   []string
		not    []string
	}{
		{"keelbox turned it on", func(*sim) {},
			[]string{"UFW stays on", "allow 22/tcp", "allow from 192.168.0.0/16 to any port 8080 proto tcp", "Everything else stays closed", "keelbox turned UFW on", "sudo ufw disable", "The system Docker guard stops."},
			[]string{"only way in"}},
		{"on before", func(s *sim) { s.AddFile(BeforePath, `{"ufw_active":true}`, 0600) },
			[]string{"UFW stays on"}, []string{"sudo ufw disable", "no record of whether UFW"}},
		{"unknown", func(s *sim) { delete(s.Files, BeforePath) },
			[]string{"no record of whether UFW"}, []string{"sudo ufw disable"}},
		{"damaged", func(s *sim) { s.AddFile(BeforePath, `{"ufw`, 0600) },
			[]string{BeforePath + " is damaged", "no record of whether UFW"}, []string{"sudo ufw disable"}},
		{"off", func(s *sim) { s.ufw["enable"] = false },
			[]string{"UFW is off"}, []string{"sudo ufw disable", "UFW stays on", "SSH opens"}},
		{"public SSH closed", closed(func(s *sim) {}),
			[]string{"SSH (port 22)", "Tailscale is then the only way in", "Before you remove Tailscale", "sudo ufw allow 22/tcp"}, []string{"SSH opens"}},
		{"public SSH closed, UFW off", closed(func(s *sim) { s.ufw["enable"] = false }), opens, nil},
		{"public SSH closed, UFW allows by default", closed(func(s *sim) { s.ufw["allow in"] = true }), opens, nil},
		{"public SSH closed, allowed by default but denied", closed(func(s *sim) {
			s.ufw["allow in"] = true
			s.ufwAdded = append(s.ufwAdded, "ufw deny 22/tcp")
		}), nil, []string{"SSH opens"}},
		{"public SSH closed, allowed by default, one interface denied", closed(func(s *sim) {
			s.ufw["allow in"] = true
			s.ufwAdded = append(s.ufwAdded, "ufw deny in on eth0 to any port 22 proto tcp")
		}), opens, nil},
		{"public SSH closed, UFW has the app's rule", closed(func(s *sim) { s.ufwAdded = append(s.ufwAdded, "ufw allow OpenSSH") }), opens, []string{"only way"}},
		{"public SSH closed, UFW has a bare rule", closed(func(s *sim) { s.ufwAdded = append(s.ufwAdded, "ufw allow 22") }), opens, []string{"only way"}},
		{"public SSH closed, a rule for one interface", closed(func(s *sim) {
			s.ufwAdded = append(s.ufwAdded, "ufw allow in on eth0 to any port 22 proto tcp")
		}), opens, []string{"only way"}},
		{"public SSH closed, UFW cannot be read", closed(func(s *sim) { s.OnFunc("ufw status", failed) }),
			[]string{"SSH can open to every network", "sudo cp " + sshdTailnetOnly}, nil},
		{"public SSH closed, the owner's copy stays", closed(func(s *sim) {
			s.ufw["enable"] = false
			s.AddFile(sshdOwnClosed, sshdTailnetOnlyConfig, 0644)
		}), []string{sshdOwnClosed + " still refuses", "sudo rm " + sshdOwnClosed}, []string{"SSH opens"}},
		{"public SSH closed, unrelated owner file", closed(func(s *sim) {
			s.ufw["enable"] = false
			s.AddFile(sshdOwnClosed, "# mine\n", 0644)
		}), []string{"sudo cat " + sshdOwnClosed}, []string{"sudo rm " + sshdOwnClosed, "sudo cp " + sshdTailnetOnly}},
		{"SSH from the LAN", func(s *sim) {
			s.ufw["ssh"] = false
			s.ufwAdded = append(s.ufwAdded, "ufw allow from 10.0.0.0/8 to any port 22 proto tcp comment 'keelbox allow ssh-lan'")
		}, []string{"Tailscale and the networks listed above", "sudo ufw allow 22/tcp"}, nil},
		{"another port without a rule", func(s *sim) { s.AddFile("/etc/ssh/sshd_config.d/port.conf", "Port 2222\n", 0644) },
			[]string{"SSH (port 2222)", "sudo ufw allow 2222/tcp"}, []string{"SSH (port 22)"}},
		{"another port with a rule", func(s *sim) {
			s.AddFile("/etc/ssh/sshd_config.d/port.conf", "Port 2222\n", 0644)
			s.ufwAdded = append(s.ufwAdded, "ufw allow 2222/tcp")
		}, []string{"allow 2222/tcp"}, []string{"only way"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, e := installedBox(t)
			tc.change(s)
			if s.has("/etc/ssh/sshd_config.d/port.conf") {
				s.units["ssh.socket"] = false
				e.SSHConnection = "192.0.2.1 43000 192.0.2.2 2222"
			}
			p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range tc.want {
				if !strings.Contains(p.String(), w) {
					t.Errorf("no %q in %s", w, p)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(p.String(), w) {
					t.Errorf("%q in %s", w, p)
				}
			}
			s.Calls = nil
			if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			if s.Ran("ufw ") {
				t.Error("uninstall changed UFW")
			}
			if s.has(sshdTailnetOnly) {
				t.Error("the sshd setting stays")
			}
		})
	}
}

func TestRuleAdmits(t *testing.T) {
	for rule, want := range map[string]bool{
		"allow 22/tcp": true, "allow 22": true, "limit OpenSSH": true, "allow 20:30/tcp": true, "allow 22,80/tcp": true,
		"allow from 10.0.0.0/8 to any port 22 proto tcp": true, "allow proto tcp from any to any port 22": true,
		"allow in on tailscale0": false, "deny 22/tcp": false, "allow 22/udp": false, "allow 2222/tcp": false,
		"allow from 10.0.0.0/8 to any port 22 proto udp": false, "allow out 22/tcp": false, "allow": false,
		"allow in on eth0 to any port 22 proto tcp": true, "allow from 10.0.0.0/8": true, "allow from any to any app OpenSSH": true, "allow Samba": false,
	} {
		if admission(inventory.InboundRules(t.Context(), newSim(t), "ufw "+rule), 22).some != want {
			t.Errorf("%s: want %v", rule, want)
		}
	}
}

// The first apply records the state it found. A later one, or an older
// keelbox before it, leaves the answer alone or unknown.
func TestBeforeRecord(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(s *sim)
		want   string
	}{
		{"off", func(*sim) {}, "false"},
		{"on", func(s *sim) { s.ufw["enable"] = true }, "true"},
		{"an older keelbox", func(s *sim) {
			s.ufwAdded = []string{"ufw allow from 10.0.0.0/8 to any port 1 proto tcp comment 'keelbox allow x'"}
		}, "unknown"},
	} {
		s := newSim(t)
		tc.change(s)
		e := simEnv(t, s, testConfig(t, ""))
		for range 2 {
			if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
				t.Fatal(err, res.Failed)
			}
			r, ok := readBefore(s)
			got := "unknown"
			if r.UFWActive != nil {
				got = fmt.Sprint(*r.UFWActive)
			}
			if !ok || got != tc.want || r.Created["agent"] != s.Users["agent"].UID {
				t.Fatalf("%s: %s %+v", tc.name, got, r)
			}
			// The owner turns UFW off, and the next apply turns it on.
			s.ufw["enable"] = false
		}
	}
}

func TestUninstallWarnsAboutAdoptedAccount(t *testing.T) {
	s, e := installedBox(t)
	s.AddFile(BeforePath, `{"created_accounts":{"agent":1}}`, 0600)
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin", RemoveAgent: true})
	if err != nil || !strings.Contains(p.String(), "no record of creating the account agent") {
		t.Fatal(err, p)
	}
}

func TestUninstallNamesWhatStopsAndStays(t *testing.T) {
	s, e := installedBox(t)
	s.AddFile("/home/agent/.claude/.credentials.json", "x", 0600)
	s.Files["/home/agent/.claude/.credentials.json"].Owner = "agent"
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Scheduled backups.", "Automatic updates of Docker, Tailscale and the GitHub CLI", "Remote Control. Its sessions end",
		"/etc/keelbox/backup/restic.password", "/etc/keelbox/backup/s3.credentials", "/etc/keelbox/notify/phone.token", "/var/lib/tailscale", "/home/agent/.claude/.credentials.json"} {
		if !strings.Contains(p.String(), want) {
			t.Errorf("no %q in %s", want, p)
		}
	}
	for _, secret := range []string{credsSecret, passSecret} {
		if strings.Contains(p.String(), secret) {
			t.Error("printed a secret")
		}
	}
	if len(p.Remaining) > 0 {
		t.Error(p.Remaining)
	}
}

// oldBox has the exact files keelbox 0.7.0 wrote and no records.
func oldBox(t *testing.T) (*sim, *engine.Env) {
	t.Helper()
	s, e := installedBox(t)
	b, err := os.ReadFile("testdata/box-v0.7.0.json")
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]struct{ Mode, Owner, Data string }
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatal(err)
	}
	for f := range s.Files {
		if strings.HasPrefix(f, engine.Originals) || f == BeforePath {
			delete(s.Files, f)
		}
	}
	for f := range removalRules(e) {
		if f != ConfigPath {
			delete(s.Files, f)
		}
	}
	for f, o := range old {
		mode, err := strconv.ParseUint(o.Mode, 8, 32)
		if err != nil {
			t.Fatal(err)
		}
		s.Files[f] = &system.FakeFile{Data: []byte(o.Data), Mode: os.FileMode(mode), Owner: o.Owner, Group: o.Owner}
	}
	s.AddFile("/new/keelbox", "ELF new Managed by keelbox", 0755)
	e.Self = "/new/keelbox"
	return s, e
}

func TestUninstallAfterUpdateFromOldRelease(t *testing.T) {
	s, e := oldBox(t)
	if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
		t.Fatal(err, res.Failed)
	}
	for f, rec := range s.Files {
		if strings.HasPrefix(f, engine.Originals+"/") && strings.Contains(string(rec.Data), `"Saved":true`) {
			t.Errorf("%s holds keelbox's own file as somebody's original", f)
		}
	}
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil || len(p.Remaining) > 0 {
		t.Fatal(err, p)
	}
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	for f, phase := range removalRules(e) {
		if s.has(f) && phase != keep && f != adminSudoers {
			t.Errorf("%s remains", f)
		}
	}
}

func TestUninstallOldShellPathWithoutDocker(t *testing.T) {
	for _, edit := range []bool{false, true} {
		s, e := oldBox(t)
		e.Cfg.Runtime.Docker = new(false)
		path := e.AgentUser().Home + "/.bashrc"
		if edit {
			s.Files[path].Data = []byte(strings.Replace(s.content(path), "/docker.sock", "/mine.sock", 1))
		}
		s.Files[path].Data = append(s.Files[path].Data, "personal\n"...)
		p := removalPlan(t, e)
		if strings.Contains(p.String(), "(edited path block)") != edit {
			t.Errorf("wrong assessment of the 0.7.0 path block, edited %t", edit)
		}
		if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		got := s.content(path)
		if !strings.Contains(got, "personal") || strings.Contains(got, "DOCKER_HOST") != edit || edit && !strings.Contains(got, "/mine.sock") {
			t.Errorf("edited %t: %q", edit, got)
		}
	}
}

// Straight from the old release: what cannot be verified stays, stopped
// and named, and the hooks keep the binary they call.
func TestUninstallOldReleaseDirectly(t *testing.T) {
	s, e := oldBox(t)
	s.units["keelbox-watch.timer"], s.units["enabled:keelbox-watch.timer"] = true, true
	s.Files[unitDir+"keelbox-watch.timer"].Data = append(s.Files[unitDir+"keelbox-watch.timer"].Data, "# older\n"...)
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.String(), "keelbox apply "+e.Cfg.Box) {
		t.Error("missing the option to update enabled features first")
	}
	if !strings.HasPrefix(p.String(), "Check first\n") || !strings.Contains(p.String(), "run keelbox uninstall "+e.Cfg.Box+" again") || !strings.Contains(p.String(), "Check each file") {
		t.Error(p)
	}
	for _, f := range []string{claudeHooksFile, BinaryPath, unitDir + "keelbox-watch.timer", unitDir + "keelbox-doctor.service"} {
		if !slices.Contains(p.Remaining, f) {
			t.Errorf("%s not among %v", f, p.Remaining)
		}
	}
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if s.units["keelbox-watch.timer"] || s.units["enabled:keelbox-watch.timer"] {
		t.Error("the timer still runs")
	}
	if !s.has(claudeHooksFile) || !s.has(BinaryPath) || !s.has(PrimerPath) {
		t.Error("removed a file it could not verify, or the binary a hook calls")
	}
	if s.content("/home/agent/.tmux.conf") != "" || s.content("/home/agent/.claude/CLAUDE.md") != "" {
		t.Error("the shared files still point at keelbox")
	}
	if retry := removalPlan(t, e); strings.Contains(retry.String(), "keelbox apply ") {
		t.Error("a retry would reinstall the services just removed")
	}
}

func TestUninstallKeepsBinaryForEditedHook(t *testing.T) {
	s, e := installedBox(t)
	s.Files[CodexRequirements].Data = append(s.Files[CodexRequirements].Data, "# mine\n"...)
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p.String(), "keelbox apply ") {
		t.Error("do not recommend another apply for an edited hook with a receipt")
	}
	if !slices.Equal(p.Remaining, []string{CodexRequirements, BinaryPath}) || !s.has(BinaryPath) || !s.has(CodexRequirements) {
		t.Fatal(p.Remaining)
	}
	// Somebody's own requirements file is not keelbox's.
	s, e = installedBox(t)
	s.Files[CodexRequirements].Data = []byte("[features]\n")
	if p, err = PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"}); err != nil || len(p.Remaining) > 0 {
		t.Fatal(err, p.Remaining)
	}
}

func TestUninstallStopsEditedUnits(t *testing.T) {
	s, e := installedBox(t)
	timer, tmux := unitDir+"keelbox-watch.timer", "/home/agent/.config/systemd/user/"+tmuxService
	for _, f := range []string{timer, agentNetUnit, tmux} {
		s.Files[f].Data = append(s.Files[f].Data, "# mine\n"...)
	}
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.String(), "keelbox-watch.timer, which was edited") {
		t.Error(p)
	}
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if s.units["keelbox-watch.timer"] || s.units[agentNetName] || !s.units["user:"+tmuxService] || s.has("/home/agent/.config/systemd/user/default.target.wants/"+tmuxService) {
		t.Error("an edited unit still runs, or the tmux server was stopped")
	}
	for _, f := range []string{timer, agentNetUnit, tmux} {
		if !strings.HasSuffix(s.content(f), "# mine\n") || !slices.Contains(p.Remaining, f) {
			t.Errorf("%s: %v", f, p.Remaining)
		}
	}
}

// A record nobody can trust makes its file unverified. It stops neither
// uninstall nor apply, and apply makes a new one.
func TestUninstallDamagedRecord(t *testing.T) {
	for name, damage := range map[string]func(f *system.FakeFile){
		"cut short": func(f *system.FakeFile) { f.Data = []byte(`{"Inst`) },
		"writable":  func(f *system.FakeFile) { f.Mode = 0666 },
		"not root":  func(f *system.FakeFile) { f.Owner = "agent" },
	} {
		s, e := installedBox(t)
		rec := engine.OriginalPath(sysctlFile)
		// The file is keelbox's, but only the record could prove it.
		s.Files[sysctlFile].Data = []byte("# Managed by keelbox.\nold = 1\n")
		damage(s.Files[rec])
		p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
		if err != nil || !strings.Contains(p.String(), sysctlFile+" (unverified, its record "+rec+" is damaged)") {
			t.Fatalf("%s: %v %s", name, err, p)
		}
		if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
			t.Fatal(name, err, res.Failed)
		}
		if _, ok, err := engine.ReadOriginal(s, sysctlFile); !ok || err != nil {
			t.Fatal(name, err)
		}
	}
}

// Docker's own setup tool writes this unit. The owner's version is kept
// and named, and uninstall leaves the file alone.
func TestUninstallNamesSavedOriginal(t *testing.T) {
	s := newSim(t)
	unit := "/home/agent/.config/systemd/user/docker.service"
	s.addManagedAgent(1002)
	s.Files[unit] = &system.FakeFile{Data: []byte("mine"), Mode: 0600, Owner: "agent", Group: "agent"}
	e := simEnv(t, s, testConfig(t, ""))
	for range 2 {
		if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
			t.Fatal(err, res.Failed)
		}
		if r, ok, err := engine.ReadOriginal(s, unit); err != nil || !ok || !r.Saved || string(r.Data) != "mine" {
			t.Fatalf("%+v %v", r, err)
		}
		s.Files[unit].Mode = 0600 // the next apply writes it again
	}
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil || !strings.Contains(p.String(), "Your own "+unit+" from before keelbox") || !strings.Contains(p.String(), engine.OriginalPath(unit)) {
		t.Fatal(err, p)
	}
	for _, m := range All() {
		for _, step := range m.Steps(e) {
			if f := step.File; f != nil && f.Shared && removalRules(e)[f.Path] != keep {
				t.Errorf("%s may be somebody else's and must stay", f.Path)
			}
		}
	}
}

func TestUninstallLeavesChangedModeLinkAndBlock(t *testing.T) {
	s, e := installedBox(t)
	s.Files[sysctlFile].Mode = 0600
	s.Files[LogindDropIn].Owner = "sam"
	conf := "/home/agent/.config/tmux/keelbox.conf"
	s.Files[conf] = &system.FakeFile{Target: "/etc/hostname", Owner: "agent", Group: "agent"}
	rc := "/home/agent/.bashrc"
	s.Files[rc].Data = []byte(strings.Replace(s.content(rc), ShellPath, "edited\n", 1))
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{sysctlFile, LogindDropIn, conf, rc} {
		if !strings.Contains(p.String(), file+" (edited") {
			t.Errorf("did not name edit to %s", file)
		}
	}
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.content(rc), "edited") || s.Files[conf].Target != "/etc/hostname" || s.Files[sysctlFile].Mode != 0600 || !s.has(LogindDropIn) {
		t.Fatal("lost an edit")
	}
}

// systemd keeps a removed unit loaded until it reads its files again.
func TestUninstallReloadsSystemd(t *testing.T) {
	s, e := installedBox(t)
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	reloaded := false
	s.OnFunc("systemctl daemon-reload", func(system.Cmd) (system.Result, error) {
		reloaded = true
		for file := range s.Files {
			if strings.HasPrefix(file, "/etc/systemd/system/keelbox-") {
				t.Errorf("read the units again with %s still there", file)
			}
		}
		return system.Result{}, nil
	})
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil || !reloaded {
		t.Fatal(err, reloaded)
	}
}

// After a boot sshd is not up until the first connection, and then its
// checks refuse to run. Nobody may be left with half an uninstall for it.
func TestUninstallAfterBoot(t *testing.T) {
	s, e := installedBox(t)
	delete(s.Files, "/run/sshd")
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil || s.has("/run/sshd") {
		t.Fatal(err)
	}
	if err := p.Run(t.Context(), e, func() error { return nil }); err != nil || s.has(sshdDropIn) {
		t.Fatal(err)
	}
}

// What already fails would fail again at the end, with most of keelbox gone.
func TestUninstallStopsAtSettingsThatFailAlready(t *testing.T) {
	for _, cmd := range []string{"sshd -t", "visudo -c"} {
		s, e := installedBox(t)
		s.OnFunc(cmd, failed)
		p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
		if err != nil {
			t.Fatal(err)
		}
		before := maps.Clone(s.Files)
		if err := p.Run(t.Context(), e, func() error { return nil }); err == nil || !strings.Contains(err.Error(), "sudo "+cmd) {
			t.Fatal(err)
		}
		delete(s.Files, "/run/sshd")
		delete(before, "/run/sshd")
		if !maps.Equal(before, s.Files) {
			t.Errorf("%s: changed the box first", cmd)
		}
	}
}

// What the agent's own shell and its machine lose with keelbox's settings, on
// a real box: docker went to the system's socket, node and mise left PATH and
// tmux did not come back after a restart.
func TestUninstallSaysWhatTheAgentsShellLoses(t *testing.T) {
	_, e := oldBox(t)
	for _, remove := range []bool{false, true} {
		p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin", RemoveAgent: remove})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"`export DOCKER_HOST=unix:///run/user/$UID/docker.sock PATH=", "at the top of /home/agent/.bashrc", "Starting tmux of agent at boot"} {
			if strings.Contains(p.String(), want) == remove {
				t.Errorf("remove agent %v: %q in\n%s", remove, want, p)
			}
		}
	}
}

func TestUninstallSaysAgentLoginEnds(t *testing.T) {
	const ends = "SSH login as agent. Use ssh to log in as admin, then run sudo -iu agent."
	s, e := installedBox(t)
	plan := func(o UninstallOptions) string {
		t.Helper()
		p, err := PlanRemoval(t.Context(), e, o)
		if err != nil {
			t.Fatal(err)
		}
		return p.String()
	}
	if p := plan(UninstallOptions{Login: "admin"}); strings.Contains(p, "SSH login as agent") {
		t.Error("the agent has no key, so nobody could log in as it")
	}
	keys := AuthorizedKeys(e.AgentUser(), []string{adminKey})
	e.Cfg.Users.Agent.SSHAuthorizedKeys = []string{adminKey}
	file := s.Files["/home/agent/.ssh/authorized_keys"]
	file.Data = []byte(keys.Render(""))
	if p := plan(UninstallOptions{Login: "admin"}); !strings.Contains(p, ends) {
		t.Error(p)
	}
	if p := plan(UninstallOptions{Login: "sam"}); !strings.Contains(p, "log in as sam,") {
		t.Error(p)
	}
	if p := plan(UninstallOptions{Login: "admin", RemoveAgent: true}); strings.Contains(p, "SSH login as agent") {
		t.Error("the account goes, and its sessions are named already")
	}
	file.Data = []byte(keys.Render(adminKey + "\n"))
	if p := plan(UninstallOptions{Login: "admin"}); !strings.Contains(p, "SSH login as agent with the keys keelbox put there.") {
		t.Error("the owner's own key for agent still works")
	}
}

// Nothing is deleted for an owner who has gone since the last check.
func TestUninstallProvesAgainBeforeDeleting(t *testing.T) {
	s, e := installedBox(t)
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin", RemoveAgent: true, RemoveHome: true})
	if err != nil {
		t.Fatal(err)
	}
	ran := deletions(s, "/home/agent", nil)
	proofs := 0
	err = p.Run(t.Context(), e, func() error {
		if proofs++; proofs == 4 {
			return errors.New("gone")
		}
		return nil
	})
	if _, ok := s.Users["agent"]; err == nil || !ok || len(*ran) > 0 || s.has(sshdDropIn) {
		t.Fatal(err, *ran)
	}
}

// Targets the owner had masked stay masked.
func TestUninstallKeepsOwnersSleepMasks(t *testing.T) {
	for _, tc := range []struct {
		name string
		mine []string
	}{{"none", nil}, {"some", SleepTargets[:2]}, {"all", SleepTargets}} {
		s := newSim(t)
		for _, u := range tc.mine {
			s.units["masked:"+u] = true
		}
		e := simEnv(t, s, testConfig(t, "host: {power: {sleep: never}}\n"))
		for range 2 {
			if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
				t.Fatal(err, res.Failed)
			}
		}
		p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
		if err != nil || strings.Contains(p.String(), "The masks on ") == (tc.name == "all") {
			t.Fatal(tc.name, err, p)
		}
		if err := p.Run(t.Context(), e, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		for _, u := range SleepTargets {
			if s.units["masked:"+u] != slices.Contains(tc.mine, u) {
				t.Errorf("%s: %s masked %v", tc.name, u, s.units["masked:"+u])
			}
		}
	}
	// The same when the config goes back to sleep: allow, and the record
	// then ends with keelbox's hold on the targets.
	s := newSim(t)
	s.units["masked:sleep.target"] = true
	for _, mode := range []string{"never", "allow"} {
		e := simEnv(t, s, testConfig(t, "host: {power: {sleep: "+mode+"}}\n"))
		if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
			t.Fatal(err, res.Failed)
		}
	}
	if r, _ := readBefore(s); r.SleepMasks != nil || !s.units["masked:sleep.target"] || s.units["masked:suspend.target"] {
		t.Fatalf("%+v %v", r, s.units)
	}
}

// An empty file at a path keelbox does not render now is not keelbox's.
func TestUninstallEmptyFileIsNotVerified(t *testing.T) {
	s, e := installedBox(t)
	for f := range s.Files {
		if strings.HasPrefix(f, engine.Originals+"/") {
			delete(s.Files, f)
		}
	}
	e.Self = "/missing"
	s.Files[BinaryPath].Data = nil
	s.AddFile(unitDir+"keelbox-previews.path", "", 0644)
	e.Cfg.Previews.Enabled = new(bool)
	p, err := PlanRemoval(t.Context(), e, UninstallOptions{Login: "admin"})
	if err != nil || !slices.Contains(p.Remaining, BinaryPath) || !slices.Contains(p.Remaining, unitDir+"keelbox-previews.path") {
		t.Fatal(err, p.Remaining)
	}
}

func TestUninstallChangedNetworkRules(t *testing.T) {
	s, e := installedBox(t)
	s.nftLoaded += "\n# different\n  counter drop\n"
	err := removeLoadedRules(t.Context(), e, s.Files[agentNetRules].Data)
	if err == nil || !strings.Contains(err.Error(), "sudo nft delete table inet keelbox_agent") ||
		!strings.HasSuffix(err.Error(), "keelbox uninstall testbox") || s.nftLoaded == "" {
		t.Fatalf("expected manual removal and a retry: %v", err)
	}
}
