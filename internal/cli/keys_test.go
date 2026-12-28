package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/runlock"
	"github.com/keelbox/keelbox/internal/system"
)

type keyBox struct {
	*system.Fake
	lock string
	t    *testing.T
}

func newKeyBox(t *testing.T, keys ...string) *keyBox {
	t.Helper()
	x := system.NewFake()
	lastApplied(t, x, keys...)
	for i, user := range []string{"admin", "agent"} {
		x.AddUser(user, 1001+i)
		u, _ := x.LookupUser(user)
		b := modules.AuthorizedKeys(u, keys)
		if err := x.UserFS(user).WriteFile(b.Path, []byte(b.Render("# by hand\n")), 0600, user, ""); err != nil {
			t.Fatal(err)
		}
	}
	x.UserWrites = nil
	return &keyBox{x, filepath.Join(t.TempDir(), "apply.lock"), t}
}

func (x *keyBox) run(q keyRequest) (keyResult, error) {
	q.Box = "acme"
	return runKeys(x.t.Context(), x, q, x.lock, "")
}

func (x *keyBox) check(k keysOnBox) {
	x.t.Helper()
	got, found, err := lastKeys(x)
	data, _ := x.ReadFile(modules.ConfigPath)
	copied, ok := copyKeys(data)
	if err != nil || !found || !ok || !sameKeys(got, k) || !sameKeys(copied, k) {
		x.t.Fatalf("want %+v, record %+v, copy %+v, err %v", k, got, copied, err)
	}
	for user, keys := range map[string][]string{"admin": k.Admin, "agent": k.Agent} {
		u, _ := x.LookupUser(user)
		b := modules.AuthorizedKeys(u, keys)
		data, err := x.UserFS(user).ReadFile(b.Path)
		if err != nil || string(data) != b.Render("# by hand\n") {
			x.t.Fatalf("%s: %v\n%s", user, err, data)
		}
	}
}

func TestKeysAddRemove(t *testing.T) {
	for _, agentOnly := range []bool{false, true} {
		x := newKeyBox(t, laptopA) // no record, before ADR 0097
		a, ab := []string{laptopA}, []string{laptopA, laptopB}
		want := keysOnBox{ab, ab}
		if agentOnly {
			want.Admin = a
		}
		q := keyRequest{Add: laptopB, AgentOnly: agentOnly}
		if r, err := x.run(q); err != nil || !r.Changed {
			t.Fatalf("add: %+v %v", r, err)
		}
		x.check(want)
		rec := x.Files[KeysRecord]
		copyFile := x.Files[modules.ConfigPath]
		writes := len(x.UserWrites)
		q.Add = keyBlob(laptopB) + " new comment"
		if r, err := x.run(q); err != nil || r.Changed || writes != len(x.UserWrites) || x.Files[KeysRecord] != rec || x.Files[modules.ConfigPath] != copyFile {
			t.Fatalf("add twice: %+v %v", r, err)
		}
		if agentOnly && !slices.Equal(x.UserWrites, []string{"/home/agent/.ssh/authorized_keys"}) {
			t.Fatalf("agent only: %v", x.UserWrites)
		}
		r, err := x.run(keyRequest{Remove: keyInfo(laptopB).short(), Mine: keyInfo(laptopA).Fingerprint})
		if err != nil || r.Removed != laptopB || !strings.Contains(strings.Join(r.Notes, " "), "Unidentified") {
			t.Fatalf("remove: %+v %v", r, err)
		}
		x.check(keysOnBox{a, a})
		if f := x.Files[removedKeysPath]; f.Mode != 0600 || f.Owner != "root" {
			t.Fatalf("mode %o owner %s", f.Mode, f.Owner)
		}
		// Lost reply. Retrying finishes the local edit too.
		if r, err := x.run(keyRequest{Remove: "laptop-b"}); err != nil || r.Removed != laptopB {
			t.Fatal(r, err)
		}
		if _, err := x.run(q); err != nil {
			t.Fatal(err)
		}
		if marks, err := removedKeys(x); err != nil || len(marks) != 0 {
			t.Fatal(marks, err)
		}
	}
}

func TestKeysAgentOnlyChecksAdminAccess(t *testing.T) {
	x := newKeyBox(t, laptopA)
	q := keyRequest{Add: laptopB, AgentOnly: true}
	f := x.Files[modules.ConfigPath]
	data := f.Data
	f.Data = bytes.Replace(data, []byte("  agent:\n"), []byte("  agent:\n    permissions: full\n"), 1)
	if _, err := x.run(q); err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Fatal(err)
	}
	f.Data = data
	file := x.Files["/home/admin/.ssh/authorized_keys"]
	file.Data = append(file.Data, []byte(laptopB+"\n")...)
	if _, err := x.run(q); err == nil || !strings.Contains(err.Error(), "already opens the admin") || len(x.UserWrites) != 0 {
		t.Fatal(err)
	}
}

func TestKeysRefusals(t *testing.T) {
	for _, tc := range []struct {
		keys               []string
		remove, mine, want string
	}{
		{[]string{laptopA, laptopB}, "laptop-a", keyInfo(laptopA).Fingerprint, "this computer"},
		{[]string{laptopA}, "laptop-a", "", "last admin key"},
		{[]string{laptopA, keyBlob(laptopB) + " laptop-a"}, "laptop-a", "", "more than one"},
		{[]string{laptopA, laptopB}, "absent", "", "no matching"},
	} {
		x := newKeyBox(t, tc.keys...)
		_, err := x.run(keyRequest{Remove: tc.remove, Mine: tc.mine})
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(x.UserWrites) > 0 || x.Files[KeysRecord] != nil || x.Files[removedKeysPath] != nil {
			t.Errorf("%s: %v, writes %v", tc.want, err, x.UserWrites)
		}
		if tc.want == "more than one" && strings.Count(err.Error(), "SHA256:") != 2 {
			t.Errorf("missing candidates: %s", err)
		}
	}
	x := newKeyBox(t, laptopA)
	lock, err := runlock.Apply(x.lock, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	if _, err = x.run(keyRequest{Add: laptopB}); !errors.Is(err, runlock.ErrBusy) || !strings.Contains(err.Error(), "keelbox keys add acme") || x.Files[KeysRecord] != nil {
		t.Fatal(err)
	}
}

func TestKeysStaleApplyAndRollback(t *testing.T) {
	x := newKeyBox(t, laptopA, laptopB)
	stale, _ := x.ReadFile(modules.ConfigPath)
	c, _ := config.Parse(stale, "old")
	if _, err := x.run(keyRequest{Remove: "laptop-b"}); err != nil {
		t.Fatal(err)
	}
	c.Users.Agent.SSHAuthorizedKeys = []string{keyBlob(laptopB) + " different"}
	c.Users.Admin.SSHAuthorizedKeys = []string{laptopA}
	e := &engine.Env{Cfg: c, X: x}
	rec := x.Files[KeysRecord]
	for _, flag := range []bool{false, true} {
		var out bytes.Buffer
		if code := applyKeepingKeys(e, flag, &out, func() int { t.Fatal("applied"); return 0 }); code != 1 || !strings.Contains(out.String(), "keelbox keys add acme") || !strings.Contains(out.String(), "Take its line out") {
			t.Errorf("stale apply %v: %d %s", flag, code, out.String())
		}
		// Even a copy rewritten by an older binary must be checked.
		x.AddFile(modules.ConfigPath, string(stale), 0600)
		out.Reset()
		if path, ok := rollbackConfig(x, "acme", flag, &out); ok || path != "" || x.Files[KeysRecord] != rec || x.Files[RollbackConfig] != nil || !strings.Contains(out.String(), "keelbox keys add acme") {
			t.Errorf("stale rollback %v: %s %s", flag, path, out.String())
		}
	}
}

func TestKeysHostileFile(t *testing.T) {
	x := newKeyBox(t, laptopA)
	const path = "/home/agent/.ssh/authorized_keys"
	fake := keyBlob(laptopB) + " \x1b[2J\u202ehidden"
	file := x.Files[path]
	file.Data = append(file.Data, []byte(strings.Repeat(`command="echo a b",restrict `+fake+"\n", 100))...)
	r, err := x.run(keyRequest{Mine: keyInfo(laptopA).Fingerprint})
	if err != nil || len(r.Keys) != 66 || len(r.Notes) != 1 {
		t.Fatalf("list %d %v %v", len(r.Keys), r.Notes, err)
	}
	for i, k := range r.Keys {
		if k.Managed != (i < 2) || k.Mine != (i < 2) || i >= 2 && !strings.Contains(k.Comment, `\x1b[2J\u202e`) {
			t.Fatalf("row %d: %+v", i, k)
		}
	}
	if _, err := x.run(keyRequest{Remove: keyInfo(laptopB).short()}); err == nil {
		t.Fatal("removed a key from untrusted input")
	}
	file.Data = []byte(strings.Repeat("x", maxAuthorizedKeys+1))
	r, err = x.run(keyRequest{})
	if err != nil || len(r.Keys) != 2 || len(r.Notes) != 1 {
		t.Fatalf("large file: %v %v", r, err)
	}
	file.Data = []byte("# >>> keelbox keys >>>\n" + fake + "\n# <<< keelbox keys <<<\n")
	r, err = x.run(keyRequest{})
	if err != nil || len(r.Keys) != 2 || r.Keys[1].Comment != "laptop-a" {
		t.Fatal(r, err)
	}
	if _, err = x.run(keyRequest{Add: keyBlob(laptopA) + " new"}); err != nil {
		t.Fatal(err)
	}
	if k, _, _ := lastKeys(x); hasSSHKey(k.Agent, laptopB) {
		t.Fatal("trusted a planted key")
	}
}

// Simulate loss of power after each successful rename, including the
// last one. A flush may fail even after a rename has taken effect.
type cutKeys struct {
	*keyBox
	left int
}
type cutUser struct {
	system.FS
	cut *cutKeys
}

func (x *cutKeys) wrote(err error) error {
	x.left--
	if x.left == 0 {
		return errors.New("power cut")
	}
	return err
}
func (x *cutKeys) WriteFile(p string, d []byte, m fs.FileMode, u, g string) error {
	return x.wrote(x.Fake.WriteFile(p, d, m, u, g))
}
func (x *cutKeys) UserFS(u string) system.FS                 { return cutUser{x.Fake.UserFS(u), x} }
func (u cutUser) ReadData(p string, n int64) ([]byte, error) { return system.ReadData(u.FS, p, n) }
func (u cutUser) WriteFile(p string, d []byte, m fs.FileMode, name, g string) error {
	return u.cut.wrote(u.FS.WriteFile(p, d, m, name, g))
}

func TestKeysCutAfterEveryWrite(t *testing.T) {
	for cut := 1; cut <= 4; cut++ {
		t.Run(fmt.Sprint(cut), func(t *testing.T) {
			x := &cutKeys{newKeyBox(t, laptopA), cut}
			if _, err := runKeys(t.Context(), x, keyRequest{Box: "acme", Add: laptopB}, x.lock, ""); err == nil || x.left != 0 {
				t.Fatalf("cut %d: %v", cut, err)
			}
			for _, user := range []string{"admin", "agent"} {
				f, _ := x.UserFS(user).ReadFile("/home/" + user + "/.ssh/authorized_keys")
				if !bytes.Contains(f, []byte(laptopA)) {
					t.Fatalf("lost %s's first key", user)
				}
			}
			// A local apply uses the copy left at the cut. Exercise the
			// actual block steps and config-copy step after the gate.
			data, _ := x.ReadFile(modules.ConfigPath)
			c, err := config.Parse(data, "copy")
			if err != nil {
				t.Fatal(err)
			}
			e := &engine.Env{X: x.Fake, Cfg: c}
			var log bytes.Buffer
			if code := applyKeepingKeys(e, false, &log, func() int {
				for _, b := range []engine.Block{modules.AuthorizedKeys(e.AdminUser(), c.Users.Admin.SSHAuthorizedKeys), modules.AuthorizedKeys(e.AgentUser(), c.Users.Agent.SSHAuthorizedKeys)} {
					if _, err := engine.ApplyStep(t.Context(), e, "host", engine.BlockStep("keys", b)); err != nil {
						t.Fatal(err)
					}
				}
				for _, step := range (modules.Logbook{}).Steps(e) {
					if step.Name == "config-copy" {
						if _, err := engine.ApplyStep(t.Context(), e, "logbook", step); err != nil {
							t.Fatal(err)
						}
					}
				}
				return 0
			}); code != 0 {
				t.Fatalf("apply stopped: %s", log.String())
			}
			x.check(keysOnBox{[]string{laptopA, laptopB}, []string{laptopA, laptopB}})
		})
	}
}

func TestKeysRecoveryRespectsLaterRemoval(t *testing.T) {
	x := &cutKeys{newKeyBox(t, laptopA), 1}
	for _, q := range []keyRequest{{Box: "acme", Add: laptopB}, {Box: "acme", Remove: "laptop-b"}} {
		x.left = 1
		if _, err := runKeys(t.Context(), x, q, x.lock, ""); err == nil || x.left != 0 {
			t.Fatal("expected interruption after the first write")
		}
	}
	data, _ := x.ReadFile(modules.ConfigPath)
	cfg, err := config.Parse(data, "copy")
	if err != nil {
		t.Fatal(err)
	}
	if keysGate(&engine.Env{X: x, Cfg: cfg}, false, io.Discard) {
		t.Fatal("recovered a key marked for removal")
	}
}

func TestKeyConfigEditing(t *testing.T) {
	home := isolate(t)
	pub := filepath.Join(home, "first.pub")
	if err := os.WriteFile(pub, []byte(laptopA+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "box.yaml")
	for _, form := range []string{
		"ssh_authorized_key_files: [" + pub + "] # kept",
		"ssh_authorized_key_files:\n      - " + pub + " # kept",
		"ssh_authorized_keys: # kept\n      - '" + laptopA + "' # first",
		"ssh_authorized_keys: ['" + laptopA + "'] # kept [first]",
		"ssh_authorized_keys: [] # kept\n    ssh_authorized_key_files: [" + pub + "]",
	} {
		text := "# heading\nversion: 1\nbox: acme\nusers:\n  admin:\n    " + form + "\n  agent:\n    " + form + "\n# end\n"
		if err := os.WriteFile(path, []byte(text), 0640); err != nil {
			t.Fatal(err)
		}
		existing := []string{laptopA}
		if err := editKeyConfig(path, keyRequest{Box: "acme", Add: laptopA}, keyResult{Managed: keysOnBox{existing, existing}}); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != text {
			t.Fatalf("duplicate add rewrote %s", form)
		}
		for _, removed := range []string{"", laptopB} {
			keep := []string{laptopA}
			if removed == "" {
				keep = append(keep, laptopB)
			}
			if err := editKeyConfig(path, keyRequest{Box: "acme", Add: laptopB}, keyResult{Removed: removed, Managed: keysOnBox{keep, keep}}); err != nil {
				t.Fatalf("%s: %v", form, err)
			}
			b, _ := os.ReadFile(path)
			fi, _ := os.Stat(path)
			if fi.Mode().Perm() != 0640 || !bytes.HasPrefix(b, []byte("# heading")) || !bytes.HasSuffix(b, []byte("# end\n")) || bytes.Count(b, []byte("# kept")) != 2 || bytes.Count(b, []byte(laptopA)) != 2 || bytes.Contains(b, []byte(laptopB)) != (removed == "") {
				t.Fatalf("%s\n%s", form, b)
			}
		}
	}
}

func TestKeysCLI(t *testing.T) {
	home := isolate(t)
	if code, _, errs := run("keys", "--mine"); code != 1 || !strings.Contains(errs, "ssh-keygen -t ed25519") {
		t.Fatalf("mine: %d %s", code, errs)
	}
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(home, ".ssh/id_ed25519.pub")
	if err := os.WriteFile(pub, []byte(laptopA+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := run("keys", "--mine"); code != 0 || out != laptopA+"\n" {
		t.Fatalf("mine: %d %s", code, out)
	}
	secret := "-----BEGIN OPENSSH PRIVATE KEY-----\nneverprintme\n"
	path := filepath.Join(home, "private.pub")
	if err := os.WriteFile(path, []byte(secret), 0600); err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{secret, path, laptopA + "\n" + laptopB, "ssh-rsa bad", "ssh-dss AAAA"} {
		if code, out, errs := run("keys", "add", "acme", arg); code != 2 || strings.Contains(out+errs, "neverprintme") || (arg == path || arg == secret) && !strings.Contains(errs, "private key") {
			t.Fatalf("bad input: %d %s%s", code, out, errs)
		}
	}
	x := newKeyBox(t, laptopA)
	data, _ := x.ReadFile(modules.ConfigPath)
	path = filepath.Join(home, "acme.yaml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := run("keys", "add", path, pub); code != 2 || !strings.Contains(errs, "--yes") || !strings.Contains(out, keyInfo(laptopA).Fingerprint) {
		t.Fatalf("confirmation: %d %s%s", code, out, errs)
	}
	defer func(old func([]string, io.Writer, io.Writer) int) { sudoRun = old }(sudoRun)
	sudoRun = func(args []string, out, stderr io.Writer) int {
		var q keyRequest
		if args[len(args)-2] != "__keys" || json.Unmarshal([]byte(args[len(args)-1]), &q) != nil {
			t.Fatal("unexpected sudo")
		}
		r, err := x.run(q)
		if err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(out).Encode(r)
		return 0
	}
	var buf bytes.Buffer
	c, _ := config.Parse(data, path)
	if code := cmdKeys(t.Context(), c, options{sub: "add", keyArg: laptopB, configFile: path}, prompt.New(strings.NewReader("n\n"), &buf, true), &buf, &buf); code != exitDeclined || len(x.UserWrites) != 0 {
		t.Fatal(buf.String())
	}
	if os.Geteuid() == 0 {
		return
	}
	for _, a := range []struct {
		args []string
		want string
	}{
		{[]string{"add", path, laptopB, "--yes"}, "Added"},
		{[]string{"add", path, laptopB, "--yes"}, "already present"},
		{[]string{path}, "(this computer)"},
		{[]string{path, "--json"}, `"managed":true`},
		{[]string{"remove", path, "laptop-b"}, "Removed"},
	} {
		code, out, errs := run(append([]string{"keys"}, a.args...)...)
		if code != 0 || !strings.Contains(out, a.want) {
			t.Fatalf("%v: %d %s%s", a.args, code, out, errs)
		}
	}
}

func TestKeysIdentifyLiveConnections(t *testing.T) {
	x := newKeyBox(t, laptopA, laptopB)
	data, _ := x.ReadFile(modules.ConfigPath)
	cfg, _ := config.Parse(data, "copy")
	e := &engine.Env{X: x, Cfg: cfg, SSHConnection: "192.0.2.5 4141 192.0.2.6 22"}
	a, b := keyInfo(laptopA).Fingerprint, keyInfo(laptopB).Fingerprint
	var ps, journal strings.Builder
	fmt.Fprintf(&ps, "%d 800001 0 keelbox\n", os.Getpid())
	for i, fp := range []string{a, b, b, b, a, ""} {
		pid := 800001 + i
		fmt.Fprintf(&ps, "%d 1 0 sshd-session\n", pid)
		dir := fmt.Sprintf("/proc/%d", pid)
		x.AddFile(dir+"/cmdline", "sshd-session: admin [priv]\x00", 0600)
		x.AddFile(dir+"/stat", strings.Repeat("1 ", 21)+"100", 0600)
		when, port := 2000000, 4141+i
		switch i {
		case 2:
			when = 500000 // PID reused
		case 3:
			port = 4141 // same peer, leave it alone
		case 5:
			continue // journal rotated
		}
		fmt.Fprintf(&journal, `{"_PID":"%d","__MONOTONIC_TIMESTAMP":"%d","MESSAGE":"Accepted publickey for admin from 192.0.2.5 port %d ssh2: ED25519 %s"}`+"\n", pid, when, port, fp)
	}
	x.OK("ps -eo", ps.String())
	x.OK("journalctl -b", journal.String())
	old := signalSSHMonitor
	defer func() { signalSSHMonitor = old }()
	var signalled []int
	signalSSHMonitor = func(p *os.Process) error { signalled = append(signalled, p.Pid); return nil }
	if mine, n, unknown := sshConnections(t.Context(), e, b); mine != a || n != 1 || !unknown || !slices.Equal(signalled, []int{800002}) {
		t.Fatalf("mine %s, ended %d, unknown %t, signals %v", mine, n, unknown, signalled)
	}
	signalled = nil
	if _, err := x.run(keyRequest{Remove: "laptop-a", Mine: b}); err == nil || !strings.Contains(err.Error(), "this computer") || len(signalled) != 0 {
		t.Fatalf("current key: %v, signals %v", err, signalled)
	}
}

func TestKeysRemoveCutAndRetry(t *testing.T) {
	for cut := 1; cut <= 5; cut++ {
		x := &cutKeys{newKeyBox(t, laptopA, laptopB), cut}
		q := keyRequest{Box: "acme", Remove: "laptop-b", Mine: keyInfo(laptopA).Fingerprint}
		stale, _ := x.ReadFile(modules.ConfigPath)
		c, _ := config.Parse(stale, "stale")
		if _, err := runKeys(t.Context(), x, q, x.lock, ""); err == nil || x.left != 0 {
			t.Fatalf("cut %d: %v", cut, err)
		}
		if keysGate(&engine.Env{X: x, Cfg: c}, true, io.Discard) {
			t.Fatalf("cut %d accepted a stale config", cut)
		}
		if _, err := x.run(q); err != nil {
			t.Fatalf("retry after cut %d: %v", cut, err)
		}
		x.check(keysOnBox{[]string{laptopA}, []string{laptopA}})
	}
}

func TestKeysRemoveOutsideDuplicate(t *testing.T) {
	x := newKeyBox(t, laptopA, laptopB)
	path := "/home/admin/.ssh/authorized_keys"
	file := x.Files[path]
	file.Data = append([]byte(`from="192.0.2.1" `+keyBlob(laptopB)+" by image\n"), file.Data...)
	if _, err := x.run(keyRequest{Remove: keyInfo(laptopB).Fingerprint}); err != nil {
		t.Fatal(err)
	}
	x.check(keysOnBox{[]string{laptopA}, []string{laptopA}})
}
