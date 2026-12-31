package backup

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/system"
)

func TestLabel(t *testing.T) {
	for in, want := range map[string]string{"/home/agent": "home-agent", "/srv/data/x": "srv-data-x", "/": "root"} {
		if got := Label(in); got != want {
			t.Errorf("Label(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAccountFor(t *testing.T) {
	agent := system.User{Name: "agent", Home: "/home/agent"}
	admin := system.User{Name: "admin", Home: "/home/admin"}
	for in, want := range map[string]string{
		"/home/agent":          "agent",
		"/home/agent/projects": "agent",
		"/home/agentx":         "root",
		"/home/admin/notes":    "admin",
		"/srv":                 "root",
	} {
		if got := accountFor(in, agent, admin); got != want {
			t.Errorf("accountFor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReaderRunsAsTheOwnerWithACleanEnvironment(t *testing.T) {
	cmd := ReaderCommand(Source{Path: "/home/agent", Account: "agent", Label: "home-agent"}, []string{"node_modules", "a b"})
	got := strings.Join(cmd, " ")
	if !strings.HasPrefix(got, "/usr/sbin/runuser -u agent -- env -i PATH=/usr/bin:/bin LANG=C.UTF-8 LC_ALL=C.UTF-8 LANGUAGE= /bin/sh -c ") {
		t.Errorf("reader does not start as the agent with a clean environment: %s", got)
	}
	if cmd[len(cmd)-1] != "--exclude=a b" || cmd[len(cmd)-3] != "/home/agent" {
		t.Errorf("path and excludes are not separate arguments: %q", cmd)
	}
	root := ReaderCommand(Source{Path: "/srv", Account: "root"}, nil)
	if root[0] != "env" {
		t.Errorf("root reader: %q", root)
	}
}

func TestParseSummary(t *testing.T) {
	out := `{"message_type":"status","percent_done":0.5}
{"message_type":"summary","snapshot_id":"4f1c2a9e0000","data_added":10,"total_bytes_processed":20}`
	s, ok := parseSummary(out)
	if !ok || s.SnapshotID != "4f1c2a9e0000" || s.DataAdded != 10 || s.TotalBytes != 20 {
		t.Errorf("parseSummary = %+v, %v", s, ok)
	}
	if _, ok := parseSummary("garbage"); ok {
		t.Error("parseSummary accepted garbage")
	}
}

// What restic 0.20.0 printed for a snapshot file whose contents no longer
// match its ID, on a MinIO repository.
func TestUnreadableReadsResticsErrors(t *testing.T) {
	for _, stderr := range []string{
		"failed to load snapshot bcd2bd9d: LoadRaw(<snapshot/bcd2bd9db4>): invalid data returned",                                                              // forget
		`{"message_type":"exit_error","code":1,"message":"failed to load snapshot bcd2bd9d: LoadRaw(\u003csnapshot/bcd2bd9db4\u003e): invalid data returned"}`, // snapshots --json
		"Fatal: failed loading snapshot: failed to load snapshot bcd2bd9d: LoadRaw(<snapshot/bcd2bd9db4>): invalid data returned",                              // prune
	} {
		err := &system.ExitError{Cmd: system.C(ResticBin, "forget"), Result: system.Result{ExitCode: 1, Stderr: stderr}}
		if got := unreadable(err); got != "bcd2bd9d" {
			t.Errorf("unreadable(%q) = %q", stderr, got)
		}
	}
	// Damage restic 0.20.0 reports in other words: authentication, and a
	// file shorter than any ciphertext.
	for _, stderr := range []string{
		"failed to load snapshot bcd2bd9d: ciphertext verification failed",
		"failed to load snapshot bcd2bd9d: invalid data in snapshot file, too short",
		// Noise before the line that names the file.
		"Load(<snapshot/bcd2bd9db4>, 0, 0) returned error, retrying after 552ms: Access Denied.\nfailed to load snapshot bcd2bd9d: LoadRaw(<snapshot/bcd2bd9db4>): invalid data returned",
		// restic 0.19.1's warning for a file it skips.
		`Ignoring "bcd2bd9db4": failed to load snapshot bcd2bd9d: LoadRaw(<snapshot/bcd2bd9db4>): invalid data returned`,
	} {
		err := &system.ExitError{Cmd: system.C(ResticBin, "forget"), Result: system.Result{ExitCode: 1, Stderr: stderr}}
		if got := unreadable(err); got != "bcd2bd9d" {
			t.Errorf("unreadable(%q) = %q", stderr, got)
		}
	}
	// A file that could not be fetched is not damaged, nor is a lock.
	for _, stderr := range []string{
		"failed to load snapshot bcd2bd9d: client.GetObject: Access Denied.",
		`{"message_type":"exit_error","code":1,"message":"failed to load snapshot bcd2bd9d: client.GetObject: The operation is not valid for the object's storage class"}`,
		"failed to load snapshot bcd2bd9d: client.GetObject: We encountered an internal error, please try again.",
		"Fatal: unable to create lock in backend: repository is already locked",
		// "invalid data returned" in a later line is not this file's cause.
		"failed to load snapshot bcd2bd9d: Access Denied.\nsomething else: invalid data returned",
		// Nor in the same JSON message after an escaped newline.
		`{"message_type":"exit_error","code":1,"message":"failed to load snapshot bcd2bd9d: Access Denied.\nLoadRaw(\u003csnapshot/bcd2bd9db4\u003e): invalid data returned"}`,
		// The words must open the cause, not appear in it.
		"failed to load snapshot bcd2bd9d: client.GetObject: response too short",
		"failed to load snapshot bcd2bd9d: client.GetObject: Access Denied (ciphertext verification failed)",
	} {
		err := &system.ExitError{Cmd: system.C(ResticBin, "forget"), Result: system.Result{ExitCode: 1, Stderr: stderr}}
		if got := unreadable(err); got != "" {
			t.Errorf("unreadable(%q) = %q, want none", stderr, got)
		}
	}
	// Only stderr counts: a damage message in stdout is not restic's error.
	stdout := &system.ExitError{Cmd: system.C(ResticBin, "forget"), Result: system.Result{ExitCode: 1,
		Stdout: "failed to load snapshot bcd2bd9d: LoadRaw(<snapshot/bcd2bd9db4>): invalid data returned"}}
	if got := unreadable(stdout); got != "" {
		t.Errorf("unreadable(damage in stdout only) = %q, want none", got)
	}
	if unreadable(nil) != "" {
		t.Error("unreadable(nil)")
	}
}

// Exercise the actual reader without switching accounts. Tar still produces
// an archive on a failed read. The diagnostic is what distinguishes it
// from a file that changed while being archived.
func TestReaderWarnings(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read mode 000 files")
	}
	if out, _ := exec.Command("tar", "--version").Output(); !strings.Contains(string(out), "GNU tar") {
		t.Skip("needs GNU tar")
	}
	dir := t.TempDir()
	write := func(name string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, mode); err != nil {
			t.Fatal(err)
		}
	}
	write("busy", make([]byte, 128*1024), 0o600)
	write("excluded", nil, 0)
	write("vanishes", nil, 0600)
	run := func() Status {
		t.Helper()
		args := ReaderCommand(Source{Account: "root", Path: dir}, []string{"excluded"})
		args = append(args, "--sort=name", "--checkpoint=2", "--checkpoint-action=exec=touch busy; rm -f vanishes")
		var diag strings.Builder
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stderr = &diag
		cmd.Stdout = io.Discard // A pipe as in restic. Tar skips reading file data for /dev/null.
		if err := cmd.Run(); err != nil {
			t.Fatalf("tar: %v: %s", err, diag.String())
		}
		var st Status
		st.tarWarnings(dir, diag.String())
		return st
	}
	if st := run(); st.Skipped != 0 {
		t.Errorf("live file or exclusion counted: %+v", st)
	}
	write("hidden\x1b[2J\nname", nil, 0)
	st := run()
	if st.Skipped != 1 || len(st.Examples) != 1 || !strings.Contains(st.Examples[0], "hidden") || strings.ContainsAny(st.Examples[0], "\n\x1b") {
		t.Errorf("missing or unquoted warning: %+v", st)
	}
}

func TestTarWarningsBounded(t *testing.T) {
	var st Status
	st.tarWarnings("/first", strings.Repeat("subprocess env: tar: ./bad\x1b[2J: Warning: Cannot open: Permission denied\n", 9))
	st.tarWarnings("/second", `subprocess /usr/sbin/runuser: tar: "./volume/": file is on a different filesystem; not dumped
subprocess /usr/sbin/runuser: tar: "./busy": file changed as we read it
restic retry
`)
	var out strings.Builder
	st.printSkipped(&out, "lab")
	if st.Skipped != 10 || strings.Count(out.String(), "bad") != 3 || !strings.Contains(out.String(), "volume") || strings.ContainsAny(out.String(), "\x1b") {
		t.Errorf("unexpected warnings: %q", out.String())
	}
}

func TestTarVanished(t *testing.T) {
	var st Status
	st.tarWarnings("/home/agent", `subprocess env: tar: "./gone": File removed before we read it
subprocess env: tar: "./gone2": Warning: Cannot stat: No such file or directory
tar: "./gone3": Warning: Cannot open: No such file or directory
tar: "./private": Warning: Cannot open: Permission denied
`)
	if st.Skipped != 1 || len(st.Examples) != 1 || !strings.Contains(st.Examples[0], "private") {
		t.Fatalf("live tree: %+v", st)
	}
}
