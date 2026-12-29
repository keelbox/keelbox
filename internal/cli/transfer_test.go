package cli

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
)

// Replay a bounded conversation with each computer's own HOME. TLS and
// discovery run over pipes in internal/pairing.
type frames struct {
	net.Conn
	in, out      bytes.Buffer
	reads        []time.Time
	remote       string
	writeBy      time.Time
	receiptDelay time.Duration
}

func (f *frames) RemoteAddr() net.Addr       { return &net.TCPAddr{IP: net.ParseIP(f.remote), Port: 3210} }
func (f *frames) Read(b []byte) (int, error) { return f.in.Read(b) }
func (f *frames) Write(b []byte) (int, error) {
	if b[0] == msgImported {
		time.Sleep(f.receiptDelay)
	}
	return f.out.Write(b)
}
func (f *frames) SetReadDeadline(d time.Time) error  { f.reads = append(f.reads, d); return nil }
func (f *frames) SetWriteDeadline(d time.Time) error { f.writeBy = d; return nil }
func (f *frames) queue(k byte, data []byte) {
	b := binary.BigEndian.AppendUint32([]byte{k}, uint32(len(data)))
	f.in.Write(append(b, data...))
}

func TestInviteJoin(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("uses the non-root sudo seam")
	}
	x := newKeyBox(t, laptopA)
	exportFixture(t, "local", false)
	x.stubKeySudo(t)
	if err := saveParkMark("lab", parkMark{Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	first := os.Getenv("HOME")
	invite := func(answer string, boxes []string, receipt byte) (int, string, []byte) {
		t.Helper()
		t.Setenv("HOME", first)
		f := &frames{}
		f.queue(msgRequestAccess, []byte("maya-air\ndarwin\n"+laptopB))
		for range boxes {
			f.queue(msgPresent, nil)
		}
		if receipt != 0 {
			f.queue(receipt, []byte("acme"))
			f.queue(msgFinished, nil)
		}
		var out bytes.Buffer
		code := offerBoxes(t.Context(), f, "maya-tail", boxes, prompt.New(strings.NewReader(answer), &out, true), &out, &out)
		return code, out.String(), f.out.Bytes()
	}
	code, out, _ := invite("\n", []string{"acme"}, 0)
	if code != exitDeclined || len(x.UserWrites) != 0 || !strings.HasPrefix(out, "Tailscale device maya-tail\nWarning! It calls itself maya-air (darwin). If maya-tail is not the computer you are adding, press Enter to decline.") || !strings.Contains(out, keyInfo(laptopB).Fingerprint) {
		t.Fatal(code, out)
	}
	code, out, _ = invite("yes\n", []string{"acme"}, 0)
	remove := "keelbox keys remove acme " + keyInfo(laptopB).Fingerprint
	if code == 0 || !strings.Contains(out, remove) {
		t.Fatal("lost receipt", code, out)
	}
	keys := []string{laptopA, laptopB}
	x.check(keysOnBox{keys, keys})
	writes := len(x.UserWrites)
	code, out, files := invite("y\n", []string{"lab", "missing", "acme"}, msgImported)
	if code == 0 || !strings.Contains(out, "keelbox resume lab, then keelbox invite lab") || !strings.Contains(out, "key already present") || strings.Contains(out, remove) || strings.Count(out, "Add this key?") != 1 || len(x.UserWrites) != writes {
		t.Fatal("retry", code, out)
	}
	if bytes.Contains(files, []byte(first)) {
		t.Fatal("local path travelled")
	}
	t.Setenv("HOME", t.TempDir())
	var output bytes.Buffer
	join := &frames{}
	join.in.Write(files)
	code = receiveBoxes(t.Context(), join, laptopB, false, prompt.New(strings.NewReader("y\n"), &output, true), &output, &output)
	out = output.String()
	if code != 0 || !strings.HasSuffix(out, "keelbox attach acme\n") || !strings.Contains(out, keyInfo(laptopA).Fingerprint) || !strings.Contains(out, "100.64.0.9") || !strings.Contains(out, "cat ~/.config/keelbox/boxes/acme.yaml") || strings.Contains(out, "ssh_authorized_keys") {
		t.Fatal(code, out)
	}
	cfg, err := config.Load(boxConfigPath("acme"))
	if err != nil || !cfg.KeepOnBox || !hasSSHKey(cfg.Users.Admin.SSHAuthorizedKeys, laptopB) {
		t.Fatal(cfg, err)
	}
	pins, err := provider.FromConfig(cfg).Pins("100.64.0.9")
	if err != nil || len(pins) != 1 || pins[0].Fingerprint() != keyInfo(laptopA).Fingerprint {
		t.Fatal(pins, err)
	}
	ack := &frames{}
	ack.in.Write(join.out.Bytes())
	for _, kind := range []byte{msgPresent, msgPresent, msgPresent, msgImported, msgFinished} {
		got, b, err := (transfer{Conn: ack}).read(transferIO)
		if err != nil || got != kind || got == msgImported && string(b) != "acme" {
			t.Fatal(got, string(b), err)
		}
	}
	// A repeat leaves the registration alone but distinguishes this
	// skip from a refused or interrupted import.
	retry := &frames{}
	retry.in.Write(files)
	output.Reset()
	if code := receiveBoxes(t.Context(), retry, laptopB, false, noPrompt(), &output, &output); code != 0 ||
		!strings.Contains(output.String(), "already here, key already present") || !bytes.Contains(retry.out.Bytes(), append([]byte{msgMatched, 0, 0, 0, 4}, []byte("acme")...)) {
		t.Fatal("repeat missed prior registration")
	}
	code, out, _ = invite("y\n", []string{"acme"}, msgMatched)
	if code != 0 || !strings.HasSuffix(out, "Done.\n") {
		t.Fatal(code, out)
	}
}

func TestInviteConfirmsRecoveredKeys(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("uses the non-root sudo seam")
	}
	for _, first := range []string{"no", "expiry", "interrupt", "eof", ""} {
		synctest.Test(t, func(t *testing.T) {
			cfg := exportFixture(t, "local", false)
			// The agent already has this key here under a different comment.
			other := keyBlob(laptopC) + " other label"
			cfg.Users.Agent.SSHAuthorizedKeys = []string{other}
			data, err := cfg.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			path := boxConfigPath("acme")
			writeBoxFileTest(t, path, string(data))
			x := newKeyBox(t, laptopA, laptopC)
			x.stubKeySudo(t)
			for i, answer := range []string{first, "yes", "repeat"} {
				send := i > 0
				f := &frames{}
				f.queue(msgRequestAccess, []byte("maya\nlinux\n"+laptopB))
				f.queue(msgPresent, nil)
				if send {
					f.queue(msgImported, []byte("acme"))
				}
				f.queue(msgFinished, nil)
				var out, errs bytes.Buffer
				ctx, cancel := context.WithCancel(t.Context())
				var in io.Reader = strings.NewReader(answer + "\n")
				switch answer {
				case "expiry", "interrupt":
					r, w := io.Pipe()
					defer r.Close()
					defer w.Close()
					in = r
					if answer == "interrupt" {
						time.AfterFunc(time.Minute, cancel)
					}
				case "eof", "repeat":
					in = strings.NewReader("")
				}
				p := prompt.New(io.MultiReader(strings.NewReader("yes\n"), in), &out, true)
				code := offerBoxes(ctx, f, "maya", []string{"acme"}, p, &out, &errs)
				cancel()
				if answer == "interrupt" {
					stoppedAtQuestion.Store(false)
					stopSaid.Store(false)
					if code != exitInterrupted {
						t.Fatal(code, out.String(), errs.String())
					}
				}
				if answer == "expiry" && !strings.Contains(errs.String(), "time ran out") {
					t.Fatal(errs.String())
				}
				notice := strings.Index(out.String(), "users.admin key "+keyLabel(laptopC)+" is on acme but missing from this computer's config")
				remove := strings.Index(out.String(), "keelbox keys remove acme "+keyInfo(laptopC).Fingerprint)
				ask := strings.Index(out.String(), "Send the box file with these extra keys?")
				if answer == "repeat" {
					if notice >= 0 || remove >= 0 || ask >= 0 {
						t.Fatal("asked again after approval", out.String())
					}
				} else if notice < 0 || remove < notice || ask < remove || strings.Count(out.String(), "keelbox keys remove ") != 1 {
					t.Fatal(answer, out.String())
				}
				if (code == 0) != send || strings.Contains(errs.String(), "keelbox keys remove acme "+keyInfo(laptopB).Fingerprint) == send {
					t.Fatal(answer, code, out.String(), errs.String())
				}
				want := keysOnBox{[]string{laptopA, laptopB}, []string{other, laptopA, laptopB}}
				if send {
					want.Admin = append(want.Admin, laptopC)
				}
				local, err := config.Load(path)
				if err != nil {
					t.Fatal(err)
				}
				got, err := configKeys(local)
				if err != nil || !sameKeys(got, want) {
					t.Fatal(answer, got, want, err)
				}
				granted := []string{laptopA, laptopC, laptopB}
				x.check(keysOnBox{granted, granted})
				// After approval the entire file must match an export
				// of the config just checked on disk.
				wire := &frames{}
				wire.queue(msgProbe, nil)
				if send {
					_, data, err := exportGrant(t.Context(), "acme", laptopB)
					if err != nil {
						t.Fatal(err)
					}
					wire.queue(msgBoxUnchanged, data)
				}
				if answer != "interrupt" {
					wire.queue(msgFinished, nil)
				}
				if !bytes.Equal(f.out.Bytes(), wire.in.Bytes()) {
					t.Fatal(answer, "sent unexpected data")
				}
			}
		})
	}
}

type onExtraKeyQuestion func()

func (f onExtraKeyQuestion) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("Send the box file")) {
		f()
	}
	return len(b), nil
}

func TestInviteConfigChangeDuringReview(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("uses the non-root sudo seam")
	}
	for _, answer := range []string{"yes", "no"} {
		cfg := exportFixture(t, "local", false)
		x := newKeyBox(t, laptopA, laptopC)
		x.stubKeySudo(t)
		path := boxConfigPath("acme")
		before, _ := os.ReadFile(path)
		change := onExtraKeyQuestion(func() {
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, before) {
				t.Fatal("config changed before the answer", err)
			}
			if answer == "no" {
				// The fallback write must report the joining key alone.
				writeBoxFileTest(t, path, "")
				return
			}
			cfg.Users.Admin.SSHAuthorizedKeys = []string{boxHostKey}
			data, err := cfg.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			writeBoxFileTest(t, path, string(data))
		})
		var errs bytes.Buffer
		p := prompt.New(strings.NewReader(answer+"\n"), change, true)
		data, err := grantBox(t.Context(), "acme", laptopB, p, io.Discard, &errs, map[string]bool{})
		if answer == "no" {
			if err == nil || data != nil || !strings.Contains(errs.String(), "could not update") ||
				!strings.Contains(errs.String(), laptopB) || strings.Contains(errs.String(), laptopC) {
				t.Fatal(err, errs.String())
			}
			continue
		}
		local, readErr := os.ReadFile(path)
		if err != nil || readErr != nil || !bytes.Contains(local, []byte(boxHostKey)) || bytes.Contains(data, []byte(boxHostKey)) ||
			!bytes.Contains(data, []byte(laptopC)) || !bytes.Contains(local, []byte(laptopC)) {
			t.Fatal("local edit lost or sent without approval", err, readErr, errs.String())
		}
	}
}

func TestJoinChecksEachBox(t *testing.T) {
	c := exportFixture(t, "ssh", false)
	c.Users.Agent.Sudo = new(true)
	c.Users.Admin.SSHAuthorizedKeys = []string{laptopB}
	c.Target.SSH.User = "operator"
	c.Access.Tailscale.Enabled = new(false)
	c.Access.Tailscale.AuthKeyFile = ""
	c.Host.Firewall.Enabled = new(false)
	st, _ := loadUpState(c)
	b, err := exportBox(t.Context(), c, st)
	if err != nil {
		t.Fatal(err)
	}
	batch := func(t *testing.T, names ...string) *frames {
		t.Helper()
		f := &frames{}
		for _, name := range names {
			f.queue(msgProbe, nil)
			if name == "invalid" {
				f.queue(msgBoxData, []byte("bad: \x1b[2J"))
				continue
			}
			b.Box, b.Config.Box = name, name
			data, err := b.marshal()
			if err != nil {
				t.Fatal(err)
			}
			f.queue(msgBoxData, data)
		}
		f.queue(msgFinished, nil)
		return f
	}
	runBatch := func(f *frames, yes bool, answer string) (int, string) {
		var out bytes.Buffer
		code := receiveBoxes(t.Context(), f, laptopA, yes, prompt.New(strings.NewReader(answer), &out, true), &out, &out)
		return code, out.String()
	}
	t.Setenv("HOME", t.TempDir())
	code, out := runBatch(batch(t, "acme", "lab"), false, "n\n")
	if code != exitDeclined || len(registeredBoxes()) != 0 || strings.Count(out, "Trust these") != 1 || !strings.Contains(out, "15 minutes to review") {
		t.Fatal(code, out)
	}
	writeBoxFileTest(t, boxConfigPath("old"), "keep me")
	unlock, err := lockBox("busy", "keelbox join")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	code, out = runBatch(batch(t, "invalid", "old", "busy", "acme", "lab"), false, "y\n")
	if code == 0 || !slices.Equal(registeredBoxes(), []string{"acme", "lab", "old"}) || strings.Count(out, "Trust these") != 1 || strings.Contains(out, "\x1b") {
		t.Fatal(code, out)
	}
	for _, want := range []string{"old already registered", "passwordless sudo", "firewall unmanaged", "SSH from the internet", "keelbox attach acme", "another keelbox command"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if data, _ := os.ReadFile(boxConfigPath("old")); string(data) != "keep me" {
		t.Fatal("replaced existing config")
	}
	t.Setenv("HOME", t.TempDir())
	writeBoxFileTest(t, provider.DefaultKnownHosts(), b.names()[0]+" "+keyBlob(laptopB)+"\n")
	code, out = runBatch(batch(t, "acme"), true, "")
	if code == 0 || isRegistered("acme") || !strings.Contains(out, keyInfo(laptopB).Fingerprint) || !strings.Contains(out, "ssh-keygen -R") {
		t.Fatal(code, out)
	}
	t.Setenv("HOME", t.TempDir())
	code, out = runBatch(batch(t, "acme", "lab"), true, "")
	if code != 0 || strings.Contains(out, "Trust these") || len(registeredBoxes()) != 2 {
		t.Fatal(code, out)
	}
	for _, want := range []string{"SSH user operator, agent permissions full", "Admin login admin " + keyLabel(laptopB),
		"Admin login admin (this computer) " + keyLabel(laptopA), "Agent login agent (this computer) " + keyLabel(laptopA)} {
		if strings.Count(out, want) != 2 {
			t.Errorf("--yes missing %q in %s", want, out)
		}
	}
}

func TestJoinNoTailnetOrBadCode(t *testing.T) {
	home := isolate(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte("#!/bin/sh\nprintf %s \"$FAKE_STATUS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_STATUS", `{"BackendState":"Stopped"}`)
	if code, _, msg := run("invite"); code != 2 || !strings.Contains(msg, "keelbox up") || !strings.Contains(msg, "keelbox join") {
		t.Fatal(code, msg)
	}
	writeBoxFileTest(t, boxConfigPath("acme"), "")
	if code, out, msg := run("invite", "acme", "missing"); code != 2 || out != "" || !strings.Contains(msg, "keelbox ls") {
		t.Fatal(code, out, msg)
	}
	for _, args := range [][]string{{"invite", "acme"}, {"join", "K7Q-2M9", "--yes"}} {
		code, out, msg := run(args...)
		if code == 0 || strings.Contains(out+msg, "K7Q") {
			t.Fatal(code, out, msg)
		}
		for _, want := range []string{"keelbox keys --mine", "keelbox keys add", "keelbox export", "keelbox import"} {
			if !strings.Contains(msg, want) {
				t.Fatal(msg)
			}
		}
		if args[0] == "invite" && !strings.Contains(msg, "import acme.keelbox") {
			t.Fatal(msg)
		}
	}
	t.Setenv("FAKE_STATUS", `{"BackendState":"Running","TUN":true,"Self":{"UserID":4,"TailscaleIPs":["100.64.1.2"]}}`)
	for _, bad := range []string{"--K7Q-2M9", "K7Q/2M9", "K7Q-2M9"} {
		if code, out, msg := run("join", bad, "--yes"); code == 0 || strings.Contains(out+msg, "K7Q") {
			t.Fatal(code, out, msg)
		}
	}
	writeBoxFileTest(t, home+"/.ssh/id_ed25519.pub", laptopB)
	var b bytes.Buffer
	if code := cmdJoin(t.Context(), options{}, nil, prompt.New(strings.NewReader("k7q2m9\n"), &b, true), &b, &b); code != 1 || strings.Contains(b.String(), "k7q") || !strings.Contains(b.String(), "input hidden") {
		t.Fatal(code, b.String())
	}
	if fp, miss, decline := strings.Index(b.String(), keyInfo(laptopB).Fingerprint), strings.Index(b.String(), "no invitation matched"), strings.Index(b.String(), "decline it"); fp < 0 || miss < fp || decline < miss {
		t.Fatal(b.String())
	}
}

func TestTransferRejectsMalformed(t *testing.T) {
	isolate(t)
	writeBoxFileTest(t, "client.pub", laptopA)
	for _, input := range []string{"\x1b[2J\nlinux\n" + laptopA, "x\nlinux\x1b\n" + laptopA, "x\nlinux\n" + laptopA + "\x1b", "x\nlinux\nclient.pub", "x\nlinux\n" + laptopA + "\n" + laptopB, "x\nlinux\nssh-ed25519 AAAA", "a\nlinux\n" + laptopA + strings.Repeat("x", maxKey), "a\nlinux\nPRIVATE KEY", strings.Repeat("a", 64) + "\nlinux\n" + laptopA} {
		if _, err := parseAccess([]byte(input)); err == nil {
			t.Error("bad access request accepted")
		}
	}
	for _, kind := range []byte{msgRequestAccess, msgBoxData, msgPresent, msgImported, 255} {
		f := &frames{}
		f.in.Write(binary.BigEndian.AppendUint32([]byte{kind}, uint32(frameLimit(kind)+1)))
		if _, _, err := (transfer{Conn: f}).read(transferIO); err == nil {
			t.Fatal("oversize accepted")
		}
	}
	f := &frames{}
	f.queue(msgBoxData, []byte("wrong direction"))
	if code := offerBoxes(t.Context(), f, "maya", nil, noPrompt(), io.Discard, io.Discard); code == 0 || f.out.Len() != 0 {
		t.Fatal("reflected frame")
	}
}

func TestTransferCancellationAndDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		c, other := net.Pipe()
		defer other.Close()
		defer closeOnStop(ctx, c)()
		start := time.Now()
		if _, _, err := (transfer{Conn: c}).read(transferIO); err == nil || time.Since(start) != transferIO {
			t.Fatal("read not bounded")
		}
		cancel()
		if _, _, err := (transfer{Conn: c}).read(transferWait); err == nil || time.Since(start) != transferIO {
			t.Fatal("cancellation did not close connection")
		}
	})
}

func FuzzTransfer(f *testing.F) {
	f.Add([]byte{msgProbe, 0, 0, 0, 0})
	f.Add([]byte{msgBoxData, 255, 255, 255, 255})
	f.Add([]byte{msgRequestAccess, 0, 0, 0, 3, 'x', '\n', 'y'})
	f.Fuzz(func(t *testing.T, b []byte) {
		c := &frames{}
		c.in.Write(b)
		k, data, err := (transfer{Conn: c}).read(transferIO)
		if err != nil {
			return
		}
		if len(data) > frameLimit(k) || len(data) > maxBoxFile {
			t.Fatal("bad length")
		}
		if k == msgRequestAccess {
			_, _ = parseAccess(data)
		}
		if k == msgBoxData || k == msgBoxUnchanged {
			_, _, _ = readImport(bytes.NewReader(data))
		}
	})
}

func TestInviteScreen(t *testing.T) {
	cfg := exportFixture(t, "ssh", false)
	if err := saveRecord(cfg, boxRecord{TailnetHost: "100.64.0.9", TailnetName: "acme-1.tail1234.ts.net."}); err != nil {
		t.Fatal(err)
	}
	writeBoxFileTest(t, boxConfigPath("worker"), "")
	for _, tc := range []struct{ name, ip, box string }{
		{"worker", "100.64.0.8", "worker"},
		{"ACME-1", "100.64.0.8", "acme"},
		{"renamed", "100.64.0.9", "acme"},
		{"maya", "100.64.0.8", ""},
	} {
		f := &frames{remote: tc.ip}
		f.queue(msgRequestAccess, []byte(strings.ToLower(tc.name)+"\nlinux\n"+laptopB))
		var out bytes.Buffer
		p := prompt.New(strings.NewReader("\n"), &out, true)
		code := offerBoxes(t.Context(), f, tc.name, []string{"lab", "dev"}, p, &out, &out)
		const stop = "Stop. This is a registered box"
		if code != exitDeclined || strings.Contains(out.String(), stop) != (tc.box != "") ||
			tc.box != "" && !strings.Contains(out.String(), stop+" ("+tc.box+")") ||
			strings.Contains(out.String(), "Warning!") || !strings.Contains(out.String(), "access to lab, dev") || !strings.Contains(out.String(), "fingerprint matches") {
			t.Fatal(tc, code, out.String())
		}
	}
}

func TestInviteBeforeGrant(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("uses the non-root sudo seam")
	}
	for _, tc := range []struct{ name, via, want string }{
		{"vm", "vm", "needs a tailnet address"},
		{"local", "local", "needs a tailnet address"},
		{"cloud", "hetzner", "no address"},
		{"pins", "ssh", "no pinned SSH host keys"},
		{"record", "local", "invalid tailnet record"},
		{"setup", "local", "finish setup"},
		{"alias", "local", errNotBlock.Error()},
		{"multiline", "local", errNotBlock.Error()},
		{"readonly", "local", "permission denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := exportFixture(t, tc.via, false)
			x := newKeyBox(t, laptopA)
			x.stubKeySudo(t)
			switch tc.name {
			case "vm", "local", "cloud":
				forgetRecord(cfg)
				if err := os.Remove(upStatePath("acme")); err != nil {
					t.Fatal(err)
				}
			case "pins":
				writeBoxFileTest(t, cfg.Target.SSH.KnownHosts, "")
			case "record":
				if err := saveRecord(cfg, boxRecord{TailnetHost: "100.64.0.9", TailnetName: "bad name", TailnetPort: 22}); err != nil {
					t.Fatal(err)
				}
			case "setup":
				if err := saveUpState("acme", upState{Via: tc.via, Stage: stageApplied}); err != nil {
					t.Fatal(err)
				}
			case "alias", "multiline":
				keys := "&keys\n      - '" + laptopA + "'"
				agent := "*keys"
				if tc.name == "multiline" {
					keys = "[\n      '" + laptopA + "'\n    ]"
					agent = "[]"
				}
				writeBoxFileTest(t, boxConfigPath("acme"), "version: 1\nbox: acme\ntarget:\n  ssh:\n    known_hosts: ~/original-hosts\nusers:\n  admin:\n    ssh_authorized_keys: "+keys+"\n  agent:\n    ssh_authorized_keys: "+agent+"\n")
			case "readonly":
				if err := os.Chmod(boxesDir(), 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(boxesDir(), 0700) })
			}
			before, _ := os.ReadFile(boxConfigPath("acme"))
			pending := map[string]bool{}
			data, err := grantBox(t.Context(), "acme", laptopB, noPrompt(), io.Discard, io.Discard, pending)
			after, _ := os.ReadFile(boxConfigPath("acme"))
			if data != nil || err == nil || !strings.Contains(err.Error(), tc.want) || !bytes.Equal(before, after) || len(x.UserWrites) != 0 || len(pending) != 0 {
				t.Fatal(err, pending, x.UserWrites)
			}
		})
	}
}

func TestInviteAndJoinRequireBothLogins(t *testing.T) {
	for _, missing := range []string{"admin", "agent"} {
		t.Run(missing, func(t *testing.T) {
			cfg := exportFixture(t, "ssh", false)
			if missing == "agent" {
				cfg.Users.Admin.SSHAuthorizedKeys = []string{laptopB}
				cfg.Users.Agent.SSHAuthorizedKeys = nil
			}
			raw, err := cfg.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			writeBoxFileTest(t, boxConfigPath(cfg.Box), string(raw))
			_, file, err := exportGrant(t.Context(), cfg.Box, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, data, err := exportGrant(t.Context(), cfg.Box, laptopB); err == nil || data != nil {
				t.Error("exported without the new key for", missing)
			}
			t.Setenv("HOME", t.TempDir())
			f := &frames{}
			f.queue(msgProbe, nil)
			f.queue(msgBoxData, file)
			f.queue(msgFinished, nil)
			var out bytes.Buffer
			if code := receiveBoxes(t.Context(), f, laptopB, true, noPrompt(), &out, &out); code == 0 || isRegistered(cfg.Box) || !strings.Contains(out.String(), "invalid or repeated") {
				t.Error("imported without this computer's key for", missing, out.String())
			}
		})
	}
}

func TestInvitePendingBeforeWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("uses the non-root sudo seam")
	}
	exportFixture(t, "local", false)
	pending := map[string]bool{}
	old := sudoRun
	t.Cleanup(func() { sudoRun = old })
	sudoRun = func(_ context.Context, _ []string, _, _ io.Writer) int {
		if !pending["acme"] {
			t.Error("no grant recorded when the request arrived")
		}
		return 1 // reply lost
	}
	_, err := grantBox(t.Context(), "acme", laptopB, prompt.New(nil, io.Discard, true), io.Discard, io.Discard, pending)
	if err == nil || !pending["acme"] {
		t.Fatal(err, pending)
	}
}

func TestInviteSSHFailure(t *testing.T) {
	cfg := exportFixture(t, "ssh", false)
	forgetRecord(cfg)
	portAnswers(t, nil)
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
	for _, sent := range []bool{true, false} {
		if !sent {
			stub.fails("admin", 255, timedOut)
		}
		f := &frames{}
		f.queue(msgRequestAccess, []byte("maya\nlinux\n"+laptopB))
		f.queue(msgPresent, nil)
		f.queue(msgFinished, nil)
		var out bytes.Buffer
		code := offerBoxes(t.Context(), f, "maya", []string{"acme"}, prompt.New(strings.NewReader("y\n"), &out, true), &out, &out)
		if code != 1 || strings.Contains(out.String(), "not reached. Nothing changed there") == sent ||
			strings.Count(out.String(), "keelbox keys remove acme "+keyInfo(laptopB).Fingerprint) != map[bool]int{true: 1}[sent] {
			t.Fatal(sent, code, out.String())
		}
	}
}

func TestInviteReceipts(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("uses the non-root sudo seam")
	}
	for _, tc := range []struct {
		name    string
		receipt byte
		want    string
	}{
		{"different", msgExisting, "Could not match the SSH host keys"},
		{"same", msgMatched, "Done."},
		{"unsent", msgImported, errTransfer.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exportFixture(t, "local", false)
			x := newKeyBox(t, laptopA)
			x.stubKeySudo(t)
			f := &frames{}
			f.queue(msgRequestAccess, []byte("maya\nlinux\n"+laptopB))
			f.queue(msgPresent, nil)
			if tc.name == "unsent" {
				f.queue(msgImported, []byte("other"))
			}
			f.queue(tc.receipt, []byte("acme"))
			f.queue(msgFinished, nil)
			var out bytes.Buffer
			code := offerBoxes(t.Context(), f, "maya", []string{"acme"}, prompt.New(strings.NewReader("y\n"), &out, true), &out, &out)
			if tc.name == "same" {
				// The matched receipt must not restart the wait for the final frame.
				if len(f.reads) != 4 || time.Until(f.reads[2]) < reviewWait || !f.reads[2].Equal(f.reads[3]) {
					t.Fatal(f.reads)
				}
			}
			if (code == 0) != (tc.name == "same") || !strings.Contains(out.String(), tc.want) ||
				strings.Contains(out.String(), "keelbox keys remove acme") == (tc.name == "same") {
				t.Fatal(code, out.String())
			}
		})
	}
}

func TestJoinExistingPins(t *testing.T) {
	const ecdsa = "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBNEBDSaJU9lBf1B4woprIytt2lD4Bgi48fmSixnoUz5aOyJgHyhBPyhmW0Vtfd3kbRNEWMlw1dzFk4DyflKhQCk="
	a, b := keyBlob(laptopA), keyBlob(laptopB)
	for _, tc := range []struct {
		offer, here []string
		match       bool
	}{
		{[]string{a}, []string{a}, true},
		{[]string{a}, []string{b}, false},
		{[]string{a, ecdsa}, []string{a}, true},
		{[]string{a}, []string{ecdsa, a}, true},
		{[]string{ecdsa}, []string{a}, false},
		{[]string{ecdsa, a}, []string{ecdsa, b}, false},
		{[]string{a, b}, []string{a}, false},
	} {
		cfg := exportFixture(t, "ssh", false)
		writeBoxFileTest(t, cfg.Target.SSH.KnownHosts, "[192.0.2.10]:2222 "+strings.Join(tc.offer, "\n[192.0.2.10]:2222 ")+"\n")
		_, file, err := exportGrant(t.Context(), cfg.Box, laptopA)
		if err != nil {
			t.Fatal(err)
		}
		// Local registration with a different address, and no local login
		// entry for this computer, as on a third laptop.
		local := exportFixture(t, "vm", false)
		writeBoxFileTest(t, config.ExpandHome("~/original.pub"), laptopB)
		pins := "100.64.0.9 " + strings.Join(tc.here, "\n100.64.0.9 ") + "\n"
		writeBoxFileTest(t, local.Target.SSH.KnownHosts, pins)
		if tc.match && len(tc.offer) != len(tc.here) {
			if err := provider.FromConfig(local).CheckPins([]string{"100.64.0.9"}, provider.ParseHostKeys(strings.Join(tc.offer, "\n"))); err == nil {
				t.Fatal("import accepted a different pin set")
			}
		}
		before, _ := os.ReadFile(boxConfigPath(cfg.Box))
		f := &frames{}
		f.queue(msgProbe, nil)
		f.queue(msgBoxData, file)
		f.queue(msgFinished, nil)
		var out bytes.Buffer
		code := receiveBoxes(t.Context(), f, laptopA, false, noPrompt(), &out, &out)
		after, _ := os.ReadFile(boxConfigPath(cfg.Box))
		same := tc.match
		got, _ := os.ReadFile(local.Target.SSH.KnownHosts)
		if (code == 0) != same || !bytes.Equal(before, after) || string(got) != pins || strings.Contains(out.String(), "already here, key added") != same ||
			strings.Contains(out.String(), "Could not match the SSH host keys") == same {
			t.Fatal(tc, code, out.String())
		}
		for _, want := range []string{"different box with the same name", "keelbox forget acme here", "removes this computer's registration of the existing box", "keelbox invite acme on the first computer", "keelbox join here"} {
			if strings.Contains(out.String(), want) == same {
				t.Errorf("match %t, advice %q in %s", same, want, out.String())
			}
		}
		ack := &frames{}
		ack.in.Write(f.out.Bytes())
		for _, k := range []byte{msgPresent, map[bool]byte{true: msgMatched, false: msgExisting}[same], msgFinished} {
			if got, _, err := (transfer{Conn: ack}).read(transferIO); err != nil || got != k {
				t.Fatal(got, k, err)
			}
		}
	}
}

func TestJoinBounds(t *testing.T) {
	cfg := exportFixture(t, "ssh", false)
	_, file, err := exportGrant(t.Context(), cfg.Box, laptopA)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	for _, probes := range []int{0, 129} {
		f := &frames{}
		for range probes {
			f.queue(msgProbe, nil)
		}
		f.queue(msgBoxData, file)
		f.queue(msgFinished, nil)
		var out bytes.Buffer
		if code := receiveBoxes(t.Context(), f, laptopA, true, noPrompt(), &out, &out); code == 0 || isRegistered(cfg.Box) ||
			!strings.Contains(out.String(), errTransfer.Error()) || f.out.Len() != min(probes, 128)*5 {
			t.Fatal(probes, code, out.String(), f.out.Len())
		}
	}
	t.Setenv("PATH", t.TempDir())
	for i := range 129 {
		writeBoxFileTest(t, boxConfigPath(fmt.Sprintf("box%d", i)), "")
	}
	if code, _, msg := run("invite"); code != 2 || !strings.Contains(msg, "up to 128 boxes") {
		t.Fatal(code, msg)
	}
}

func TestInviteStopAfterGrant(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("uses the non-root sudo seam")
	}
	cfg := exportFixture(t, "local", false)
	cfg.Box = "lab"
	data, err := cfg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	writeBoxFileTest(t, boxConfigPath("lab"), string(data))
	if err := saveRecord(cfg, boxRecord{TailnetHost: "100.64.0.9", TailnetPort: 22}); err != nil {
		t.Fatal(err)
	}
	x := newKeyBox(t, laptopA)
	x.stubKeySudo(t)
	t.Cleanup(func() { stoppedAtQuestion.Store(false); stopSaid.Store(false) })
	var out bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runKeys := sudoRun
	sudoRun = func(grant context.Context, args []string, result, stderr io.Writer) int {
		if len(x.UserWrites) == 0 {
			return runKeys(grant, args, result, stderr)
		}
		// Model Ctrl-C at a later host-key question.
		cancel()
		stoppedAtQuestion.Store(true)
		return 1
	}
	f := &frames{}
	f.queue(msgRequestAccess, []byte("maya\nlinux\n"+laptopB))
	f.queue(msgPresent, nil)
	f.queue(msgPresent, nil)
	code := offerBoxes(ctx, f, "maya", []string{"acme", "lab"}, prompt.New(strings.NewReader("y\n"), &out, true), &out, &out)
	if code = stoppedExit("invite", code, &out); code != exitInterrupted || !strings.Contains(out.String(), "keelbox keys remove acme ") || strings.Contains(strings.ToLower(out.String()), "nothing changed") {
		t.Fatal(code, out.String())
	}
}

func TestTransferReview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, delay := range []time.Duration{6 * time.Minute, 16 * time.Minute} {
			r, w := io.Pipe()
			timer := time.AfterFunc(delay, func() { _, _ = io.WriteString(w, "yes\n"); _ = w.Close() })
			start := time.Now()
			yes, err := confirmTransfer(t.Context(), prompt.New(r, io.Discard, true), "Accept?")
			timer.Stop()
			_ = r.Close()
			if yes != (delay < 15*time.Minute) || (err == nil) != yes || time.Since(start) != min(delay, 15*time.Minute) || stoppedAtQuestion.Load() {
				t.Fatal(delay, yes, err, time.Since(start))
			}
		}
	})
}

func TestInviteBatchDeadline(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("uses the non-root sudo seam")
	}
	for _, tc := range []struct {
		completed int
		prompt    bool
		want      time.Duration
	}{
		{1, false, 9 * time.Minute},  // four minutes, then one grant times out
		{1, true, 9 * time.Minute},   // grant expires while reviewing extra keys
		{7, false, 30 * time.Minute}, // only two minutes left in the batch
	} {
		synctest.Test(t, func(t *testing.T) {
			cfg := exportFixture(t, "local", false)
			old := sudoRun
			t.Cleanup(func() { sudoRun = old })
			grants := 0
			sudoRun = func(ctx context.Context, _ []string, result, _ io.Writer) int {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != transferWait {
					t.Fatal("sudo missing grant deadline", deadline)
				}
				time.Sleep(4 * time.Minute)
				keys := []string{laptopA, laptopB}
				grants++
				if grants > tc.completed {
					keys = append(keys, laptopC)
				}
				if err := json.NewEncoder(result).Encode(keyResult{Changed: true, Managed: keysOnBox{keys, keys}}); err != nil {
					t.Fatal(err)
				}
				return 0
			}
			// Expire during export unless the slow box has a prompt.
			tailnetSelf = func(ctx context.Context) modules.TailnetSelf {
				select {
				case <-ctx.Done():
				case <-time.After(6 * time.Minute):
				}
				return modules.TailnetSelf{}
			}
			f := &frames{}
			f.queue(msgRequestAccess, []byte("maya\nlinux\n"+laptopB))
			var boxes []string
			for i := range tc.completed + 1 {
				cfg.Box = fmt.Sprintf("box%d", i)
				if i == tc.completed {
					cfg.Box = "slow"
				}
				if i < tc.completed || tc.prompt {
					if err := saveRecord(cfg, boxRecord{TailnetHost: "100.64.0.9", TailnetPort: 22}); err != nil {
						t.Fatal(err)
					}
				}
				data, err := cfg.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				writeBoxFileTest(t, boxConfigPath(cfg.Box), string(data))
				boxes = append(boxes, cfg.Box)
				f.queue(msgPresent, nil)
			}
			for _, box := range boxes[:tc.completed] {
				f.queue(msgImported, []byte(box))
			}
			f.queue(msgFinished, nil)
			var out bytes.Buffer
			r, w := io.Pipe()
			defer r.Close()
			defer w.Close()
			p := prompt.New(io.MultiReader(strings.NewReader("y\n"), r), &out, true)
			start := time.Now()
			code := offerBoxes(t.Context(), f, "maya", append(boxes, "later"), p, &out, &out)
			if code != 1 || stoppedAtQuestion.Load() || time.Since(start) != tc.want || time.Until(f.writeBy) != transferIO ||
				!strings.Contains(out.String(), "keelbox invite slow later") || strings.Contains(out.String(), "No import confirmed for box") ||
				strings.Contains(out.String(), "Send the box file") != tc.prompt || strings.Contains(out.String(), "No import confirmed for slow") != tc.prompt ||
				!strings.Contains(out.String(), "Waiting for the other computer to review the boxes (up to 15 minutes) and import them (up to 5 minutes)") {
				t.Fatal(code, time.Since(start), f.writeBy, out.String())
			}
			t.Setenv("HOME", t.TempDir())
			join := &frames{}
			join.in.Write(f.out.Bytes())
			if code := receiveBoxes(t.Context(), join, laptopB, true, noPrompt(), &out, &out); code != 0 || !slices.Equal(registeredBoxes(), boxes[:tc.completed]) {
				t.Fatal(code, registeredBoxes(), out.String())
			}
		})
	}
}

func TestJoinApprovalDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer server.Close()
		defer client.Close()
		defer time.AfterFunc(16*time.Minute, func() { server.Close() }).Stop()
		start := time.Now()
		if code := receiveBoxes(t.Context(), client, laptopA, true, noPrompt(), io.Discard, io.Discard); code != 1 || time.Since(start) != 15*time.Minute+transferIO {
			t.Fatal(code, time.Since(start))
		}
	})
}

func TestJoinBatchDeadline(t *testing.T) {
	for probes, minutes := range map[int]int{1: 5, 8: 30} {
		synctest.Test(t, func(t *testing.T) {
			client, server := net.Pipe()
			defer server.Close()
			defer client.Close()
			start := time.Now()
			go func() {
				c := transfer{Conn: server}
				for i := range probes {
					if i > 0 {
						time.Sleep(4 * time.Minute)
					}
					if err := c.send(msgProbe, nil); err != nil {
						t.Error(err)
						return
					}
					if k, _, err := c.read(transferIO); err != nil || k != msgPresent {
						t.Error(k, err)
						return
					}
				}
			}()
			if code := receiveBoxes(t.Context(), client, laptopA, true, noPrompt(), io.Discard, io.Discard); code != 1 || time.Since(start) != time.Duration(minutes)*time.Minute+transferIO {
				t.Fatal(code, time.Since(start))
			}
		})
	}
}

func joinOffers(t *testing.T, count int) *frames {
	t.Helper()
	cfg := exportFixture(t, "ssh", false)
	st, _ := loadUpState(cfg)
	file, err := exportBox(t.Context(), cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	f := &frames{}
	for i := range count {
		file.Box = fmt.Sprintf("box%d", i)
		file.Config.Box = file.Box
		data, err := file.marshal()
		if err != nil {
			t.Fatal(err)
		}
		f.queue(msgProbe, nil)
		f.queue(msgBoxData, data)
	}
	f.queue(msgFinished, nil)
	t.Setenv("HOME", t.TempDir())
	return f
}

func TestJoinImportDeadline(t *testing.T) {
	f := joinOffers(t, 13)
	// Each receipt fits its 30 seconds. Twelve use the whole import phase.
	f.receiptDelay = 25 * time.Second
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		start := time.Now()
		code := receiveBoxes(t.Context(), f, laptopA, true, noPrompt(), &out, &out)
		if code != 1 || time.Since(start) != 5*time.Minute || len(registeredBoxes()) != 12 || isRegistered("box12") || !strings.Contains(out.String(), errTransfer.Error()) {
			t.Fatal(code, time.Since(start), registeredBoxes(), out.String())
		}
	})
}

func TestJoinReviewExpired(t *testing.T) {
	f := joinOffers(t, 1)
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer r.Close()
		defer time.AfterFunc(16*time.Minute, func() { w.Close() }).Stop()
		var out bytes.Buffer
		start := time.Now()
		code := receiveBoxes(t.Context(), f, laptopA, false, prompt.New(r, &out, true), &out, &out)
		if code != 1 || time.Since(start) != 15*time.Minute || len(registeredBoxes()) != 0 ||
			!strings.Contains(out.String(), "15-minute review expired. Run keelbox invite again, then keelbox join") ||
			!strings.Contains(out.String(), "The SSH key may already have access") {
			t.Fatal(code, time.Since(start), out.String())
		}
	})
}
