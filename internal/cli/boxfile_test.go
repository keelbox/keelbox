package cli

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/events"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/notify"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/runlock"
	"github.com/keelbox/keelbox/internal/runs"
	"github.com/keelbox/keelbox/internal/system"
)

// Walk the actual schema, including list elements and embedded fields.
// Adding a field requires a decision even when all fixtures omit it.
func TestBoxFileClassifiesConfig(t *testing.T) {
	local := map[string]string{
		"config.sessions.remote_control": "directory",
		"config.primer":                  "notes",
		"config.backup":                  "paths exclude",
		"config":                         "agent_updates keep_on_box",
		"config.target":                  "vm",
		"config.target.vm":               "cpus memory_gib disk_gib autostart",
		"config.target.ssh":              "identity_file known_hosts",
		"config.target.hetzner":          "credential token_file hcloud_context",
		"config.target.aws":              "profile",
		"config.target.digitalocean":     "context",
		"config.users.admin":             "ssh_authorized_key_files reuse_existing",
		"config.users.agent":             "ssh_authorized_key_files reuse_existing",
		"config.access.tailscale":        "auth_key_file",
	}
	var walk func(reflect.Type, string)
	walk = func(typ reflect.Type, section string) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || typ == reflect.TypeFor[config.PortRange]() {
			return
		}
		for f := range typ.Fields() {
			name, opts, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if name == "-" { // Internal metadata never appears in the config.
				continue
			}
			if opts == "inline" {
				walk(f.Type, section)
				continue
			}
			n := 0
			for _, list := range []map[string]string{boxFields, boxSecrets, local} {
				if boxField(list, section, name) {
					n++
				}
			}
			if n != 1 {
				t.Errorf("classify %s.%s (%s) exactly once", section, name, f.Name)
			}
			walk(f.Type, section+"."+name)
		}
	}
	walk(reflect.TypeFor[config.Config](), "config")
}

func writeBoxFileTest(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func exportFixture(t *testing.T, via string, parked bool) *config.Config {
	t.Helper()
	home := isolate(t)
	self := tailnetSelf
	tailnetSelf = func(context.Context) modules.TailnetSelf { return modules.TailnetSelf{} }
	t.Cleanup(func() { tailnetSelf = self })
	writeBoxFileTest(t, home+"/original.pub", laptopA+"\n")
	c := &config.Config{Version: 1, Box: "acme", Agents: []string{}}
	c.Users.Admin.SSHAuthorizedKeyFiles = []string{"~/original.pub"}
	c.Users.Agent.SSHAuthorizedKeys = []string{laptopB}
	c.Users.Agent.SSHAuthorizedKeyFiles = []string{"~/original.pub"}
	c.Target.Provider = via
	s := &c.Target.SSH
	s.IdentityFile = home + "/private"
	s.KnownHosts = home + "/original-hosts"
	c.Access.Tailscale.AuthKeyFile = home + "/join"
	c.Backup = config.Backup{Repository: "s3:https://test.invalid/acme", CredentialsFile: home + "/bucket", PasswordFile: home + "/restic"}
	c.Notify.Channels = []config.Channel{
		{Name: "ping", Type: "ntfy", TopicFile: home + "/topic", TokenFile: home + "/bearer"},
		{Name: "push", Type: "pushover", TokenFile: home + "/application", UserFile: home + "/user"},
		{Name: "chat", Type: "telegram", ChatID: "12345", BotTokenFile: home + "/bot"},
		{Name: "hook", Type: "webhook", Format: "json", URLFile: home + "/url", HeaderFile: home + "/header"},
	}
	const ip = "192.0.2.10"
	const tail = "100.64.0.9"
	pin := ip
	s.Port = 2222
	switch via {
	case "vm", "local":
		s.Port = 22
		pin = tail
	case "ssh":
		s.Host = ip
	case "hetzner":
		c.Target.Hetzner = config.Hetzner{ServerType: "cx23", Location: "fsn1", Image: "ubuntu-24.04", SSHKeys: []string{"laptop"}, Credential: "private-store", HcloudContext: "private-ctx", Labels: map[string]string{"test": "yes"}}
	case "aws":
		c.Target.AWS = config.AWS{Region: "eu-central-1", Profile: "private-profile", Bundle: "medium_3_0", AvailabilityZone: "eu-central-1a", Tags: map[string]string{"test": "yes"}}
	case "digitalocean":
		c.Target.DigitalOcean = config.DigitalOcean{Region: "fra1", Size: "s-2vcpu-4gb", Context: "private-do", Tags: []string{"test"}}
	case "gcp":
		c.Target.GCP = config.GCP{Project: "my-project", Zone: "europe-west3-a", MachineType: "e2-medium", DiskGB: 60, Labels: map[string]string{"test": "yes"}}
	}
	c.ApplyDefaults()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, _ := c.Marshal()
	writeBoxFileTest(t, boxConfigPath(c.Box), string(raw))
	now := time.Now().UTC()
	if err := saveUpState(c.Box, upState{Via: via, Stage: stageReady, Address: ip, Answers: map[string]string{"ignored": "private-draft"}}); err != nil {
		t.Fatal(err)
	}
	if err := saveRecord(c, boxRecord{TailnetHost: tail, TailnetPort: 22, TailnetName: "acme.example.ts.net", Reached: now}); err != nil {
		t.Fatal(err)
	}
	if parked {
		if err := saveParkMark(c.Box, parkMark{Since: now, Address: ip, Snapshot: "snapshot 42", Server: "EUR 5"}); err != nil {
			t.Fatal(err)
		}
	}
	writeBoxFileTest(t, s.KnownHosts, knownHostsName(addr{pin, s.Port})+" "+keyBlob(laptopA)+"\n")
	return c
}

func TestBoxFileRoundTrip(t *testing.T) {
	for _, via := range []string{"ssh", "hetzner", "aws", "digitalocean", "gcp", "vm", "local"} {
		t.Run(via, func(t *testing.T) {
			src := exportFixture(t, via, via == "hetzner")
			r, _ := loadRecord(src)
			m, parked := loadParkMark(src.Box)
			if code, out, msg := run("export", "acme"); code != 0 || !strings.Contains(out, "keelbox import acme.keelbox") || (via == "vm" || via == "local") && !strings.Contains(out, "provider ssh") {
				t.Fatalf("%d %s %s", code, out, msg)
			}
			file := "acme.keelbox"
			fi, err := os.Stat(file)
			if err != nil || fi.Mode().Perm() != 0600 {
				t.Fatalf("file: %v %v", fi, err)
			}
			data, _ := os.ReadFile(file)
			for _, bad := range []string{os.Getenv("HOME"), "private-", "identity_file", "known_hosts", "auth_key_file", "ssh_authorized_key_files", "hcloud_context", "credential:", "profile:", "context:"} {
				if bytes.Contains(data, []byte(bad)) {
					t.Fatalf("export contains %q", bad)
				}
			}
			if code, _, _ := run("export", "acme"); code == 0 {
				t.Fatal("export overwrote file")
			}
			if code, out, msg := run("export", "acme", "-"); code != 0 || out != string(data) || !strings.Contains(msg, "keelbox import -") {
				t.Fatalf("stdout: %d %s", code, msg)
			}
			home := t.TempDir()
			t.Setenv("HOME", home)
			writeBoxFileTest(t, home+"/.ssh/id_ed25519.pub", keyBlob(laptopB)+" new comment")
			if code, out, msg := run("import", file); code != 2 || !strings.Contains(msg, "--yes") || !strings.Contains(out, keyInfo(laptopA).Fingerprint) || isRegistered("acme") {
				t.Fatalf("no terminal: %d %s %s", code, out, msg)
			}
			if code, out, msg := run("import", file, "--yes"); code != 0 || !strings.Contains(out, "keelbox attach acme") {
				t.Fatalf("import: %d %s %s", code, out, msg)
			}
			got, err := config.Load(boxConfigPath("acme"))
			if err != nil {
				t.Fatal(err)
			}
			st, ok := loadUpState(got)
			if !ok || !st.Imported || st.Stage != stageReady || st.Address == "" || st.Via != got.Target.Provider || st.Answers != nil {
				t.Fatalf("state: %+v", st)
			}
			if g, ok := loadRecord(got); !ok || g != r {
				t.Fatalf("tailnet: %+v", g)
			}
			if g, ok := loadParkMark(got.Box); ok != parked || g != m {
				t.Fatalf("parked: %+v", g)
			}
			if via == "vm" || via == "local" {
				if got.Target.Provider != "ssh" || got.Target.SSH.Host != r.TailnetHost || st.Address != r.TailnetHost {
					t.Fatalf("target %+v", got.Target)
				}
			} else {
				want := src.Target
				want.Hetzner.Credential, want.Hetzner.HcloudContext, want.AWS.Profile, want.DigitalOcean.Context = "", "", "", ""
				if via == "hetzner" {
					want.Hetzner.Credential = "hetzner"
				}
				want.SSH.IdentityFile, want.SSH.KnownHosts = "", ""
				if !reflect.DeepEqual(got.Target, want) {
					t.Fatalf("got %+v want %+v", got.Target, want)
				}
			}
			if !got.KeepOnBox || len(got.Agents) != 0 || !slices.Equal(got.Users.Admin.SSHAuthorizedKeys, []string{laptopA}) || !slices.Equal(got.Users.Agent.SSHAuthorizedKeys, []string{laptopB, laptopA}) || got.Backup.PasswordFile != config.OnBox || got.Backup.CredentialsFile != config.OnBox || len(got.Notify.Channels) != 4 {
				t.Fatalf("config: %+v", got)
			}
			for _, ch := range got.Notify.Channels {
				for _, f := range ch.SecretFiles() {
					if *f.Path != config.OnBox {
						t.Errorf("path: %s", f.Key)
					}
				}
			}
			if _, secrets, err := provider.ShipConfig(got); err != nil || len(secrets) != 0 {
				t.Fatalf("secrets: %v %v", secrets, err)
			}
			for _, name := range []string{r.TailnetHost, knownHostsName(addr{st.Address, got.Target.SSH.Port})} {
				pins, err := provider.FromConfig(got).Pins(name)
				if err != nil || len(pins) != 1 || pins[0].Fingerprint() != keyInfo(laptopA).Fingerprint {
					t.Fatalf("pins: %v %v", pins, err)
				}
			}
			if code, _, _ := run("import", file, "--yes"); code == 0 {
				t.Fatal("import overwrote box")
			}
		})
	}
}

func TestBoxFileRefusals(t *testing.T) {
	for _, via := range []string{"local", "vm"} {
		c := exportFixture(t, via, false)
		forgetRecord(c)
		c.Access.Tailscale.AuthKeyFile = ""
		c.Access.Tailscale.Enabled = new(false)
		b, _ := c.Marshal()
		writeBoxFileTest(t, boxConfigPath("acme"), string(b))
		if code, _, msg := run("export", "acme"); code == 0 || !strings.Contains(msg, "keelbox login acme tailscale") {
			t.Fatalf("%s: %s", via, msg)
		}
	}
	exportFixture(t, "ssh", false)
	code, raw, msg := run("export", "acme", "-")
	if code != 0 {
		t.Fatal(msg)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	other := keyBlob(laptopA)[:len(keyBlob(laptopA))-1] + "b me's laptop"
	writeBoxFileTest(t, home+"/.ssh/id_ed25519.pub", other)
	file := "acme.keelbox"
	writeBoxFileTest(t, file, raw)
	kh := provider.DefaultKnownHosts()
	writeBoxFileTest(t, kh, "100.64.0.9 "+keyBlob(laptopB)+"\n")
	old, _ := os.ReadFile(kh)
	code, _, msg = run("import", file, "--yes")
	now, _ := os.ReadFile(kh)
	if code == 0 || !strings.Contains(msg, "ssh-keygen -R '100.64.0.9' -f ~/.config/keelbox/known_hosts") || !strings.Contains(msg, keyInfo(laptopA).Fingerprint) || !strings.Contains(msg, keyInfo(laptopB).Fingerprint) || isRegistered("acme") || exists(upStatePath("acme")) || !bytes.Equal(old, now) {
		t.Fatalf("conflict: %d %s", code, msg)
	}
	writeBoxFileTest(t, kh, "")
	var out bytes.Buffer
	if code := cmdImport(t.Context(), options{}, []string{"-"}, strings.NewReader(raw), prompt.New(strings.NewReader("n\n"), &out, true), &out, &out); code != exitDeclined || isRegistered("acme") {
		t.Fatal(out.String())
	}
	out.Reset()
	if code := cmdImport(t.Context(), options{}, []string{"-"}, strings.NewReader(raw), prompt.New(strings.NewReader("y\n"), &out, true), &out, &out); code != 0 || !strings.Contains(out.String(), "keelbox keys add acme "+quoteSh(other)) {
		t.Fatal(out.String())
	}
}

func TestImportRechecksAfterConfirmation(t *testing.T) {
	exportFixture(t, "ssh", false)
	code, raw, msg := run("export", "acme", "-")
	if code != 0 {
		t.Fatal(msg)
	}
	for _, tc := range []string{"config", "pin"} {
		t.Run(tc, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			path, contents, want := boxConfigPath("acme"), "existing", "already has a config"
			if tc == "pin" {
				path, contents = provider.DefaultKnownHosts(), "[192.0.2.10]:2222 "+keyBlob(laptopB)+"\n"
				want = "ssh-keygen -R '[192.0.2.10]:2222' -f ~/.config/keelbox/known_hosts"
			}
			p := prompt.New(readerFunc(func(b []byte) (int, error) {
				writeBoxFileTest(t, path, contents)
				return copy(b, "y\n"), nil
			}), io.Discard, true)
			var out bytes.Buffer
			code := cmdImport(t.Context(), options{}, []string{"-"}, strings.NewReader(raw), p, io.Discard, &out)
			got, _ := os.ReadFile(path)
			if code != 1 || !strings.Contains(out.String(), want) || string(got) != contents {
				t.Fatalf("did not preserve %s: %d %s", tc, code, out.String())
			}
			if tc == "config" && exists(upStatePath("acme")) || tc == "pin" && isRegistered("acme") {
				t.Fatal("published despite conflict")
			}
		})
	}
}

func TestBoxFileHostile(t *testing.T) {
	exportFixture(t, "ssh", false)
	code, raw, msg := run("export", "acme", "-")
	if code != 0 {
		t.Fatal(msg)
	}
	t.Setenv("HOME", t.TempDir())
	for _, pair := range [][2]string{
		{"password_file: on-box", "paths: [/etc]"}, {"password_file: on-box", "exclude: [/tmp]"},
		{"primer: {}", "primer: {notes: 'a command'}"}, {"remote_control: {}", "remote_control: {directory: /tmp}"},
		{"version: 1", "version: 2"}, {"box: acme", "box: wrong"}, {"box: acme", "box: ../../acme"},
		{"address: 192.0.2.10", "address: -oProxyCommand=run"}, {"user: admin", "user: -Jjump"},
		{"host: 192.0.2.10", "host: user@host"}, {"tailnet_host: 100.64.0.9", "tailnet_host: host:22 -Jjump"},
		{"tailnet_name: acme.example.ts.net", `tailnet_name: "a\u001b[2J"`},
		{"password_file: on-box", "password_file: /secret"}, {"topic_file: on-box", "topic_file: ../../../secret"},
		{"password_file: on-box", "password_file: " + backup.PasswordPath},
		{"topic_file: on-box", "topic_file: " + notify.SecretPath("ping", "topic_file")},
		{"channel: stable", "keep_on_box: false"}, {"channel: stable", "keep_on_box: true"},
		{"provider: ssh", "provider: local"}, {"port: 2222", "port: 99999"},
		{"user: admin", "identity_file: ~/.ssh/id_rsa"}, {"user: admin", "proxyjump: ssh-host"},
		{"name: agent", "ssh_authorized_key_files: [/etc/key]"}, {"name: agent", "name: ../agent"}, {"user: admin", "known_hosts: /tmp/file"},
		{"user: admin", "proxy_jump: host"}, {"user: admin", "proxy_command: run"},
		{"user: admin", "user: &login admin"}, {"user: admin", "user: !!str admin"},
		{"user: admin", "!!str user: admin"}, {"user: admin", "&key user: admin"},
		{"box: acme", "box: &name acme"},
		{"version: 1", "version: 1\nsign_ins_left: [invented]"}, {"version: 1", "version: 1\nsign_ins_left: [gh, gh]"},
		{"user: admin", "command: run"}, {"user: admin", "user: !!binary YQo="},
		{"provider: ssh", "aws: {region: eu-west-1}"}, {"provider: ssh", "aws: {profile: work}"}, {"provider: ssh", "digitalocean: {context: dev}"},
		{"provider: ssh", "hetzner: {token_file: /secret}"}, {"provider: ssh", "hetzner: {credential: x}"},
		{"provider: ssh", "hetzner: {hcloud_context: x}"}, {"version: 1", "other: 1"},
		{"channel: stable", "channel: bogus"}, {"version: 1", "version: 1\nversion: 1"},
		{"version: 1", "version: 1\n<<: {version: 2}"}, {"version: 1", "version: 1\n---\nversion: 1"},
		{keyBlob(laptopA), "ssh-ed25519 AAAA"},
	} {
		bad := strings.Replace(raw, pair[0], pair[1], 1)
		if bad == raw {
			t.Fatalf("missing fixture %q", pair[0])
		}
		if _, err := readBoxFile(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", pair[1])
		}
	}
	wrongPin := strings.Replace(raw, "host: 192.0.2.10", "host: 192.0.2.10\n            host_key: "+keyInfo(laptopB).Fingerprint, 1)
	if _, err := readBoxFile(strings.NewReader(wrongPin)); err == nil || !strings.Contains(err.Error(), "target.ssh.host_key differs") {
		t.Errorf("expected a host key mismatch: %v", err)
	}
	aliased := strings.Replace(raw, "box: acme", "box: &box acme", 1)
	aliased = strings.Replace(aliased, "box: acme", "box: *box", 1)
	if _, err := readBoxFile(strings.NewReader(aliased)); err == nil {
		t.Error("accepted aliased box name")
	}
	if _, err := readBoxFile(io.MultiReader(strings.NewReader(raw), strings.NewReader(strings.Repeat(" ", maxBoxFile)))); err == nil {
		t.Fatal("accepted oversized file")
	}
}

func TestLocalInstalledPathsAreSources(t *testing.T) {
	c, x := shippedBox(t)
	c.KeepOnBox = false
	for _, f := range provider.BoxSecrets(c) {
		*f.Path = f.Installed
	}
	e := &engine.Env{Cfg: c, X: x}
	delete(x.Files, modules.ConfigPath)
	if err := prepareBoxSettings("apply", e); err != nil {
		t.Errorf("first local apply: %v", err)
	}
	for name, change := range map[string]func(*config.Config){
		"adding backups": func(old *config.Config) { old.Backup = config.Backup{} },
		"repository":     func(old *config.Config) { old.Backup.Repository = "s3:https://other.example.org/bucket" },
		"channel":        func(old *config.Config) { old.Notify.Channels[0].Server = "https://other.example.org" },
	} {
		t.Run(name, func(t *testing.T) {
			old, err := c.Resolve()
			if err != nil {
				t.Fatal(err)
			}
			change(old)
			saveAppliedConfig(t, x, old)
			if err := applyBoxSettings(e); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOnBoxInstalledSecret(t *testing.T) {
	for name, change := range map[string]func(*system.FakeFile){
		"owner":   func(f *system.FakeFile) { f.Owner = "agent" },
		"mode":    func(f *system.FakeFile) { f.Mode = 0644 },
		"symlink": func(f *system.FakeFile) { f.Target = "/another" },
		"empty":   func(f *system.FakeFile) { f.Data = nil },
	} {
		t.Run(name, func(t *testing.T) {
			c, x := shippedBox(t)
			change(x.Files[backup.PasswordPath])
			if err := prepareBoxSettings("apply", &engine.Env{Cfg: c, X: x}); err == nil || !strings.Contains(err.Error(), "backup.password_file") {
				t.Fatalf("expected refusal of installed password: %v", err)
			}
		})
	}
}

func TestOnBoxApplyGate(t *testing.T) {
	c, x := shippedBox(t)
	for _, f := range provider.BoxSecrets(c) {
		delete(x.Files, f.Installed)
	}
	e := &engine.Env{Cfg: c, X: x}
	var msg bytes.Buffer
	missing := func(field string) {
		t.Helper()
		msg.Reset()
		if err := prepareBoxSettings("apply", e); err == nil || !strings.Contains(err.Error(), field) {
			t.Fatalf("preflight missed %s: %v", field, err)
		}
		if code := applyKeepingKeys(e, false, &msg, func() int { t.Fatal("applied"); return 0 }); code != 1 || !strings.Contains(msg.String(), field) || !strings.Contains(msg.String(), "keelbox apply acme") {
			t.Fatal(msg.String())
		}
		if _, ok := x.Files[KeysRecord]; ok {
			t.Fatal("wrote keys")
		}
	}
	missing("backup.credentials_file")
	x.AddFile(backup.CredentialsPath, "credentials", 0600)
	missing("backup.password_file")
	x.AddFile(backup.PasswordPath, "password", 0600)
	for _, ch := range e.Cfg.Notify.Channels {
		for _, f := range ch.SecretFiles() {
			missing(f.Key)
			x.AddFile(notify.SecretPath(ch.Name, f.Key), "installed", 0600)
		}
	}
	if err := prepareBoxSettings("apply", e); err != nil {
		t.Fatal(err)
	}
	if code := applyKeepingKeys(e, false, &msg, func() int { return 0 }); code != 0 {
		t.Fatal(msg.String())
	}
}

func TestImportedProviderNeedsSignIn(t *testing.T) {
	for via, cmd := range map[string]string{"aws": "aws login", "digitalocean": "doctl auth login", "gcp": "gcloud auth login", "hetzner": "hcloud context create acme"} {
		t.Run(via, func(t *testing.T) {
			exportFixture(t, via, false)
			if code, _, msg := run("export", "acme"); code != 0 {
				t.Fatal(msg)
			}
			t.Setenv("HOME", t.TempDir())
			if code, _, msg := run("import", "acme.keelbox", "--yes"); code != 0 {
				t.Fatal(msg)
			}
			fakeHetzner(t)
			fakeAWS(t).SignedIn = false
			fakeDO(t).SignedIn = false
			fakeGCP(t).SignedIn = false
			for _, action := range []string{"park", "resume", "resize", "destroy"} {
				if code, _, msg := run(action, "acme"); code != 1 || !strings.Contains(msg, cmd) {
					t.Errorf("%s: %d %s", action, code, msg)
				}
			}
			c, err := loadConfig(boxConfigPath("acme"))
			if err != nil {
				t.Fatal(err)
			}
			forgetRecord(c)
			sh, err := boxShell(t.Context(), c, options{}, c.Users.Agent.Name, io.Discard, io.Discard)
			if err != nil || sh.ssh.Host != "192.0.2.10" || !sh.ssh.IsKnown() {
				t.Fatalf("SSH without provider: %v %v", sh, err)
			}
		})
	}
}

// The other provider blocks and the mutually exclusive hcloud_context
// are exercised by TestBoxFileRoundTrip.
func TestBoxFileAllFields(t *testing.T) {
	c := exportFixture(t, "hetzner", true)
	home := os.Getenv("HOME")
	c.Target.Hetzner.HcloudContext = ""
	c.Target.Hetzner.TokenFile = home + "/token"
	c.Target.SSH.Host = "acme.example.org"
	c.Target.SSH.HostKey = keyInfo(laptopA).Fingerprint
	c.Target.SSH.TailnetHost = "100.64.0.9:22"
	c.Host.Packages = []string{"jq"}
	c.Host.UnattendedUpgrades = new(true)
	c.Host.Firewall = config.Firewall{Enabled: new(true), PublicSSH: config.PublicSSHAuto,
		Outbound: config.InternetOnly, OutboundAllow: []config.OutboundAllow{{To: "10.1.2.3", Port: new(config.Port(443)), Why: "Git"}},
		Allow:             []config.Allow{{Name: "web", Port: config.Port(8000), Proto: "tcp", From: "lan"}, {Service: "unifi"}},
		LinkLocalAccounts: []string{"monitor"}}
	c.Host.Power.Sleep = config.SleepNever
	c.Host.Disk = config.Disk{WarnPercent: new(80), FailPercent: new(90)}
	c.Users.Admin.Sudo = new(true)
	c.Users.Admin.SSHAuthorizedKeys = []string{laptopB}
	c.Users.Agent.Sudo = new(false)
	c.Users.Agent.Permissions = "auto"
	c.Users.Agent.Limits = &config.AgentLimits{CPU: "75%", Memory: "80%", CPUWeight: 50, IOWeight: 50}
	c.Users.Agent.Git = &config.GitIdentity{Name: "Dev", Email: "dev@example.org"}
	c.Users.LockCloudUser = new(true)
	c.Runtime = config.Runtime{Docker: new(true), Node: new(true), GH: new(true)}
	c.Agents = []string{config.AgentClaudeCode, config.AgentCodex}
	c.Sessions = config.Sessions{Tmux: new(true), Recovery: new(true), StartOnBoot: new(true), Watchdog: new(true), Welcome: new(true),
		RemoteControl: config.RemoteControl{Enabled: new(true), Directory: "projects", Spawn: "worktree"}}
	c.Access.Tailscale.Enabled = new(true)
	c.Access.Tailscale.Hostname = "acme"
	c.Primer = config.Primer{Enabled: new(true), Notes: "DO-NOT-COPY notes\nsecond line"}
	c.Previews.Enabled = new(true)
	c.Backup.Keep = config.Keep{Daily: new(3), Weekly: new(2), Monthly: new(1)}
	c.Backup.Paths = []string{"/srv/data"}
	c.Backup.Exclude = []string{"*.tmp"}
	c.Notify.Mute = []string{"agent-done"}
	c.Notify.QuietHours, c.Notify.QuietHoursUrgent, c.Notify.AgentText = "20:00-06:00", new(true), new(false)
	c.Notify.Channels[0].Level, c.Notify.Channels[0].Server = "warn", "https://notify.example.org"
	c.Doctor = config.Doctor{Schedule: "daily", NotifyWarnings: new(true)}
	c.Reports.Enabled = new(true)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"token", "join", "bucket", "restic", "topic", "bearer", "application", "user", "bot", "url", "header"} {
		writeBoxFileTest(t, home+"/"+name, "DO-NOT-COPY-"+name)
	}
	writeBoxFileTest(t, c.Target.SSH.IdentityFile, "-----BEGIN OPENSSH PRIVATE KEY-----")
	st, _ := loadUpState(c)
	b, err := exportBox(t.Context(), c, st)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := b.marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{home, "/srv/data", "*.tmp", "directory:", "keep_on_box", "private-", "PRIVATE KEY", "DO-NOT-COPY", "credential:", "identity_file", "known_hosts", "auth_key_file", "ssh_authorized_key_files", "hcloud_context", "profile:", "context:"} {
		if bytes.Contains(raw, []byte(bad)) {
			t.Errorf("export contains %q", bad)
		}
	}
	got, err := readBoxFile(bytes.NewReader(raw))
	if err != nil || !got.Config.KeepOnBox {
		t.Fatalf("box-only settings: %v", err)
	}
	shipped, _, err := provider.ShipConfig(&got.Config)
	if err != nil {
		t.Fatal(err)
	}
	x := system.NewFake()
	if err := resolveBoxSettings(x, shipped, "apply"); err == nil {
		t.Fatal("no installed config")
	}
	installed, _ := c.Resolve()
	installed.Target = config.Target{Provider: config.ProviderLocal}
	data, _ := installed.Marshal()
	x.AddFile(modules.ConfigPath, string(data), 0600)
	if err := resolveBoxSettings(x, shipped, "apply"); err != nil || shipped.KeepOnBox ||
		!slices.Equal(shipped.Backup.Paths, c.Backup.Paths) || !slices.Equal(shipped.Backup.Exclude, c.Backup.Exclude) ||
		shipped.Primer.Notes != c.Primer.Notes || shipped.Sessions.RemoteControl.Directory != c.Sessions.RemoteControl.Directory {
		t.Fatalf("installed paths and notes not retained: %v", err)
	}
	for _, f := range provider.BoxSecrets(shipped) {
		if *f.Path != f.Installed {
			t.Errorf("unresolved %s in rollback config", f.Field)
		}
	}
	if bytes.Count(raw, []byte("_file: on-box")) != 9 {
		t.Error("expected only the two backup files and seven channel files")
	}
}

func TestBoxFileInterruptedAndExistingSymlink(t *testing.T) {
	exportFixture(t, "ssh", false)
	if err := os.Symlink("missing", "taken"); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := run("export", "acme", "taken"); code == 0 || exists("missing") {
		t.Fatal("followed export symlink")
	}
	if code, _, msg := run("export", "acme"); code != 0 {
		t.Fatal(msg)
	}
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(boxesDir(), 0700); err != nil {
		t.Fatal(err)
	}
	dest := boxConfigPath("acme")
	if err := os.Symlink("missing", dest); err != nil {
		t.Fatal(err)
	}
	receive := func() int {
		code, _, _ := run("import", "acme.keelbox", "--yes")
		return code
	}
	if receive() == 0 || exists(upStatePath("acme")) {
		t.Fatal("import touched state for existing symlink")
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	path := recordPath(&config.Config{Box: "acme"})
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if receive() == 0 || !exists(upStatePath("acme")) || isRegistered("acme") || exists(provider.DefaultKnownHosts()) {
		t.Fatal("incomplete import registered a box or installed pins")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if receive() != 0 || !isRegistered("acme") {
		t.Fatal("could not retry import")
	}
}

func shippedBox(t *testing.T) (*config.Config, *system.Fake) {
	t.Helper()
	src := exportFixture(t, "ssh", false)
	code, raw, msg := run("export", src.Box, "-")
	if code != 0 {
		t.Fatal(msg)
	}
	b, err := readBoxFile(strings.NewReader(raw))
	if err != nil || !b.Config.KeepOnBox {
		t.Fatalf("expected import to keep omitted settings: %v", err)
	}
	c, files, err := provider.ShipConfig(&b.Config)
	if err != nil || len(files) != 0 {
		t.Fatalf("ship: %v %v", files, err)
	}
	installed, err := src.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	installed.Target = config.Target{Provider: config.ProviderLocal}
	x := system.NewFake()
	saveAppliedConfig(t, x, installed)
	x.AddFile(backup.CredentialsPath, "installed", 0600)
	x.AddFile(backup.PasswordPath, "installed", 0600)
	for _, ch := range c.Notify.Channels {
		for _, f := range ch.SecretFiles() {
			x.AddFile(notify.SecretPath(ch.Name, f.Key), "installed", 0600)
		}
	}
	return c, x
}

func saveAppliedConfig(t *testing.T, x *system.Fake, c *config.Config) {
	t.Helper()
	data, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := config.Parse(data, modules.ConfigPath); err != nil {
		t.Fatal(err)
	}
	x.AddFile(modules.ConfigPath, string(data), 0600)
}

func TestOnBoxRequiresMatchingConfig(t *testing.T) {
	// Even if the check regresses, notify test must never send a message.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []string{"missing", "unknown field", "other box", "missing channel", "missing token", "changed type", "changed chat", "changed server", "changed repository", "password only"} {
		t.Run(tc, func(t *testing.T) {
			c, x := shippedBox(t)
			// The secret checks also apply to a hand-written on-box reference.
			c.KeepOnBox = false
			switch tc {
			case "missing":
				delete(x.Files, modules.ConfigPath)
			case "unknown field":
				f := x.Files[modules.ConfigPath]
				f.Data = append(f.Data, "unknown_field: true\n"...)
			case "other box":
				c.Box = "acme2"
			case "missing channel":
				old := *c
				old.Notify.Channels = old.Notify.Channels[1:]
				saveAppliedConfig(t, x, &old)
			case "missing token":
				old := *c
				old.Notify.Channels = slices.Clone(c.Notify.Channels)
				old.Notify.Channels[0].TokenFile = ""
				saveAppliedConfig(t, x, &old)
			case "changed type":
				// Both types use token_file. Only that field reuses a secret.
				c.Notify.Channels[0] = config.Channel{Name: "ping", Type: config.ChannelPushover,
					TokenFile: config.OnBox, UserFile: provider.RemoteNotifySecret("ping", "user_file")}
			case "changed chat":
				c.Notify.Channels[2].ChatID = "67890"
			case "changed server":
				c.Notify.Channels[0].Server = "https://other.example.org"
			case "password only":
				c.Backup.CredentialsFile = provider.RemoteBackupCredentials
				fallthrough
			case "changed repository":
				c.Backup.Repository = "s3:https://other.example.org/bucket"
			}
			if err := prepareBoxSettings("apply", &engine.Env{Cfg: c, X: x}); err == nil {
				t.Fatal("apply accepted reuse of installed secrets")
			}
			for _, cmd := range []string{"notify", "backup", "restore"} {
				var msg bytes.Buffer
				e := &engine.Env{Cfg: c, X: x}
				if code := runLocalCommand(ctx, cmd, e, options{}, io.Discard, &msg); code != 1 ||
					!strings.Contains(msg.String(), "applied") || len(x.Calls) != 0 {
					t.Errorf("%s did not refuse before using secrets: %d %s", cmd, code, msg.String())
				}
				if strings.HasPrefix(tc, "changed") {
					for _, advice := range []string{"another computer", "keelbox export acme", "keelbox forget acme", "keelbox import fresh.keelbox"} {
						if !strings.Contains(msg.String(), advice) {
							t.Errorf("%s: %s", cmd, msg.String())
						}
					}
				}
			}
			for _, cmd := range []string{"status", "doctor", "plan", "reboot"} {
				if err := prepareBoxSettings(cmd, &engine.Env{Cfg: c, X: x}); err != nil {
					t.Errorf("%s: %v", cmd, err)
				}
			}
		})
	}
}

func TestImportShowsAccessBeforeConfirmation(t *testing.T) {
	for _, sudo := range []bool{false, true} {
		c := exportFixture(t, "ssh", false)
		c.Users.Admin.Name = "owner"
		c.Users.Admin.SSHAuthorizedKeys = []string{laptopB}
		c.Users.LockCloudUser = new(false)
		c.Host.Packages = []string{"jq"}
		c.Host.UnattendedUpgrades = new(false)
		c.Agents = []string{config.AgentClaudeCode}
		c.Sessions.RemoteControl.Enabled = new(true)
		c.Backup.Keep.Daily = new(1)
		fw := &c.Host.Firewall
		fw.LinkLocalAccounts = []string{"monitor", "relay"}
		want := []string{"owner " + keyLabel(laptopA), "owner " + keyLabel(laptopB), "agent " + keyLabel(laptopB), "agent " + keyLabel(laptopA),
			"lock_cloud_user: false", "link_local_accounts:", "jq", "unattended_upgrades: false", "remote_control:", "daily: 1"}
		warnings := []string{"allows SSH from the internet", "passwordless sudo"}
		if sudo {
			c.Users.Agent.Sudo = new(true)
			c.Access.Tailscale.Enabled = new(false)
			c.Access.Tailscale.AuthKeyFile = ""
			fw.Enabled = new(false)
			want = append(want, "sudo: true")
			warnings = append(warnings, "Tailscale is off", "host firewall unmanaged")
		} else {
			c.Users.Agent.Permissions = "full"
			fw.PublicSSH = config.PublicSSHOpen
			fw.Allow = []config.Allow{{Name: "web", Port: config.Ports(8000, 8010), Proto: "udp", From: "192.168.1.0/24"}, {Service: "unifi"}}
			want = append(want, "public_ssh: open", "permissions: full", "8000-8010", "service: unifi")
		}
		st, _ := loadUpState(c)
		b, err := exportBox(t.Context(), c, st)
		if err != nil {
			t.Fatal(err)
		}
		data, err := b.marshal()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", t.TempDir())
		var out bytes.Buffer
		if code := cmdImport(t.Context(), options{}, []string{"-"}, bytes.NewReader(data), prompt.New(strings.NewReader("y\n"), &out, true), &out, &out); code != 0 {
			t.Fatal(out.String())
		}
		before, _, asked := strings.Cut(out.String(), "Trust these keys")
		saved, err := os.ReadFile(boxConfigPath(c.Box))
		lead, _, shown := strings.Cut(before, string(saved))
		if err != nil || !asked || !shown {
			t.Fatalf("preview differs from saved config: %v", err)
		}
		for _, w := range warnings {
			if !strings.Contains(lead, w) {
				t.Errorf("missing %q before config:\n%s", w, lead)
			}
		}
		for _, w := range want {
			if !strings.Contains(before, w) {
				t.Errorf("missing %q before prompt:\n%s", w, out.String())
			}
		}
		if !strings.HasSuffix(strings.TrimSpace(out.String()), "Review "+tildePath(boxConfigPath("acme"))+", then keelbox plan acme") {
			t.Error(out.String())
		}
	}
}

func TestImportedBackupUsesAppliedSettings(t *testing.T) {
	c, x := shippedBox(t)
	// These settings were added on the first computer after the export.
	old, err := config.Parse(x.Files[modules.ConfigPath].Data, modules.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	old.Backup.Paths = []string{"/srv/data"}
	old.Backup.Exclude = []string{"*.tmp"}
	old.Backup.Keep.Daily = new(14)
	old.Primer.Notes = "on the box"
	saveAppliedConfig(t, x, old)
	c.Backup.Keep.Daily = new(1)
	x.Files["/srv/data"] = &system.FakeFile{Dir: true, Owner: "root", Mode: 0700}
	prevLock := backupLockPath
	backupLockPath = filepath.Join(t.TempDir(), "backup.lock")
	t.Cleanup(func() { backupLockPath = prevLock })
	x.OK(backup.ResticBin, "")
	x.OnFunc(backup.ResticBin+" backup ", func(system.Cmd) (system.Result, error) {
		if lock, err := runlock.Own(backupLockPath, 0); err == nil {
			lock.Unlock()
			t.Error("another backup could run during this one")
		}
		return system.Result{Stdout: `{"message_type":"summary","snapshot_id":"123456789abcdef0"}`}, nil
	})
	var out bytes.Buffer
	resolved, err := c.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	e := &engine.Env{Cfg: resolved, X: x}
	if code := runLocalCommand(t.Context(), "backup", e, options{}, &out, &out); code != 0 ||
		!strings.Contains(out.String(), "backed up /srv/data") || !strings.Contains(out.String(), "kept 14 daily") ||
		!slices.Equal(resolved.Backup.Exclude, old.Backup.Exclude) || resolved.Primer.Notes != old.Primer.Notes {
		t.Fatalf("backup ignored applied settings: %d %s", code, out.String())
	}
	if c.Notify.Channels[0].TokenFile != config.OnBox {
		t.Fatal("resolving secrets changed the source config")
	}
	if err := applyBoxSettings(&engine.Env{Cfg: c, X: x}); err != nil || *c.Backup.Keep.Daily != 1 {
		t.Fatalf("apply ignored the new retention policy: %v", err)
	}
}

func TestOnBoxApplyReadsAgainUnderLock(t *testing.T) {
	c, x := shippedBox(t)
	old := *c
	old.KeepOnBox = false
	old.Notify.Channels = slices.Clone(c.Notify.Channels)
	old.Primer.Notes = "before"
	old.Agents = []string{config.AgentClaudeCode}
	old.Sessions.RemoteControl = config.RemoteControl{Enabled: new(true), Directory: "work"}
	saveAppliedConfig(t, x, &old)
	e := &engine.Env{Cfg: c, X: x}
	if err := prepareBoxSettings("apply", e); err != nil {
		t.Fatal(err)
	}
	if !c.KeepOnBox || c.Primer.Notes != "" || c.Notify.Channels[0].TokenFile != config.OnBox {
		t.Fatal("preflight changed the config before locking")
	}
	// Another computer changed a destination between preflight and the lock.
	old.Backup.Repository = "s3:https://test.invalid/changed"
	saveAppliedConfig(t, x, &old)
	var out bytes.Buffer
	if code := applyKeepingKeys(e, false, &out, func() int { t.Fatal("applied"); return 0 }); code != 1 || !strings.Contains(out.String(), "backup.repository") || x.Files[KeysRecord] != nil {
		t.Fatal(out.String())
	}
	old.Backup.Repository = c.Backup.Repository
	old.Primer.Notes = "after"
	saveAppliedConfig(t, x, &old)
	if code := applyKeepingKeys(e, false, &out, func() int {
		if c.KeepOnBox || c.Primer.Notes != "after" || c.Sessions.RemoteControl.Directory != "" ||
			c.Notify.Channels[0].TokenFile != notify.SecretPath("ping", "token_file") {
			t.Errorf("stale settings or restored disabled Remote Control directory: %+v", c.Sessions.RemoteControl)
		}
		return 0
	}); code != 0 {
		t.Fatal(out.String())
	}
}

func TestExportCloudWithoutAddress(t *testing.T) {
	c := exportFixture(t, "aws", false)
	forgetUpState(c.Box)
	forgetRecord(c)
	if code, out, msg := run("export", c.Box, "-"); code == 0 || out != "" || !strings.Contains(msg, "target.ssh.host") || strings.Contains(msg, "doctor") {
		t.Fatalf("no address: %d %s", code, msg)
	}
}

func TestExportSetupState(t *testing.T) {
	c := exportFixture(t, "ssh", false)
	for _, stage := range stageOrder {
		if stage == stageReady {
			continue
		}
		if err := saveUpState(c.Box, upState{Via: viaSSH, Stage: stage}); err != nil {
			t.Fatal(err)
		}
		if code, raw, msg := run("export", c.Box, "-"); code == 0 || raw != "" || !strings.HasSuffix(strings.TrimSpace(msg), "keelbox up acme") {
			t.Errorf("%s: %d %s", stage, code, msg)
		}
	}
	writeBoxFileTest(t, upStatePath(c.Box), "{")
	if code, _, _ := run("export", c.Box, "-"); code == 0 {
		t.Error("exported with unreadable progress")
	}
	forgetUpState(c.Box)
	if code, _, msg := run("export", c.Box, "-"); code != 0 {
		t.Fatal(msg)
	}
	left := []string{"gh", "tailscale"}
	if err := saveUpState(c.Box, upState{Via: viaSSH, Stage: stageReady, Left: left}); err != nil {
		t.Fatal(err)
	}
	if code, _, msg := run("export", c.Box); code != 0 {
		t.Fatal(msg)
	}
	t.Setenv("HOME", t.TempDir())
	if code, _, msg := run("import", "acme.keelbox", "--yes"); code != 0 {
		t.Fatal(msg)
	}
	if st, ok := loadUpState(c); !ok || !slices.Equal(st.Left, left) {
		t.Errorf("lost skipped sign-ins: %+v", st)
	}
}

func TestExportDirectWriteAndDiagnostics(t *testing.T) {
	c := exportFixture(t, "ssh", false)
	// A full-length name fits, but adding a temporary file suffix does not.
	name := strings.Repeat("a", 255)
	if code, _, msg := run("export", c.Box, name); code != 0 || !exists(name) {
		t.Fatal(msg)
	}
	if code, raw, msg := run("export", c.Box, "-"); code != 0 || !strings.HasPrefix(raw, "version:") ||
		strings.Contains(msg, "not secret") || !strings.Contains(msg, "directly") {
		t.Errorf("stdout: %d %s", code, msg)
	}
	writeBoxFileTest(t, c.Target.SSH.KnownHosts, "[192.0.2.10]:2222 "+keyBlob(laptopA)+"\n100.64.0.9 "+keyBlob(laptopB)+"\n")
	if code, _, msg := run("export", c.Box, "-"); code == 0 || strings.Contains(msg, "In the file") ||
		!strings.Contains(msg, keyInfo(laptopA).Fingerprint) || !strings.Contains(msg, keyInfo(laptopB).Fingerprint) {
		t.Errorf("conflicting pins: %d %s", code, msg)
	}
	writeBoxFileTest(t, boxConfigPath(c.Box), "box: acme\nunknown_setting: true\n")
	if code, _, msg := run("export", c.Box); code != 2 || !strings.Contains(msg, "unknown_setting") {
		t.Errorf("config error: %d %s", code, msg)
	}
	writeBoxFileTest(t, "broken", "wrong: value\n")
	if code, _, msg := run("import", "broken"); code != 2 || !strings.Contains(msg, "wrong") || strings.Contains(msg, "check the name") {
		t.Errorf("bad file: %d %s", code, msg)
	}
}

func TestImportedCloudFirstAddress(t *testing.T) {
	c := exportFixture(t, "aws", false)
	forgetUpState(c.Box)
	writeBoxFileTest(t, knownHosts(c), "100.64.0.9 "+keyBlob(laptopA)+"\n")
	wantRun(t, 0, "keelbox import", "export", c.Box)
	t.Setenv("HOME", t.TempDir())
	wantRun(t, 0, "Imported acme", "import", "acme.keelbox", "--yes")
	c = mustLoad(t, c.Box)
	awsBox(fakeAWS(t))
	_, _, ip, err := cloudTarget(t.Context(), c, options{}, false, io.Discard)
	if saved, ok := importedAddress(c); err != nil || ip.host != "203.0.113.7" || !ok || saved != ip {
		t.Fatalf("lookup: %v, saved %v: %v", ip, saved, err)
	}
	pins, err := provider.FromConfig(c).Pins("[203.0.113.7]:2222")
	if err != nil || !slices.Equal(pins, provider.ParseHostKeys(laptopA)) {
		t.Errorf("missing tailnet pins: %v %v", pins, err)
	}
}

func TestImportedCloudAddress(t *testing.T) {
	c := exportFixture(t, "aws", false)
	forgetRecord(c)
	if code, _, msg := run("export", c.Box); code != 0 {
		t.Fatal(msg)
	}
	t.Setenv("HOME", t.TempDir())
	c.Target.SSH.KnownHosts = ""
	if err := saveRecord(c, boxRecord{TailnetHost: "100.64.0.1"}); err != nil {
		t.Fatal(err)
	}
	if err := saveParkMark(c.Box, parkMark{Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := saveDestroyedMark(c.Box, destroyedMark{At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	writeBoxFileTest(t, sshConfigPath(), "unchanged")
	if code, _, _ := run("import", "acme.keelbox"); code == 0 {
		t.Fatal("accepted without confirmation")
	}
	if data, _ := os.ReadFile(sshConfigPath()); string(data) != "unchanged" {
		t.Fatal("failed import refreshed SSH config")
	}
	if code, _, msg := run("import", "acme.keelbox", "--yes"); code != 0 {
		t.Fatal(msg)
	}
	c = mustLoad(t, c.Box)
	if exists(recordPath(c)) || exists(parkMarkPath(c.Box)) || exists(destroyedMarkPath(c.Box)) {
		t.Fatal("stale local marks survived import")
	}
	if data, _ := os.ReadFile(sshConfigPath()); !strings.Contains(string(data), "HostName 192.0.2.10\n  Port 2222") {
		t.Fatalf("missing imported address: %s", data)
	}
	aws := fakeAWS(t)
	aws.SignedIn = false
	stub := stubSSH(t)
	stub.noHostKey()
	stub.write("ssh", `#!/bin/sh
echo "$*" >> "$KB_SSH_STUB/log"
exit 1
`, 0700)
	statusAt := func(ip string) {
		t.Helper()
		stub.forgetCalls()
		_, _, msg := run("status", c.Box, "--json")
		if !strings.Contains(stub.calls(), "admin@"+ip) {
			t.Errorf("expected status at %s, got %q %s", ip, stub.calls(), msg)
		}
	}
	statusAt("192.0.2.10")
	for _, cmd := range []string{"apply", "doctor"} {
		stub.forgetCalls()
		if code, _, msg := run(cmd, c.Box); code != 1 || !strings.Contains(msg, "aws login") || stub.calls() != "" {
			t.Errorf("%s used saved address: %d %s %s", cmd, code, msg, stub.calls())
		}
	}
	aws.SignedIn = true
	awsBox(aws)
	statusAt("203.0.113.7")
	for _, mark := range []string{"parked", "destroyed"} {
		aws.SignedIn = false
		if mark == "parked" {
			if err := saveParkMark(c.Box, parkMark{Since: time.Now()}); err != nil {
				t.Fatal(err)
			}
		} else if err := saveDestroyedMark(c.Box, destroyedMark{At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, ok := importedAddress(c); ok {
			t.Errorf("kept %s fallback address", mark)
		}
		if _, ok := sshConfigAddr(c); ok {
			t.Errorf("%s address used for ssh-config", mark)
		}
		if err := saveRecord(c, boxRecord{TailnetHost: "100.64.0.1", TailnetPort: 22}); err != nil {
			t.Fatal(err)
		}
		if _, ok := sshConfigAddr(c); ok {
			t.Errorf("%s tailnet address used for ssh-config", mark)
		}
		forgetRecord(c)
		stub.forgetCalls()
		if code, _, _ := run("status", c.Box, "--json"); code == 0 || stub.calls() != "" {
			t.Errorf("%s: attempted SSH: %s", mark, stub.calls())
		}
		if changed, err := writeSSHConfig(); err != nil || !changed {
			t.Fatalf("removing alias for %s box: %v", mark, err)
		}
		aws.SignedIn = true
		statusAt("203.0.113.7")
		if data, _ := os.ReadFile(sshConfigPath()); !strings.Contains(string(data), "Host acme.keelbox\n") {
			t.Errorf("%s: missing alias after resume at same IP: %s", mark, data)
		}
	}
	aws.Instances[c.Box].IP = "203.0.113.8"
	sh, err := boxShell(t.Context(), c, options{}, c.Users.Agent.Name, io.Discard, io.Discard)
	if err != nil || sh.ssh.Host != "203.0.113.8" || !sh.ssh.IsKnown() {
		t.Errorf("shell after address change: %v %v", sh, err)
	}
	aws.SignedIn = false
	statusAt("203.0.113.8")
	if data, _ := os.ReadFile(sshConfigPath()); !strings.Contains(string(data), "HostName 203.0.113.8") {
		t.Fatalf("ssh-config kept the old address: %s", data)
	}
	// Moving to a name already pinned to a different key must fail.
	conflict := addr{"203.0.113.9", 2222}
	if err := sshTarget(c, conflict, options{}, io.Discard, io.Discard).Pin(provider.ParseHostKeys(laptopB)); err != nil {
		t.Fatal(err)
	}
	aws.SignedIn = true
	aws.Instances[c.Box].IP = conflict.host
	if code, _, msg := run("status", c.Box, "--json"); code != 1 || !strings.Contains(msg, "ssh-keygen -R '[203.0.113.9]:2222' -f ~/.config/keelbox/known_hosts") {
		t.Errorf("conflict: %d %s", code, msg)
	}
	// A pinned, answering tailnet route must still work without copying
	// the conflicting public key over it.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	tail := addr{"127.0.0.1", l.Addr().(*net.TCPAddr).Port}
	if err := saveRecord(c, boxRecord{TailnetHost: tail.host, TailnetPort: tail.port}); err != nil {
		t.Fatal(err)
	}
	if err := sshTarget(c, tail, options{}, io.Discard, io.Discard).Pin(provider.ParseHostKeys(laptopA)); err != nil {
		t.Fatal(err)
	}
	statusAt(tail.host)
	for a, key := range map[addr]string{conflict: laptopB, tail: laptopA} {
		if pins, err := provider.FromConfig(c).Pins(knownHostsName(a)); err != nil || !slices.Equal(pins, provider.ParseHostKeys(key)) {
			t.Errorf("changed pin for %v: %v %v", a, pins, err)
		}
	}
	aws.SignedIn = false
	forgetRecord(c)
	statusAt("203.0.113.8")
	wantRun(t, 0, "", "forget", c.Box, "--yes")
	if pins, err := provider.FromConfig(c).Pins("[203.0.113.8]:2222"); err != nil || len(pins) > 0 {
		t.Errorf("forgotten pin: %v %v", pins, err)
	}
}

func TestImportedProviderAccount(t *testing.T) {
	for via, field := range map[string]string{"aws": "target.aws.profile", "hetzner": "target.hetzner.hcloud_context", "digitalocean": "target.digitalocean.context", "gcp": "target.gcp.project"} {
		t.Run(via, func(t *testing.T) {
			c := exportFixture(t, via, false)
			forgetRecord(c)
			stubSSH(t)
			code, out, msg := run("export", "acme")
			if code != 0 {
				t.Fatal(msg)
			}
			if via != "gcp" && (!strings.Contains(out, field) || strings.Contains(out, "private-")) {
				t.Errorf("omitted profile: %s", out)
			}
			t.Setenv("HOME", t.TempDir())
			if code, _, msg := run("import", "acme.keelbox", "--yes"); code != 0 {
				t.Fatal(msg)
			}
			_, store := fakeHetzner(t)
			if err := store.Set(t.Context(), "hetzner", goodToken); err != nil {
				t.Fatal(err)
			}
			fakeAWS(t)
			fakeDO(t)
			fakeGCP(t).Projects["my-project"] = true
			for _, action := range []string{"doctor", "park", "resume", "resize", "destroy"} {
				if code, _, msg := run(action, "acme"); code != 1 || !strings.Contains(msg, "another account") || !strings.Contains(msg, field) || strings.Contains(msg, "keelbox up") {
					t.Errorf("%s: %d %s", action, code, msg)
				}
			}
		})
	}
}

type recordingFirewall struct {
	cloud
	calls []string
}

func (f *recordingFirewall) firewall(_ context.Context, _ *cloudServer, open *bool) ([]string, string, error) {
	state := "attach"
	if open != nil {
		state = "open"
		if !*open {
			state = "closed"
		}
	}
	f.calls = append(f.calls, state)
	return nil, "", nil
}

func TestImportedCloudApplyKeepsFirewallOnFailure(t *testing.T) {
	c := setUpBox(t)
	stub := stubSSH(t)
	stub.write("ssh", `#!/bin/sh
case "$*" in
  *'cat `+modules.PublicSSHStatusPath+`'*) echo '{"state":"closed"}' ;;
  *) exit 1 ;;
esac
`, 0700)
	for _, keep := range []bool{false, true} {
		c.KeepOnBox = keep
		c.Notify.Channels = nil
		if !keep {
			c.Notify.Channels = []config.Channel{{Name: "ping", Type: "ntfy", TopicFile: config.OnBox}}
		}
		fw := &recordingFirewall{}
		code := cloudApply(t.Context(), fw, c, &cloudServer{}, publicAddr(c, ""), options{}, t.Logf, io.Discard, io.Discard)
		if code == 0 || len(fw.calls) != 0 {
			t.Errorf("failed apply exit %d, firewall %v", code, fw.calls)
		}
	}
}

func TestOnBoxRejectedDetachedNotification(t *testing.T) {
	c, x := shippedBox(t)
	c.Notify.Channels = c.Notify.Channels[:1]
	c.Notify.Channels[0].Server = "https://other.example.org"
	// Even without the topic file, an attempted send would create a queue.
	delete(x.Files, notify.SecretPath("ping", "topic_file"))
	notifyRun(t.Context(), x, c, "test", runs.Record{Code: 1, Result: runs.ResultFailed})
	if x.Files[events.QueueDir] != nil {
		t.Fatal("queued a failure notification using the rejected config")
	}
}

func TestCloudApplyReconcilesRecordedFailure(t *testing.T) {
	c := setUpBox(t)
	stub := stubSSH(t)
	stub.write("ssh", `#!/bin/sh
case "$*" in
 *'cat `+modules.PublicSSHStatusPath+`'*) echo '{"state":"closed","ports":[2222]}' ;;
 *) exit 1 ;;
esac
`, 0700)
	fw := &recordingFirewall{}
	srv := &cloudServer{}
	code := cloudApply(t.Context(), fw, c, srv, publicAddr(c, ""), options{}, t.Logf, io.Discard, io.Discard)
	if code == 0 || !slices.Equal(fw.calls, []string{"closed"}) || !slices.Equal(srv.sshPorts, []int{2222}) {
		t.Errorf("exit %d, calls %v, ports %v", code, fw.calls, srv.sshPorts)
	}
}

func TestCloudApplyUnfinishedServer(t *testing.T) {
	c := setUpBox(t)
	if err := saveUpState(c.Box, upState{Stage: stageServer, Applying: true, Address: c.Target.SSH.Host}); err != nil {
		t.Fatal(err)
	}
	stub := stubSSH(t)
	stub.write("ssh", "#!/bin/sh\nexit 1\n", 0700)
	fw := &recordingFirewall{}
	code := cloudApply(t.Context(), fw, c, &cloudServer{ip: c.Target.SSH.Host}, publicAddr(c, ""), options{}, t.Logf, io.Discard, io.Discard)
	if code == 0 || !slices.Equal(fw.calls, []string{"attach"}) {
		t.Errorf("exit %d, calls %v", code, fw.calls)
	}
}

func TestCloudApplyPreservesWorkingPortOnStaleFailure(t *testing.T) {
	c := setUpBox(t)
	stub := stubSSH(t)
	stub.write("ssh", `#!/bin/sh
case "$*" in
 *'cat `+modules.PublicSSHStatusPath+`'*) echo '{"state":"open","ports":[2222]}' ;;
 *) exit 1 ;;
esac
`, 0700)
	fw := &recordingFirewall{}
	code := cloudApply(t.Context(), fw, c, &cloudServer{}, publicAddr(c, ""), options{}, t.Logf, io.Discard, io.Discard)
	if code == 0 || len(fw.calls) != 0 {
		t.Errorf("exit %d, replaced the current SSH port with an old record: %v", code, fw.calls)
	}
}

func TestCloudRestrictedSSHNeedsTailnetProof(t *testing.T) {
	c := setUpBox(t)
	stub := stubSSH(t)
	stub.write("session", `#!/bin/sh
echo '{"state":"restricted","ports":[22]}'
`, 0700)
	fw := &recordingFirewall{}
	code := reconcileFirewall(t.Context(), fw, c, &cloudServer{}, publicAddr(c, ""), false, t.Logf, io.Discard)
	if code != 0 || !slices.Equal(fw.calls, []string{"open"}) {
		t.Errorf("A local restriction must not close the cloud firewall. Got %d and %v.", code, fw.calls)
	}
}
