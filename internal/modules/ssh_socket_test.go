package modules

import (
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

func TestLocalSSHSocket(t *testing.T) {
	s, e := installedBox(t)
	ctx := t.Context()
	if s.has(localSSHDropIn) || s.Ran("systemctl try-restart "+localSSHUnit) {
		t.Fatal("changed a machine without the generated unit")
	}
	s.units[localSSHUnit] = true
	s.AddFile(localSSHPath, "", 0o666)
	s.Calls = nil
	apply := func() {
		t.Helper()
		if _, err := engine.Apply(ctx, e, All()); err != nil {
			t.Fatal(err)
		}
		if s.Files[localSSHPath].Mode != 0o600 || !strings.Contains(s.content(localSSHDropIn), "SocketMode=0600") ||
			!s.Ran("systemctl daemon-reload") || !s.Ran("systemctl try-restart "+localSSHUnit) ||
			s.Ran("systemctl restart ssh") || s.Ran("systemctl try-restart ssh.") || s.Ran("systemctl reload ssh") {
			t.Fatalf("wrong socket or listener changed: %v", s.Calls)
		}
		s.Calls = nil
	}
	apply()
	if r, err := engine.Apply(ctx, e, All()); err != nil || len(r.Changes) != 0 {
		t.Fatalf("second apply: %v, %v", r.Changes, err)
	}
	s.Files[localSSHPath].Mode = 0o666
	doctorRow(t, engine.Doctor(ctx, e, All()), "host", "ssh-unix-local", engine.LevelFail, localSSHPath, "0600", "keelbox apply testbox")
	if s.Ran("systemctl try-restart " + localSSHUnit) {
		t.Fatal("doctor restarted the socket")
	}
	apply()
	s.Files[localSSHPath].Owner = "agent"
	doctorRow(t, engine.Doctor(ctx, e, All()), "host", "ssh-unix-local", engine.LevelFail, localSSHPath, "root")
	apply()
	delete(s.Files, localSSHDropIn)
	doctorRow(t, engine.Doctor(ctx, e, All()), "host", "ssh-unix-local", engine.LevelFail, localSSHDropIn)
	apply()
	p, err := PlanRemoval(ctx, e, UninstallOptions{Login: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Run(ctx, e, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if s.has(localSSHDropIn) || s.Files[localSSHPath].Mode != 0o666 {
		t.Fatal("uninstall did not restore the generated socket")
	}
}

func TestInactiveLocalSSHSocket(t *testing.T) {
	s := newSim(t)
	s.units[localSSHUnit] = false
	applied(t, s, "auto")
	if !s.has(localSSHDropIn) || s.has(localSSHPath) || s.units[localSSHUnit] || s.Ran("systemctl try-restart "+localSSHUnit) {
		t.Fatal("expected a drop-in without starting the socket")
	}
}

func TestMaskedLocalSSHSocket(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	check := localSSHSocketStep().Check
	const show = "systemctl show -p LoadState -p ActiveState " + localSSHUnit
	s.OK(show, "LoadState=masked\nActiveState=active\n")
	_, activeErr := check(t.Context(), e)
	s.OK(show, "LoadState=masked\nActiveState=inactive\n")
	if st, err := check(t.Context(), e); err != nil || !st.OK {
		t.Fatalf("The stopped socket failed the check. Got %+v and %v.", st, err)
	}
	if activeErr == nil || !strings.HasSuffix(activeErr.Error(), "sudo systemctl stop sshd-unix-local.socket") {
		t.Fatalf("The active socket needs a stop command. Got %v.", activeErr)
	}
}

func TestUninstallMissingLocalSSHSocket(t *testing.T) {
	for _, tc := range []struct {
		name     string
		state    system.Result
		warnings int
	}{
		{"masked", system.Result{Stdout: "LoadState=masked\nActiveState=active\n"}, 0},
		{"not-found", system.Result{Stdout: "LoadState=not-found\nActiveState=inactive\n", ExitCode: 4}, 0},
		{"unreadable", system.Result{ExitCode: 1}, 1},
		{"incomplete", system.Result{Stdout: "LoadState=loaded\n"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, e := installedBox(t)
			s.AddFile(localSSHDropIn, "# Managed by keelbox.\n[Socket]\nSocketUser=root\nSocketMode=0600\n", 0o644)
			// Masking a unit need not stop the existing listener.
			s.units[localSSHUnit] = tc.name != "not-found"
			s.On("systemctl show -p LoadState -p ActiveState "+localSSHUnit, tc.state)
			s.Fail("systemctl try-restart " + localSSHUnit)
			var log strings.Builder
			e.Log = &log
			p := removalPlan(t, e)
			if err := p.Run(t.Context(), e, func() error { return nil }); err != nil || s.has(localSSHDropIn) || s.Ran("systemctl try-restart "+localSSHUnit) {
				t.Fatalf("Uninstall failed to leave the %s socket alone. Got %v.", tc.name, err)
			}
			if strings.Count(log.String(), "Local SSH stays limited to root until the socket restarts.\n") != tc.warnings {
				t.Errorf("Expected %d local SSH warnings. Got %q.", tc.warnings, log.String())
			}
		})
	}
}
