package cli

import (
	"bytes"
	"context"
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
	"testing/synctest"
	"time"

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

// Older doctors compare the applied copy byte for byte with Marshal.
func TestKeysAppliedCopy(t *testing.T) {
	const header = "# Applied by keelbox; edit the source config and re-apply.\n"
	a := keyBlob(laptopA) + " home laptop: desk #1"
	for _, agent := range [][]string{{a}, nil} {
		x := newKeyBox(t, a)
		cfg, err := config.Parse(x.Files[modules.ConfigPath].Data, modules.ConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Users.Agent.SSHAuthorizedKeys = agent
		cfg.Users.Agent.Permissions = "auto"
		copyBytes := func() []byte {
			data, err := cfg.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			return append([]byte(header), data...)
		}
		x.Files[modules.ConfigPath].Data = copyBytes()
		for _, q := range []keyRequest{{Add: laptopB}, {Remove: "laptop-b"}} {
			r, err := x.run(q)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Users.Admin.SSHAuthorizedKeys = r.Managed.Admin
			cfg.Users.Agent.SSHAuthorizedKeys = r.Managed.Agent
			if got, want := x.Files[modules.ConfigPath].Data, copyBytes(); !bytes.Equal(got, want) {
				t.Errorf("after %+v, got\n%s\nwant\n%s", q, got, want)
			}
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
	for _, space := range []string{"\v", "\x00"} {
		file.Data = []byte(strings.Replace(laptopB, "AAAAC3Nz", "AAAAC3Nz"+space, 1))
		if _, err := x.run(q); err == nil || !strings.Contains(err.Error(), "embedded whitespace") || len(x.UserWrites) != 0 {
			t.Fatalf("%q: %v", space, err)
		}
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
}

func TestKeysLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newKeyBox(t, laptopA)
		reader, err := runlock.Shared(x.lock)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if _, err := x.run(keyRequest{}); err != nil || time.Since(start) != 0 {
			t.Fatalf("list blocked by reader: %v", err)
		}
		if _, err = x.run(keyRequest{Add: laptopB}); !errors.Is(err, runlock.ErrBusy) || !strings.Contains(err.Error(), "keelbox keys add acme") || x.Files[KeysRecord] != nil || time.Since(start) != 30*time.Second {
			t.Fatalf("add waited %s: %v", time.Since(start), err)
		}
		time.AfterFunc(time.Second, reader.Unlock)
		if _, err := x.run(keyRequest{Add: laptopB}); err != nil {
			t.Fatal(err)
		}
		writer, err := runlock.Apply(x.lock, 0)
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(time.Second, writer.Unlock)
		if _, err := x.run(keyRequest{}); err != nil {
			t.Fatal(err)
		}
		reader, err = runlock.Shared(x.lock)
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(29*time.Second, reader.Unlock)
		start = time.Now()
		if _, err := x.run(keyRequest{Remove: "laptop-b"}); err != nil || time.Since(start) < 29*time.Second {
			t.Fatalf("remove waited %s: %v", time.Since(start), err)
		}
	})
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
		out.Reset()
		if path, ok := rollbackConfig(t.Context(), x, c, flag, &out); ok || path != "" || x.Files[KeysRecord] != rec || !strings.Contains(out.String(), "was removed from") {
			t.Errorf("stale incoming rollback %v: %s %s", flag, path, out.String())
		}
		// Even a copy rewritten by an older binary must be checked.
		current := x.Files[modules.ConfigPath]
		x.AddFile(modules.ConfigPath, string(stale), 0600)
		out.Reset()
		if path, ok := rollbackConfig(t.Context(), x, &config.Config{Box: "acme"}, flag, &out); ok || path != "" || x.Files[KeysRecord] != rec || x.Files[RollbackConfig] != nil || !strings.Contains(out.String(), "keelbox keys add acme") {
			t.Errorf("stale rollback %v: %s %s", flag, path, out.String())
		}
		x.Files[modules.ConfigPath] = current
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
	if err != nil || len(r.Keys) != 2 || len(r.Notes) != 1 || !r.Keys[1].Unchecked || r.Keys[1].Missing {
		t.Fatalf("large file: %v %v", r, err)
	}
	file.Data = nil
	r, err = x.run(keyRequest{})
	if err != nil || len(r.Keys) != 2 || !r.Keys[1].Missing || r.Keys[1].Unchecked {
		t.Fatalf("empty file: %v %v", r, err)
	}
	file.Data = []byte("# >>> keelbox keys >>>\n" + fake + "\n# <<< keelbox keys <<<\n")
	r, err = x.run(keyRequest{})
	if err != nil || len(r.Keys) != 3 || r.Keys[1].Comment != "laptop-a" || !r.Keys[1].Missing || r.Keys[2].Managed || r.Keys[2].Fingerprint != keyInfo(laptopB).Fingerprint {
		t.Fatal(r, err)
	}
	if _, err = x.run(keyRequest{Add: keyBlob(laptopA) + " new"}); err != nil {
		t.Fatal(err)
	}
	if k, _, _ := lastKeys(x); hasSSHKey(k.Agent, laptopB) {
		t.Fatal("trusted a planted key")
	}
	if !bytes.Contains(x.Files[path].Data, []byte("\n"+fake+"\n")) {
		t.Fatal("lost the hand-added line inside the block")
	}
}

func TestKeysCommentDisplay(t *testing.T) {
	x := newKeyBox(t, laptopA)
	path := x.client(t)
	comment := "(this computer)" + strings.Repeat("x", 180)
	file := x.Files["/home/agent/.ssh/authorized_keys"]
	file.Data = append(file.Data, []byte(keyBlob(laptopB)+" "+comment+"\n")...)
	want := "(not put there by keelbox)  " + comment[:160] + "...\n"
	if code, out, errs := run("keys", path); code != 0 || !strings.Contains(out, want) {
		t.Fatalf("exit %d: %s%s", code, out, errs)
	}
}

func TestKeysEmbeddedWhitespace(t *testing.T) {
	const agent = "/home/agent/.ssh/authorized_keys"
	for _, space := range []string{"\v", "\f", "\r", "\x00"} {
		x := newKeyBox(t, laptopA, laptopB)
		path := x.client(t)
		line := "restrict " + strings.Replace(laptopB, "AAAAC3Nz", "AAAAC3Nz"+space, 1) + "\r\n"
		file := x.Files[agent]
		file.Data = append(file.Data, []byte(line)...)
		if code, out, errs := run("keys", path); code != 0 || !strings.Contains(errs, "could not parse 1 line") || strings.Contains(out, "(not put there by keelbox)") {
			t.Errorf("list %q: %d %s%s", space, code, out, errs)
		}
		if err := x.UserFS("agent").WriteFile(agent+"2", []byte(line+"restrict "+laptopB+"\n"), 0600, "agent", ""); err != nil {
			t.Fatal(err)
		}
		if code, out, errs := run("keys", "remove", path, "laptop-b"); code != 1 || strings.Contains(out, "Removed") || !strings.Contains(errs, "agent revocation incomplete") || strings.Count(errs, "embedded whitespace") != 2 {
			t.Errorf("remove %q: %d %s%s", space, code, out, errs)
		}
		for _, name := range []string{agent, agent + "2"} {
			if got := string(x.Files[name].Data); strings.Contains(got, keyBlob(laptopB)) || !strings.Contains(got, line) {
				t.Errorf("remove %q in %s: %q", space, name, got)
			}
		}
	}
}

func TestKeysBeforeWrite(t *testing.T) {
	const admin = "/home/admin/.ssh/authorized_keys"
	for _, tc := range []struct {
		name string
		q    keyRequest
		want string
	}{
		{"wrong box", keyRequest{Box: "other", Add: laptopB}, "keelbox status other"},
		{"too large", keyRequest{Box: "acme", Add: laptopB}, "would be too large"},
		{"symlink", keyRequest{Box: "acme", Remove: "laptop-b"}, "symbolic link"},
		{"ambiguous admin key", keyRequest{Box: "acme", Remove: "laptop-b"}, "embedded whitespace"},
	} {
		x := newKeyBox(t, laptopA, laptopB)
		switch tc.name {
		case "too large":
			x.Files[admin].Data = bytes.Repeat([]byte("#"), maxAuthorizedKeys)
		case "symlink":
			x.Files[admin].Target = "/home/admin/keys"
		case "ambiguous admin key":
			x.Files[admin].Data = append(x.Files[admin].Data, []byte(laptopB+"\x00\n")...)
		}
		_, err := runKeys(t.Context(), x, tc.q, x.lock, "")
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "may already open") ||
			len(x.UserWrites) != 0 || x.Files[KeysRecord] != nil || x.Files[removedKeysPath] != nil {
			t.Errorf("%s: %v, writes %v", tc.name, err, x.UserWrites)
		} else if tc.name == "symlink" && (!strings.Contains(err.Error(), "sudo -u admin ") || !strings.Contains(err.Error(), "keelbox keys remove acme laptop-b")) {
			t.Errorf("missing repair: %v", err)
		}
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
			if _, err := runKeys(t.Context(), x, keyRequest{Box: "acme", Add: laptopB}, x.lock, ""); err == nil || x.left != 0 ||
				!strings.Contains(err.Error(), "may already open the admin") || !strings.Contains(err.Error(), "keelbox keys remove acme "+keyInfo(laptopB).Fingerprint) {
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
			if cut < 4 && (!strings.Contains(log.String(), "interrupted keys add") || !strings.Contains(log.String(), keyInfo(laptopB).Fingerprint)) {
				t.Fatalf("silent grant: %s", log.String())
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
	// Only the record has B. Neither rollback nor another add may restore it.
	var log bytes.Buffer
	if _, ok := rollbackConfig(t.Context(), x, cfg, false, &log); ok || !strings.Contains(log.String(), "was removed from acme") || x.Files[RollbackConfig] != nil {
		t.Fatal(log.String())
	}
	if _, err := x.run(keyRequest{Add: laptopA}); err == nil || !strings.Contains(err.Error(), "finish the interrupted removal first with keelbox keys remove acme "+keyInfo(laptopB).Fingerprint) {
		t.Fatal(err)
	}
	if keysGate(&engine.Env{X: x, Cfg: cfg}, false, io.Discard) {
		t.Fatal("recovered a key marked for removal")
	}
	if _, err := x.run(keyRequest{Remove: "laptop-b"}); err != nil {
		t.Fatal(err)
	}
	x.check(keysOnBox{[]string{laptopA}, []string{laptopA}})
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
		if _, err := editKeyConfig(path, keyRequest{Box: "acme", Add: laptopA}, keyResult{Managed: keysOnBox{existing, existing}}); err != nil {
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
			if _, err := editKeyConfig(path, keyRequest{Box: "acme", Add: laptopB}, keyResult{Removed: removed, Managed: keysOnBox{keep, keep}}); err != nil {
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
	if code, _, errs := run("keys", "add", path, pub, "--agent-only"); code != 1 || !strings.Contains(errs, "this config already gives that key admin access") {
		t.Fatalf("local admin key: %d %s", code, errs)
	}
	// Valid base64 and a recognised type, but not an OpenSSH key.
	if _, err := publicLine("ssh-ed25519 AAAA"); !errors.Is(err, errPublicKey) {
		t.Fatalf("ssh-keygen check: %v", err)
	}
	x.stubKeySudo(t)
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

const laptopC = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICcccccccccccccccccccccccccccccccccccccccccc lost laptop"

func TestKeysShowRecovered(t *testing.T) {
	for _, sub := range []string{"add", "remove"} {
		t.Run(sub, func(t *testing.T) {
			keys, arg := []string{laptopA}, laptopB
			if sub == "remove" {
				keys, arg = append(keys, laptopB), "laptop-b"
			}
			x := newKeyBox(t, keys...)
			x.client(t)
			path := boxConfigPath("acme")
			writeBoxFileTest(t, path, string(x.Files[modules.ConfigPath].Data))
			extra := laptopC + "\x1b[2J\u202e"
			recorded(t, x.Fake, append(keys, extra)...)
			code, out, errs := run("keys", sub, "acme", arg, "--yes")
			fp := keyInfo(extra).Fingerprint
			if code != 0 || strings.ContainsAny(out, "\x1b\u202e") || strings.Count(out, "keelbox keys remove ") != 2 {
				t.Fatal(code, out, errs)
			}
			for _, role := range []string{"users.admin", "users.agent"} {
				_, line, _ := strings.Cut(out, role)
				line, _, _ = strings.Cut(line, "\n")
				if !strings.Contains(line, fp+` lost laptop\x1b[2J\u202e`) || !strings.HasSuffix(line, "keelbox keys remove acme "+fp) {
					t.Errorf("missing details for %s in %s", role, out)
				}
			}
			cfg, err := config.Load(path)
			if err != nil || !hasSSHKey(cfg.Users.Admin.SSHAuthorizedKeys, extra) || !hasSSHKey(cfg.Users.Agent.SSHAuthorizedKeys, extra) {
				t.Fatal(cfg, err)
			}
			if code, out, errs := run("keys", sub, "acme", arg, "--yes"); code != 0 || strings.Contains(out, fp) {
				t.Fatal("repeat", code, out, errs)
			}
		})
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
	previous := map[int]uint64{800002: 90} // same PID, earlier start
	if mine, n, unknown := sshConnections(t.Context(), e, b, previous); mine != a || n != 1 || !unknown || !slices.Equal(signalled, []int{800002}) {
		t.Fatalf("mine %s, ended %d, unknown %t, signals %v", mine, n, unknown, signalled)
	}
	signalled = nil
	if _, err := x.run(keyRequest{Remove: "laptop-a", Mine: b}); err == nil || !strings.Contains(err.Error(), "this computer") || len(signalled) != 0 {
		t.Fatalf("current key: %v, signals %v", err, signalled)
	}
	x.Files["/home/agent/.ssh/authorized_keys"].Special = true
	r, err := runKeys(t.Context(), x, keyRequest{Box: "acme", Remove: "laptop-b"}, x.lock, e.SSHConnection)
	if err != nil || len(r.AgentErrors) != 1 || !slices.Equal(signalled, []int{800002}) || !strings.Contains(strings.Join(r.Notes, " "), "0 connections afterwards") {
		t.Fatalf("remove: %+v %v, signals %v", r, err, signalled)
	}
}

func TestKeysRemoveChecksConnectionsAroundAgentEdit(t *testing.T) {
	x := newKeyBox(t, laptopA, laptopB)
	fp := keyInfo(laptopB).Fingerprint
	ps := fmt.Sprintf("%d 1 0 keelbox\n800001 1 0 sshd\n", os.Getpid())
	x.OK("ps -eo", ps+"800003 1 0 sshd\n") // unreadable monitor on the first pass
	var journal strings.Builder
	for _, pid := range []string{"800001", "800002"} {
		fmt.Fprintf(&journal, `{"_PID":"%s","__MONOTONIC_TIMESTAMP":"2000000","MESSAGE":"Accepted publickey for agent from 192.0.2.1 port 1234 ssh2: ED25519 %s"}`+"\n", pid, fp)
		x.AddFile("/proc/"+pid+"/cmdline", "sshd: agent [priv]", 0600)
		x.AddFile("/proc/"+pid+"/stat", strings.Repeat("1 ", 21)+"100", 0600)
	}
	x.OK("journalctl -b", journal.String())
	old := signalSSHMonitor
	defer func() { signalSSHMonitor = old }()
	var present []bool
	signalSSHMonitor = func(*os.Process) error {
		present = append(present, bytes.Contains(x.Files["/home/agent/.ssh/authorized_keys"].Data, []byte(laptopB)))
		x.OK("ps -eo", ps+"800002 1 0 sshd\n") // new login during the edit
		return nil
	}
	r, err := x.run(keyRequest{Remove: fp})
	notes := strings.Join(r.Notes, " ")
	if err != nil || len(r.AgentErrors) != 0 || !slices.Equal(present, []bool{true, false}) ||
		!strings.Contains(notes, "close 1 connection") || !strings.Contains(notes, "1 connection afterwards") || strings.Contains(notes, "Unidentified") {
		t.Fatalf("key present at signal %v, result %+v, error %v", present, r, err)
	}
}

func TestKeysMonitorChecks(t *testing.T) {
	x := newKeyBox(t, laptopA)
	cfg, _ := config.Parse(x.Files[modules.ConfigPath].Data, "copy")
	fp := keyInfo(laptopA).Fingerprint
	x.AddFile("/proc/800001/stat", strings.Repeat("1 ", 21)+"100", 0600)
	old := signalSSHMonitor
	defer func() { signalSSHMonitor = old }()
	for _, tc := range []struct {
		name, uid, title, login string
		signalErr               error
		signal, unknown         bool
	}{
		{"non-root", "1001", "admin", "admin", nil, false, false},
		{"different user", "0", "admin", "agent", nil, false, true},
		{"other account", "0", "ubuntu", "ubuntu", nil, false, false},
		{"unreadable title", "0", "", "admin", nil, false, true},
		{"signal failed", "0", "agent", "agent", fs.ErrPermission, true, true},
	} {
		x.OK("ps -eo", fmt.Sprintf("%d 1 0 keelbox\n800001 1 %s sshd\n", os.Getpid(), tc.uid))
		x.OK("journalctl -b", fmt.Sprintf(`{"_PID":"800001","__MONOTONIC_TIMESTAMP":"2000000","MESSAGE":"Accepted publickey for %s from 192.0.2.1 port 1234 ssh2: ED25519 %s"}`, tc.login, fp))
		delete(x.Files, "/proc/800001/cmdline")
		if tc.title != "" {
			x.AddFile("/proc/800001/cmdline", "sshd: "+tc.title+" [priv]", 0600)
		}
		called := false
		signalSSHMonitor = func(*os.Process) error { called = true; return tc.signalErr }
		_, n, unknown := sshConnections(t.Context(), &engine.Env{X: x, Cfg: cfg}, fp, make(map[int]uint64))
		if n != 0 || called != tc.signal || unknown != tc.unknown {
			t.Errorf("%s: count %d, signalled %v, unknown %v", tc.name, n, called, unknown)
		}
	}
}

func TestKeysRemoveCutAndRetry(t *testing.T) {
	for cut := 1; cut <= 5; cut++ {
		x := &cutKeys{newKeyBox(t, laptopA, laptopB), cut}
		q := keyRequest{Box: "acme", Remove: "laptop-b", Mine: keyInfo(laptopA).Fingerprint}
		stale, _ := x.ReadFile(modules.ConfigPath)
		c, _ := config.Parse(stale, "stale")
		if result, err := runKeys(t.Context(), x, q, x.lock, ""); err == nil && len(result.AgentErrors) == 0 || x.left != 0 {
			t.Fatalf("cut %d: %v", cut, err)
		}
		if cut <= 2 {
			r, err := x.run(keyRequest{})
			if err != nil || len(r.Keys) != 4 || !r.Keys[1].Removed || !r.Keys[3].Removed || r.Keys[1].Managed != (cut == 1) || strings.Count(strings.Join(r.Notes, " "), "keelbox keys remove acme "+keyInfo(laptopB).Fingerprint) != 2 {
				t.Fatalf("interrupted removal %d: %+v %v", cut, r, err)
			}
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

func TestKeysSecondFilesAndOptions(t *testing.T) {
	x := newKeyBox(t, laptopA)
	const options = `environment="A=a\\" x" `
	const kept = "# keep\nnot a key\n"
	for _, user := range []string{"admin", "agent"} {
		path := "/home/" + user + "/.ssh/authorized_keys2"
		if err := x.UserFS(user).WriteFile(path, []byte(kept+options+laptopB+"\n"), 0600, user, ""); err != nil {
			t.Fatal(err)
		}
	}
	r, err := x.run(keyRequest{})
	notes := strings.Join(r.Notes, " ")
	if err != nil || len(r.Keys) != 4 || strings.Count(notes, "could not parse 1 line") != 2 || strings.Contains(notes, "not a key") {
		t.Fatalf("list: %+v %v", r, err)
	}
	for _, i := range []int{1, 3} {
		k := r.Keys[i]
		if k.Managed || !strings.HasSuffix(k.File, "/authorized_keys2") || k.Fingerprint != keyInfo(laptopB).Fingerprint {
			t.Fatal(k)
		}
	}
	if _, err := x.run(keyRequest{Add: laptopB, AgentOnly: true}); err == nil || !strings.Contains(err.Error(), "opens the admin") {
		t.Fatal(err)
	}
	if _, err := x.run(keyRequest{Add: laptopB}); err != nil {
		t.Fatal(err)
	}
	if r, err := x.run(keyRequest{Remove: "laptop-b"}); err != nil || len(r.AgentErrors) != 0 {
		t.Fatal(r, err)
	}
	for _, user := range []string{"admin", "agent"} {
		path := "/home/" + user + "/.ssh/authorized_keys2"
		if got := string(x.Files[path].Data); got != kept {
			t.Fatalf("%s: %q", path, got)
		}
		// A reintroduced key must be visible even after the row limit.
		x.Files[path].Data = []byte(strings.Repeat(laptopA+"\n", 70) + options + laptopB + "\n")
	}
	r, err = x.run(keyRequest{})
	if err != nil || strings.Count(strings.Join(r.Notes, " "), "keelbox keys remove acme "+keyInfo(laptopB).Fingerprint) != 2 || !r.Keys[len(r.Keys)-1].Removed {
		t.Fatalf("removed key after the limit: %v %v", r.Notes, err)
	}
}

func TestKeysRootValidation(t *testing.T) {
	x := newKeyBox(t, laptopA)
	for _, request := range []string{"{", `{"Box":"../acme"}`, `{"Box":"acme","AgentOnly":true}`, `{"Box":"acme","Add":"not a key"}`, `{"Box":"acme","Add":"` + laptopB + `","Remove":"laptop-a"}`, `{"Box":"acme","Add":"` + laptopB + ` PRIVATE KEY"}`} {
		var out, errs bytes.Buffer
		if code := serveKeyRequest(t.Context(), x, x.lock, request, &out, &errs); code != 2 || out.Len() != 0 || !strings.Contains(errs.String(), "invalid key request") {
			t.Fatalf("bad request: %d %s %s", code, out.String(), errs.String())
		}
	}
	if x.Files[KeysRecord] != nil || len(x.UserWrites) > 0 {
		t.Fatal("changed files")
	}
}

const testKeyPeer = "192.0.2.1 1234 192.0.2.2 22"

func TestKeysUnknownConnection(t *testing.T) {
	x := newKeyBox(t, laptopA, laptopB)
	t.Setenv("KEELBOX_SSH_CONNECTION", "")
	t.Setenv("SSH_CONNECTION", testKeyPeer)
	// An identity on the box does not establish which computer logged in.
	q, _ := json.Marshal(keyRequest{Box: "acme", Remove: "laptop-b", Mine: keyInfo(laptopA).Fingerprint, ExplicitIdentity: true})
	var out bytes.Buffer
	if code := serveKeyRequest(t.Context(), x, x.lock, string(q), io.Discard, &out); code != 1 || !strings.Contains(out.String(), "outside tmux") || strings.Contains(out.String(), "identity_file") || x.Files[removedKeysPath] != nil || len(x.UserWrites) != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
}

func TestKeysLocalPaneAndConsole(t *testing.T) {
	x := newKeyBox(t, laptopA, laptopB)
	path := x.client(t)
	for _, name := range []string{"TMUX", "STY"} {
		t.Setenv(name, "old")
		if code, _, errs := run("keys", "remove", path, "laptop-b"); code != 1 || !strings.Contains(errs, "another computer") || x.Files[removedKeysPath] != nil || len(x.UserWrites) != 0 {
			t.Fatalf("%s: %d %s", name, code, errs)
		}
		t.Setenv(name, "")
	}
	if code, _, errs := run("keys", "remove", path, "laptop-b"); code != 0 {
		t.Fatalf("console: %d %s", code, errs)
	}
}

func TestKeysRemoteIdentity(t *testing.T) {
	x := newKeyBox(t, laptopA, laptopB)
	path := x.client(t)
	t.Setenv("KEELBOX_SSH_CONNECTION", testKeyPeer)
	identity := filepath.Join(filepath.Dir(path), ".ssh/id_ed25519")
	if err := os.MkdirAll(filepath.Dir(identity), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(identity+".pub", []byte(laptopA), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := run("keys", path); code != 0 || strings.Contains(out, "(this computer)") {
		t.Fatalf("guess: %d %s%s", code, out, errs)
	}
	if code, _, errs := run("keys", "remove", path, "laptop-b"); code != 1 || !strings.Contains(errs, "target.ssh.identity_file") || x.Files[removedKeysPath] != nil {
		t.Fatalf("unknown login: %d %s", code, errs)
	}
	data := string(x.Files[modules.ConfigPath].Data) + "target:\n  ssh:\n    identity_file: " + identity + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := run("keys", path); code != 0 || strings.Count(out, "(this computer)") != 2 {
		t.Fatalf("explicit identity: %d %s%s", code, out, errs)
	}
	if code, _, errs := run("keys", "remove", path, "laptop-b"); code != 0 {
		t.Fatalf("explicit identity: %d %s", code, errs)
	}
}

func TestKeysManualSudo(t *testing.T) {
	x := newKeyBox(t, laptopA, laptopB)
	t.Setenv("KEELBOX_SSH_CONNECTION", "")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SUDO_USER", "admin")
	t.Setenv(envChild, "")
	var errs bytes.Buffer
	if code := serveKeyRequest(t.Context(), x, x.lock, `{"Box":"acme","Remove":"laptop-b"}`, io.Discard, &errs); code != 1 ||
		!strings.Contains(errs.String(), "without sudo") || !strings.Contains(errs.String(), "keelbox keys remove acme laptop-b") || x.Files[removedKeysPath] != nil {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
}

func TestKeysAsRoot(t *testing.T) {
	t.Setenv("SSH_CONNECTION", testKeyPeer)
	old := sudoRun
	t.Cleanup(func() { sudoRun = old })
	sudoRun = func(_ context.Context, args []string, _, _ io.Writer) int {
		if !slices.Contains(args, "--preserve-env=SSH_CONNECTION,TMUX,STY") || !slices.Equal(args[len(args)-5:], []string{"keys", "add", modules.ConfigPath, laptopB, "--agent-only=true"}) {
			t.Errorf("sudo %q", args)
		}
		return 0
	}
	asRoot("keys", modules.ConfigPath, options{sub: "add", keyArg: laptopB, agentOnly: true, set: map[string]bool{"agent-only": true}}, io.Discard, io.Discard)
}

func TestKeysStoppedCloud(t *testing.T) {
	w := newParkWorld(t)
	w.api.Servers[0]["status"] = "off"
	_, err := boxShell(t.Context(), w.cfg, options{}, w.cfg.Users.Admin.Name, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "keelbox resume acme") {
		t.Fatal(err)
	}
}

func TestKeysUnreadableRollbackCopy(t *testing.T) {
	x := newKeyBox(t, laptopA, laptopB)
	if _, err := x.run(keyRequest{Remove: "laptop-b"}); err != nil {
		t.Fatal(err)
	}
	x.AddFile(modules.ConfigPath, "users: 5\n", 0600)
	rec := x.Files[KeysRecord]
	var out bytes.Buffer
	if _, ok := rollbackConfig(t.Context(), x, &config.Config{Box: "acme"}, true, &out); ok || !strings.Contains(out.String(), "cannot check") || x.Files[KeysRecord] != rec {
		t.Fatal(out.String())
	}
}

func TestKeysConfigVersionAndRepair(t *testing.T) {
	x := newKeyBox(t, laptopA)
	f := x.Files[modules.ConfigPath]
	before := f.Data
	f.Data = append(f.Data, []byte("future_field: true\n")...)
	if _, err := x.run(keyRequest{}); err == nil || !strings.Contains(err.Error(), "future_field") || !strings.Contains(err.Error(), "keelbox self-update") {
		t.Fatal(err)
	}
	f.Data = before
	cfg, _ := config.Parse(before, "copy")
	x.AddFile(removedKeysPath, "[", 0600)
	for _, flag := range []bool{false, true} {
		var out bytes.Buffer
		if keysGate(&engine.Env{X: x, Cfg: cfg}, flag, &out) || !strings.Contains(out.String(), "sudoedit "+removedKeysPath) {
			t.Fatal(out.String())
		}
	}
}

func TestKeysRecordedComments(t *testing.T) {
	for comment, want := range map[string]string{"work\u00a0laptop": "work laptop", "PRIVATE KEY label": "PRIVATE KEY label"} {
		x := newKeyBox(t, laptopA, keyBlob(laptopB)+" "+comment)
		if r, err := x.run(keyRequest{}); err != nil || len(r.Keys) < 2 || r.Keys[1].Comment != want {
			t.Fatal(r, err)
		}
		if _, err := x.run(keyRequest{Remove: keyInfo(laptopB).Fingerprint}); err != nil {
			t.Fatal(err)
		}
		marks, err := removedKeys(x)
		if err != nil || !slices.Equal(marks, []string{keyBlob(laptopB) + " " + want}) {
			t.Fatal(marks, err)
		}
		x.check(keysOnBox{[]string{laptopA}, []string{laptopA}})
	}
}

// A successful write followed by a different file must fail verification.
type lostKeyWrite struct {
	*keyBox
	path string
}
type lostKeyFS struct{ system.FS }

func (f lostKeyFS) ReadData(path string, n int64) ([]byte, error) {
	return system.ReadData(f.FS, path, n)
}
func (f lostKeyFS) WriteFile(string, []byte, fs.FileMode, string, string) error { return nil }
func (x lostKeyWrite) UserFS(user string) system.FS {
	f := x.Fake.UserFS(user)
	if x.path == "/home/"+user+"/.ssh/authorized_keys" {
		return lostKeyFS{f}
	}
	return f
}

func (x lostKeyWrite) WriteFile(p string, d []byte, m fs.FileMode, u, g string) error {
	if p == x.path {
		return nil
	}
	return x.Fake.WriteFile(p, d, m, u, g)
}

func TestKeysReadBack(t *testing.T) {
	for _, path := range []string{"/home/admin/.ssh/authorized_keys", "/home/agent/.ssh/authorized_keys", KeysRecord, modules.ConfigPath, removedKeysPath} {
		keys := []string{laptopA}
		q := keyRequest{Box: "acme", Add: laptopB}
		if path == removedKeysPath {
			keys = append(keys, laptopB)
			q = keyRequest{Box: "acme", Remove: "laptop-b"}
		}
		x := lostKeyWrite{newKeyBox(t, keys...), path}
		_, err := runKeys(t.Context(), x, q, x.lock, "")
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("lost %s: %v", path, err)
		} else if path == "/home/agent/.ssh/authorized_keys" && (!bytes.Contains(x.Files["/home/admin/.ssh/authorized_keys"].Data, []byte(laptopB)) ||
			!strings.Contains(err.Error(), "may already open the admin") || !strings.Contains(err.Error(), "keelbox keys remove acme "+keyInfo(laptopB).Fingerprint)) {
			t.Errorf("partial add: %v", err)
		}
	}
}

// Run the real client and root handlers with only sudo and the box replaced.
func (x *keyBox) client(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("tests sudo as a non-root user")
	}
	path := filepath.Join(isolate(t), "acme.yaml")
	if err := os.WriteFile(path, x.Files[modules.ConfigPath].Data, 0600); err != nil {
		t.Fatal(err)
	}
	x.stubKeySudo(t)
	return path
}

func (x *keyBox) stubKeySudo(t *testing.T) {
	t.Helper()
	t.Setenv("KEELBOX_SSH_CONNECTION", "")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("TMUX", "")
	t.Setenv("STY", "")
	old, needs := sudoRun, sudoNeedsPassword
	t.Cleanup(func() { sudoRun, sudoNeedsPassword = old, needs })
	sudoRun = func(ctx context.Context, args []string, out, stderr io.Writer) int {
		if args[len(args)-2] != "__keys" || !slices.Contains(args, "--preserve-env=SSH_CONNECTION,TMUX,STY") || !slices.Contains(args, envChild+"=1") {
			t.Fatal(args)
		}
		t.Setenv("SUDO_USER", "admin")
		t.Setenv(envChild, "1")
		return serveKeyRequest(ctx, x, x.lock, args[len(args)-1], out, stderr)
	}
}

func TestKeysClientConfirmation(t *testing.T) {
	x := newKeyBox(t, laptopA)
	path := x.client(t)
	sudoRun = func(_ context.Context, _ []string, out, _ io.Writer) int {
		_ = json.NewEncoder(out).Encode(keyResult{Managed: keysOnBox{[]string{laptopA}, []string{laptopA, laptopB}}})
		return 0
	}
	code, _, errs := run("keys", "add", path, laptopB, "--yes")
	got, _ := os.ReadFile(path)
	if code != 1 || !strings.Contains(errs, "could not confirm") || !strings.Contains(errs, "keelbox keys remove "+path+" "+keyInfo(laptopB).Fingerprint) || bytes.Contains(got, []byte(laptopB)) {
		t.Fatal(code, errs)
	}
}

func TestKeysAddSSHFailure(t *testing.T) {
	cfg := setUpBox(t)
	stub := stubSSH(t)
	stub.write("scp", "#!/bin/sh\nexit 0\n", 0755)
	stub.write("session", `#!/bin/sh
case "$1" in
  "uname -m") echo x86_64 ;;
  "mktemp -d") echo /tmp/stage ;;
  *__keys*) exit 255 ;;
  *) exit 97 ;;
esac
`, 0755)
	o := options{sub: "add", keyArg: laptopB, agentOnly: true, yes: true, configFile: "my box.yaml", binary: "keelbox"}
	var out, errs bytes.Buffer
	code := cmdKeys(t.Context(), cfg, o, nil, &out, &errs)
	if code != 1 || !strings.Contains(out.String(), "the agent's work only") || !strings.Contains(errs.String(), "may already open the agent account") ||
		!strings.Contains(errs.String(), "keelbox keys remove 'my box.yaml' "+keyInfo(laptopB).Fingerprint) || strings.Contains(errs.String(), "admin account") {
		t.Fatalf("lost reply: %d %s%s", code, out.String(), errs.String())
	}
	stub.fails("admin", 255, timedOut)
	errs.Reset()
	if code := cmdKeys(t.Context(), cfg, o, nil, io.Discard, &errs); code != 1 || strings.Contains(errs.String(), "may already open") {
		t.Fatalf("before upload: %d %s", code, errs.String())
	}
}

func TestKeysLocalSudo(t *testing.T) {
	x := newKeyBox(t, laptopA, laptopB)
	path := x.client(t)
	t.Setenv("SSH_CONNECTION", testKeyPeer)
	if code, _, errs := run("keys", "remove", path, "laptop-b"); code != 1 || !strings.Contains(errs, "cannot identify the key") {
		t.Fatal(code, errs)
	}
	sudoNeedsPassword = func() bool { return true }
	sudoRun = func(_ context.Context, args []string, _, _ io.Writer) int {
		if args[0] != "-n" {
			t.Fatal(args)
		}
		return 1
	}
	if code, _, errs := run("keys", "remove", path, "laptop-b"); code != 1 || !strings.Contains(errs, "In a terminal run keelbox keys remove "+path+" laptop-b") {
		t.Fatal(code, errs)
	}
}

func TestKeysAgentFailure(t *testing.T) {
	for _, failure := range []string{"large", "unwritable", "link"} {
		t.Run(failure, func(t *testing.T) {
			x := newKeyBox(t, laptopA, laptopB)
			path := x.client(t)
			const agent = "/home/agent/.ssh/authorized_keys"
			const admin = "/home/admin/.ssh/authorized_keys"
			switch failure {
			case "large":
				x.Files[agent].Data = make([]byte, maxAuthorizedKeys+1)
			case "unwritable":
				x.Files[filepath.Dir(agent)].Owner = "root"
			case "link":
				x.Files[agent].Target = admin
				if err := x.UserFS("agent").WriteFile(agent+"2", []byte(laptopB+"\n"), 0600, "agent", ""); err != nil {
					t.Fatal(err)
				}
			}
			code, out, errs := run("keys", "remove", path, "laptop-b")
			chmod := strings.Index(errs, "sudo -u agent chmod 700 /home/agent/.ssh")
			move := strings.Index(errs, "sudo -u agent mv -i "+agent)
			if code != 1 || strings.Contains(out, "Removed") || chmod < 0 || failure != "unwritable" && move < chmod || !strings.Contains(errs, agent) || !strings.Contains(errs, "keelbox keys remove acme "+keyInfo(laptopB).Fingerprint) || !strings.Contains(errs, "Asked sshd to close") {
				t.Fatalf("exit %d %s %s", code, out, errs)
			}
			if failure == "link" && len(x.Files[agent+"2"].Data) != 0 {
				t.Fatal("first failure blocked the other file")
			}
			marks, err := removedKeys(x)
			if err != nil || !hasSSHKey(marks, laptopB) {
				t.Fatal(marks, err)
			}
			local, _ := os.ReadFile(path)
			for _, data := range [][]byte{local, x.Files[modules.ConfigPath].Data, x.Files[KeysRecord].Data, x.Files[admin].Data} {
				if bytes.Contains(data, []byte(laptopB)) || !bytes.Contains(data, []byte(laptopA)) {
					t.Fatalf("wrong keys: %s", data)
				}
			}
			cfg, err := config.Parse(local, path)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := rollbackConfig(t.Context(), x, cfg, false, io.Discard); !ok {
				t.Fatal("agent blocked rollback")
			}
			x.Files[filepath.Dir(agent)].Owner = "agent"
			x.Files[agent].Target = ""
			x.Files[agent].Data = []byte(laptopB + "\n")
			if code, _, errs := run("keys", "remove", path, "laptop-b"); code != 0 || bytes.Contains(x.Files[agent].Data, []byte(laptopB)) {
				t.Fatal(code, errs)
			}
		})
	}
}

func TestKeysManualEdit(t *testing.T) {
	x := newKeyBox(t, laptopA)
	path := x.client(t)
	for _, sub := range []string{"add", "remove"} {
		lines := "  admin:\n    ssh_authorized_keys: [\n      '" + laptopA + "',\n"
		arg, want := laptopB, "Add the missing lines"
		if sub == "remove" {
			lines += "      '" + laptopB + "',\n"
			arg, want = "laptop-b", "Remove these lines"
		}
		doc := "version: 1\nbox: acme\nusers:\n" + lines + "    ]\n  agent: {permissions: auto}\n"
		if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		code, _, errs := run("keys", sub, path, arg, "--yes")
		got, _ := os.ReadFile(path)
		if code != 1 || !strings.Contains(errs, want) || !strings.Contains(errs, "under users.admin.ssh_authorized_keys:\n    - \""+laptopB+"\"") || string(got) != doc {
			t.Fatalf("exit %d %s\n%s", code, errs, got)
		}
		if sub == "add" && (!strings.Contains(errs, "may already open the admin") || !strings.Contains(errs, "keelbox keys remove "+path+" "+keyInfo(laptopB).Fingerprint)) {
			t.Fatal(errs)
		}
	}
}
