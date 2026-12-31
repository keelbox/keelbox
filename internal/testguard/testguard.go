// Package testguard keeps unit tests off the machine that runs them. Every
// package with tests calls Main from its TestMain.
package testguard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// standIns are the commands through which keelbox changes a machine or
// reaches another one. A test that needs one puts its own first in PATH.
var standIns = []string{"sudo", "ssh", "scp", "sftp", "ssh-copy-id", "systemctl"}

// Main runs a package's tests, then cleanup, and exits.
func Main(m *testing.M, cleanup ...func()) {
	if why := refuse(os.Args, os.Geteuid()); why != "" {
		fmt.Fprintln(os.Stderr, why)
		os.Exit(1)
	}
	code := run(m.Run)
	for _, f := range cleanup {
		f()
	}
	os.Exit(code)
}

func refuse(args []string, euid int) string {
	// A command that starts itself again (sudo SELF __keys) gets the
	// test binary, which would ignore the word and run every test.
	if len(args) > 1 && strings.HasPrefix(args[1], "__") {
		return "This is a test binary, not keelbox. It does not run " + args[1] + "."
	}
	// As root keelbox takes the config folder from SUDO_USER, so a test's
	// own HOME does not keep it out of that person's real one.
	if euid == 0 {
		return "keelbox's tests do not run as root. Run them from an ordinary account, without sudo."
	}
	return ""
}

// run calls tests with the stand-ins first in PATH. It fails if one was
// used, also when the test took the failed command for an expected error.
func run(tests func() int) int {
	dir, err := os.MkdirTemp("", "kb-testguard-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	used := filepath.Join(dir, "used")
	for _, name := range standIns {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> '" + used + "'\necho 'testguard: a test started the real " + name + "' >&2\nexit 97\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if err := os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	code := tests()
	if calls, err := os.ReadFile(used); err == nil {
		fmt.Fprintf(os.Stderr, "FAIL: tests started commands without their own stand-in:\n%s", calls)
		return 1
	}
	return code
}
