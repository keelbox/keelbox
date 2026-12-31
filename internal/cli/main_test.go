package cli

import (
	"context"
	"os"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/provider/vm"
	"github.com/keelbox/keelbox/internal/testguard"
)

// TestMain keeps every test off real boxes: destroy's Tailscale sign-out
// would otherwise run ssh to the fake clouds' addresses.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "__settings" {
		os.Exit(settingsHere(os.Args[2], os.Stdin, os.Stdout))
	}
	if os.Getenv(fakeSudoEnv) == "1" {
		os.Exit(fakeSudo(os.Args[1:]))
	}
	signOutTailscale = func(context.Context, *config.Config, string, options) error { return nil }
	// The same choices on every machine: tests that want a Mac say so.
	localPlatform = func() machineFacts { return parseProbe(ubuntuProbe) }
	vmHost = func(context.Context) vm.Host { return vm.Host{OS: hostOS} }
	// Tests run as a script would, also when an agent runs them.
	_ = os.Unsetenv("CLAUDECODE")
	for _, v := range []string{"KEELBOX_AGENT", "CODEX_THREAD_ID", "CODEX_SESSION_ID"} {
		_ = os.Unsetenv(v)
	}
	// No test reads the skills of whoever runs it.
	empty, err := os.MkdirTemp("", "kb-skills-")
	if err != nil {
		panic(err)
	}
	skillHome = func() (string, error) { return empty, nil }
	testguard.Main(m, func() { _ = os.RemoveAll(empty) })
}
