package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// plainPath is a path every shell reads as one word, with a leading ~.
var plainPath = regexp.MustCompile(`^[~/][A-Za-z0-9/._+@-]*$`)

// keelboxCommand is how the user runs this keelbox again: "keelbox" when
// that name finds this program, else its path. An older copy on PATH can
// refuse a config this one has just written.
func keelboxCommand() string {
	const name = "keelbox"
	exe, err := selfExe()
	if err != nil || !strings.HasPrefix(filepath.Base(exe), name) {
		return name
	}
	if found, err := exec.LookPath(name); err == nil {
		here, herr := os.Stat(exe)
		there, terr := os.Stat(found)
		if herr == nil && terr == nil && os.SameFile(here, there) {
			return name
		}
	}
	if p := tildePath(exe); plainPath.MatchString(p) {
		return p
	}
	return quoteSh(exe)
}
