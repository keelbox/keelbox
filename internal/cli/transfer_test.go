package cli

import (
	"bytes"
	"context"
	"encoding/binary"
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
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
)

// Replay a bounded conversation with each computer's own HOME. TLS and
// discovery run over pipes in internal/pairing.
type frames struct {
	net.Conn
	in, out bytes.Buffer
}

func (f *frames) Read(b []byte) (int, error)     { return f.in.Read(b) }
func (f *frames) Write(b []byte) (int, error)    { return f.out.Write(b) }
func (*frames) SetReadDeadline(time.Time) error  { return nil }
func (*frames) SetWriteDeadline(time.Time) error { return nil }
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
	if code != exitDeclined || len(x.UserWrites) != 0 || !strings.Contains(out, "maya-air (darwin, Tailscale: maya-tail)") || !strings.Contains(out, keyInfo(laptopB).Fingerprint) {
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
	if code == 0 || !strings.Contains(out, "keelbox resume lab, then keelbox invite lab") || !strings.Contains(out, "key already present") || strings.Contains(out, remove) || strings.Count(out, "Add it?") != 1 || len(x.UserWrites) != writes {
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
		got, b, err := readFrame(ack, transferIO)
		if err != nil || got != kind || got == msgImported && string(b) != "acme" {
			t.Fatal(got, string(b), err)
		}
	}
	// A repeat leaves the registration alone but distinguishes this
	// skip from a refused or interrupted import.
	retry := &frames{}
	retry.in.Write(files)
	if code := receiveBoxes(t.Context(), retry, laptopB, false, noPrompt(), io.Discard, io.Discard); code != 0 || !bytes.Contains(retry.out.Bytes(), append([]byte{msgExisting, 0, 0, 0, 4}, []byte("acme")...)) {
		t.Fatal("repeat missed prior registration")
	}
	code, out, _ = invite("y\n", []string{"acme"}, msgExisting)
	if code != 0 || !strings.HasSuffix(out, "Done.\n") {
		t.Fatal(code, out)
	}
}

func TestJoinChecksEachBox(t *testing.T) {
	c := exportFixture(t, "ssh", false)
	c.Users.Agent.Sudo = new(true)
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
	if code != exitDeclined || len(registeredBoxes()) != 0 || strings.Count(out, "Trust these") != 1 {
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
}

func TestJoinNoTailnetOrBadCode(t *testing.T) {
	home := isolate(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte("#!/bin/sh\nprintf %s \"$FAKE_STATUS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("FAKE_STATUS", `{"BackendState":"Stopped"}`)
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
	var b bytes.Buffer
	if code := cmdJoin(t.Context(), options{}, nil, prompt.New(strings.NewReader("k7q2m9\n"), &b, true), &b, &b); code != 1 || strings.Contains(b.String(), "k7q") || !strings.Contains(b.String(), "input hidden") {
		t.Fatal(code, b.String())
	}
	if files, _ := os.ReadDir(home); len(files) != 0 {
		t.Fatal(files)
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
		if _, _, err := readFrame(f, transferIO); err == nil {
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
		if _, _, err := readFrame(c, transferIO); err == nil || time.Since(start) != transferIO {
			t.Fatal("read not bounded")
		}
		cancel()
		if _, _, err := readFrame(c, transferWait); err == nil || time.Since(start) != transferIO {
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
		k, data, err := readFrame(c, transferIO)
		if err != nil {
			return
		}
		if len(data) > frameLimit(k) || len(data) > maxBoxFile {
			t.Fatal("bad length")
		}
		if k == msgRequestAccess {
			_, _ = parseAccess(data)
		}
		if k == msgBoxData {
			_, _, _ = readImport(bytes.NewReader(data))
		}
	})
}
