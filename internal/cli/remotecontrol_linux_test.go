package cli

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

// On a real terminal: Claude Code finds stderr as wide as the terminal, and
// the cursor it hid is shown again, though the relay dropped the text that
// showed it.
func TestRemoteControlLeavesTheTerminalSane(t *testing.T) {
	cfg, sh, stub := rcBox(t, 1, 0, `echo "size $(stty size <&2)" >> "$d/box.log"
printf '\033[?25lConnected'
`+rcUserAnswers+`printf 'Error: \033[?25h' >&2`+"\n")
	pt := openPTYTerm(t, 90)
	os.Stdout, os.Stderr = pt.slave, pt.slave
	var buf bytes.Buffer
	if !remoteControlLogin(context.Background(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("not running:\n%s", buf.String())
	}
	if size := stub.asked("size"); len(size) != 1 || size[0] != "50 90" {
		t.Errorf("the size of stderr: %q", size)
	}
	pt.expect(t, pt.expect(t, 0, `\x1b\[\?25lConnected`), `\x1b\[\?25h`)
	if strings.Contains(pt.output(), "Error") {
		t.Errorf("on the terminal: %q", pt.output())
	}
}

// With 2>log, ssh still writes the remote terminal to stdout.
func TestRemoteControlRestoresCursorWithRedirectedStderr(t *testing.T) {
	cfg, sh, stub := rcBox(t, 1, 0, `printf '\033[?25lConnected'`+"\n"+rcUserAnswers+`printf '\033[?25h' >&2`+"\n")
	pt := openPTYTerm(t, 90)
	os.Stdout = pt.slave // rcBox keeps stderr in a file
	var buf bytes.Buffer
	if !remoteControlLogin(t.Context(), cfg, sh, nil, signInView{}, &buf, &buf) {
		t.Fatalf("not running:\n%s", buf.String())
	}
	pt.expect(t, pt.expect(t, 0, `\x1b\[\?25lConnected`), `\x1b\[\?25h`)
	if got := stub.shown(); got != "" {
		t.Errorf("redirected stderr: %q", got)
	}
}
