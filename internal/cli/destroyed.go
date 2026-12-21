package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
)

// keelbox destroy deletes a cloud box's server and keeps its config, so
// that keelbox up can create the box again. This computer notes that the
// server is gone, beside the config, so that keelbox ls, keelbox status
// --all and the question "Which box?" can say so without asking the cloud.
// Like the parked note it is never the authority: a command that finds a
// server deletes it.

// destroyedMark is this computer's note that keelbox destroy deleted a
// box's server.
type destroyedMark struct {
	At time.Time `json:"at"`
	// Left marks a destroy that deleted the server but left snapshots of
	// the box: the next destroy deletes them, those taken before At, and
	// forgets the box. Address is the server's, for that. Unlike the rest
	// of this note, it is kept for a box run from its own config file too,
	// by the box's name, as the parked note is.
	Left    bool   `json:"left,omitempty"`
	Address string `json:"address,omitempty"`
}

func destroyedMarkPath(box string) string { return filepath.Join(boxesDir(), box+".destroyed.json") }

func loadDestroyedMark(box string) (destroyedMark, bool) {
	data, err := os.ReadFile(destroyedMarkPath(box))
	if err != nil {
		return destroyedMark{}, false
	}
	var m destroyedMark
	if json.Unmarshal(data, &m) != nil || m.At.IsZero() {
		return destroyedMark{}, false
	}
	return m, true
}

func saveDestroyedMark(box string, m destroyedMark) error {
	if err := os.MkdirAll(boxesDir(), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(destroyedMarkPath(box), append(data, '\n'), 0o600)
}

func forgetDestroyedMark(box string) { _ = os.Remove(destroyedMarkPath(box)) }

// destroyedStatus is a destroyed box's status in keelbox ls and keelbox
// status --all: when, and the ways on.
func destroyedStatus(box string, m destroyedMark) string {
	if m.Left {
		return "server destroyed " + day(m.At) + "; snapshots left: keelbox destroy " + box
	}
	return "server destroyed " + day(m.At) + ": keelbox up " + box + " or keelbox forget " + box
}

// stdoutIsTerminal reports whether a person reads out as it is written;
// tests replace it.
var stdoutIsTerminal = func(out io.Writer) bool {
	f, ok := out.(*os.File)
	return ok && prompt.IsTerminal(f)
}

// noteDestroyed is the end of a keelbox destroy that deleted the server of
// a box in the registry, at at: it notes here that the server is gone and,
// on a terminal, says that the config is kept and what to do with it.
func noteDestroyed(cfg *config.Config, o options, at time.Time, stdout, stderr io.Writer) {
	box := cfg.Box
	if boxRef(cfg, o.configFile) != box || !isRegistered(box) {
		return // a config file of the user's own: the registry has nothing to note
	}
	if err := saveDestroyedMark(box, destroyedMark{At: at}); err != nil {
		notef(stderr, "warning: could not note here that the server is destroyed: %v", err)
	}
	if stdoutIsTerminal(stdout) {
		fmt.Fprintf(stdout, "keelbox: %s's config is kept: keelbox up %s creates the server again, keelbox forget %s removes the box from keelbox.\n", box, box, box)
	}
}
