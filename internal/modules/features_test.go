package modules

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/previews"
	"github.com/keelbox/keelbox/internal/system"
)

const agentPreviews = "/home/agent/" + previews.AgentFile

func status(t *testing.T, s *sim) previews.Status {
	t.Helper()
	st, err := previews.ParseStatus([]byte(s.content(previews.StatusPath)))
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	return st
}

func writeAgentPreviews(s *sim, content string) {
	s.Files[agentPreviews] = &system.FakeFile{Data: []byte(content), Mode: 0o644, Owner: "agent", Group: "agent"}
}

// TestPreviewsServeOnlyOnTheTailnet: off the tailnet nothing listens and the
// status says why; on it, Caddy gets a config that listens on the tailnet
// addresses only, with the certificate readable by root and Caddy's user.
func TestPreviewsServeOnlyOnTheTailnet(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	writeAgentPreviews(s, `{"version":1,"previews":[{"name":"web","port":3000,"https_port":8401}]}`)
	st, err := previews.Sync(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if st.Certificate {
		t.Error("certificate reported before the box has one")
	}
	if st.Error != previews.NotOnTailnet || s.units[previews.CaddyUnit] || s.has(previews.CaddyConfig) {
		t.Fatalf("off the tailnet: error %q, caddy running %v", st.Error, s.units[previews.CaddyUnit])
	}
	if !strings.Contains(PreviewsSummary(e), "not on the tailnet") {
		t.Errorf("status line: %s", PreviewsSummary(e))
	}

	s.tailscale = "Running"
	s.listening = "LISTEN 0 4096 127.0.0.1:3000 0.0.0.0:*\n"
	if _, err := previews.Sync(ctx, e); err != nil {
		t.Fatal(err)
	}
	st = status(t, s)
	if st.Error != "" || len(st.Previews) != 1 || st.Previews[0].URL != "https://testbox.tail1234.ts.net:8401/" || !st.Previews[0].Listening || !st.Certificate {
		t.Fatalf("on the tailnet: %+v", st)
	}
	cfg := s.content(previews.CaddyConfig)
	for _, want := range []string{`"100.101.102.103:8401"`, `"[fd7a:115c:a1e0::1]:8401"`, `"disabled": true`, `"localhost:3000"`} {
		if !strings.Contains(cfg, want) {
			t.Errorf("caddy config lacks %s:\n%s", want, cfg)
		}
	}
	if !s.units[previews.CaddyUnit] {
		t.Error("caddy not started")
	}
	key := s.Files[previews.KeyPath]
	if key == nil || key.Mode != 0o640 || key.Owner != "root" || key.Group != previews.ServiceUser {
		t.Errorf("key file: %+v", key)
	}
	if s.has(previews.KeyPath+".new") || s.has(previews.CertPath+".new") {
		t.Error("staged certificate left behind")
	}
	if f := s.Files[previews.CaddyConfig]; f.Mode != 0o640 || f.Group != previews.ServiceUser {
		t.Errorf("caddy config file: %+v", f)
	}

	// No previews left: Caddy stops, so nothing listens at all.
	writeAgentPreviews(s, `{"version":1,"previews":[]}`)
	if _, err := previews.Sync(ctx, e); err != nil {
		t.Fatal(err)
	}
	if s.units[previews.CaddyUnit] {
		t.Error("caddy still running with nothing to serve")
	}
	for _, it := range engine.Plan(ctx, e, All()) {
		if !it.OK {
			t.Errorf("sync left %s/%s pending: %s", it.Module, it.Step, it.Detail)
		}
	}
}

// TestPreviewsRenderAgainAfterUpgrade: a status written by a keelbox whose
// Caddy config was older (one that sent the tailnet Host upstream) makes
// the next apply sync, so an upgrade fixes running previews at once and not
// at the next timer run.
func TestPreviewsRenderAgainAfterUpgrade(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, ""))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	writeAgentPreviews(s, `{"version":1,"previews":[{"name":"web","port":5173,"https_port":8401}]}`)
	if _, err := previews.Sync(ctx, e); err != nil {
		t.Fatal(err)
	}
	// What an older keelbox left: no render version, a config without the Host.
	var old map[string]any
	if err := json.Unmarshal([]byte(s.content(previews.StatusPath)), &old); err != nil {
		t.Fatal(err)
	}
	delete(old, "render")
	b, _ := json.Marshal(old)
	s.Files[previews.StatusPath].Data = b
	s.Files[previews.CaddyConfig].Data = []byte("{}\n")

	var pending []string
	for _, it := range engine.Plan(ctx, e, All()) {
		if !it.OK {
			pending = append(pending, it.Step)
		}
	}
	if len(pending) != 1 || pending[0] != "previews-sync" {
		t.Fatalf("after the upgrade, pending: %v", pending)
	}
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	if st := status(t, s); st.Render != previews.Render {
		t.Errorf("render after apply: %d", st.Render)
	}
	if !strings.Contains(s.content(previews.CaddyConfig), `"localhost:5173"`) {
		t.Errorf("caddy config not rewritten:\n%s", s.content(previews.CaddyConfig))
	}
	for _, it := range engine.Plan(ctx, e, All()) {
		if !it.OK {
			t.Errorf("second plan: %s/%s pending: %s", it.Module, it.Step, it.Detail)
		}
	}
}

// TestPreviewsReadTheAgentFileAsTheAgent: a link from the agent's previews
// file to a root-only file gets the service a permission error, not the
// file, and nothing of it reaches the status or Caddy.
func TestPreviewsReadTheAgentFileAsTheAgent(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, ""))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	s.Files[agentPreviews] = &system.FakeFile{Target: "/etc/shadow", Owner: "agent", Group: "agent"}
	st, err := previews.Sync(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Problems) == 0 || !strings.Contains(st.Problems[0], "as agent") {
		t.Errorf("want a read error as the agent, got %v", st.Problems)
	}
	if strings.Contains(s.content(previews.StatusPath), "root:") || strings.Contains(s.content(previews.CaddyConfig), "root:") {
		t.Error("shadow content reached a file the agent can read")
	}
}

// TestPreviewsRefuseInvalidAgentInput: entries that try to inject Caddy
// config, privileged ports or ports outside the range are dropped and
// reported; doctor warns about them.
func TestPreviewsRefuseInvalidAgentInput(t *testing.T) {
	s := newSim(t)
	s.tailscale = "Running"
	e := simEnv(t, s, testConfig(t, "previews:\n  ports: 9000-9001\n"))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	writeAgentPreviews(s, `{"version":1,"previews":[
		{"name":"x\",\"listen\":[\"0.0.0.0:443\"]","port":3000,"https_port":9000},
		{"name":"web","port":3000,"https_port":443},
		{"name":"ok","port":3000,"https_port":9001}]}`)
	st, err := previews.Sync(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Previews) != 1 || st.Previews[0].Name != "ok" || len(st.Problems) != 2 {
		t.Fatalf("published %+v, problems %v", st.Previews, st.Problems)
	}
	cfg := s.content(previews.CaddyConfig)
	if strings.Contains(cfg, "0.0.0.0") || strings.Contains(cfg, ":443") {
		t.Errorf("agent input reached the caddy config:\n%s", cfg)
	}
	warned := false
	for _, f := range engine.Doctor(ctx, e, All()) {
		warned = warned || (f.Module == "previews" && f.Check == "agent-file" && f.Level == engine.LevelWarn)
	}
	if !warned {
		t.Error("doctor did not report the refused entries")
	}
}

// TestPreviewsDoctorFailsOnAPublicListener: Caddy listening anywhere but a
// tailnet address, or a firewall rule admitting the preview ports off the
// tailnet, fails doctor.
func TestPreviewsDoctorFailsOnAPublicListener(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	find := func(check string) engine.Finding {
		for _, f := range engine.Doctor(ctx, e, All()) {
			if f.Module == "previews" && f.Check == check {
				return f
			}
		}
		t.Fatalf("no previews/%s finding", check)
		return engine.Finding{}
	}
	s.listening = "LISTEN 0 4096 100.101.102.103:8401 0.0.0.0:* users:((\"caddy\",pid=9,fd=7))\n"
	if f := find("binding"); f.Level != engine.LevelOK {
		t.Errorf("tailnet listener: %+v", f)
	}
	s.listening += "LISTEN 0 4096 0.0.0.0:8402 0.0.0.0:* users:((\"caddy\",pid=9,fd=8))\n"
	if f := find("binding"); f.Level != engine.LevelFail || !strings.Contains(f.Detail, "sudo ss -Hltnp") ||
		!strings.Contains(f.Detail, "sudo systemctl stop "+previews.TimerUnit+" "+previews.PathUnit+" "+previews.SyncUnit+" "+previews.CaddyUnit) ||
		!strings.HasSuffix(f.Detail, "keelbox apply testbox") {
		t.Errorf("public listener: %+v", f)
	}
	if f := find("firewall"); f.Level != engine.LevelOK {
		t.Errorf("firewall: %+v", f)
	}
	s.OK("ufw status numbered", "[ 1] Anywhere on tailscale0 ALLOW IN Anywhere\n[ 2] 8401/tcp ALLOW IN Anywhere\n")
	if f := find("firewall"); f.Level != engine.LevelFail || !strings.HasSuffix(f.Detail, "sudo ufw delete 2") {
		t.Errorf("open preview port: %+v", f)
	}
	for _, to := range []string{"8401/tcp", "8000:9000/tcp", "Anywhere", "8443"} {
		if !portRuleOverlaps(to, 8401, 8499, nil) {
			t.Errorf("%s not seen as admitting preview ports", to)
		}
	}
	for _, to := range []string{"22/tcp", "8443/tcp", "8443", "8443:8444/tcp", "8450/udp"} {
		if portRuleOverlaps(to, 8401, 8499, []int{8443, 8444}) {
			t.Errorf("%s seen as admitting preview ports", to)
		}
	}
}

// A port host.firewall.allow keeps open to the LAN inside previews.ports
// (UniFi's 8443 in the default 8401-8499) is left out of the range, not a
// doctor failure: previews never use it, and doctor says so.
func TestPreviewsSkipPortsKeptOpenToTheLAN(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, "host:\n  firewall:\n    allow:\n      - {service: unifi}\n      - {port: 8450-8451}\n      - {port: 8460, proto: udp}\n"))
	if got := fmt.Sprint(e.Cfg.PreviewSkipped()); got != "[8443 8450 8451]" {
		t.Fatalf("skipped %s", got)
	}
	ctx := context.Background()
	if _, err := engine.Apply(ctx, e, All()); err != nil {
		t.Fatal(err)
	}
	for _, f := range engine.Doctor(ctx, e, All()) {
		if f.Module == "previews" && f.Check == "firewall" && (f.Level != engine.LevelOK || !strings.Contains(f.Detail, "previews skip 8443, 8450, 8451, kept open to the LAN by host.firewall.allow (unifi, 8450-8451)")) {
			t.Errorf("firewall: %+v", f)
		}
	}
	st, _ := previews.ReadStatus(e)
	if fmt.Sprint(st.Skip) != "[8443 8450 8451]" {
		t.Errorf("status skip %v", st.Skip)
	}
	for _, it := range engine.Plan(ctx, e, All()) {
		if !it.OK {
			t.Errorf("not converged: %+v", it)
		}
	}
}

func TestPreviewsNeedTailscale(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, "access:\n  tailscale:\n    enabled: false\n"))
	if (Previews{}).Enabled(e.Cfg) {
		t.Error("previews enabled without tailscale")
	}
}

const backupYAML = `backup:
  repository: s3:https://s3.example.com/bucket/testbox
  credentials_file: /run/keelbox/backup.credentials
  password_file: /run/keelbox/backup.password
`

const (
	credsSecret = "aws_secret_access_key = SECRETKEYVALUE"
	passSecret  = "REPOSITORYPASSWORD"
)

func backupSim(t *testing.T, extra string) (*sim, *engine.Env) {
	t.Helper()
	s := newSim(t)
	s.AddFile("/run/keelbox/backup.credentials", "[default]\naws_access_key_id = AKIA\n"+credsSecret+"\n", 0o600)
	s.AddFile("/run/keelbox/backup.password", passSecret+"\n", 0o600)
	e := simEnv(t, s, testConfig(t, backupYAML+extra))
	if _, err := engine.Apply(context.Background(), e, All()); err != nil {
		t.Fatalf("apply: %v", err)
	}
	return s, e
}

func TestBackupConvergesAndKeepsSecretsRootOnly(t *testing.T) {
	s, e := backupSim(t, "")
	ctx := context.Background()
	for _, it := range engine.Plan(ctx, e, All()) {
		if !it.OK {
			t.Errorf("after apply, %s/%s pending: %s", it.Module, it.Step, it.Detail)
		}
	}
	for _, p := range []string{backup.CredentialsPath, backup.PasswordPath} {
		f := s.Files[p]
		if f == nil || f.Mode != 0o600 || f.Owner != "root" {
			t.Errorf("%s: %+v", p, f)
		}
	}
	if !strings.Contains(s.content(unitDir+backup.Timer), "OnCalendar=daily") || !s.units[backup.Timer] {
		t.Error("timer not installed and running")
	}
	// The staged copies go away; the installed ones stand.
	delete(s.Files, "/run/keelbox/backup.credentials")
	delete(s.Files, "/run/keelbox/backup.password")
	res, err := engine.Apply(ctx, e, All())
	if err != nil || len(res.Changes) != 0 {
		t.Errorf("apply without the staged secrets: %v %v", err, res.Changes)
	}
	for _, c := range s.Calls {
		line := c.String() + " " + strings.Join(c.Env, " ")
		if strings.Contains(line, "SECRETKEYVALUE") || strings.Contains(line, passSecret) {
			t.Errorf("secret in a command: %s", line)
		}
	}
	for _, it := range engine.Plan(ctx, e, All()) {
		if strings.Contains(it.Detail, "SECRET") || strings.Contains(it.Detail, passSecret) {
			t.Errorf("secret in plan output: %s", it.Detail)
		}
	}
}

func TestBackupSecretOutsideRootOnlyDirIsRefused(t *testing.T) {
	s := newSim(t)
	s.AddUser("admin", 1000)
	s.Files["/home/admin/s3"] = &system.FakeFile{Data: []byte("x"), Mode: 0o600, Owner: "admin", Group: "admin"}
	s.AddFile("/root/pw", "x", 0o644)
	e := simEnv(t, s, testConfig(t, "backup:\n  repository: s3:https://s3.example.com/b\n  credentials_file: /home/admin/s3\n  password_file: /root/pw\n"))
	ctx := context.Background()
	if _, err := secretFileStep("c", "backup.credentials_file", "/home/admin/s3", backup.CredentialsPath).Check(ctx, e); err == nil || !strings.Contains(err.Error(), backup.SecretDir) {
		t.Errorf("credentials in the admin's home accepted: %v", err)
	}
	if _, err := secretFileStep("p", "backup.password_file", "/root/pw", backup.PasswordPath).Check(ctx, e); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("world-readable password accepted: %v", err)
	}
}

// resticSim answers restic 0.20 like an S3 repository with the given
// snapshots. Snapshots in unreadable are files restic cannot load: like
// restic, every command that loads all snapshots stops at one.
type resticSim struct {
	snapshots  []backup.Snapshot
	unreadable []string // damaged files
	denied     []string // files the bucket key may not read
	calls      []system.Cmd
	exists     bool
	password   bool // the password file does not open the repository
}

func resticFail(c system.Cmd, code int, stderr string) (system.Result, error) {
	rr := system.Result{ExitCode: code, Stderr: stderr}
	return rr, &system.ExitError{Cmd: c, Result: rr}
}

// loadErr is restic 0.20.0's error for a snapshot file it cannot load:
// damaged, or one the bucket refuses to hand over.
func (r *resticSim) loadErr(id string) string {
	if slices.Contains(r.denied, id) {
		return "failed to load snapshot " + id[:8] + ": client.GetObject: Access Denied.\n"
	}
	return "failed to load snapshot " + id[:8] + ": LoadRaw(<snapshot/" + id[:10] + ">): invalid data returned\n"
}

// bad is every snapshot file restic cannot load.
func (r *resticSim) bad() []string {
	return append(append([]string(nil), r.unreadable...), r.denied...)
}

func (r *resticSim) run(c system.Cmd) (system.Result, error) {
	r.calls = append(r.calls, c)
	if c.Name == "/bin/bash" {
		return res("")
	}
	if !r.exists && c.Args[0] != "init" {
		return resticFail(c, 10, "Fatal: repository does not exist: unable to open config file: Stat: The specified key does not exist.\n")
	}
	if r.password && c.Args[0] != "init" {
		return resticFail(c, 12, "Fatal: wrong password or no key found\n")
	}
	var named []string // snapshot IDs given as arguments
	for _, a := range c.Args[1:] {
		if len(a) == 64 && strings.Trim(a, "0123456789abcdef") == "" {
			named = append(named, a)
		}
	}
	switch c.Args[0] {
	case "init":
		if r.exists {
			return resticFail(c, 1, "Fatal: Fatal: create key in repository at s3:https://s3.example.com/bucket/testbox failed: repository master key and config already initialized\n")
		}
		r.exists = true
	case "backup":
		// Without --force restic looks for a parent, loading every snapshot.
		if len(r.bad()) > 0 && !slices.Contains(c.Args, "--force") {
			return resticFail(c, 1, `{"message_type":"exit_error","code":1,"message":"Error loading snapshot `+r.bad()[0][:8]+`: `+strings.TrimSpace(r.loadErr(r.bad()[0]))+`"}`+"\n")
		}
		id := strings.Repeat("ab", 32)
		return res(`{"message_type":"status"}` + "\n" + `{"message_type":"summary","snapshot_id":"` + id + `","total_bytes_processed":2048,"data_added":1024}` + "\n")
	case "list":
		var ids []string
		for _, sn := range r.snapshots {
			ids = append(ids, sn.ID)
		}
		return res(strings.Join(append(ids, r.bad()...), "\n") + "\n")
	case "snapshots":
		if len(named) == 0 && len(r.bad()) > 0 {
			return resticFail(c, 1, `{"message_type":"exit_error","code":1,"message":"`+strings.TrimSpace(r.loadErr(r.bad()[0]))+`"}`+"\n")
		}
		var out []backup.Snapshot
		for _, sn := range r.snapshots {
			if len(named) == 0 || slices.Contains(named, sn.ID) {
				out = append(out, sn)
			}
		}
		for _, id := range named {
			if slices.Contains(r.bad(), id) {
				return resticFail(c, 1, `{"message_type":"exit_error","code":1,"message":"`+strings.TrimSpace(r.loadErr(id))+`"}`+"\n")
			}
		}
		b, _ := json.Marshal(out)
		return res(string(b))
	case "forget":
		if len(r.bad()) > 0 {
			return resticFail(c, 1, r.loadErr(r.bad()[0]))
		}
	case "repair":
		// Like restic, it deletes a file it cannot load for any reason.
		if len(named) == 1 && slices.Contains(r.bad(), named[0]) && slices.Contains(c.Args, "--forget") {
			gone := func(id string) bool { return id == named[0] }
			r.unreadable, r.denied = slices.DeleteFunc(r.unreadable, gone), slices.DeleteFunc(r.denied, gone)
			return res("removed unreadable snapshot " + named[0] + "\n\nmodified 1 snapshots\n")
		}
		return res("\nno snapshots were modified\n")
	}
	return res("")
}

func TestBackupReadsEachPathAsItsOwner(t *testing.T) {
	s, e := backupSim(t, "  paths: [/home/agent, /etc/keelbox]\n")
	r := &resticSim{}
	s.restic = r.run
	var out strings.Builder
	if err := backup.Run(context.Background(), e, &out); err != nil {
		t.Fatal(err)
	}
	var backups []string
	for _, c := range r.calls {
		env := strings.Join(c.Env, " ")
		for _, want := range []string{"RESTIC_PASSWORD_FILE=" + backup.PasswordPath, "AWS_SHARED_CREDENTIALS_FILE=" + backup.CredentialsPath, "AWS_SECRET_ACCESS_KEY="} {
			if !strings.Contains(env, want) {
				t.Errorf("%s: env lacks %s", c, want)
			}
		}
		if c.Args[0] == "backup" {
			backups = append(backups, c.String())
		}
	}
	if !strings.Contains(r.calls[0].String(), "init") {
		t.Errorf("repository not initialised: %v", r.calls)
	}
	if len(backups) != 2 {
		t.Fatalf("backups: %v", backups)
	}
	if !strings.Contains(backups[0], "-- /usr/sbin/runuser -u agent -- env -i") || !strings.Contains(backups[0], "--exclude=node_modules") {
		t.Errorf("agent's home not read as the agent: %s", backups[0])
	}
	if strings.Contains(backups[1], "runuser") || !strings.Contains(backups[1], "keelbox-path=/etc/keelbox") {
		t.Errorf("root path: %s", backups[1])
	}
	last := r.calls[len(r.calls)-1].String()
	for _, want := range []string{"forget", "--prune", "--keep-daily 7", "--keep-weekly 4", "--keep-monthly 6", "--group-by host,tags"} {
		if !strings.Contains(last, want) {
			t.Errorf("retention lacks %s: %s", want, last)
		}
	}
	st, _ := backup.ReadStatus(e)
	if st.LastSuccess.IsZero() || st.Error != "" || s.Files[backup.StatusPath].Mode != 0o600 {
		t.Errorf("status: %+v", st)
	}
	if !strings.Contains(out.String(), "backed up /home/agent as agent") {
		t.Errorf("output: %s", out.String())
	}

	// Later runs skip init; a status from before (or for another
	// repository) gets an init that finds the repository and goes on.
	r.calls = nil
	if err := backup.Run(context.Background(), e, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.calls[0].String(), "init") {
		t.Errorf("second run tried init again: %v", r.calls[0])
	}
	delete(s.Files, backup.StatusPath)
	r.calls = nil
	if err := backup.Run(context.Background(), e, &out); err != nil {
		t.Fatalf("init on an existing repository: %v", err)
	}
}

// On S3, restic init on an existing repository fails with "repository
// master key and config already initialized", not the "config file
// already exists" of the local, sftp and rest backends. A box that has no
// status file (a new box restoring, or the file lost) must still back up.
func TestBackupFindsAnExistingS3RepositoryWithoutAStatusFile(t *testing.T) {
	s, e := backupSim(t, "")
	r := &resticSim{exists: true}
	s.restic = r.run
	ctx := context.Background()
	var out strings.Builder
	if err := backup.Run(ctx, e, &out); err != nil {
		t.Fatalf("backup to an existing S3 repository with no status file: %v", err)
	}
	if r.calls[0].Args[0] != "init" || strings.Join(r.calls[1].Args, " ") != "cat config --no-lock" {
		t.Errorf("want init, then cat config --no-lock: %v", r.calls[:2])
	}
	// restic's retry backend would keep cat config going for 15 minutes on
	// an error it does not know (a wrong key, a mistyped endpoint).
	if r.calls[1].Timeout != backup.ProbeTimeout || backup.ProbeTimeout > 2*time.Minute {
		t.Errorf("cat config runs without a short deadline: %v", r.calls[1].Timeout)
	}
	if st, _ := backup.ReadStatus(e); st.Repository == "" || st.Error != "" || st.LastSuccess.IsZero() {
		t.Errorf("status: %+v", st)
	}

	// The repository is there, but the password is not its own.
	delete(s.Files, backup.StatusPath)
	r.password = true
	err := backup.Run(ctx, e, &out)
	if err == nil || !strings.HasSuffix(err.Error(), "put the repository's password there and run keelbox apply testbox") {
		t.Errorf("wrong password: %v", err)
	}
	if st, _ := backup.ReadStatus(e); st.Repository != "" || st.Error == "" {
		t.Errorf("status after a wrong password: %+v", st)
	}

	// init fails, and cat config finds no repository either: init's error.
	r.password, r.exists = false, false
	s.restic = func(c system.Cmd) (system.Result, error) {
		if c.Args[0] == "init" {
			r.calls = append(r.calls, c)
			return resticFail(c, 1, "Fatal: create repository at s3:x failed: client.BucketExists: Access Denied.\n")
		}
		return r.run(c)
	}
	if err := backup.Run(ctx, e, &out); err == nil || !strings.Contains(err.Error(), "Access Denied") {
		t.Errorf("init refused: %v", err)
	}

	// init fails at once (a wrong key), and cat config, retrying, runs out
	// its deadline: init's error stands.
	s.restic = func(c system.Cmd) (system.Result, error) {
		switch c.Args[0] {
		case "init":
			return resticFail(c, 1, "Fatal: Fatal: create repository at s3:x failed: client.BucketExists: The request signature we calculated does not match the signature you provided.\n")
		case "cat":
			return resticFail(c, -1, "Stat(<config/>) returned error, retrying after 1.1s: Stat: The request signature we calculated does not match\nkeelbox: stopped after 1m30s")
		}
		return r.run(c)
	}
	if err := backup.Run(ctx, e, &out); err == nil || !strings.Contains(err.Error(), "init --quiet: exit 1") || !strings.Contains(err.Error(), "signature we calculated") {
		t.Errorf("init with a wrong key, cat config out of time: %v", err)
	}
}

// From restic 0.20, snapshots and forget stop at a snapshot file restic
// cannot load, of any box in the repository. Backups still land, a named
// restore still works, and every error ends with the command that removes
// the file (docs/adr/0108-unreadable-snapshots.md).
func TestUnreadableSnapshot(t *testing.T) {
	s, e := backupSim(t, "")
	mine := backup.Snapshot{ID: strings.Repeat("cd", 32), Time: time.Now(), Hostname: "testbox", Tags: []string{backup.Tag, backup.PathTag + "/home/agent"}}
	other := backup.Snapshot{ID: strings.Repeat("ef", 32), Time: time.Now(), Hostname: "otherbox", Tags: []string{backup.Tag, backup.PathTag + "/home/agent"}}
	broken := strings.Repeat("12", 32)
	r := &resticSim{exists: true, snapshots: []backup.Snapshot{mine, other}, unreadable: []string{broken}}
	s.restic = r.run
	ctx := context.Background()
	fix := "keelbox backup testbox --remove-unreadable 12121212"
	var out strings.Builder

	err := backup.Run(ctx, e, &out)
	if err == nil || !strings.HasSuffix(err.Error(), fix) || !strings.HasPrefix(err.Error(), "the snapshots are saved, but applying the retention policy failed") {
		t.Fatalf("backup with an unreadable snapshot: %v", err)
	}
	st, _ := backup.ReadStatus(e)
	if st.LastSuccess.IsZero() || st.Error != "" || !strings.HasSuffix(st.RetentionError, fix) || !st.LastRetention.IsZero() {
		t.Errorf("status: %+v", st)
	}
	finding := func(check string) engine.Finding {
		for _, f := range engine.Doctor(ctx, e, All()) {
			if f.Module == "backup" && f.Check == check {
				return f
			}
		}
		return engine.Finding{}
	}
	if f := finding("last-backup"); f.Level != engine.LevelOK {
		t.Errorf("last-backup with the snapshots saved: %+v", f)
	}
	if f := finding("retention"); f.Level != engine.LevelWarn || !strings.Contains(f.Detail, "retention policy failed, so old snapshots stay") || !strings.HasSuffix(f.Detail, fix) {
		t.Errorf("retention finding: %+v", f)
	}
	if got := BackupSummary(e); !strings.Contains(got, "retention policy failed") {
		t.Errorf("status line: %s", got)
	}

	if err := backup.List(ctx, e, &out); err == nil || !strings.HasSuffix(err.Error(), fix) {
		t.Errorf("--list: %v", err)
	}
	if err := backup.Restore(ctx, e, backup.RestoreOptions{}, &out); err == nil || !strings.HasSuffix(err.Error(), fix) {
		t.Errorf("restore of the latest: %v", err)
	}
	r.calls = nil
	if err := backup.Restore(ctx, e, backup.RestoreOptions{Snapshot: "cdcdcdcd"}, &out); err != nil {
		t.Fatalf("a named restore while another snapshot is unreadable: %v", err)
	}
	for _, c := range r.calls {
		if c.Args[0] == "snapshots" && !slices.Contains(c.Args, mine.ID) {
			t.Errorf("a named restore loaded more than its snapshot: %s", c)
		}
	}
	if err := backup.Restore(ctx, e, backup.RestoreOptions{Snapshot: "efefefef"}, &out); err == nil || !strings.Contains(err.Error(), "not one keelbox made of testbox") {
		t.Errorf("another box's snapshot restored: %v", err)
	}
	if err := backup.Restore(ctx, e, backup.RestoreOptions{Snapshot: "12121212"}, &out); err == nil || !strings.HasSuffix(err.Error(), fix) {
		t.Errorf("restore of the unreadable snapshot: %v", err)
	}
	if err := backup.Restore(ctx, e, backup.RestoreOptions{Snapshot: "99999999"}, &out); err == nil || !strings.HasSuffix(err.Error(), "keelbox backup testbox --list") {
		t.Errorf("an unknown snapshot: %v", err)
	}

	// The fix: a readable snapshot is refused; the unreadable one goes.
	if err := backup.RemoveUnreadable(ctx, e, "cdcdcdcd", &out); err == nil || !strings.Contains(err.Error(), "restic reads snapshot cdcdcdcd") {
		t.Errorf("--remove-unreadable of a readable snapshot: %v", err)
	}
	for _, c := range r.calls {
		if c.Args[0] == "repair" && slices.Contains(c.Args, mine.ID) {
			t.Errorf("repair run on a readable snapshot: %s", c)
		}
	}
	out.Reset()
	if err := backup.RemoveUnreadable(ctx, e, "12121212", &out); err != nil || !strings.Contains(out.String(), "removed unreadable snapshot 12121212") {
		t.Fatalf("--remove-unreadable: %v\n%s", err, out.String())
	}
	if len(r.unreadable) != 0 {
		t.Errorf("still unreadable: %v", r.unreadable)
	}
	if err := backup.Run(ctx, e, &out); err != nil {
		t.Fatalf("backup after the fix: %v", err)
	}
	if st, _ := backup.ReadStatus(e); st.RetentionError != "" || st.LastRetention.IsZero() || st.Error != "" {
		t.Errorf("status after the fix: %+v", st)
	}
	if f := finding("retention"); f.Check != "" {
		t.Errorf("retention finding after the fix: %+v", f)
	}
	if err := backup.List(ctx, e, &out); err != nil {
		t.Errorf("--list after the fix: %v", err)
	}
}

// Every way --remove-unreadable can stop ends with the command that gets
// past it, and a retention error from before a failed backup is not shown
// as current.
func TestRemoveUnreadableSaysWhatToDo(t *testing.T) {
	s, e := backupSim(t, "")
	mine := backup.Snapshot{ID: strings.Repeat("cd", 32), Time: time.Now(), Hostname: "testbox", Tags: []string{backup.Tag, backup.PathTag + "/home/agent"}}
	broken := strings.Repeat("12", 32)
	twin := "1212121299" + strings.Repeat("0", 54)
	r := &resticSim{exists: true, snapshots: []backup.Snapshot{mine}, unreadable: []string{broken}}
	ctx := context.Background()
	var out strings.Builder
	fix := "keelbox backup testbox --remove-unreadable 12121212"

	// Another run holds the lock.
	s.restic = func(c system.Cmd) (system.Result, error) {
		if c.Args[0] == "repair" {
			r.calls = append(r.calls, c)
			return resticFail(c, 11, "Fatal: unable to create lock in backend: repository is already locked exclusively by PID 4242 on testbox by root\n")
		}
		return r.run(c)
	}
	if err := backup.RemoveUnreadable(ctx, e, "12121212", &out); err == nil || !strings.Contains(err.Error(), "holds the repository's lock") || !strings.HasSuffix(err.Error(), fix) {
		t.Errorf("repair while locked: %v", err)
	}
	// repair fails otherwise.
	s.restic = func(c system.Cmd) (system.Result, error) {
		if c.Args[0] == "repair" {
			return resticFail(c, 1, "Fatal: unable to save snapshot: connection reset\n")
		}
		return r.run(c)
	}
	if err := backup.RemoveUnreadable(ctx, e, "12121212", &out); err == nil || !strings.HasSuffix(err.Error(), fix) {
		t.Errorf("repair failed: %v", err)
	}
	// restic before 0.20.0: repair leaves the file.
	s.restic = func(c system.Cmd) (system.Result, error) {
		if c.Args[0] == "repair" {
			return res("Ignoring \"12121212\": failed to load snapshot 12121212: LoadRaw(<snapshot/1212121212>): invalid data returned\n\nno snapshots were modified\n")
		}
		return r.run(c)
	}
	if err := backup.RemoveUnreadable(ctx, e, "12121212", &out); err == nil || !strings.Contains(err.Error(), "keelbox apply testbox") || !strings.HasSuffix(err.Error(), fix) {
		t.Errorf("repair left the file: %v", err)
	}
	// restic before 0.20.0 answers a damaged ID with [] and exit 0: not
	// "restic reads it".
	s.restic = func(c system.Cmd) (system.Result, error) {
		if c.Args[0] == "snapshots" && slices.Contains(c.Args, broken) {
			return res("[]")
		}
		return r.run(c)
	}
	if err := backup.RemoveUnreadable(ctx, e, "12121212", &out); err == nil || strings.Contains(err.Error(), "restic reads") || !strings.Contains(err.Error(), "keelbox apply testbox") || !strings.HasSuffix(err.Error(), fix) {
		t.Errorf("restic 0.19.1's empty answer: %v", err)
	}
	// Listing the snapshot files or reading the one named fails.
	for _, tc := range []struct {
		name, args string
		code       int
		want       string
	}{
		{"list locked", "list snapshots", 11, fix},
		{"read locked", "snapshots --json " + broken, 11, fix},
		{"list, wrong password", "list snapshots", 12, "keelbox apply testbox"},
		{"list, network", "list snapshots", 1, fix},
	} {
		s.restic = func(c system.Cmd) (system.Result, error) {
			if strings.Join(c.Args, " ") == tc.args {
				return resticFail(c, tc.code, "Fatal: boom\n")
			}
			return r.run(c)
		}
		if err := backup.RemoveUnreadable(ctx, e, "12121212", &out); err == nil || !strings.HasSuffix(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	// repair runs, then listing fails: say it ran and how to check.
	lists := 0
	s.restic = func(c system.Cmd) (system.Result, error) {
		if c.Args[0] == "list" {
			if lists++; lists > 1 {
				return resticFail(c, 1, "Fatal: connection reset\n")
			}
		}
		return r.run(c)
	}
	if err := backup.RemoveUnreadable(ctx, e, "12121212", &out); err == nil || !strings.Contains(err.Error(), "ran") || !strings.HasSuffix(err.Error(), "keelbox backup testbox --list") {
		t.Errorf("list after repair: %v", err)
	}
	// An ambiguous prefix names the candidates and the command.
	r.unreadable = []string{broken, twin}
	s.restic = r.run
	err := backup.RemoveUnreadable(ctx, e, "12121212", &out)
	if err == nil || !strings.Contains(err.Error(), "121212121212, 121212129900") || !strings.HasSuffix(err.Error(), "keelbox backup testbox --remove-unreadable 121212121212") {
		t.Errorf("ambiguous prefix: %v", err)
	}
	if err := backup.Restore(ctx, e, backup.RestoreOptions{Snapshot: "12121212"}, &out); err == nil || !strings.HasSuffix(err.Error(), "keelbox restore 121212121212 testbox") {
		t.Errorf("ambiguous prefix to restore: %v", err)
	}
	for _, c := range r.calls {
		if c.Args[0] == "repair" && !slices.Contains(c.Args, broken) {
			t.Errorf("repair of another file: %s", c)
		}
	}

	// A retention error left from before a failed backup is not shown.
	b, _ := json.Marshal(backup.Status{LastAttempt: time.Now(), LastSuccess: time.Now().Add(-time.Hour), Error: "back up /home/agent: boom", RetentionError: "old"})
	s.Files[backup.StatusPath] = &system.FakeFile{Data: b, Mode: 0o600, Owner: "root", Group: "root"}
	for _, f := range engine.Doctor(ctx, e, All()) {
		if f.Module == "backup" && f.Check == "retention" {
			t.Errorf("stale retention finding: %+v", f)
		}
	}
}

// A snapshot file the bucket key may not read (AccessDenied, an archived
// object, a server error) is not damaged: it reads again once that is
// fixed. restic's repair snapshots --forget would delete it all the same,
// so keelbox neither suggests nor runs it.
func TestSnapshotRefusedByTheBucketIsNotRemoved(t *testing.T) {
	s, e := backupSim(t, "")
	mine := backup.Snapshot{ID: strings.Repeat("cd", 32), Time: time.Now(), Hostname: "testbox", Tags: []string{backup.Tag, backup.PathTag + "/home/agent"}}
	denied := strings.Repeat("34", 32)
	r := &resticSim{exists: true, snapshots: []backup.Snapshot{mine}, denied: []string{denied}}
	s.restic = r.run
	ctx := context.Background()
	var out strings.Builder

	err := backup.Run(ctx, e, &out)
	if err == nil || !strings.Contains(err.Error(), "Access Denied") || strings.Contains(err.Error(), "--remove-unreadable") {
		t.Errorf("retention with a denied snapshot: %v", err)
	}
	if err := backup.List(ctx, e, &out); err == nil || strings.Contains(err.Error(), "--remove-unreadable") {
		t.Errorf("--list with a denied snapshot: %v", err)
	}
	if err := backup.Restore(ctx, e, backup.RestoreOptions{Snapshot: "cdcdcdcd"}, &out); err != nil {
		t.Errorf("a named restore beside a denied snapshot: %v", err)
	}
	err = backup.RemoveUnreadable(ctx, e, "34343434", &out)
	if err == nil || !strings.Contains(err.Error(), "not because the file is damaged") || !strings.HasSuffix(err.Error(), "keelbox backup testbox --list") {
		t.Errorf("--remove-unreadable of a denied snapshot: %v", err)
	}
	for _, c := range r.calls {
		if c.Args[0] == "repair" {
			t.Errorf("repair run on a snapshot the bucket refused: %s", c)
		}
	}
	if len(r.denied) != 1 {
		t.Errorf("the denied snapshot was removed")
	}
}

func TestRestoreGoesToANewDirectoryUnlessOverwrite(t *testing.T) {
	s, e := backupSim(t, "")
	snap := backup.Snapshot{ID: strings.Repeat("cd", 32), Time: time.Now(), Tags: []string{backup.Tag, backup.PathTag + "/home/agent"}}
	r := &resticSim{exists: true, snapshots: []backup.Snapshot{snap}}
	s.restic = r.run
	ctx := context.Background()
	var out strings.Builder
	if err := backup.Restore(ctx, e, backup.RestoreOptions{}, &out); err != nil {
		t.Fatal(err)
	}
	want := "/home/agent/keelbox-restore/cdcdcdcd"
	if f := s.Files[want]; f == nil || !f.Dir || f.Owner != "agent" {
		t.Fatalf("default target %s not made by the agent: %+v", want, f)
	}
	extract := r.calls[len(r.calls)-1]
	line := extract.String()
	if !strings.Contains(line, "/usr/sbin/runuser -u agent -- env -i") || !strings.Contains(line, "--directory="+want) || !strings.Contains(line, "/home-agent.tar") {
		t.Errorf("restore not extracted as the agent into %s: %s", want, line)
	}

	// A target with files in it is refused without --overwrite.
	s.Files["/home/agent/x"] = &system.FakeFile{Dir: true, Mode: 0o755, Owner: "agent", Group: "agent"}
	s.Files["/home/agent/x/old"] = &system.FakeFile{Data: []byte("old"), Mode: 0o644, Owner: "agent", Group: "agent"}
	if err := backup.Restore(ctx, e, backup.RestoreOptions{Target: "/home/agent/x"}, &out); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("non-empty target: %v", err)
	}
	if err := backup.Restore(ctx, e, backup.RestoreOptions{Overwrite: true}, &out); err != nil {
		t.Fatal(err)
	}
	if line := r.calls[len(r.calls)-1].String(); !strings.HasSuffix(line, "--directory=/home/agent") {
		t.Errorf("overwrite did not restore over the original path: %s", line)
	}
	if err := backup.Restore(ctx, e, backup.RestoreOptions{Overwrite: true, Target: "/tmp/x"}, &out); err == nil {
		t.Error("--overwrite with --target accepted")
	}
	if err := backup.Restore(ctx, e, backup.RestoreOptions{Snapshot: "ffff0000"}, &out); err == nil {
		t.Error("unknown snapshot accepted")
	}
}

func TestBackupDoctorReportsAge(t *testing.T) {
	s, e := backupSim(t, "")
	ctx := context.Background()
	level := func() engine.Level {
		for _, f := range engine.Doctor(ctx, e, All()) {
			if f.Module == "backup" && f.Check == "last-backup" {
				return f.Level
			}
		}
		t.Fatal("no backup/last-backup finding")
		return 0
	}
	if l := level(); l != engine.LevelWarn {
		t.Errorf("never backed up: %v", l)
	}
	write := func(st backup.Status) {
		b, _ := json.Marshal(st)
		s.Files[backup.StatusPath] = &system.FakeFile{Data: b, Mode: 0o600, Owner: "root", Group: "root"}
	}
	write(backup.Status{LastAttempt: time.Now(), LastSuccess: time.Now().Add(-time.Hour)})
	if l := level(); l != engine.LevelOK {
		t.Errorf("fresh backup: %v", l)
	}
	write(backup.Status{LastAttempt: time.Now(), LastSuccess: time.Now().Add(-72 * time.Hour), Error: "boom"})
	if l := level(); l != engine.LevelFail {
		t.Errorf("stale backup: %v", l)
	}
}

func TestPreviewFirewallLocalRules(t *testing.T) {
	s := newSim(t)
	s.ufw["enable"] = true
	s.OK("ip -o addr show", "1: lo inet 127.0.0.1/8\n2: docker0 inet 172.17.0.1/16\n3: br-test inet6 fd12::1/64\n")
	s.ufwAdded = []string{"ufw allow in on lo", "ufw allow in on docker0", "ufw allow from 172.17.0.0/16", "ufw allow from fd12::/64"}
	e := simEnv(t, s, testConfig(t, ""))
	local := "[ 1] Anywhere on lo ALLOW IN Anywhere\n[ 2] Anywhere on docker0 ALLOW IN Anywhere\n[ 3] Anywhere ALLOW IN 172.17.0.0/16\n[ 4] Anywhere (v6) ALLOW IN fd12::/64\n"
	s.OK("ufw status numbered", local)
	if f := verifyPreviewFirewall(t.Context(), e); f.Level != engine.LevelOK {
		t.Errorf("Only local sources were admitted. Got %+v.", f)
	}
	for _, rule := range []string{"Anywhere on eth0 ALLOW IN Anywhere", "Anywhere ALLOW IN 172.16.0.0/12", "8401/tcp ALLOW IN 192.168.1.5", "Anywhere (v6) ALLOW IN fd12::/48", "8401/tcp ALLOW IN Anywhere # on docker0"} {
		s.OK("ufw status numbered", local+"[ 5] "+rule+"\n")
		if f := verifyPreviewFirewall(t.Context(), e); f.Level != engine.LevelFail || !strings.HasSuffix(f.Detail, "sudo ufw delete 5") {
			t.Errorf("Doctor should report %q as rule 5. Got %+v.", rule, f)
		}
	}
}
