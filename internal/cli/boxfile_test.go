package cli

import (
	"bytes"
	"io"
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
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/notify"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/system"
)

// Walk the actual schema, including list elements and embedded fields.
// Adding a field requires a decision even when all fixtures omit it.
func TestBoxFileClassifiesConfig(t *testing.T) {
	local := map[string]string{
		"config.sessions.remote_control": "directory",
		"config.primer":                  "notes",
		"config.backup":                  "paths exclude",
		"config":                         "agent_updates",
		"config.target":                  "vm",
		"config.target.vm":               "cpus memory_gib disk_gib autostart",
		"config.target.ssh":              "identity_file known_hosts",
		"config.target.hetzner":          "credential token_file hcloud_context",
		"config.target.aws":              "profile",
		"config.target.digitalocean":     "context",
		"config.users.admin":             "ssh_authorized_key_files",
		"config.users.agent":             "ssh_authorized_key_files",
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
		c.Target.AWS = config.AWS{Region: "eu-west-1", Profile: "private-profile", Bundle: "medium_3_0", AvailabilityZone: "eu-west-1a", Tags: map[string]string{"test": "yes"}}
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
			if len(got.Agents) != 0 || !slices.Equal(got.Users.Admin.SSHAuthorizedKeys, []string{laptopA}) || !slices.Equal(got.Users.Agent.SSHAuthorizedKeys, []string{laptopB, laptopA}) || got.Backup.PasswordFile != config.OnBox || got.Backup.CredentialsFile != config.OnBox || len(got.Notify.Channels) != 4 {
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
	if code == 0 || !strings.Contains(msg, keyInfo(laptopA).Fingerprint) || !strings.Contains(msg, keyInfo(laptopB).Fingerprint) || isRegistered("acme") || exists(upStatePath("acme")) || !bytes.Equal(old, now) {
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
		{"provider: ssh", "provider: local"}, {"port: 2222", "port: 99999"},
		{"user: admin", "identity_file: ~/.ssh/id_rsa"}, {"user: admin", "proxyjump: ssh-host"},
		{"name: agent", "ssh_authorized_key_files: [/etc/key]"}, {"name: agent", "name: ../agent"}, {"user: admin", "known_hosts: /tmp/file"},
		{"user: admin", "proxy_jump: host"}, {"user: admin", "proxy_command: run"},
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
	if _, err := readBoxFile(io.MultiReader(strings.NewReader(raw), strings.NewReader(strings.Repeat(" ", maxBoxFile)))); err == nil {
		t.Fatal("accepted oversized file")
	}
}

func TestOnBoxApplyGate(t *testing.T) {
	cfg := exportFixture(t, "ssh", false)
	b, err := exportBox(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := b.marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := readBoxFile(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	x := system.NewFake()
	e := &engine.Env{Cfg: &got.Config, X: x}
	var msg bytes.Buffer
	missing := func(field string) {
		t.Helper()
		msg.Reset()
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
	if err := modules.CheckOnBoxSecrets(e); err != nil {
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
	b, err := exportBox(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := b.marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{home, "/srv/data", "*.tmp", "directory:", "private-", "PRIVATE KEY", "DO-NOT-COPY", "credential:", "identity_file", "known_hosts", "auth_key_file", "ssh_authorized_key_files", "hcloud_context", "profile:", "context:"} {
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
	if err := resolveBoxSettings(x, shipped); err == nil {
		t.Fatal("no installed config")
	}
	installed, _ := c.Resolve()
	installed.Target = config.Target{Provider: config.ProviderLocal}
	data, _ := installed.Marshal()
	x.AddFile(modules.ConfigPath, string(data), 0600)
	if err := resolveBoxSettings(x, shipped); err != nil || shipped.KeepOnBox ||
		!slices.Equal(shipped.Backup.Paths, c.Backup.Paths) || !slices.Equal(shipped.Backup.Exclude, c.Backup.Exclude) ||
		shipped.Primer.Notes != c.Primer.Notes || shipped.Sessions.RemoteControl.Directory != c.Sessions.RemoteControl.Directory {
		t.Fatalf("installed paths and notes not retained: %v", err)
	}
	shipped.Notify.Channels[0].Server = "https://other.example.org"
	if err := resolveBoxSettings(x, shipped); err == nil || !strings.Contains(err.Error(), "notify channel ping") {
		t.Fatalf("redirecting an installed topic and token: %v", err)
	}
	shipped.Backup.Repository = "s3:https://other.example.org/bucket"
	if err := resolveBoxSettings(x, shipped); err == nil || !strings.Contains(err.Error(), "backup.credentials_file") {
		t.Fatalf("redirecting installed credentials: %v", err)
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
