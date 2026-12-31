package cli

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/provider"
)

func TestNetworkHostKeyQuestion(t *testing.T) {
	isolate(t)
	cfg, err := config.Load(register(t, config.StarterFor("work", "ssh")))
	if err != nil {
		t.Fatal(err)
	}
	pt := openPTYTerm(t, 80)
	old := os.Stdin
	os.Stdin = pt.slave
	defer func() { os.Stdin = old }()
	var out, msg bytes.Buffer
	s := sshTargetFor(t.Context(), cfg, addr{host: "work"}, options{json: true, internetOnly: true}, &out, &msg)
	keys := []provider.HostKey{{Type: "ssh-ed25519", Blob: "YWJj"}}
	if _, err := pt.master.WriteString("n\n"); err != nil {
		t.Fatal(err)
	}
	if s.ConfirmKeys("work", keys) {
		t.Fatal("accepted the key")
	}
	s.Vouched("work", keys, "already known")
	if s.Stdout != &out || out.Len() != 0 || !strings.Contains(msg.String(), "Does it match?") || !strings.Contains(msg.String(), "Pinned work") {
		t.Fatalf("stdout %q, stderr %q", out.String(), msg.String())
	}
}
