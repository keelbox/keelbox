// Package logbook is the box's change record: one JSON line per apply and
// per action a day-two run takes, appended to a root-owned file on the box.
// It records what keelbox changed, never command output or secrets
// (docs/adr/0031-logbook-kinds.md).
package logbook

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// Dir and Path locate the logbook on the box.
const (
	Dir      = "/var/lib/keelbox"
	Path     = Dir + "/logbook.jsonl"
	maxBytes = 1 << 20
	lockPath = "/run/keelbox-logbook.lock"
)

// Kinds of record. An apply record has no kind field, so a reader that
// knows no kinds reads it as an apply.
const (
	KindApply = "apply"
	KindWatch = "watch" // a restart or a change of size
	// KindAgents is an agent CLI upgrade or rollback by the agent store
	// (ADR 0088). Nothing writes it; it is kept so such records on a box
	// still read.
	KindAgents = "agents"
	KindDoctor = "doctor" // a scheduled doctor check changed state
	KindPower  = "power"  // the box came back after an unclean shutdown
	// KindInstall is a package request of the agent's and what became of
	// it (docs/adr/0074-agent-permissions.md).
	KindInstall = "install"
	KindNetwork = "network" // an owner's outbound policy edit
)

// Kinds lists every kind a record may carry.
var Kinds = []string{KindApply, KindWatch, KindAgents, KindDoctor, KindPower, KindInstall, KindNetwork}

// Results of a day-two record. Apply records also use partial and
// interrupted.
const (
	ResultOK     = "ok"
	ResultFailed = "failed"
)

// Record is one apply, or one action of a day-two run.
type Record struct {
	Time time.Time `json:"time"`
	// Kind is empty for an apply (KindApply); see Kinds.
	Kind    string `json:"kind,omitempty"`
	Box     string `json:"box"`
	Keelbox string `json:"keelbox"`
	// Release is the release the box is on. A day-two record carries the
	// release of the box's last converged apply, so an older keelbox that
	// takes the newest record as the last apply still reads the box's
	// release from it.
	Release string `json:"release"`
	// FromRelease is the release the box was on before, when this apply
	// moved it: an upgrade, or a downgrade with --allow-downgrade.
	FromRelease string          `json:"from_release,omitempty"`
	ConfigHash  string          `json:"config_hash"`
	Result      string          `json:"result"` // ok | partial (a soft step failed) | failed | interrupted (Ctrl-C, between two steps)
	Error       string          `json:"error,omitempty"`
	Checked     int             `json:"checked"`
	Changes     []engine.Change `json:"changes"`
	Deferred    []engine.Change `json:"deferred,omitempty"`
	Failed      []engine.Change `json:"failed,omitempty"`
	Seconds     float64         `json:"seconds"`
}

// IsApply reports whether r records an apply.
func (r Record) IsApply() bool { return r.Kind == "" || r.Kind == KindApply }

// Append normally writes one line with O_APPEND. Serialise all writers
// across rotation, including the install service and unattended runs.
func Append(x system.Executor, r Record) error {
	return x.WithFileLock(lockPath, func() error { return appendLocked(x, r) })
}

func appendLocked(x system.Executor, r Record) error {
	if r.Kind == KindApply {
		r.Kind = ""
	}
	if err := r.check(); err != nil {
		return err
	}
	if r.Changes == nil {
		r.Changes = []engine.Change{}
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := x.MkdirAll(Dir, 0o755, "root", "root"); err != nil {
		return err
	}
	line = append(line, '\n')
	if len(line) > maxBytes {
		return fmt.Errorf("logbook entry exceeds %d bytes. Reduce the number of changes and retry keelbox apply %s", maxBytes, r.Box)
	}
	st, err := x.Stat(Path)
	if err != nil {
		return err
	}
	if st.Exists && !st.IsRegular {
		return fmt.Errorf("logbook is not a regular file. Restore %s from a backup", Path)
	}
	if st.Size+int64(len(line)) <= maxBytes {
		return x.AppendFile(Path, line, 0o644, "root", "root")
	}
	data, err := x.ReadFile(Path)
	if err != nil {
		return err
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n') // A torn write must not swallow the new record.
	}
	kept, err := rotate(append(data, line...))
	if err != nil {
		return err
	}
	return x.WriteFile(Path, kept, 0o644, "root", "root")
}

// rotate keeps the most recent half of the file and, even if older, the
// latest apply attempt (doctor) and latest converged apply (rollback).
// Keep whole lines, including fields only a newer keelbox understands.
// A single atomic replacement leaves older readers one chronological file.
func rotate(data []byte) ([]byte, error) {
	lines := bytes.SplitAfter(data, []byte{'\n'})
	lines = lines[:len(lines)-1] // The new record always ends in a newline.
	attempt, converged := -1, -1
	malformed := make(map[int]bool)
	for i, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			// Preserve unrecognised lines verbatim, even outside the tail.
			malformed[i] = true
			continue
		}
		if r.IsApply() {
			attempt = i
		}
		if r.converged() {
			converged = i
		}
	}
	// Reserve space for required records before taking the recent tail.
	required := func(i int) bool { return i == attempt || i == converged || i == len(lines)-1 || malformed[i] }
	size := 0
	for i, line := range lines {
		if required(i) {
			size += len(line)
		}
	}
	if size > maxBytes {
		return nil, fmt.Errorf("logbook records exceed %d bytes. Archive %s and shorten the error details in the last apply records", maxBytes, Path)
	}
	first := len(lines) - 1
	for first > 0 {
		if !required(first - 1) {
			if size+len(lines[first-1]) > maxBytes/2 {
				break
			}
			size += len(lines[first-1])
		}
		first--
	}
	kept := make([]byte, 0, size)
	for i, line := range lines {
		if i >= first || required(i) {
			kept = append(kept, line...)
		}
	}
	return kept, nil
}

func (r Record) converged() bool {
	return r.IsApply() && r.Result != "failed" && r.Result != "interrupted"
}

// check keeps day-two records readable by a reader that knows no kinds:
// they carry the box's release, and a result an older doctor can report (it reads a
// partial record's first failed step, so a record without one would stop
// it).
func (r Record) check() error {
	if r.IsApply() {
		return nil
	}
	if !contains(Kinds, r.Kind) {
		return fmt.Errorf("logbook: unknown record kind %q", r.Kind)
	}
	if r.Release == "" {
		return fmt.Errorf("logbook: a %s record needs the box's release", r.Kind)
	}
	if r.Result != ResultOK && r.Result != ResultFailed {
		return fmt.Errorf("logbook: a %s record's result is ok or failed, not %q", r.Kind, r.Result)
	}
	return nil
}

// Action records what a day-two run did. It fills the time, the box and
// the box's release from the last converged apply, and refuses when the
// box has never been applied: then nothing installed the run.
func Action(x system.Executor, r Record) error {
	if r.IsApply() {
		return fmt.Errorf("logbook: Action records day-two runs; apply records use Append")
	}
	return x.WithFileLock(lockPath, func() error {
		last, err := LastApplied(x)
		if err != nil {
			return err
		}
		if last == nil {
			return fmt.Errorf("logbook: no apply recorded, so no release to record the %s action against", r.Kind)
		}
		if r.Time.IsZero() {
			r.Time = time.Now().UTC()
		}
		if r.Box == "" {
			r.Box = last.Box
		}
		r.Release = last.Release
		if r.Result == "" {
			r.Result = ResultOK
		}
		return appendLocked(x, r)
	})
}

// LastApplied returns the newest readable converged apply. An unrelated
// damaged line must not stop writers from recording the box's release.
func LastApplied(x system.Executor) (*Record, error) {
	recs, err := Read(x)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].converged() {
			return &recs[i], nil
		}
	}
	return nil, err
}

// BinaryStep records when apply replaces the installed CLI.
const BinaryStep = "keelbox-binary"

// BoxVersion returns the installed CLI and last applied release. A failed
// or interrupted apply may have swapped the binary before it stopped.
func BoxVersion(recs []Record) (version, release string) {
	for i := len(recs) - 1; i >= 0; i-- {
		r := &recs[i]
		if r.converged() {
			if version == "" {
				version = r.Keelbox
			}
			return version, r.Release
		}
		if version == "" && r.IsApply() {
			for _, c := range r.Changes {
				if c.Module == "logbook" && c.Step == BinaryStep {
					version = r.Keelbox
					break
				}
			}
		}
	}
	return version, ""
}

// Last returns the newest record of kind in recs, or nil.
func Last(recs []Record, kind string) *Record {
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Kind == kind || (kind == KindApply && recs[i].IsApply()) {
			return &recs[i]
		}
	}
	return nil
}

// Read returns all readable records, oldest first, and reports the first
// malformed line so doctor can still flag it.
func Read(x system.Executor) ([]Record, error) {
	data, err := x.ReadFile(Path)
	if err != nil {
		return nil, err
	}
	var out []Record
	for i, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		var r Record
		if decodeErr := json.Unmarshal([]byte(l), &r); decodeErr != nil {
			if err == nil {
				err = fmt.Errorf("%s line %d: %w", Path, i+1, decodeErr)
			}
			continue
		}
		out = append(out, r)
	}
	return out, err
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
