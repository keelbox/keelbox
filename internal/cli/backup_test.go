package cli

import (
	"bytes"
	"strings"
	"testing"
)

// --remove-unreadable takes a snapshot ID, checked before any box is
// reached, and reaches the box as given.
func TestRemoveUnreadableFlag(t *testing.T) {
	for _, args := range [][]string{
		{"backup", "acme", "--remove-unreadable", "latest"},
		{"backup", "acme", "--remove-unreadable", "--list"},
		{"backup", "acme", "--remove-unreadable", "12ab"},
		{"backup", "acme", "--remove-unreadable", "4f3a9c1e", "--list"},
	} {
		var out, errb bytes.Buffer
		if code := Main(args, &out, &errb); code != 2 || !strings.Contains(errb.String(), "keelbox backup acme --remove-unreadable 4f3a9c1e") {
			t.Errorf("%v: exit %d %s", args, code, errb.String())
		}
	}
	if got := strings.Join(remoteExtra(options{removeUnreadable: "4f3a9c1e"}), " "); got != "--remove-unreadable 4f3a9c1e" {
		t.Errorf("remote arguments: %q", got)
	}
}
