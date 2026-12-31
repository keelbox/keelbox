package provider

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
)

const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKey you@laptop"

func cfg(t *testing.T, extra string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte("version: 1\nbox: acme\ntarget: {provider: ssh, ssh: {host: 192.0.2.1}}\nusers:\n  admin:\n    ssh_authorized_keys: [\""+key+"\"]\n"+extra), "t")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestShipConfig(t *testing.T) {
	dir := t.TempDir()
	kf := filepath.Join(dir, "ts.key")
	if err := os.WriteFile(kf, []byte("tskey-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := cfg(t, "access: {tailscale: {auth_key_file: \""+kf+"\"}}\n")
	shipped, secrets, err := ShipConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 1 || secrets[0].Local != kf || shipped.Access.Tailscale.AuthKeyFile != RemoteAuthKey {
		t.Errorf("auth key: secrets %v remote %s", secrets, shipped.Access.Tailscale.AuthKeyFile)
	}
	if shipped.Target.Provider != config.ProviderLocal || shipped.Target.SSH.Host != "" {
		t.Errorf("target not reset: %+v", shipped.Target)
	}
	data, _ := shipped.Marshal()
	if strings.Contains(string(data), "tskey-secret") {
		t.Error("auth key content in shipped config")
	}
	if _, err := config.Parse(data, "shipped"); err != nil {
		t.Errorf("shipped config invalid: %v", err)
	}
	if c.Target.Provider != config.ProviderSSH {
		t.Error("ShipConfig mutated the original")
	}
	if err := os.Chmod(kf, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ShipConfig(c); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("readable key accepted: %v", err)
	}
}

func TestRemoteScript(t *testing.T) {
	s := RemoteScript("/tmp/tmp.abc", "apply", []string{"--verbose"}, "")
	for _, want := range []string{
		"sudo -n install -m 0755 \"$s/keelbox\" /var/lib/keelbox/stage/keelbox",
		"sudo -n install -m 0600 \"$s/keelbox.yaml\" /run/keelbox/keelbox.yaml",
		`sudo -n env "KEELBOX_SSH_CONNECTION=$SSH_CONNECTION" KEELBOX_DETACH=1 /var/lib/keelbox/stage/keelbox apply --verbose --local /run/keelbox/keelbox.yaml || rc=$?`,
		// The config goes at once; the secrets only while no detached
		// apply is running, which removes them itself when it ends.
		"sudo -n rm -f /run/keelbox/keelbox.yaml\nif ! systemctl list-units --quiet --no-legend --state=active,activating 'keelbox-apply-*' 2>/dev/null | grep -q .; then\n" +
			"sudo -n rm -f /run/keelbox/tailscale.authkey /run/keelbox/backup.credentials /run/keelbox/backup.password \nsudo -n sh -c 'rm -f /run/keelbox/notify.*'\nfi\nexit $rc",
		`for f in "$s"/notify.*; do if [ -f "$f" ]; then sudo -n install -m 0600 "$f" /run/keelbox/"${f##*/}"; fi; done`,
		`if [ -f "$s/backup.password" ]; then sudo -n install -m 0600 "$s/backup.password" /run/keelbox/backup.password; fi`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script missing %q:\n%s", want, s)
		}
	}
}

// Under AskSudo the whole script runs under one sudo, which asks on the
// terminal: run with a stand-in sudo that records its arguments, the inner
// script must arrive intact, with the session's address passed on and
// stdout going to the file.
func TestAskSudoScript(t *testing.T) {
	dir := t.TempDir()
	rec := filepath.Join(dir, "args")
	sudo := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done > " + rec + "\necho on-stdout\n"
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(sudo), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "it's.out")
	const addrs = "203.0.113.7:22,[2001:db8::7]:22"
	script := AskSudoScript("/tmp/tmp.abc", "plan", []string{"--impact", "--json"}, addrs, out)
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "SSH_CONNECTION=192.168.1.5 50000 192.168.1.20 22"}
	if b, err := cmd.CombinedOutput(); err != nil || len(b) != 0 {
		t.Fatalf("%v %s", err, b)
	}
	data, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	want := []string{"env", "SSH_CONNECTION=192.168.1.5 50000 192.168.1.20 22", "sh", "-c", "trap '' INT\n" + RemoteScript("/tmp/tmp.abc", "plan", []string{"--impact", "--json"}, addrs)}
	if strings.Join(args, "|") != strings.Join(want, "|") {
		t.Errorf("sudo got\n%q\nwant\n%q", args, want)
	}
	if b, _ := os.ReadFile(out); string(b) != "on-stdout\n" {
		t.Errorf("stdout not in the file: %q", b)
	}
	if fi, err := os.Stat(out); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("out file mode: %v %v", fi, err)
	}
	// An apply only starts the detached run under sudo; its stdout, the
	// run's id, goes to the file like any other command's.
	if a := AskSudoScript("/tmp/tmp.abc", "apply", nil, "", out); !strings.Contains(a, "KEELBOX_DETACH=1") || !strings.HasSuffix(a, " >"+shellQuote(out)) {
		t.Errorf("apply under sudo:\n%s", a)
	}
}

func TestShipConfigStagesNotifySecrets(t *testing.T) {
	dir := t.TempDir()
	topic, url := filepath.Join(dir, "topic"), filepath.Join(dir, "hook")
	for _, f := range []string{topic, url} {
		if err := os.WriteFile(f, []byte("secret-value"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := cfg(t, "notify:\n  channels:\n    - {name: phone, type: ntfy, topic_file: "+topic+"}\n    - {name: ha, type: webhook, format: json, url_file: "+url+"}\n")
	shipped, secrets, err := ShipConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if shipped.Notify.Channels[0].TopicFile != "/run/keelbox/notify.phone.topic" || shipped.Notify.Channels[1].URLFile != "/run/keelbox/notify.ha.url" || len(secrets) != 2 {
		t.Errorf("notify secrets not staged: %+v %v", shipped.Notify, secrets)
	}
	if err := os.Chmod(url, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ShipConfig(c); err == nil || !strings.Contains(err.Error(), "notify.channels[1].url_file") {
		t.Errorf("world-readable url_file accepted: %v", err)
	}
}

func TestShipConfigStagesBackupSecrets(t *testing.T) {
	dir := t.TempDir()
	creds, pass := filepath.Join(dir, "s3"), filepath.Join(dir, "pw")
	for _, f := range []string{creds, pass} {
		if err := os.WriteFile(f, []byte("secret-value"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := cfg(t, "backup:\n  repository: s3:https://s3.example.com/bucket/acme\n  credentials_file: "+creds+"\n  password_file: "+pass+"\n")
	shipped, secrets, err := ShipConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if shipped.Backup.CredentialsFile != RemoteBackupCredentials || shipped.Backup.PasswordFile != RemoteBackupPassword || len(secrets) != 2 {
		t.Errorf("backup secrets not staged: %+v %v", shipped.Backup, secrets)
	}
	data, _ := shipped.Marshal()
	if strings.Contains(string(data), "secret-value") {
		t.Error("secret content in the shipped config")
	}
	if err := os.Chmod(pass, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ShipConfig(c); err == nil || !strings.Contains(err.Error(), "backup.password_file") {
		t.Errorf("group-readable password file accepted: %v", err)
	}
}

// Where this machine reaches the box goes to keelbox on the box beside the
// session's own $SSH_CONNECTION, quoted for the shell, and survives sudo.
func TestRemoteScriptPassesTheSSHAddresses(t *testing.T) {
	for addrs, want := range map[string]string{
		"203.0.113.7:22":                  `sudo -n env "KEELBOX_SSH_CONNECTION=$SSH_CONNECTION" KEELBOX_SSH_ADDRS=203.0.113.7:22 KEELBOX_DETACH=1 /var/lib/keelbox/stage/keelbox apply --local`,
		"203.0.113.7:22,[2001:db8::7]:22": `sudo -n env "KEELBOX_SSH_CONNECTION=$SSH_CONNECTION" 'KEELBOX_SSH_ADDRS=203.0.113.7:22,[2001:db8::7]:22' KEELBOX_DETACH=1 /var/lib/keelbox/stage/keelbox apply --local`,
	} {
		if s := RemoteScript("/tmp/tmp.abc", "apply", nil, addrs); !strings.Contains(s, want) {
			t.Errorf("script for %q missing %q:\n%s", addrs, want, s)
		}
	}
	if s := RemoteScript("/tmp/tmp.abc", "doctor", nil, ""); strings.Contains(s, EnvSSHAddrs) {
		t.Errorf("no addresses, yet the script names them:\n%s", s)
	}
	// Run the env line with a stand-in sudo: the value arrives as one word.
	dir := t.TempDir()
	sudo := "#!/bin/sh\nfor a in \"$@\"; do case $a in KEELBOX_SSH_ADDRS=*) printf '%s\\n' \"$a\";; esac; done\n"
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(sudo), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", RemoteScript("/tmp/tmp.abc", "doctor", nil, "203.0.113.7:22,[2001:db8::7]:22"))
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
	if out, _ := cmd.Output(); string(out) != "KEELBOX_SSH_ADDRS=203.0.113.7:22,[2001:db8::7]:22\n" {
		t.Errorf("sudo got %q", out)
	}
}

func TestRemoteScriptQuotesArguments(t *testing.T) {
	s := RemoteScript("/tmp/tmp.abc", "restore", []string{"abcd1234", "--target", "/srv/a b; rm -rf /"}, "")
	if !strings.Contains(s, `restore abcd1234 --target '/srv/a b; rm -rf /' --local`) {
		t.Errorf("arguments not quoted:\n%s", s)
	}
}

func TestDpkgArch(t *testing.T) {
	for in, want := range map[string]string{"x86_64\n": "amd64", "aarch64": "arm64"} {
		if got, err := dpkgArch(in); err != nil || got != want {
			t.Errorf("%q: %s %v", in, got, err)
		}
	}
	if _, err := dpkgArch("riscv64"); err == nil {
		t.Error("riscv64 accepted")
	}
}

func TestSSHOptions(t *testing.T) {
	s := &SSH{Host: "h", Port: 2222, User: "admin", IdentityFile: "/k", KnownHosts: filepath.Join(t.TempDir(), "kh")}
	args := strings.Join(s.sshArgs("true"), " ")
	for _, want := range []string{"BatchMode=yes", "StrictHostKeyChecking=yes", "UserKnownHostsFile=", "-i /k", "IdentitiesOnly=yes", "-p 2222 admin@h -- true"} {
		if !strings.Contains(args, want) {
			t.Errorf("ssh args missing %q: %s", want, args)
		}
	}
}

func stagedSSH(t *testing.T, scp string) *SSH {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("STUB_DIR", dir)
	stubs := map[string]string{
		"ssh-keygen": "exit 0\n",
		"ssh": `for a in "$@"; do last=$a; done
case $last in
"uname -m") echo x86_64;;
"mktemp -d") echo /tmp/tmp.abc;;
*__keys*) printf '%s' "$last" > "$STUB_DIR/script";;
esac
`,
		"scp": scp,
	}
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil { //nolint:gosec // G306: an executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	bin := filepath.Join(dir, "keelbox")
	if err := os.WriteFile(bin, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return &SSH{Host: "192.0.2.1", Port: 22, User: "admin", KnownHosts: filepath.Join(dir, "kh"), Binary: bin}
}

func TestRunKeysOwnStage(t *testing.T) {
	s := stagedSSH(t, `echo "$*" >> "$STUB_DIR/uploads"`)
	dir := filepath.Dir(s.Binary)
	called := false
	if err := s.RunKeys(t.Context(), `{"Box":"acme","Remove":"Sam's laptop"}`, func() {
		called = true
		if _, err := os.Stat(filepath.Join(dir, "uploads")); err != nil {
			t.Fatal("marked before upload")
		}
		if _, err := os.Stat(filepath.Join(dir, "script")); !os.IsNotExist(err) {
			t.Fatal("marked after request")
		}
	}); err != nil || !called {
		t.Fatal(err, called)
	}
	uploads, err := os.ReadFile(filepath.Join(dir, "uploads"))
	if err != nil || strings.Count(string(uploads), "\n") != 1 || !strings.Contains(string(uploads), s.Binary+" admin@192.0.2.1:/tmp/tmp.abc/keelbox") {
		t.Fatalf("uploads: %v %s", err, uploads)
	}
	path := filepath.Join(dir, "script")
	if out, err := exec.Command("sh", "-n", path).CombinedOutput(); err != nil {
		t.Fatalf("remote script: %v %s", err, out)
	}
	b, _ := os.ReadFile(path)
	script := string(b)
	if !strings.Contains(script, cleanStages("keys")) || strings.Contains(RemoteScript("/tmp/tmp.abc", "apply", nil, ""), cleanStages("keys")) {
		t.Fatal("only RunKeys should clean up stale key stages")
	}
	if !strings.Contains(script, "/var/lib/keelbox/stage/keys.") || !strings.Contains(script, "KEELBOX_SSH_CONNECTION") || strings.Contains(script, RemoteBinary) || strings.Contains(script, "apply") {
		t.Fatal(script)
	}
}

// A copy to the box that fails exits 1, like a keelbox command on the box
// that failed. Run must not hand that on as the box's own exit code: the
// caller would print nothing.
func TestRunSetupFailureKeepsItsMessage(t *testing.T) {
	s := stagedSSH(t, "echo 'lost connection' >&2\nexit 1\n")
	uploadRetryWait = 0
	err := s.Run(context.Background(), "doctor", cfg(t, ""))
	if err == nil || !strings.Contains(err.Error(), "scp keelbox") || !strings.Contains(err.Error(), "lost connection (tried twice). Check the connection to 192.0.2.1 and run the command again") {
		t.Fatalf("error %v", err)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		t.Errorf("the copy's exit code would pass for the box's: %v", err)
	}
}

// A copy that fails once is tried again before the command gives up: a
// connection that drops mid-copy is not an error to hand the user.
func TestUploadTriesTwice(t *testing.T) {
	dir := t.TempDir()
	count := filepath.Join(dir, "tries")
	scp := "#!/bin/sh\necho x >> " + count + "\n[ \"$(wc -l < " + count + ")\" -ge 2 ] && exit 0\necho 'lost connection' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "scp"), []byte(scp), 0o755); err != nil { //nolint:gosec // G306: an executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	uploadRetryWait = 0
	s := &SSH{Host: "192.0.2.1", Port: 22, User: "admin", KnownHosts: filepath.Join(dir, "kh")}
	if err := s.upload(context.Background(), filepath.Join(dir, "scp"), "/tmp/x"); err != nil {
		t.Fatalf("a copy that works the second time: %v", err)
	}
	if data, _ := os.ReadFile(count); strings.Count(string(data), "x") != 2 {
		t.Errorf("scp ran %d times, want 2", strings.Count(string(data), "x"))
	}
	// A command that was cancelled is not tried again.
	if err := os.Remove(count); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.upload(ctx, filepath.Join(dir, "scp"), "/tmp/x"); err == nil {
		t.Error("a cancelled copy reported success")
	}
	if data, _ := os.ReadFile(count); strings.Count(string(data), "x") > 1 {
		t.Errorf("a cancelled copy was tried again: %q", data)
	}
}

// A session that can be opened again gives a silent connection up sooner.
// Its keepalives come before the base options', since ssh keeps the first
// value it is given.
func TestSessionOptsGiveUpSooner(t *testing.T) {
	s := &SSH{Host: "192.0.2.10", Port: 22, User: "agent", KnownHosts: t.TempDir() + "/known_hosts"}
	if got := strings.Join(s.sessionOpts(), " "); strings.Contains(got, "ServerAliveCountMax") || !strings.Contains(got, "ServerAliveInterval=15") {
		t.Errorf("without LostAfter: %s", got)
	}
	s.LostAfter = 10 * time.Second
	got := strings.Join(s.sessionOpts(), " ")
	if !strings.HasPrefix(got, "-o ServerAliveInterval=5 -o ServerAliveCountMax=2 ") || !strings.Contains(got, "ServerAliveInterval=15") {
		t.Errorf("with LostAfter: %s", got)
	}
}

// scp reads "host:path", so an IPv6 address goes in brackets; ssh takes it
// bare.
func TestSCPDestBracketsIPv6(t *testing.T) {
	for host, want := range map[string]string{
		"203.0.113.7":                         "admin@203.0.113.7",
		"devbox.example":                      "admin@devbox.example",
		"2001:db8::7":                         "admin@[2001:db8::7]",
		"fd42:6b62:7636:0:216:3eff:fea0:8252": "admin@[fd42:6b62:7636:0:216:3eff:fea0:8252]",
	} {
		s := &SSH{User: "admin", Host: host}
		if got := s.scpDest(); got != want {
			t.Errorf("%s: scp target %q, want %q", host, got, want)
		}
		if got := s.dest(); got != "admin@"+host {
			t.Errorf("%s: ssh target %q", host, got)
		}
	}
}

// upload hands scp the bracketed IPv6 target and the port, as recorded by
// a fake scp on PATH.
func TestUploadToAnIPv6Host(t *testing.T) {
	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	scp := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argv + "\n"
	if err := os.WriteFile(filepath.Join(dir, "scp"), []byte(scp), 0o755); err != nil { //nolint:gosec // G306: an executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	s := &SSH{Host: "2001:db8::7", Port: 2222, User: "admin", KnownHosts: filepath.Join(dir, "kh")}
	if err := s.upload(context.Background(), filepath.Join(dir, "scp"), "/var/lib/keelbox/stage/keelbox"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(data)), "\n")
	if last := args[len(args)-1]; last != "admin@[2001:db8::7]:/var/lib/keelbox/stage/keelbox" {
		t.Errorf("scp target %q", last)
	}
	if !strings.Contains(string(data), "-P\n2222\n") {
		t.Errorf("scp port missing: %q", data)
	}
}

func TestCleanKeyStages(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	for _, name := range []string{"keys.abcdefgh", "keys.fresh123", "keys.manual", "keelbox", "rollback.yaml"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if name != "keys.fresh123" {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	script := strings.Replace(strings.TrimPrefix(cleanStages("keys"), "sudo -n "), "/var/lib/keelbox/stage", shellQuote(dir), 1)
	if out, err := exec.Command("sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 4 || files[0].Name() != "keelbox" || files[1].Name() != "keys.fresh123" {
		t.Fatalf("kept %v: %v", files, err)
	}
}

func TestOnBoxDoesNotStageAFile(t *testing.T) {
	t.Chdir(t.TempDir())
	c := cfg(t, "backup: {repository: s3:https://example.org/acme, credentials_file: on-box, password_file: on-box}\nnotify:\n  channels: [{name: phone, type: ntfy, topic_file: on-box}]\n")
	// Before on-box, the shipper sent every non-empty *_file through
	// secretSource's check. In an empty directory that fails closed.
	f := c.Notify.Channels[0].SecretFiles()[0]
	if _, err := secretSource(f.Key, *f.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("older path check: %v", err)
	}
	// A file with this name must not be touched, even if it exists.
	if err := os.WriteFile("on-box", []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	shipped, files, err := ShipConfig(c)
	if err != nil || len(files) != 0 || shipped.Notify.Channels[0].TopicFile != config.OnBox ||
		shipped.Backup.CredentialsFile != config.OnBox || shipped.Backup.PasswordFile != config.OnBox || *f.Path != config.OnBox {
		t.Fatalf("staging: %v %v", files, err)
	}
}

func TestBringLimitsBoxOutput(t *testing.T) {
	s := stagedSSH(t, "exit 0")
	path := filepath.Join(filepath.Dir(s.Binary), "ssh")
	if err := os.WriteFile(path, []byte(`#!/bin/sh
for a in "$@"; do last=$a; done
case "$last" in
  "uname -m") echo x86_64 ;;
  "mktemp -d") echo /tmp/tmp.abc ;;
  *__bring*) echo "Connection reset" >&2; head -c 200000 /dev/zero >&2; exit 255 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	err := s.RunBring(t.Context(), "lab", "agent", "projects", strings.NewReader(""))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || len(exit.Stderr) > 4096 || !strings.HasPrefix(string(exit.Stderr), "Connection reset") {
		t.Error(err)
	}
}

// A RequestTTY line in the user's ssh_config would echo and alter the stream.
func TestBringAsksForNoTerminal(t *testing.T) {
	s := stagedSSH(t, "exit 0")
	dir := filepath.Dir(s.Binary)
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(`#!/bin/sh
for a in "$@"; do last=$a; done
case "$last" in
  "uname -m") echo x86_64 ;;
  "mktemp -d") echo /tmp/tmp.abc ;;
  *__bring*) printf '%s\n' "$@" >"$(dirname "$0")/bring-args"; echo received ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.RunBring(t.Context(), "lab", "agent", "projects", strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "bring-args"))
	if err != nil {
		t.Fatal(err)
	}
	options, _, _ := strings.Cut(string(b), "\n"+s.dest()+"\n")
	if args := strings.Split(options, "\n"); !slices.Contains(args, "-T") || slices.Contains(args, "-t") {
		t.Errorf("%q", args)
	}
}

func TestBringStageFailure(t *testing.T) {
	old := uploadRetryWait
	uploadRetryWait = 0
	defer func() { uploadRetryWait = old }()
	for _, step := range []string{"upload", "disconnected", "directory", "mktemp", "install"} {
		t.Run(step, func(t *testing.T) {
			s := stagedSSH(t, `touch "$UPLOAD/keelbox"
if [ "$STEP" = upload ]; then echo 'write remote: Failure' >&2; exit 1; fi`)
			upload, err := os.MkdirTemp("/tmp", "tmp.")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(upload)
			t.Setenv("STEP", step)
			t.Setenv("UPLOAD", upload)
			// Exercise the actual EXIT trap. Replace all privileged operations
			// with a stand-in restricted to files in the fixture.
			mock := `#!/bin/sh
for a in "$@"; do last=$a; done
case "$last" in
 "uname -m") echo x86_64; exit ;;
 "mktemp -d") echo "$UPLOAD"; exit ;;
 df*) echo 'Filesystem Available'; if [ "$STEP" = upload ]; then echo "tmpfs 0"; else echo "/dev/vda1 0"; fi; exit ;;
 *__bring*) if [ "$STEP" = disconnected ]; then exit 255; fi ;;
 *"$UPLOAD"*) ;;
 *) exit ;;
esac
as_root() {
 case "$1" in
  find) return 0 ;;
  rm) rm -f "$STUB_DIR/receiver"; return ;;
  mktemp) if [ "$STEP" != mktemp ]; then touch "$STUB_DIR/receiver"; echo "$STUB_DIR/receiver"; return; fi ;;
  install) if [ "$2" = "-d" ] && [ "$STEP" != directory ]; then return 0; fi ;;
 esac
 echo "PRIVATE: No space left on device" >&2
 return 1
}
script=$(printf '%s' "$last" | sed 's/sudo -n /as_root /g')
eval "$script"
`
			if err := os.WriteFile(filepath.Join(filepath.Dir(s.Binary), "ssh"), []byte(mock), 0700); err != nil {
				t.Fatal(err)
			}
			err = s.RunBring(t.Context(), "lab", "agent", "projects", strings.NewReader("project"))
			path, disk := "/var/lib/keelbox/stage", "/dev/vda1"
			if step == "upload" {
				path, disk = "/tmp", "tmpfs"
			}
			if step == "disconnected" {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 255 {
					t.Errorf("lost SSH failure: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "space") || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), disk) || strings.Contains(err.Error(), "PRIVATE") {
				t.Errorf("expected a space error at %s: %v", path, err)
			}
			for _, f := range []string{upload, filepath.Join(filepath.Dir(s.Binary), "receiver")} {
				if _, err := os.Stat(f); !os.IsNotExist(err) {
					t.Errorf("left %s behind: %v", f, err)
				}
			}
		})
	}
}

func TestUninstallProvesFreshLogin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	stub := `#!/bin/sh
case "$*" in
  *ControlMaster=auto*|*ControlPersist=*) exit 1 ;;
  *StrictHostKeyChecking=yes*ControlMaster=no*ControlPath=none*ForwardAgent=no*admin@example.test*"sudo -n id -u") echo 0 ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	s := &SSH{Host: "example.test", Port: 22, User: "admin", KnownHosts: filepath.Join(dir, "known_hosts"), controlDir: dir}
	if !s.ProveLogin(t.Context()) || s.controlDir != dir {
		t.Fatal("login probe must leave the existing connection alone")
	}
	s.User = "other"
	if s.ProveLogin(t.Context()) {
		t.Fatal("accepted a failed login")
	}
}
