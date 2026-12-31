package logbook

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

func TestAppendRead(t *testing.T) {
	x := system.NewFake()
	if _, err := Read(x); err == nil {
		t.Error("read of missing logbook succeeded")
	}
	for i, res := range []string{"ok", "failed"} {
		r := Record{Time: time.Unix(int64(i), 0).UTC(), Box: "b", Result: res}
		if res == "ok" {
			r.Changes = []engine.Change{{Module: "host", Step: "packages", Detail: "install jq"}}
		}
		if err := Append(x, r); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := Read(x)
	if err != nil || len(recs) != 2 || recs[0].Changes[0].Step != "packages" || recs[1].Result != "failed" || recs[1].Changes == nil {
		t.Fatalf("%+v %v", recs, err)
	}
	if f := x.Files[Path]; f.Mode != 0o644 || f.Owner != "root" {
		t.Errorf("mode %o owner %s", f.Mode, f.Owner)
	}
}

func TestDayTwoRecords(t *testing.T) {
	x := system.NewFake()
	if err := Action(x, Record{Kind: KindWatch}); err == nil {
		t.Error("a day-two record before any apply was accepted")
	}
	if err := Append(x, Record{Time: time.Unix(1, 0).UTC(), Box: "b", Keelbox: "v0.1.0", Release: "2026.12.0", Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := Action(x, Record{Kind: KindWatch, Keelbox: "v0.1.0", Changes: []engine.Change{{Module: "watch", Step: "tmux-server", Detail: "restarted keelbox-tmux.service for agent (server was gone)"}}}); err != nil {
		t.Fatal(err)
	}
	if err := Action(x, Record{Kind: KindAgents, Result: ResultFailed, Error: "smoke test failed; rolled back"}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Record{
		{Kind: "nonsense", Release: "1", Result: "ok"},
		{Kind: KindWatch, Result: "ok"},
		{Kind: KindWatch, Release: "1", Result: "partial"},
		{Kind: KindDoctor, Release: "1", Result: "interrupted"},
	} {
		if err := Append(x, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if err := Action(x, Record{Kind: KindApply}); err == nil {
		t.Error("Action wrote an apply record")
	}
	recs, err := Read(x)
	if err != nil || len(recs) != 3 {
		t.Fatalf("%d records, %v", len(recs), err)
	}
	if w := recs[1]; w.Kind != KindWatch || w.Release != "2026.12.0" || w.Box != "b" || w.Result != "ok" || w.Time.IsZero() {
		t.Errorf("watch record: %+v", w)
	}
	if last, _ := LastApplied(x); last == nil || !last.Time.Equal(time.Unix(1, 0)) {
		t.Errorf("LastApplied took a day-two record: %+v", last)
	}
	if l := Last(recs, KindApply); l == nil || l.Kind != "" {
		t.Errorf("Last apply: %+v", l)
	}
	if l := Last(recs, KindAgents); l == nil || l.Result != ResultFailed {
		t.Errorf("Last agents: %+v", l)
	}
	if !strings.Contains(string(x.Files[Path].Data), `{"time":"1970-01-01T00:00:01Z","box":"b"`) {
		t.Errorf("an apply record carries a kind field; a reader that knows no kinds needs none:\n%s", x.Files[Path].Data)
	}
}

// kindlessRecord and kindlessLastApplied are a logbook reader that knows
// no kinds, frozen: it has no kind field, and takes the newest record that
// did not fail as the box's last apply. Its downgrade guard and
// rollback compare that record's release, so every day-two record must
// carry the box's release; its doctor reports the newest record, and reads
// a partial record's first failed step.
type kindlessRecord struct {
	Time    time.Time       `json:"time"`
	Release string          `json:"release"`
	Result  string          `json:"result"`
	Error   string          `json:"error,omitempty"`
	Changes []engine.Change `json:"changes"`
	Failed  []engine.Change `json:"failed,omitempty"`
}

func kindlessLastApplied(data []byte) (*kindlessRecord, []kindlessRecord) {
	var recs []kindlessRecord
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var r kindlessRecord
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			return nil, nil
		}
		recs = append(recs, r)
	}
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Result != "failed" {
			return &recs[i], recs
		}
	}
	return nil, recs
}

func TestKindlessReaderReadsTheLogbook(t *testing.T) {
	x := system.NewFake()
	apply := func(release, result string) {
		if err := Append(x, Record{Time: time.Now().UTC(), Box: "b", Release: release, Result: result}); err != nil {
			t.Fatal(err)
		}
	}
	apply("2026.11.2", "ok")
	apply("2026.12.0", "ok") // an upgrade to a newer release
	for _, k := range []string{KindWatch, KindDoctor, KindPower, KindAgents} {
		if err := Action(x, Record{Kind: k, Changes: []engine.Change{{Module: k, Step: "s"}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := Action(x, Record{Kind: KindAgents, Result: ResultFailed, Error: "rolled back"}); err != nil {
		t.Fatal(err)
	}
	apply("2026.12.0", "failed") // a later apply that failed changes nothing
	data := x.Files[Path].Data
	last, recs := kindlessLastApplied(data)
	if last == nil || last.Release != "2026.12.0" {
		t.Fatalf("the kindless reader reads the box's release as %+v; its guard would let an older keelbox downgrade the box", last)
	}
	for i, r := range recs {
		if r.Release == "" {
			t.Errorf("record %d has no release", i+1)
		}
		if r.Result == "partial" && len(r.Failed) == 0 {
			t.Errorf("record %d is partial without a failed step: an older doctor would stop on it", i+1)
		}
	}
}

func TestRotationKeepsApplyHistoryAndRecentActions(t *testing.T) {
	x := system.NewFake()
	for _, r := range []Record{
		{Result: "ok", Release: "old"},
		{Result: "partial", Release: "current", Failed: []engine.Change{{Step: "agent"}}},
		{Result: "failed", Release: "next"},
		{Result: "interrupted", Release: "next"},
	} {
		if err := Append(x, r); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 70 {
		if err := Append(x, Record{Kind: KindDoctor, Result: "failed", Release: "current", Checked: i, Error: strings.Repeat("x", 32768)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := Action(x, Record{Kind: KindWatch}); err != nil {
		t.Fatal(err)
	}
	file := x.Files[Path]
	if len(file.Data) > 1<<20 || file.Mode != 0o644 || file.Owner != "root" {
		t.Fatalf("logbook: %d bytes, %o %s", len(file.Data), file.Mode, file.Owner)
	}
	recs, err := Read(x)
	if err != nil || len(recs) < 4 || recs[0].Result != "partial" || recs[1].Result != "interrupted" {
		t.Fatalf("apply history: %d records, %v", len(recs), err)
	}
	if last := Last(recs, KindApply); last == nil || last.Result != "interrupted" {
		t.Error("lost latest attempt")
	}
	if last, err := LastApplied(x); err != nil || last == nil || last.Release != "current" || len(last.Failed) != 1 {
		t.Error("lost last converged apply")
	}
	if recs[len(recs)-2].Checked != 69 || recs[len(recs)-1].Kind != KindWatch || recs[len(recs)-1].Release != "current" {
		t.Error("lost recent actions")
	}
	if last, _ := kindlessLastApplied(file.Data); last == nil || last.Release != "current" {
		t.Error("old reader lost release")
	}
}

func TestRotationKeepsMalformedLines(t *testing.T) {
	x := system.NewFake()
	const applied = "{\"result\":\"ok\",\"release\":\"current\"}\n"
	const broken = "  {bad JSON\t\r\n"
	const failed = "{\"result\":\"failed\"}\n"
	const torn = "{\"kind\":"
	// The first bad line will fall outside the recent half. The second
	// lacks a newline, so the new record needs a separator.
	old := applied + broken + `{"kind":"watch","error":"` + strings.Repeat("x", maxBytes-120) + "\"}\n" + failed + torn
	x.AddFile(Path, old, 0644)
	if err := Action(x, Record{Kind: KindWatch}); err != nil {
		t.Fatal(err)
	}
	tail, ok := strings.CutPrefix(string(x.Files[Path].Data), applied+broken+failed+torn+"\n")
	var r Record
	if !ok || json.Unmarshal([]byte(tail), &r) != nil || r.Kind != KindWatch || r.Release != "current" {
		t.Fatalf("lost or changed a line, got %.240q", x.Files[Path].Data)
	}
	if err := Append(x, Record{Release: "next", Result: ResultOK}); err != nil {
		t.Fatal(err)
	}
	if last, err := LastApplied(x); err != nil || last == nil || last.Release != "next" {
		t.Fatalf("lost the apply after the damaged lines: %+v, %v", last, err)
	}
	if _, err := Read(x); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("doctor needs the first bad line: %v", err)
	}
}

func TestConcurrentRotation(t *testing.T) {
	x := system.NewFake()
	// The next burst crosses the limit. Every writer must see the same
	// inode after the rewrite, even when another writer is rotating.
	for range 31 {
		if err := Append(x, Record{Result: "ok", Release: "current", Error: strings.Repeat("x", 32768)}); err != nil {
			t.Fatal(err)
		}
	}
	const writers = 16
	errs := make(chan error, writers)
	for i := range writers {
		go func() {
			errs <- Append(x, Record{Kind: KindWatch, Release: "current", Result: "ok", Checked: i, Error: strings.Repeat("x", 4096)})
		}()
	}
	for range writers {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	recs, err := Read(x)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for _, r := range recs {
		if r.Kind == KindWatch {
			seen[r.Checked] = true
		}
	}
	if len(seen) != writers || len(x.Files[Path].Data) > 1<<20 {
		t.Fatalf("kept %d of %d writes, %d bytes", len(seen), writers, len(x.Files[Path].Data))
	}
}

func TestRotationDropsLargeObsoleteRecord(t *testing.T) {
	x := system.NewFake()
	for _, r := range []Record{
		{Result: "ok", Release: "old", Error: strings.Repeat("x", 800<<10)},
		{Result: "ok", Release: "current"},
		{Kind: KindWatch, Result: ResultFailed, Release: "current", Error: strings.Repeat("x", 240<<10)},
	} {
		if err := Append(x, r); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := Read(x)
	if err != nil || len(recs) != 2 || recs[0].Release != "current" || recs[1].Kind != KindWatch {
		t.Fatalf("kept %d records, %v", len(recs), err)
	}
}
