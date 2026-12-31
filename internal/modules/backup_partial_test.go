package modules

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/events"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/watch"
)

func TestPartialBackup(t *testing.T) {
	s, e := backupSim(t, "  paths: [/home/agent, /etc/keelbox]\n")
	r := &resticSim{}
	s.restic = r.run
	if err := backup.Run(t.Context(), e, io.Discard); err != nil {
		t.Fatal(err)
	}
	good, _ := backup.ReadStatus(e)
	r.calls = nil
	s.restic = func(c system.Cmd) (system.Result, error) {
		res, err := r.run(c)
		if c.Args[0] == "backup" && strings.Contains(c.String(), "runuser") {
			res.Stderr = `subprocess /usr/sbin/runuser: tar: "./private\033[2J\nnotes": Warning: Cannot open: Permission denied
subprocess /usr/sbin/runuser: tar: "./mount": file is on a different filesystem; not dumped
`
		}
		return res, err
	}
	const more = "keelbox backup testbox --list"
	for range 2 {
		var out strings.Builder
		err := backup.Run(t.Context(), e, &out)
		if err == nil || !strings.Contains(err.Error(), "partial") || !strings.Contains(err.Error(), more) {
			t.Errorf("partial run: %v\n%s", err, out.String())
		}
		if !strings.Contains(out.String(), "private") || !strings.Contains(out.String(), "mount") || strings.ContainsRune(out.String(), '\x1b') {
			t.Errorf("missing or unescaped names: %q", out.String())
		}
		if !strings.Contains(out.String(), "backup.exclude replaces the defaults") || !strings.Contains(out.String(), "backup.paths") ||
			!strings.HasSuffix(out.String(), "Run keelbox apply testbox, then keelbox backup testbox.\n") {
			t.Errorf("missing partial backup fix: %s", out.String())
		}
		st, _ := backup.ReadStatus(e)
		if !st.LastSuccess.Equal(good.LastSuccess) || !st.LastRetention.Equal(good.LastRetention) || st.Error == "" || len(st.Snapshots) != 2 || st.Skipped != 2 || len(st.LastComplete) != 2 {
			t.Errorf("last complete backup lost or partial not recorded: %+v", st)
		}
	}
	for _, c := range r.calls {
		if c.Args[0] == "forget" {
			t.Error("ran retention after a partial backup")
		}
	}
	check := func(detail string) {
		t.Helper()
		if !strings.Contains(detail, "partial") || !strings.Contains(detail, "2 skipped") || !strings.Contains(detail, more) || strings.Contains(detail, "private") {
			t.Errorf("want count and command, no filenames: %q", detail)
		}
	}
	check(BackupSummary(e))
	for _, f := range (Backup{}).Verify(t.Context(), e) {
		if f.Check == "last-backup" {
			if f.Level == engine.LevelOK {
				t.Error("doctor passed a partial backup")
			}
			check(f.Detail)
		}
	}
	if b := watch.Collect(t.Context(), e, time.Now()).Backup; b == nil || !b.LastFailed || b.Skipped != 2 {
		t.Errorf("public status: %+v", b)
	}
	var list strings.Builder
	if err := backup.List(t.Context(), e, &list); err != nil || !strings.Contains(list.String(), "mount") || !strings.Contains(list.String(), "private") {
		t.Errorf("--list: %v\n%s", err, list.String())
	}
	q, err := events.Pending(s)
	if err != nil || len(q) != 1 || q[0].Event.Kind != "backup-failed" || q[0].Event.Fields["fix"] != more || strings.Contains(q[0].Event.Fields["detail"], "private") {
		t.Fatalf("want one alert without file names: %v, %+v", err, q)
	}
	// Even after a config change the path with the partial snapshot
	// gets no retention until there is a complete replacement for it.
	e.Cfg.Backup.Paths = []string{"/etc/keelbox"}
	r.calls = nil
	s.restic = r.run
	if err := backup.Run(t.Context(), e, io.Discard); err != nil || strings.Contains(BackupSummary(e), "partial") {
		t.Errorf("recovery: %v, %s", err, BackupSummary(e))
	}
	last := r.calls[len(r.calls)-1]
	if last.Args[0] != "forget" || !strings.Contains(last.String(), "--tag keelbox,keelbox-path=/etc/keelbox") || strings.Contains(last.String(), "/home/agent") {
		t.Errorf("retention after a path change: %s", last)
	}
	// A new failure after recovery alerts again, even without tar warnings.
	s.restic = func(c system.Cmd) (system.Result, error) { return resticFail(c, 1, "failure") }
	for range 2 {
		if err := backup.Run(t.Context(), e, io.Discard); err == nil {
			t.Fatal("failed restic passed")
		}
	}
	if q, err := events.Pending(s); err != nil || len(q) != 2 || q[1].Event.Kind != "backup-failed" {
		t.Errorf("alerts after recovery: %+v, %v", q, err)
	}
}

func TestBackupNeedsSnapshotID(t *testing.T) {
	for _, answer := range []string{"", "garbage", `{"message_type":"summary"}`, `{"message_type":"summary","snapshot_id":" "}`} {
		s, e := backupSim(t, "")
		r := &resticSim{}
		s.restic = func(c system.Cmd) (system.Result, error) {
			if c.Args[0] == "backup" {
				return system.Result{Stdout: answer}, nil
			}
			return r.run(c)
		}
		err := backup.Run(t.Context(), e, io.Discard)
		st, _ := backup.ReadStatus(e)
		if err == nil || !strings.Contains(err.Error(), "snapshot ID") || !st.LastSuccess.IsZero() || !st.LastRetention.IsZero() || len(st.Snapshots) > 0 {
			t.Errorf("answer %q: %v, %+v", answer, err, st)
		}
	}
}
