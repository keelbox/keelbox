package modules

import (
	"context"
	"encoding/json"
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/keelbox/keelbox/internal/doctorrun"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/events"
	"github.com/keelbox/keelbox/internal/watch"
)

func TestWatchUnits(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{watch.Timer, eventsPath} {
		if !s.units[u] {
			t.Errorf("%s not enabled and running", u)
		}
	}
	svc := s.content(unitDir + watch.Service)
	for _, want := range []string{"ExecCondition=/usr/local/bin/keelbox has-command watch-run", "ExecStart=/usr/local/bin/keelbox watch-run --local /etc/keelbox/keelbox.yaml", "StartLimitIntervalSec=0"} {
		if !strings.Contains(svc, want) {
			t.Errorf("watch service lacks %q:\n%s", want, svc)
		}
	}
	if p := s.content(unitDir + eventsPath); !strings.Contains(p, "PathModified=/home/agent/.local/state/keelbox/events.jsonl\nUnit=keelbox-events.service") {
		t.Errorf("events path unit:\n%s", p)
	}
	if !strings.Contains(s.content(unitDir+eventsService), "ExecStart=/usr/local/bin/keelbox events-sync --local") {
		t.Error("events service does not run events-sync")
	}
	for p, want := range map[string]string{events.Dir: "700 root", events.QueueDir: "700 root", watch.Dir: "755 root", "/home/agent/" + events.AgentDir: "700 agent"} {
		f := s.Files[p]
		if f == nil || !f.Dir {
			t.Errorf("%s missing", p)
			continue
		}
		if got := octal(f.Mode) + " " + f.Owner; got != want {
			t.Errorf("%s: %s, want %s", p, got, want)
		}
	}
	// Before the first automatic check doctor warns; it never fails for that.
	for _, f := range (Watch{}).Verify(context.Background(), e) {
		if f.Level == engine.LevelFail {
			t.Errorf("doctor: %+v", f)
		}
	}
}

func octal(m fs.FileMode) string { return strconv.FormatUint(uint64(m.Perm()), 8) }

func TestBootMarkerUnit(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	if !s.units[watch.BootUnit] {
		t.Errorf("%s not enabled and started", watch.BootUnit)
	}
	unit := s.content(unitDir + watch.BootUnit)
	for _, want := range []string{
		"Type=oneshot\nRemainAfterExit=yes",
		"ExecCondition=/usr/local/bin/keelbox has-command boot-mark",
		"ExecStart=/usr/local/bin/keelbox boot-mark\n",
		"ExecStop=/usr/bin/touch /var/lib/keelbox/power/clean-shutdown",
		"RequiresMountsFor=/var/lib/keelbox/power",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("boot unit lacks %q:\n%s", want, unit)
		}
	}
	// Default dependencies: systemd stops it at shutdown, before /var/lib
	// goes away.
	if strings.Contains(unit, "DefaultDependencies=no") {
		t.Error("the boot unit must keep the default dependencies")
	}
	if f := s.Files[watch.PowerDir]; f == nil || f.Owner != "root" || octal(f.Mode) != "755" {
		t.Errorf("%s: %+v", watch.PowerDir, f)
	}
}

// The conversations unit's stop notes the agent's conversations at every
// orderly shutdown, and every user manager stops after it (ADR 0096).
func TestConversationsUnit(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatal(err)
	}
	if !s.units[ConversationsUnit] {
		t.Errorf("%s not enabled and started", ConversationsUnit)
	}
	unit := s.content(unitDir + ConversationsUnit)
	for _, want := range []string{
		"Type=oneshot\nRemainAfterExit=yes",
		"ExecStart=/bin/rm -f /run/keelbox-tmux-saved\n",
		"Before=keelbox-watch.service\n",
		"ExecStop=-/usr/local/bin/keelbox note-conversations --local /etc/keelbox/keelbox.yaml\n",
		"RequiresMountsFor=/var/lib/keelbox/watch",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("conversations unit lacks %q:\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "DefaultDependencies=no") {
		t.Error("the conversations unit must keep the default dependencies")
	}
	if got := s.content(unitDir + "user@.service.d/50-keelbox-conversations.conf"); !strings.Contains(got, "[Unit]\nBefore="+ConversationsUnit+"\n") {
		t.Errorf("user managers not ordered before the unit:\n%s", got)
	}
}

func TestDoctorAfterALongStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSim(t)
		e := simEnv(t, s, testConfig(t, ""))
		start := time.Now()
		last := start.Add(-48 * time.Hour)
		s.AddFile("/proc/stat", "btime "+strconv.FormatInt(start.Unix(), 10)+"\n", 0o444)
		s.AddFile("/proc/sys/kernel/random/boot_id", "new\n", 0o444)
		put := func(path string, value any) {
			b, _ := json.Marshal(value)
			s.AddFile(path, string(b), 0o644)
		}
		check := func(m engine.Module, level engine.Level, detail string) {
			t.Helper()
			for _, f := range m.Verify(t.Context(), e) {
				if f.Check == "last-run" {
					if f.Level != level || f.Detail != detail {
						t.Errorf("%s at %s: %+v, want %s %q", m.Name(), time.Since(start), f, level, detail)
					}
					return
				}
			}
			t.Fatalf("no %s/last-run", m.Name())
		}
		put(watch.StatePath, watch.State{})
		check(Watch{}, engine.LevelWarn, "no automatic check yet. It starts within two minutes of apply. To run it now, use keelbox ssh testbox --admin, then sudo systemctl start keelbox-watch.service")
		put(watch.StatePath, watch.State{Heartbeat: last, BootID: "old"})
		put(doctorrun.LastPath, doctorrun.Last{Time: last})
		time.Sleep(119 * time.Second)
		check(Watch{}, engine.LevelWarn, "the last automatic check was before this boot. The first run is due within two minutes of boot. To run it now, use keelbox ssh testbox --admin, then sudo systemctl start keelbox-watch.service")
		time.Sleep(time.Second)
		check(Watch{}, engine.LevelFail, "last automatic check 48h2m0s ago, over 10m0s: journalctl -u keelbox-watch.service. To run it now, use keelbox ssh testbox --admin, then sudo systemctl start keelbox-watch.service")

		put(watch.StatePath, watch.State{Heartbeat: start, BootID: "new"})
		time.Sleep(8 * time.Minute)
		check(Watch{}, engine.LevelOK, "10m0s ago")
		time.Sleep(time.Second)
		check(Watch{}, engine.LevelFail, "last automatic check 10m1s ago, over 10m0s: journalctl -u keelbox-watch.service. To run it now, use keelbox ssh testbox --admin, then sudo systemctl start keelbox-watch.service")
		check(Doctor{}, engine.LevelOK, "the last scheduled run was before this boot. Waiting for the first scheduled run since boot")
		time.Sleep(2*time.Minute - time.Second)
		check(Doctor{}, engine.LevelWarn, "last scheduled run 48h12m0s ago, over 25h0m0s. Run it now with keelbox ssh testbox --admin, then sudo systemctl start keelbox-doctor.service")
	})
}

func TestWatchAfterContainerRestart(t *testing.T) {
	s := newSim(t)
	s.lxc = true
	s.AddFile("/proc/stat", "btime 100\n", 0o444)
	s.AddFile("/proc/sys/kernel/random/boot_id", "host\n", 0o444)
	st := watch.State{Heartbeat: time.Now().Add(-time.Hour), BootID: "host"}
	for _, tc := range []struct {
		elapsed string
		want    engine.Level
	}{{"   119\n", engine.LevelWarn}, {"120", engine.LevelFail}, {"?", engine.LevelFail}} {
		s.OK("ps -p 1 -o etimes=", tc.elapsed)
		if f := lastWatchRun(t.Context(), s, st); f.Level != tc.want {
			t.Errorf("PID 1 age %q: %+v", tc.elapsed, f)
		}
	}
	s.lxc = false
	s.AddFile("/proc/stat", "btime "+strconv.FormatInt(time.Now().Unix(), 10), 0o444)
	if f := lastWatchRun(t.Context(), s, st); f.Level != engine.LevelFail {
		t.Errorf("same boot despite a clock change: %+v", f)
	}
}

// With remain-on-exit, tmux 3.6 lists a pane whose program ended without a
// directory. The other panes' conversations must still be noted.
func TestEndedPaneKeepsOthers(t *testing.T) {
	for _, out := range []string{
		"main:1.1\t100\t/home/agent/a\tb\nmain:2.1\t200\t",
		"main:2.1\t200\t\nmain:1.1\t100\t/home/agent/a\tb",
	} {
		s := newSim(t)
		e := simEnv(t, s, testConfig(t, ""))
		s.OK("systemctl is-system-running", "stopping")
		s.OK("ps -u agent", "100 1 codex")
		s.OK("(as agent) tmux list-panes", out)
		msg := watch.NoteAtShutdown(t.Context(), e, time.Now())
		if got := s.content(watch.ResumePath); !strings.Contains(got, `"main:1.1"`) || !strings.Contains(got, `a\tb`) || strings.Contains(got, "main:2.1") {
			t.Errorf("%q: %s, note %s", out, msg, got)
		}
	}
}

func TestMalformedPanesKeepNote(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	s.OK("systemctl is-system-running", "stopping")
	s.OK("ps -u agent", "100 1 codex")
	const old = `{"panes":[{"pane":"old:1.1"}]}`
	for _, out := range []string{"main:1.1_100_/home/agent", "main:1.1\tbad\t/home/agent", "main:1.1\t100\t/home/agent\nbad"} {
		s.AddFile(watch.ResumePath, old, 0600)
		s.OK("(as agent) tmux list-panes", out)
		msg := watch.NoteAtShutdown(t.Context(), e, time.Now())
		if !strings.Contains(msg, "last note kept: listing the tmux panes") || s.content(watch.ResumePath) != old {
			t.Errorf("Expected a listing error and the previous note for %q. Got %s.", out, msg)
		}
	}
}
