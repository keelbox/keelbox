package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/provider/aws"
	"github.com/keelbox/keelbox/internal/provider/aws/awstest"
	"github.com/keelbox/keelbox/internal/snapshot"
)

// awsWorld is the box acme in the registry and in a fake Lightsail account
// (instance acme on small_3_0 at 203.0.113.7, its static IP), its host key
// pinned, and a record of what the commands did past the AWS CLI.
type awsWorld struct {
	cli *awstest.CLI
	cfg *config.Config
	cl  cloud
	// waited and applied are the addresses boxComesBack and applyExisting
	// were called with; applyCode is what the apply returns.
	waited, applied []string
	applyCode       int
	// hasFile and fileErr are what the box answers when asked for the
	// cloud-init file; asked counts the questions.
	hasFile bool
	fileErr error
	asked   []string
	// ctx, when set, is the context the commands run with: cancelling it is
	// Ctrl-C.
	ctx context.Context
}

func newAWSWorld(t *testing.T) *awsWorld {
	t.Helper()
	isolate(t)
	cli := fakeAWS(t)
	cli.Instances["acme"] = &awstest.Instance{Name: "acme", Zone: "eu-central-1a", IP: "203.0.113.7", Blueprint: "ubuntu_24_04", Bundle: "small_3_0", DiskGB: 60,
		Tags: map[string]string{"keelbox": "true", "keelbox-box": "acme"}}
	cli.Instances["acme"].Ports = []map[string]any{
		{"fromPort": 41641, "toPort": 41641, "protocol": "udp", "state": "open", "cidrs": []string{"0.0.0.0/0"}, "ipv6Cidrs": []string{"::/0"}},
		{"fromPort": 22, "toPort": 22, "protocol": "tcp", "state": "open", "cidrs": []string{"0.0.0.0/0"}, "ipv6Cidrs": []string{"::/0"}}}
	cli.StaticIPs["keelbox-acme"], cli.StaticAddr["keelbox-acme"] = "acme", "203.0.113.7"
	s := config.StarterFor("acme", "aws")
	s.Bundle = "small_3_0"
	s.Keys = []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKey you@laptop"}
	cfg, err := config.Load(register(t, s))
	if err != nil {
		t.Fatal(err)
	}
	w := &awsWorld{cli: cli, cfg: cfg, hasFile: true}
	if w.cl, err = openCloud(context.Background(), cfg, options{}, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := sshTarget(cfg, addr{"203.0.113.7", 22}, options{}, io.Discard, io.Discard).Pin(provider.ParseHostKeys(boxHostKey)); err != nil {
		t.Fatal(err)
	}
	oldWait, oldApply, oldTerm, oldProbe, oldClosed, oldFile := boxComesBack, applyExisting, stdinIsTerminal, boxProjects, publicSSHClosed, boxHasFile
	t.Cleanup(func() {
		boxComesBack, applyExisting, stdinIsTerminal, boxProjects, publicSSHClosed, boxHasFile = oldWait, oldApply, oldTerm, oldProbe, oldClosed, oldFile
	})
	publicSSHClosed = func(context.Context, *config.Config, *cloudServer) bool { return false }
	boxHasFile = func(_ context.Context, _ *config.Config, a addr, path string) (bool, error) {
		w.asked = append(w.asked, a.host+" "+path)
		return w.hasFile, w.fileErr
	}
	boxComesBack = func(_ context.Context, _ *config.Config, public addr, _, _ io.Writer) error {
		w.waited = append(w.waited, public.host)
		return nil
	}
	applyExisting = func(_ context.Context, _ cloud, _ *config.Config, srv *cloudServer, public addr, o options, _ func(string, ...any), _, _ io.Writer) int {
		w.applied = append(w.applied, fmt.Sprintf("%s as %q, snapshots %d", public.host, o.sshUser, len(cli.Snapshots)))
		return w.applyCode
	}
	stdinIsTerminal = func() bool { return false }
	boxProjects = func(context.Context, *config.Config, string, options) (*snapshot.Projects, error) {
		return cleanBox, nil
	}
	return w
}

// do runs a command as Main would, with input as the terminal's answers
// (nil: no terminal).
func (w *awsWorld) do(t *testing.T, cmd string, o options, input *string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	p := prompt.New(strings.NewReader(""), &out, false)
	if input != nil {
		p = prompt.New(strings.NewReader(*input), &out, true)
	}
	if o.configFile == "" {
		o.configFile = boxConfigPath("acme")
	}
	logf := func(f string, a ...any) { fmt.Fprintf(&out, "keelbox: "+f+"\n", a...) }
	ctx := context.Background()
	if w.ctx != nil {
		ctx = w.ctx
	}
	var code int
	switch cmd {
	case "park":
		code = cloudPark(ctx, w.cl, w.cfg, o, p, logf, &out, &out)
	case "resume":
		code = cloudResume(ctx, w.cl, w.cfg, o, logf, &out, &out)
	case "resize":
		code = cloudResize(ctx, w.cl, w.cfg, o, p, logf, &out, &out)
	case "destroy":
		in := ""
		if input != nil {
			in = *input
		}
		code = cloudDestroy(ctx, w.cl, w.cfg, o, strings.NewReader(in), logf, &out, &out)
	default:
		t.Fatalf("no command %s", cmd)
	}
	return code, out.String()
}

// writes are the calls that changed the account, in order, without the
// reads between them: the operation and what it was on.
func (w *awsWorld) writes(from int) []string {
	var out []string
	for _, c := range w.cli.Calls()[from:] {
		f := strings.Fields(c)
		if f[0] != "lightsail" || strings.HasPrefix(f[1], "get-") {
			continue
		}
		out = append(out, f[1])
	}
	return out
}

func (w *awsWorld) snapshot(t *testing.T) *awstest.Snapshot {
	t.Helper()
	if len(w.cli.Snapshots) != 1 {
		t.Fatalf("%d snapshots", len(w.cli.Snapshots))
	}
	for _, s := range w.cli.Snapshots {
		return s
	}
	return nil
}

// park stops the instance, takes the snapshot, waits for it, and only then
// deletes the instance and releases the static IP; resume creates the
// instance from the snapshot with a new static IP, moves the pinned host
// keys, applies as the admin and deletes the snapshot after that apply.
func TestAWSParkThenResume(t *testing.T) {
	w := newAWSWorld(t)
	blob := pinned(t, "203.0.113.7")
	code, out := w.do(t, "park", options{}, str("y\n"))
	if code != 0 {
		t.Fatalf("park: exit %d\n%s", code, out)
	}
	if got := strings.Join(w.writes(0), " "); got != "stop-instance create-instance-snapshot delete-instance release-static-ip" {
		t.Errorf("park's calls: %s", got)
	}
	// The snapshot was read as available before the delete.
	calls := strings.Join(w.cli.Calls(), "\n")
	if i, j := strings.LastIndex(calls, "lightsail get-instance-snapshot "), strings.Index(calls, "lightsail delete-instance "); i < 0 || j < i {
		t.Errorf("the instance was deleted before the snapshot was read back:\n%s", calls)
	}
	if len(w.cli.Instances) != 0 || len(w.cli.StaticIPs) != 0 {
		t.Fatalf("after park: %v %v", w.cli.Instances, w.cli.StaticIPs)
	}
	snap := w.snapshot(t)
	if snap.Tags["keelbox"] != "true" || snap.Tags["keelbox-box"] != "acme" || snap.Tags["keelbox-parked"] != "true" || snap.Tags["keelbox-public-ssh"] != "open" {
		t.Errorf("snapshot tags %v", snap.Tags)
	}
	wantAll(t, "the go-ahead", flat(out), "Park acme: "+parkCardWords("Lightsail instance acme (eu-central-1)",
		"the server's price, about USD 12.00 a month (USD 0.40 a day), before tax. Its static IP is released, so that is not billed either",
		"the snapshot, at Lightsail's price per GB a month for the whole disk, 60 GB, full or not. The Lightsail API gives no price for it",
		"2 minutes", "1 to 2 minutes", 60, "1 hour 30 minutes", "203.0.113.7", true)+" Park acme? [y/N]")
	wantAll(t, "park", out,
		"keelbox: shutting acme down\n", "keelbox: snapshot "+snap.Name+" is complete (60 GB disk)\n", "keelbox: deleted instance acme\n",
		"keelbox: released static IP keelbox-acme (203.0.113.7)\n", "\nacme is parked in ")
	// No price for the snapshot, which the Lightsail API does not give; the
	// instance's is there.
	wantAll(t, "the end of park", flat(out), parkedWords("snapshot "+snap.Name+", which holds its disk (60 GB disk)", ", about USD 12.00 a month", "203.0.113.7", "1 to 2 minutes"))
	if len(w.asked) != 1 || w.asked[0] != "203.0.113.7 "+modules.CloudInitKeepFile {
		t.Errorf("asked the box: %v", w.asked)
	}
	// Every command that needs the server says parked.
	if _, _, err := cloudPublic(context.Background(), w.cl, w.cfg, "acme"); err == nil || !strings.Contains(err.Error(), "acme has been parked since") || !strings.Contains(err.Error(), "keelbox resume acme") {
		t.Errorf("a command on the parked box: %v", err)
	}
	from := len(w.cli.Calls())
	if code, out := w.do(t, "park", options{yes: true}, nil); code != 0 || len(w.writes(from)) != 0 || !strings.Contains(out, "keelbox: acme is already parked, since ") || !strings.Contains(out, ": snapshot "+snap.Name+" holds its disk (60 GB disk) and is what is billed. Bring it back: keelbox resume acme\n") {
		t.Errorf("park on a parked box: exit %d, %v\n%s", code, w.writes(from), out)
	}

	from = len(w.cli.Calls())
	code, out = w.do(t, "resume", options{sshUser: "ubuntu"}, nil)
	if code != 0 {
		t.Fatalf("resume: exit %d\n%s", code, out)
	}
	if got := strings.Join(w.writes(from), " "); got != "allocate-static-ip create-instances-from-snapshot put-instance-public-ports attach-static-ip delete-instance-snapshot" {
		t.Errorf("resume's calls: %s", got)
	}
	in := w.cli.Instances["acme"]
	if in == nil || in.Bundle != "small_3_0" || in.FromSnapshot != snap.Name || len(w.cli.Snapshots) != 0 || w.cli.StaticIPs["keelbox-acme"] != "acme" {
		t.Fatalf("after resume: %+v, %v, %v", in, w.cli.Snapshots, w.cli.StaticIPs)
	}
	// The launch script is a comment, and no key pair is named.
	if !strings.HasPrefix(in.UserData, "#!/bin/sh\n# keelbox box acme") || strings.Count(in.UserData, "\n") != 2 || strings.Contains(strings.Join(w.cli.Calls(), "\n"), "key-pair") {
		t.Errorf("user data:\n%s", in.UserData)
	}
	ip := in.IP
	if ip == "203.0.113.7" || len(w.waited) != 1 || w.waited[0] != ip || len(w.applied) != 1 || w.applied[0] != ip+` as "", snapshots 1` {
		t.Errorf("waited %v, applied %v, the new address is %s", w.waited, w.applied, ip)
	}
	if pinned(t, ip) != blob || pinned(t, "203.0.113.7") != "" {
		t.Errorf("pins: %s has %q, 203.0.113.7 has %q", ip, pinned(t, ip), pinned(t, "203.0.113.7"))
	}
	wantAll(t, "resume", out, "creating acme from snapshot "+snap.Name+": small_3_0 in eu-central-1a", "set the firewall of instance acme: in tcp 22, in udp 41641",
		"instance acme running at "+ip+"; waiting for SSH", "keelbox: deleted snapshot "+snap.Name+"\n", "\nacme is back in ")
	wantAll(t, "the end of resume", flat(out), resumedWords(ip, "203.0.113.7", "Snapshot "+snap.Name))
	from = len(w.cli.Calls())
	if code, out := w.do(t, "resume", options{}, nil); code != 0 || len(w.writes(from)) != 0 || !strings.Contains(out, "acme is not parked: instance acme runs at "+ip+". Nothing to resume.") {
		t.Errorf("resume on a running box: exit %d, %v\n%s", code, w.writes(from), out)
	}
}

// A delete that fails after the snapshot leaves the instance off beside it.
// park again finishes: it does not ask the instance, which is off, for the
// cloud-init file the first park found there, and the older snapshot is
// replaced.
func TestAWSParkAgainFinishesAfterAFailedDelete(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.Fail["lightsail delete-instance"] = "no"
	code, out := w.do(t, "park", options{yes: true}, nil)
	in := w.cli.Instances["acme"]
	if code != 1 || in == nil || in.State != "stopped" || len(w.cli.Snapshots) != 1 || len(w.asked) != 1 {
		t.Fatalf("delete fails: exit %d, instance %+v, snapshots %v, asked %v\n%s", code, in, w.cli.Snapshots, w.asked, out)
	}
	wantAll(t, "delete fails", out, "is complete, but deleting the server failed", "instance acme is off, not deleted, and still billed. Delete it and finish: keelbox park acme; or start it again: keelbox resume acme")
	// Later: the first snapshot has an older name, and the instance, being
	// off, answers nothing.
	first := w.snapshot(t)
	delete(w.cli.Snapshots, first.Name)
	first.Name = "keelbox-acme-parked-20261101T000000Z"
	w.cli.Snapshots[first.Name] = first
	delete(w.cli.Fail, "lightsail delete-instance")
	w.hasFile, w.fileErr = false, errors.New("ssh admin@203.0.113.7: exit status 255: connection timed out")
	from := len(w.cli.Calls())
	code, out = w.do(t, "park", options{yes: true}, nil)
	if code != 0 || len(w.cli.Instances) != 0 || len(w.cli.StaticIPs) != 0 || len(w.asked) != 1 {
		t.Fatalf("park again: exit %d, instances %v, asked %v\n%s", code, w.cli.Instances, w.asked, out)
	}
	if got := strings.Join(w.writes(from), " "); got != "create-instance-snapshot delete-instance release-static-ip delete-instance-snapshot" {
		t.Errorf("park again, calls: %s", got)
	}
	if s := w.snapshot(t); s.Name == first.Name {
		t.Errorf("park again kept the older snapshot %s", s.Name)
	}
	if _, ok := loadParkMark("acme"); !ok {
		t.Error("not noted as parked")
	}
	wantAll(t, "park again", out, "keelbox: deleted snapshot "+first.Name+"\n", "\nacme is parked in ", "  bring it back  keelbox resume acme\n")

	// An instance that is off with no snapshot beside it was never checked:
	// park still asks, and stops when it gets no answer.
	w = newAWSWorld(t)
	w.cli.Instances["acme"].State = "stopped"
	w.hasFile, w.fileErr = false, errors.New("ssh admin@203.0.113.7: exit status 255: connection timed out")
	if code, out := w.do(t, "park", options{yes: true}, nil); code != 1 || len(w.writes(0)) != 0 || !strings.Contains(out, "keelbox: nothing changed: acme could not be asked") {
		t.Errorf("an instance that is off, never parked: exit %d, %v\n%s", code, w.writes(0), out)
	}
}

// When the snapshot fails, nothing is left of it, and the instance is not
// deleted: it runs again at its address.
func TestAWSParkNeverDeletesWithoutAConfirmedSnapshot(t *testing.T) {
	for name, breakIt := range map[string]func(*awstest.CLI){
		"Lightsail reports the snapshot failed": func(c *awstest.CLI) { c.SnapshotFails = true },
		"the snapshot is refused":               func(c *awstest.CLI) { c.Fail["lightsail create-instance-snapshot"] = "no" },
		"the snapshot cannot be read":           func(c *awstest.CLI) { c.Fail["lightsail get-instance-snapshot"] = "no" },
		"the instance does not stop":            func(c *awstest.CLI) { c.Fail["lightsail stop-instance"] = "no" },
	} {
		w := newAWSWorld(t)
		breakIt(w.cli)
		code, out := w.do(t, "park", options{yes: true}, nil)
		in := w.cli.Instances["acme"]
		if code != 1 || in == nil || in.State != "" || len(w.cli.Snapshots) != 0 || w.cli.StaticIPs["keelbox-acme"] != "acme" ||
			w.cli.Called("lightsail delete-instance") || w.cli.Called("lightsail release-static-ip") {
			t.Errorf("%s: exit %d, instance %+v, snapshots %v\n%s", name, code, in, w.cli.Snapshots, out)
		}
		if !strings.Contains(out, "acme is not parked: instance acme was not deleted and runs again at 203.0.113.7. Nothing is lost; try again: keelbox park acme") {
			t.Errorf("%s:\n%s", name, out)
		}
		if _, ok := loadParkMark("acme"); ok {
			t.Errorf("%s: the box is noted as parked", name)
		}
	}
}

// resize lists only what Lightsail can change the instance to, says that
// there is no way back, and replaces the instance under its name and at
// its address.
func TestAWSResize(t *testing.T) {
	w := newAWSWorld(t)
	blob := pinned(t, "203.0.113.7")
	code, out := w.do(t, "resize", options{}, str("\n"))
	if code != 0 || len(w.writes(0)) != 0 {
		t.Fatalf("resize, the size it has: exit %d, %v\n%s", code, w.writes(0), out)
	}
	wantAll(t, "the question", out,
		"Prices are estimates from the Lightsail API for eu-central-1, in US dollars a month before tax, and AWS bills by the hour up to that.",
		"only on a plan at least as large", "acme cannot be made smaller again afterwards. 2 vCPU and 4 GB suit one or two agents.",
		"small_3_0", "2 vCPU, 2 GB, 60 GB disk, 3072 GB transfer, USD 12.00/month; small for agents; the size now",
		"medium_3_0", "large_3_0", "acme is small_3_0 already. Nothing changed.")
	for _, not := range []string{"nano_3_0", "medium_win_3_0", "medium_ipv6_3_0", "medium_2_0"} {
		if strings.Contains(out, not) {
			t.Errorf("the list offers %s:\n%s", not, out)
		}
	}
	// A smaller size is refused before anything changes, with what it can
	// change to.
	code, out = w.do(t, "resize", options{size: "nano_3_0", yes: true}, nil)
	if code != 2 || len(w.writes(0)) != 0 || !strings.Contains(out, `--size "nano_3_0" is not a size acme can change to and keep its disk. It is small_3_0 now and can change to medium_3_0, large_3_0: keelbox resize acme --size medium_3_0`+"\n") {
		t.Errorf("resize to a smaller size: exit %d\n%s", code, out)
	}

	// The go-ahead says what a resize does on Lightsail, and offers no way
	// back, because there is none.
	const warning = "Lightsail cannot change an instance's plan: keelbox replaces the instance with a new one made from a snapshot of its disk. " +
		"The disk grows to the new plan's size, and acme cannot be made smaller again afterwards"
	code, out = w.do(t, "resize", options{size: "medium_3_0"}, str("\n"))
	if code != 1 || len(w.writes(0)) != 0 {
		t.Errorf("Enter at the go-ahead: exit %d, %v", code, w.writes(0))
	}
	wantAll(t, "the go-ahead", flat(out),
		"Resize acme from small_3_0 to medium_3_0: from small_3_0: 2 vCPU, 2 GB, 60 GB disk, 3072 GB transfer, USD 12.00/month; small for agents "+
			"to medium_3_0: 2 vCPU, 4 GB, 80 GB disk, 4096 GB transfer, USD 24.00/month "+
			"costs about USD 12.00 a month more than now "+
			"what happens acme restarts: running sessions, agents, dev servers and containers stop. It is typically back in about 9 minutes, for a box with little on its disk: "+
			"keelbox first saves the disk as a snapshot. Its disk is 60 GB: the more it holds, the longer the snapshot takes. "+
			"If the cloud has not completed it within 1 hour 30 minutes, acme starts again as small_3_0, and the unfinished snapshot stays, billed from when the cloud completes it until it is deleted "+
			"what stays its address and everything on its disk "+
			"warning "+warning+" Resize acme? [y/N] Nothing changed.")
	if strings.Contains(out, "change back") || strings.Contains(out, "--size small_3_0") {
		t.Errorf("the go-ahead offers a way back to a smaller plan:\n%s", out)
	}

	code, out = w.do(t, "resize", options{size: "medium_3_0", yes: true}, nil)
	if code != 0 {
		t.Fatalf("resize: exit %d\n%s", code, out)
	}
	// What a resize does on Lightsail is said with --yes too.
	wantAll(t, "resize --yes", out, "keelbox: note: "+warning+"\n")
	if got := strings.Join(w.writes(0), " "); got != "stop-instance create-instance-snapshot tag-resource delete-instance create-instances-from-snapshot put-instance-public-ports attach-static-ip delete-instance-snapshot" {
		t.Errorf("resize's calls: %s", got)
	}
	in := w.cli.Instances["acme"]
	if len(w.cli.Instances) != 1 || in.Bundle != "medium_3_0" || in.IP != "203.0.113.7" || in.State != "" || len(w.cli.Snapshots) != 0 || w.cli.StaticIPs["keelbox-acme"] != "acme" {
		t.Fatalf("after resize: %+v, snapshots %v, static IPs %v", in, w.cli.Snapshots, w.cli.StaticIPs)
	}
	if len(w.waited) != 1 || w.waited[0] != "203.0.113.7" || len(w.applied) != 1 || pinned(t, "203.0.113.7") != blob {
		t.Errorf("waited %v, applied %v", w.waited, w.applied)
	}
	if data, _ := os.ReadFile(boxConfigPath("acme")); !strings.Contains(string(data), "bundle: medium_3_0") || w.cfg.Target.AWS.Bundle != "medium_3_0" {
		t.Errorf("the config does not say the new size:\n%s", data)
	}
	wantAll(t, "resize", out, "keelbox: shutting acme down\n", "instance acme is off; changing it from small_3_0 to medium_3_0\n",
		"keelbox: saving the disk of instance acme (60 GB) as a snapshot, for up to 1 hour 30 minutes\n", "is complete; deleting instance acme (small_3_0) to create it again as medium_3_0\n",
		"attached static IP keelbox-acme (203.0.113.7)\n", "keelbox: deleted snapshot keelbox-acme-resize-", "set target.aws.bundle: medium_3_0",
		"instance acme is medium_3_0 and running at 203.0.113.7; waiting for SSH\n", "\nacme is medium_3_0 now in ")
	// The disk is beside each size, because here it grew, and there is no
	// way back to offer.
	wantAll(t, "the end of resize", flat(out), resizedWords("medium_3_0: 2 vCPU, 4 GB, 80 GB disk, 4096 GB transfer, USD 24.00/month",
		"small_3_0: 2 vCPU, 2 GB, 60 GB disk, 3072 GB transfer, USD 12.00/month; small for agents",
		"costs about USD 12.00 a month more than before ", "its address and everything on its disk", ""))
	if strings.Contains(out, "change back") {
		t.Errorf("the end of a resize on Lightsail offers a way back:\n%s", out)
	}
	if _, ok := loadParkMark("acme"); ok {
		t.Error("the box is noted as parked after a resize")
	}
}

// The new size cannot be had: the instance is back on the old one, at its
// address, and the config still says the old size.
func TestAWSResizeFailureLeavesTheOldSize(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.FailWith["lightsail create-instances-from-snapshot --bundle-id medium_3_0"] = "no capacity"
	code, out := w.do(t, "resize", options{size: "medium_3_0", yes: true}, nil)
	in := w.cli.Instances["acme"]
	if code != 1 || in == nil || in.Bundle != "small_3_0" || in.IP != "203.0.113.7" || in.State != "" || len(w.cli.Snapshots) != 0 {
		t.Fatalf("exit %d, instance %+v, snapshots %v\n%s", code, in, w.cli.Snapshots, out)
	}
	wantAll(t, "failed resize", out, "keelbox: the size was not changed:", "no capacity", "instance acme was created again as small_3_0\n",
		"keelbox: acme is still small_3_0 and runs again at 203.0.113.7. Try again: keelbox resize acme\n")
	if data, _ := os.ReadFile(boxConfigPath("acme")); !strings.Contains(string(data), "bundle: small_3_0") || len(w.applied) != 0 {
		t.Errorf("config or apply after a failed resize: %v\n%s", w.applied, data)
	}

	// Before the instance is deleted, a failure leaves it untouched.
	w = newAWSWorld(t)
	w.cli.SnapshotFails = true
	code, out = w.do(t, "resize", options{size: "medium_3_0", yes: true}, nil)
	in = w.cli.Instances["acme"]
	if code != 1 || in == nil || in.FromSnapshot != "" || in.State != "" || len(w.cli.Snapshots) != 0 || w.cli.Called("lightsail delete-instance") ||
		!strings.Contains(out, "acme is still small_3_0 and runs again at 203.0.113.7") {
		t.Errorf("failed snapshot: exit %d, instance %+v\n%s", code, in, out)
	}
}

// No instance can be created again: the box is left parked with its
// address, resize says so, and resume brings it back there.
func TestAWSResizeLeavesTheBoxParked(t *testing.T) {
	w := newAWSWorld(t)
	blob := pinned(t, "203.0.113.7")
	w.cli.Fail["lightsail create-instances-from-snapshot"] = "no capacity"
	code, out := w.do(t, "resize", options{size: "medium_3_0", yes: true}, nil)
	if code != 1 || len(w.cli.Instances) != 0 || w.cli.Called("lightsail release-static-ip") || w.cli.Called("lightsail start-instance") {
		t.Fatalf("exit %d, instances %v\n%s", code, w.cli.Instances, out)
	}
	snap := w.snapshot(t)
	if snap.Tags["keelbox-parked"] != "true" || snap.Tags["keelbox-box"] != "acme" {
		t.Errorf("snapshot tags %v", snap.Tags)
	}
	wantAll(t, "resize", out, "keelbox: the size was not changed:", "no capacity",
		"keelbox: acme is parked: snapshot "+snap.Name+" holds its disk. Bring it back: keelbox resume acme\n")
	if strings.Contains(out, "is still small_3_0") {
		t.Errorf("resize says the box still has a server:\n%s", out)
	}
	if mark, ok := loadParkMark("acme"); !ok || mark.Address != "203.0.113.7" || mark.Snapshot != "snapshot "+snap.Name {
		t.Errorf("mark %+v %v", mark, ok)
	}
	if data, _ := os.ReadFile(boxConfigPath("acme")); !strings.Contains(string(data), "bundle: small_3_0") {
		t.Errorf("the config says a size the box never had:\n%s", data)
	}
	if _, _, err := cloudPublic(context.Background(), w.cl, w.cfg, "acme"); err == nil || !strings.Contains(err.Error(), "keelbox resume acme") {
		t.Errorf("a command on the box: %v", err)
	}
	delete(w.cli.Fail, "lightsail create-instances-from-snapshot")
	code, out = w.do(t, "resume", options{}, nil)
	in := w.cli.Instances["acme"]
	if code != 0 || in == nil || in.Bundle != "small_3_0" || in.IP != "203.0.113.7" || len(w.cli.Snapshots) != 0 || w.cli.Called("lightsail allocate-static-ip") {
		t.Fatalf("resume: exit %d, %+v, %v\n%s", code, in, w.cli.Snapshots, out)
	}
	if pinned(t, "203.0.113.7") != blob {
		t.Error("the host keys pinned for the address the box kept were dropped")
	}
	wantAll(t, "resume", out, "using the static IP keelbox-acme (203.0.113.7) the box kept", "acme is back in ")
}

// A resize that stopped after the new instance was up leaves the snapshot
// beside it. Every other command works on the instance, and resume
// finishes: it applies and deletes the snapshot.
func TestAWSInstanceBesideASnapshotOfAResize(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.Snapshots["keelbox-acme-resize-1"] = &awstest.Snapshot{Name: "keelbox-acme-resize-1", From: "acme", Bundle: "nano_3_0", SizeGB: 20, Created: 1794000000,
		Tags: map[string]string{"keelbox": "true", "keelbox-box": "acme", "keelbox-resize": "true", "keelbox-parked": "true", "keelbox-public-ssh": "open"}}
	a, srv, err := cloudPublic(context.Background(), w.cl, w.cfg, "acme")
	if err != nil || a.host != "203.0.113.7" || srv.ref != "instance acme" {
		t.Errorf("a command on the box: %v %v %v", a, srv, err)
	}
	code, out := w.do(t, "resume", options{}, nil)
	if code != 0 || len(w.cli.Snapshots) != 0 || len(w.applied) != 1 || w.cli.Instances["acme"].FromSnapshot != "" || called(w.cli, "create-instances-from-snapshot") != 0 {
		t.Errorf("resume: exit %d, snapshots %v, applied %v\n%s", code, w.cli.Snapshots, w.applied, out)
	}
	wantAll(t, "resume", out, "instance acme exists and snapshot keelbox-acme-resize-1 is still kept: finishing what an earlier park or resume left", "keelbox: deleted snapshot keelbox-acme-resize-1\n")
	// The same with the instance switched off, as a resize leaves it that
	// stopped between the tagging and the deletion.
	w = newAWSWorld(t)
	w.cli.Instances["acme"].State = "stopped"
	w.cli.Snapshots["keelbox-acme-resize-1"] = &awstest.Snapshot{Name: "keelbox-acme-resize-1", From: "acme", Bundle: "small_3_0", SizeGB: 60, Created: 1794000000,
		Tags: map[string]string{"keelbox": "true", "keelbox-box": "acme", "keelbox-resize": "true", "keelbox-parked": "true"}}
	code, out = w.do(t, "resume", options{}, nil)
	if code != 0 || len(w.cli.Snapshots) != 0 || w.cli.Instances["acme"].State != "" || w.cli.Instances["acme"].FromSnapshot != "" {
		t.Errorf("resume with the instance off: exit %d, %+v\n%s", code, w.cli.Instances["acme"], out)
	}
}

func called(cli *awstest.CLI, op string) int {
	n := 0
	for _, c := range cli.Calls() {
		if strings.HasPrefix(c, "lightsail "+op+" ") {
			n++
		}
	}
	return n
}

// Without the cloud-init file on the box a new instance would make new
// host keys: resize and park stop before any change and name the apply.
func TestAWSParkAndResizeNeedTheCloudInitFileOnTheBox(t *testing.T) {
	for _, cmd := range []string{"park", "resize"} {
		w := newAWSWorld(t)
		w.hasFile = false
		code, out := w.do(t, cmd, options{size: "medium_3_0", yes: true}, nil)
		want := "keelbox: nothing changed: acme has no /etc/cloud/cloud.cfg.d/99-keelbox.cfg. Without it a new Lightsail instance makes new SSH host keys, " +
			"which this computer would refuse. Put it there: keelbox apply acme; then: keelbox " + cmd + " acme\n"
		if code != 1 || out != want || len(w.writes(0)) != 0 {
			t.Errorf("%s without the file: exit %d, %v\n%s", cmd, code, w.writes(0), out)
		}
		w.fileErr = errors.New("ssh admin@203.0.113.7: exit status 255: connection timed out")
		code, out = w.do(t, cmd, options{size: "medium_3_0", yes: true}, nil)
		if code != 1 || len(w.writes(0)) != 0 || !strings.Contains(out, "acme could not be asked whether it has /etc/cloud/cloud.cfg.d/99-keelbox.cfg (ssh admin@203.0.113.7: exit status 255: connection timed out). Without it") ||
			!strings.HasSuffix(out, "Put it there: keelbox apply acme; then: keelbox "+cmd+" acme\n") {
			t.Errorf("%s with a box that does not answer: exit %d\n%s", cmd, code, out)
		}
	}
}

// destroy on a parked box deletes every snapshot keelbox made for it and
// a static IP it kept; nothing without the box's tags is touched.
func TestAWSDestroyParkedBox(t *testing.T) {
	w := newAWSWorld(t)
	if code, out := w.do(t, "park", options{yes: true}, nil); code != 0 {
		t.Fatalf("park: exit %d\n%s", code, out)
	}
	parked := w.snapshot(t).Name
	tags := func(extra map[string]string) map[string]string {
		l := map[string]string{"keelbox": "true", "keelbox-box": "acme"}
		for k, v := range extra {
			l[k] = v
		}
		return l
	}
	w.cli.Snapshots["half-done"] = &awstest.Snapshot{Name: "half-done", Tags: tags(map[string]string{"keelbox-parked": "true"}), State: "error"}
	w.cli.Snapshots["of-a-resize"] = &awstest.Snapshot{Name: "of-a-resize", Tags: tags(map[string]string{"keelbox-resize": "true"})}
	w.cli.Snapshots["yours"] = &awstest.Snapshot{Name: "yours", Tags: tags(nil)}
	w.cli.Snapshots["another-box"] = &awstest.Snapshot{Name: "another-box", Tags: map[string]string{"keelbox": "true", "keelbox-box": "other", "keelbox-parked": "true"}}
	w.cli.StaticIPs["keelbox-acme"], w.cli.StaticAddr["keelbox-acme"] = "", "203.0.113.7"
	// Nobody to ask about work nobody can look at: refused, --yes or not.
	code, out := w.do(t, "destroy", options{yes: true}, nil)
	if code != 1 || len(w.cli.Snapshots) != 5 || !strings.Contains(out, "keelbox destroy acme --yes --discard-work") {
		t.Fatalf("destroy without --discard-work: exit %d\n%s", code, out)
	}
	code, out = w.do(t, "destroy", options{yes: true, discardWork: true}, nil)
	if code != 0 {
		t.Fatalf("destroy: exit %d\n%s", code, out)
	}
	if len(w.cli.Snapshots) != 2 || w.cli.Snapshots["yours"] == nil || w.cli.Snapshots["another-box"] == nil || len(w.cli.StaticIPs) != 0 {
		t.Errorf("left: %v, %v", w.cli.Snapshots, w.cli.StaticIPs)
	}
	wantAll(t, "destroy", out, "keelbox: deleted snapshot "+parked+"\n", "keelbox: deleted snapshot half-done\n", "keelbox: deleted snapshot of-a-resize\n",
		"keelbox: released static IP keelbox-acme (203.0.113.7)\n")
	if _, ok := loadParkMark("acme"); ok {
		t.Error("the parked note is still there")
	}
}

// Instances and snapshots without keelbox's tags for the box are never
// changed by the three commands.
func TestAWSParkTouchesOnlyTaggedResources(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.Instances["acme"].Tags = map[string]string{"owner": "sam"}
	w.cli.Snapshots["by-hand"] = &awstest.Snapshot{Name: "by-hand", From: "acme", Tags: map[string]string{"keelbox-parked": "true", "keelbox-box": "acme"}}
	for _, cmd := range []string{"park", "resize", "resume"} {
		code, out := w.do(t, cmd, options{size: "medium_3_0", yes: true}, nil)
		if code != 1 || !strings.Contains(out, "was not created by keelbox") {
			t.Errorf("%s: exit %d\n%s", cmd, code, out)
		}
	}
	if len(w.writes(0)) != 0 {
		t.Errorf("changed something: %v", w.writes(0))
	}
}

// destroy on a box with an instance also deletes a snapshot an
// interrupted park or resize left beside it.
func TestAWSDestroyTakesLeftoverSnapshots(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.Snapshots["of-a-resize"] = &awstest.Snapshot{Name: "of-a-resize", Tags: map[string]string{"keelbox": "true", "keelbox-box": "acme", "keelbox-resize": "true"}}
	w.cli.Snapshots["parked"] = &awstest.Snapshot{Name: "parked", Tags: map[string]string{"keelbox": "true", "keelbox-box": "acme", "keelbox-parked": "true"}}
	w.cli.Snapshots["yours"] = &awstest.Snapshot{Name: "yours", Tags: map[string]string{"keelbox-box": "acme"}}
	code, out := w.do(t, "destroy", options{yes: true, discardWork: true}, nil)
	if code != 0 || len(w.cli.Instances) != 0 || len(w.cli.StaticIPs) != 0 || len(w.cli.Snapshots) != 1 || w.cli.Snapshots["yours"] == nil {
		t.Errorf("exit %d, left %v %v %v\n%s", code, w.cli.Instances, w.cli.StaticIPs, w.cli.Snapshots, out)
	}
	wantAll(t, "destroy", out, "keelbox: deleted instance acme\n", "keelbox: deleted snapshot of-a-resize\n", "keelbox: deleted snapshot parked\n")
}

// Ctrl-C, or the end of the wait, while Lightsail is still making the
// snapshot: Lightsail refuses to delete a pending snapshot, so park leaves
// it at once, starts the instance again and says what stays billed and
// what replaces it. Until Lightsail completes it, park and resize stop
// before any change; the next park then replaces it, and destroy says
// when it can delete it.
func TestAWSParkLeavesASnapshotStillBeingMade(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.SnapshotPolls = 1 << 30
	ctx, cancel := context.WithCancel(context.Background())
	w.ctx = ctx
	time.AfterFunc(50*time.Millisecond, cancel)
	code, out := w.do(t, "park", options{yes: true}, nil)
	w.ctx = nil
	snap := w.snapshot(t)
	in := w.cli.Instances["acme"]
	if code != 1 || in == nil || in.State != "" || w.cli.StaticIPs["keelbox-acme"] != "acme" {
		t.Fatalf("park stopped while the snapshot is pending: exit %d, instance %+v\n%s", code, in, out)
	}
	if got := strings.Join(w.writes(0), " "); got != "stop-instance create-instance-snapshot start-instance" {
		t.Errorf("calls: %s", got)
	}
	if _, ok := loadParkMark("acme"); ok {
		t.Error("the box is noted as parked")
	}
	wantAll(t, "park", out,
		"keelbox: the snapshot was not completed: the wait was interrupted; Lightsail deletes no snapshot before it is complete\n",
		"keelbox: acme is not parked: instance acme was not deleted and runs again at 203.0.113.7. Nothing is lost. Snapshot "+snap.Name+
			" stays, billed from when the cloud completes it until it is deleted. Once it is complete, park again to replace it: keelbox park acme. "+
			"Or delete it: aws lightsail delete-instance-snapshot --instance-snapshot-name "+snap.Name+" --region eu-central-1\n")

	// While it is pending, park and resize change nothing.
	stops := "keelbox: nothing changed: snapshot " + snap.Name + " of acme is still being made. A park or resize that stopped waiting left it, or another computer is taking it now. " +
		"A park or resize now could leave it behind. Its state: aws lightsail get-instance-snapshot --instance-snapshot-name " + snap.Name +
		" --region eu-central-1 --query instanceSnapshot.state. Once complete: keelbox "
	from := len(w.cli.Calls())
	if code, out := w.do(t, "park", options{yes: true}, nil); code != 1 || len(w.writes(from)) != 0 || !strings.Contains(out, stops+"park acme\n") {
		t.Errorf("park beside a pending snapshot: exit %d, %v\n%s", code, w.writes(from), out)
	}
	if code, out := w.do(t, "resize", options{size: "medium_3_0", yes: true}, nil); code != 1 || len(w.writes(from)) != 0 || !strings.Contains(out, stops+"resize acme\n") {
		t.Errorf("resize beside a pending snapshot: exit %d, %v\n%s", code, w.writes(from), out)
	}

	// Once Lightsail completes it, the next park replaces it. It was taken
	// days before.
	w.cli.SnapshotPolls = 0
	delete(w.cli.Snapshots, snap.Name)
	snap.Name = "keelbox-acme-parked-20261216T114543Z"
	w.cli.Snapshots[snap.Name] = snap
	from = len(w.cli.Calls())
	if code, out := w.do(t, "park", options{yes: true}, nil); code != 0 || !strings.Contains(out, "keelbox: deleted snapshot "+snap.Name+"\n") {
		t.Fatalf("park once it is complete: exit %d\n%s", code, out)
	}
	if got := strings.Join(w.writes(from), " "); got != "stop-instance create-instance-snapshot delete-instance release-static-ip delete-instance-snapshot" {
		t.Errorf("park once it is complete, calls: %s", got)
	}
	if s := w.snapshot(t); s.Name == snap.Name {
		t.Errorf("the older snapshot %s was kept", s.Name)
	}
}

// destroy deletes what it can and says when a snapshot still being made
// can be deleted. The box stays, noted as destroyed with snapshots left:
// ls, status --all and forget say so, and keelbox up creates nothing
// beside them. The next destroy deletes those snapshots, and only those,
// without asking again, and ends as any destroy does once none is left.
func TestAWSDestroyBesideASnapshotStillBeingMade(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.SnapshotPolls = 1 << 30
	parked := "keelbox-acme-parked-20261216T114543Z"
	w.cli.Snapshots[parked] = &awstest.Snapshot{Name: parked, Tags: map[string]string{"keelbox": "true", "keelbox-box": "acme", "keelbox-parked": "true"}}
	code, out := w.do(t, "destroy", options{yes: true, discardWork: true}, nil)
	if code != 1 || len(w.cli.Instances) != 0 || len(w.cli.Snapshots) != 1 || w.cli.Called("lightsail delete-instance-snapshot") {
		t.Errorf("exit %d, left %v %v\n%s", code, w.cli.Instances, w.cli.Snapshots, out)
	}
	wantAll(t, "destroy", out, "keelbox: deleted instance acme\n",
		"Lightsail is still making snapshot "+parked+" and deletes no snapshot before it is complete. It is billed from when it is complete until it is deleted. Once complete: keelbox destroy acme\n")
	m, ok := loadDestroyedMark("acme")
	if !ok || !m.Left || !isRegistered("acme") {
		t.Fatalf("noted %+v, %v; registered %v", m, ok, isRegistered("acme"))
	}
	left := "server destroyed " + day(m.At) + "; snapshots left: keelbox destroy acme"
	if got := listRow("acme").status; got != left {
		t.Errorf("ls: %q", got)
	}
	if got := fetchStatusAllRow(context.Background(), "acme"); got.Error != left || got.Reach != reachDestroyed {
		t.Errorf("status --all: %+v", got)
	}
	if plan := forgetPlanFor("acme", w.cfg); !strings.Contains(plan.stays, "Snapshots of its disk that keelbox destroy left on "+day(m.At)+" stay in the cloud and are billed") {
		t.Errorf("forget: %+v", plan)
	}
	var cout bytes.Buffer
	if code := cloudCreate(context.Background(), w.cl, w.cfg, options{configFile: boxConfigPath("acme")}, t.Logf, &cout, &cout); code != 1 ||
		w.cli.Called("lightsail create-instances") || !strings.HasSuffix(cout.String(), "Delete them first: keelbox destroy acme\n") {
		t.Errorf("create beside them: exit %d\n%s", code, cout.String())
	}

	// Run again while it is pending, beside a resize's snapshot also still
	// being made: the same, for both, no question and no error about the
	// instance. A snapshot of the box taken after that destroy is not
	// what it left, and is not touched.
	resize := "keelbox-acme-resize-20261216T120000Z"
	w.cli.Snapshots[resize] = &awstest.Snapshot{Name: resize, Tags: map[string]string{"keelbox": "true", "keelbox-box": "acme", "keelbox-resize": "true"}}
	newer := "keelbox-acme-parked-29990101T000000Z"
	w.cli.Snapshots[newer] = &awstest.Snapshot{Name: newer, State: "available", Created: m.At.Add(time.Hour).Unix(), Tags: map[string]string{"keelbox": "true", "keelbox-box": "acme", "keelbox-resize": "true"}}
	code, out = w.do(t, "destroy", options{}, nil)
	if code != 1 || len(w.cli.Snapshots) != 3 || strings.Contains(out, "no Lightsail instance") || strings.Contains(out, "?") ||
		!strings.Contains(out, "Lightsail is still making snapshots ") || !strings.Contains(out, resize) ||
		!strings.HasSuffix(out, "Each is billed from when it is complete until it is deleted. Once complete: keelbox destroy acme\n") {
		t.Errorf("destroy again while pending: exit %d, left %v\n%s", code, w.cli.Snapshots, out)
	}
	if m2, _ := loadDestroyedMark("acme"); !m2.Left || !m2.At.Equal(m.At) {
		t.Errorf("noted %+v after a destroy that left them again", m2)
	}

	// Once complete, the next destroy deletes them and ends as any destroy.
	w.cli.SnapshotPolls = 0
	code, out = w.do(t, "destroy", options{}, nil)
	if code != 0 || len(w.cli.Snapshots) != 1 || w.cli.Snapshots[newer] == nil || strings.Contains(out, "parked since") {
		t.Errorf("destroy once complete: exit %d, left %v\n%s", code, w.cli.Snapshots, out)
	}
	wantAll(t, "destroy", out, "keelbox: deleted snapshot "+parked+"\n", "keelbox: deleted snapshot "+resize+"\n")
	if m3, ok := loadDestroyedMark("acme"); !ok || m3.Left || !isRegistered("acme") {
		t.Errorf("after the last destroy: noted %+v, %v", m3, ok)
	}
	if got := listRow("acme").status; got != "server destroyed "+day(m.At)+": keelbox up acme or keelbox forget acme" {
		t.Errorf("ls after the last destroy: %q", got)
	}
}

// A destroy of a parked box that deletes the parked snapshot but leaves
// another still being made ends as above: noted, exit 1, and finished by
// the next destroy without the parked box's questions.
func TestAWSDestroyParkedBoxBesideASnapshotStillBeingMade(t *testing.T) {
	w := newAWSWorld(t)
	if code, out := w.do(t, "park", options{yes: true}, nil); code != 0 {
		t.Fatalf("park: exit %d\n%s", code, out)
	}
	resize := "keelbox-acme-resize-20261216T120000Z"
	pending := &awstest.Snapshot{Name: resize, State: "pending", Tags: map[string]string{"keelbox": "true", "keelbox-box": "acme", "keelbox-resize": "true"}}
	w.cli.Snapshots[resize] = pending
	code, out := w.do(t, "destroy", options{yes: true, discardWork: true}, nil)
	if code != 1 || len(w.cli.Snapshots) != 1 || w.cli.Snapshots[resize] == nil || len(w.cli.StaticIPs) != 0 ||
		!strings.HasSuffix(out, "It is billed from when it is complete until it is deleted. Once complete: keelbox destroy acme\n") {
		t.Fatalf("destroy: exit %d, left %v %v\n%s", code, w.cli.Snapshots, w.cli.StaticIPs, out)
	}
	if m, ok := loadDestroyedMark("acme"); !ok || !m.Left {
		t.Errorf("noted %+v, %v", m, ok)
	}
	if _, ok := loadParkMark("acme"); ok {
		t.Error("the box is still noted as parked")
	}
	if code, out := w.do(t, "destroy", options{}, nil); code != 1 || strings.Contains(out, "parked since") || !strings.Contains(out, "Once complete: keelbox destroy acme\n") {
		t.Errorf("destroy while still pending: exit %d\n%s", code, out)
	}
	pending.State = ""
	if code, out := w.do(t, "destroy", options{}, nil); code != 0 || len(w.cli.Snapshots) != 0 {
		t.Errorf("destroy once complete: exit %d, left %v\n%s", code, w.cli.Snapshots, out)
	}
	if m, ok := loadDestroyedMark("acme"); !ok || m.Left {
		t.Errorf("after the last destroy: noted %+v, %v", m, ok)
	}
}

// leavesSnapshots is a cloud whose destroy deletes the server and then
// fails to delete a snapshot that is complete.
type leavesSnapshots struct{ cloud }

func (l leavesSnapshots) destroy(ctx context.Context, srv *cloudServer, logf func(string, ...any)) error {
	if err := l.cloud.destroy(ctx, srv, logf); err != nil {
		return err
	}
	return &errSnapshotsLeft{msg: "a snapshot of acme could not be deleted: AccessDenied. It is billed until it is"}
}

// A snapshot that could not be deleted is noted as one still being made
// is, and the command that finishes the destroy names the box as the
// command line did: here, by its config file.
func TestAWSDestroyThatCouldNotDeleteASnapshot(t *testing.T) {
	w := newAWSWorld(t)
	w.cl = leavesSnapshots{w.cl}
	file := filepath.Join(t.TempDir(), "acme.yaml")
	code, out := w.do(t, "destroy", options{yes: true, discardWork: true, configFile: file}, nil)
	if code != 1 || len(w.cli.Instances) != 0 || !strings.HasSuffix(out, "keelbox: a snapshot of acme could not be deleted: AccessDenied. It is billed until it is: keelbox destroy "+file+"\n") {
		t.Errorf("exit %d\n%s", code, out)
	}
	if m, ok := loadDestroyedMark("acme"); !ok || !m.Left {
		t.Errorf("noted %+v, %v", m, ok)
	}
}

// The card before park's question gives the size of a large disk and the
// longest keelbox waits for its snapshot, worked out from that size.
func TestAWSParkCardGivesALargeDiskItsWait(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.Instances["acme"].DiskGB = 320
	code, out := w.do(t, "park", options{}, str("\n"))
	if code != 1 || len(w.writes(0)) != 0 {
		t.Fatalf("park, declined: exit %d, %v\n%s", code, w.writes(0), out)
	}
	wantAll(t, "the card", flat(out), "takes typically 2 minutes to park and 1 to 2 minutes to resume, for a box with little on its disk. "+
		"Its disk is 320 GB: the more it holds, the longer the snapshot takes. If the cloud has not completed it within 5 hours 50 minutes, acme starts again, "+
		"and the unfinished snapshot stays, billed from when the cloud completes it until it is deleted ")
}

// leftBehind is a cloud whose snapshot and resize stop with a snapshot
// left that the cloud is still making, and whose start fails with
// startErr when it is set.
type leftBehind struct {
	cloud
	left     *errSnapshotLeft
	startErr error
}

func (l leftBehind) snapshot(context.Context, *cloudServer, func(string, ...any)) (*cloudParked, error) {
	return nil, l.left
}

func (l leftBehind) resize(context.Context, *cloudServer, string, func(string, ...any)) (*cloudServer, error) {
	return nil, l.left
}

func (l leftBehind) start(ctx context.Context, srv *cloudServer) (*cloudServer, error) {
	if l.startErr != nil {
		return nil, l.startErr
	}
	return l.cloud.start(ctx, srv)
}

var resizeLeft = &errSnapshotLeft{ref: "snapshot keelbox-acme-resize-20261216T114543Z",
	fix: "aws lightsail delete-instance-snapshot --instance-snapshot-name keelbox-acme-resize-20261216T114543Z --region eu-central-1",
	why: "snapshot keelbox-acme-resize-20261216T114543Z is not complete after 1 hour 30 minutes, the longest keelbox waits for a disk of 60 GB; Lightsail deletes no snapshot before it is complete"}

// A Lightsail resize that stops waiting for its snapshot returns it as
// left behind; resize starts the instance again at its old size, gives
// the command that deletes the snapshot, and says when to try again.
func TestAWSResizeLeavesASnapshotStillBeingMade(t *testing.T) {
	w := newAWSWorld(t)
	srv, err := w.cl.find(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := w.cl.stop(context.Background(), srv, t.Logf); err != nil {
		t.Fatal(err)
	}
	// The provider's error becomes one the commands know.
	w.cli.SnapshotPolls = 1 << 30
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err = w.cl.resize(ctx, srv, "medium_3_0", t.Logf)
	var left *errSnapshotLeft
	if !errors.As(err, &left) || !errors.Is(err, context.Canceled) || !strings.HasPrefix(left.ref, "snapshot keelbox-acme-resize-") ||
		left.fix != "aws lightsail delete-instance-snapshot --instance-snapshot-name "+strings.TrimPrefix(left.ref, "snapshot ")+" --region eu-central-1" ||
		err.Error() != "the wait was interrupted; Lightsail deletes no snapshot before it is complete" {
		t.Fatalf("resize stopped while its snapshot is pending: %v", err)
	}
	if w.cli.Called("lightsail delete-instance-snapshot") || w.cli.Called("lightsail delete-instance") {
		t.Errorf("calls: %v", w.cli.Calls())
	}

	// What resize says.
	w = newAWSWorld(t)
	w.cl = leftBehind{cloud: w.cl, left: resizeLeft}
	code, out := w.do(t, "resize", options{size: "medium_3_0", yes: true}, nil)
	in := w.cli.Instances["acme"]
	if code != 1 || in == nil || in.State != "" || in.Bundle != "small_3_0" || w.cli.Called("lightsail delete-instance-snapshot") {
		t.Fatalf("exit %d, instance %+v\n%s", code, in, out)
	}
	wantAll(t, "resize", out,
		"keelbox: the size was not changed: "+resizeLeft.why+"\n",
		"keelbox: Snapshot keelbox-acme-resize-20261216T114543Z stays, billed from when the cloud completes it until it is deleted. Delete it once it is complete: "+resizeLeft.fix+"\n",
		"keelbox: acme is still small_3_0 and runs again at 203.0.113.7. Once snapshot keelbox-acme-resize-20261216T114543Z is complete, try again: keelbox resize acme\n")
}

// Ctrl-C during the wait for a resize's snapshot ends it, as at park: the
// instance starts again at its old size, and the snapshot is left and
// named with the command that deletes it.
func TestAWSResizeInterruptedDuringTheSnapshotWait(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.SnapshotPolls = 1 << 30
	ctx, cancel := context.WithCancel(context.Background())
	w.ctx = ctx
	time.AfterFunc(50*time.Millisecond, cancel)
	code, out := w.do(t, "resize", options{size: "medium_3_0", yes: true}, nil)
	w.ctx = nil
	snap := w.snapshot(t)
	in := w.cli.Instances["acme"]
	if code != 1 || in == nil || in.State != "" || in.Bundle != "small_3_0" || snap.Tags["keelbox-resize"] != "true" ||
		w.cli.Called("lightsail delete-instance-snapshot") || w.cli.Called("lightsail delete-instance") {
		t.Fatalf("resize interrupted during the snapshot wait: exit %d, instance %+v, snapshot %+v\n%s", code, in, snap, out)
	}
	fix := "aws lightsail delete-instance-snapshot --instance-snapshot-name " + snap.Name + " --region eu-central-1"
	wantAll(t, "resize", out,
		"keelbox: the size was not changed: the wait was interrupted; Lightsail deletes no snapshot before it is complete\n",
		"keelbox: Snapshot "+snap.Name+" stays, billed from when the cloud completes it until it is deleted. Delete it once it is complete: "+fix+"\n",
		"keelbox: acme is still small_3_0 and runs again at 203.0.113.7. Once snapshot "+snap.Name+" is complete, try again: keelbox resize acme\n")
}

// An AWS box this computer destroyed, with nothing left of it, is not
// taken for one with leftovers: destroy says there is no instance.
func TestAWSDestroyedBoxWithNothingLeft(t *testing.T) {
	w := newAWSWorld(t)
	if code, out := w.do(t, "destroy", options{yes: true, discardWork: true}, nil); code != 0 {
		t.Fatalf("destroy: exit %d\n%s", code, out)
	}
	if _, ok := loadDestroyedMark("acme"); !ok {
		t.Fatal("the box is not noted as destroyed")
	}
	code, out := w.do(t, "destroy", options{}, nil)
	if code != 1 || strings.Contains(out, "deleted what the destroy") || !strings.Contains(out, "no Lightsail instance") {
		t.Errorf("destroy again: exit %d\n%s", code, out)
	}
}

// cancelledAtCreate is a cloud whose snapshot is cancelled at the create
// and whose clean-up then fails, as aws.ParkSnapshot reports it.
type cancelledAtCreate struct{ cloud }

const cancelledName = "keelbox-acme-parked-20261216T114543Z"
const cancelledFix = "aws lightsail delete-instance-snapshot --instance-snapshot-name " + cancelledName + " --region eu-central-1"

func (c cancelledAtCreate) snapshot(context.Context, *cloudServer, func(string, ...any)) (*cloudParked, error) {
	return nil, unfinished(fmt.Errorf("%w (and the unfinished snapshot %s could not be deleted: throttled; delete it: %s)", context.Canceled, cancelledName, cancelledFix))
}

// Ctrl-C at the create, with a snapshot keelbox then could not delete:
// park says it was interrupted and keeps the name and the command.
func TestAWSParkCancelledAtTheCreateAndNotDeleted(t *testing.T) {
	w := newAWSWorld(t)
	w.cl = cancelledAtCreate{w.cl}
	code, out := w.do(t, "park", options{yes: true}, nil)
	if code != 1 || w.cli.Instances["acme"].State != "" {
		t.Fatalf("exit %d\n%s", code, out)
	}
	wantAll(t, "park", out, "keelbox: the snapshot was not completed: it was interrupted (and the unfinished snapshot "+cancelledName+
		" could not be deleted: throttled; delete it: "+cancelledFix+")")
	if unfinished(context.Canceled).Error() != "it was interrupted" {
		t.Errorf("a bare cancel: %v", unfinished(context.Canceled))
	}
}

// When the server cannot be started again after park left a snapshot
// behind, park says both, and ends with the command that starts it.
func TestAWSParkLeftASnapshotAndCouldNotStart(t *testing.T) {
	w := newAWSWorld(t)
	left := &errSnapshotLeft{ref: "snapshot keelbox-acme-parked-20261216T114543Z", fix: "aws lightsail delete-instance-snapshot --instance-snapshot-name keelbox-acme-parked-20261216T114543Z --region eu-central-1",
		why: "the wait was interrupted; Lightsail deletes no snapshot before it is complete"}
	w.cl = leftBehind{cloud: w.cl, left: left, startErr: errors.New("no capacity")}
	code, out := w.do(t, "park", options{yes: true}, nil)
	if code != 1 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	wantAll(t, "park", out,
		"keelbox: the snapshot was not completed: the wait was interrupted; Lightsail deletes no snapshot before it is complete\n",
		"keelbox: Snapshot keelbox-acme-parked-20261216T114543Z stays, billed from when the cloud completes it until it is deleted. Once it is complete, park again to replace it: keelbox park acme. Or delete it: "+left.fix+"\n",
		"keelbox: acme is not parked and not deleted, but starting it again failed: no capacity. Start it: keelbox resume acme\n")
	if !strings.HasSuffix(out, "Start it: keelbox resume acme\n") {
		t.Errorf("does not end with the fix:\n%s", out)
	}
}

// Where the cloud does not report the disk's size, the card says what a
// fuller disk means without one.
func TestParkTakesWithoutADiskSize(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.Instances["acme"].DiskGB = 0
	srv, err := w.cl.find(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := "typically 2 minutes to park and 1 to 2 minutes to resume, for a box with little on its disk. The more its disk holds, the longer the snapshot takes. " +
		"If the cloud has not completed it within 45 minutes, acme starts again, and the unfinished snapshot stays, billed from when the cloud completes it until it is deleted"
	if got := parkTakes(w.cl, srv, "acme"); got != want {
		t.Errorf("parkTakes:\n got %s\nwant %s", got, want)
	}
}

// Two snapshots still being made are named together, each with the
// command that shows its state.
func TestAWSParkBesideTwoSnapshotsStillBeingMade(t *testing.T) {
	w := newAWSWorld(t)
	w.cli.SnapshotPolls = 1 << 30
	tags := map[string]string{"keelbox": "true", "keelbox-box": "acme", "keelbox-parked": "true"}
	for _, n := range []string{"keelbox-acme-parked-20261216T114543Z", "keelbox-acme-parked-20261218T090000Z"} {
		w.cli.Snapshots[n] = &awstest.Snapshot{Name: n, Tags: tags}
	}
	code, out := w.do(t, "park", options{yes: true}, nil)
	state := func(n string) string {
		return "aws lightsail get-instance-snapshot --instance-snapshot-name " + n + " --region eu-central-1 --query instanceSnapshot.state"
	}
	if code != 1 || len(w.writes(0)) != 0 || !strings.Contains(out, "keelbox: nothing changed: snapshot keelbox-acme-parked-20261216T114543Z and snapshot keelbox-acme-parked-20261218T090000Z of acme are still being made. "+
		"A park or resize that stopped waiting left them, or another computer is taking them now. A park or resize now could leave them behind. "+
		"Their states: "+state("keelbox-acme-parked-20261216T114543Z")+"; "+state("keelbox-acme-parked-20261218T090000Z")+". Once complete: keelbox park acme\n") {
		t.Errorf("exit %d, %v\n%s", code, w.writes(0), out)
	}
	// One list of the snapshots serves the parked one and those under way.
	lists := 0
	for _, c := range w.cli.Calls() {
		if strings.HasPrefix(c, "lightsail get-instance-snapshots") {
			lists++
		}
	}
	if lists != 1 {
		t.Errorf("the snapshots were listed %d times", lists)
	}
}

// unlisted is a cloud whose snapshots under way cannot be listed.
type unlisted struct{ cloud }

func (unlisted) underWay(context.Context) ([]pendingSnapshot, error) {
	return nil, errors.New("listing snapshots: throttled")
}

// When the snapshots under way cannot be listed, park and resize stop
// before any change.
func TestParkAndResizeStopWhenSnapshotsCannotBeListed(t *testing.T) {
	w := newAWSWorld(t)
	w.cl = unlisted{w.cl}
	for _, c := range []struct {
		cmd string
		o   options
	}{{"park", options{yes: true}}, {"resize", options{size: "medium_3_0", yes: true}}} {
		from := len(w.cli.Calls())
		if code, out := w.do(t, c.cmd, c.o, nil); code != 1 || len(w.writes(from)) != 0 || !strings.Contains(out, "keelbox: nothing changed: the snapshots of acme still being made could not be listed: listing snapshots: throttled. Try again: keelbox "+c.cmd+" acme\n") {
			t.Errorf("%s: exit %d, %v\n%s", c.cmd, code, w.writes(from), out)
		}
	}
}

// expires is a cloud whose snapshot wait runs out while the AWS CLI's
// sign-in expires, as a wait of hours can.
type expires struct {
	cloud
	cli  *awstest.CLI
	left error
}

func (e expires) snapshot(context.Context, *cloudServer, func(string, ...any)) (*cloudParked, error) {
	e.cli.SignedIn = false
	return nil, e.left
}

// Park's wait runs out with the snapshot still pending, and the sign-in
// has expired meanwhile: park names the snapshot left, and the instance it
// cannot start, with how to sign in and the command that starts it.
func TestAWSParkWaitRunsOutAndTheSignInExpired(t *testing.T) {
	w := newAWSWorld(t)
	name := "keelbox-acme-parked-20261216T114543Z"
	fix := "aws lightsail delete-instance-snapshot --instance-snapshot-name " + name + " --region eu-central-1"
	left := unfinished(&aws.Unfinished{Name: name, Fix: fix,
		Cause: errors.New("snapshot " + name + " is not complete after 1 hour 30 minutes, the longest keelbox waits for a disk of 60 GB")})
	w.cl = expires{cloud: w.cl, cli: w.cli, left: left}
	code, out := w.do(t, "park", options{yes: true}, nil)
	if code != 1 || w.cli.Instances["acme"].State != "stopped" {
		t.Fatalf("exit %d, instance %+v\n%s", code, w.cli.Instances["acme"], out)
	}
	wantAll(t, "park", out,
		"keelbox: the snapshot was not completed: snapshot "+name+" is not complete after 1 hour 30 minutes, the longest keelbox waits for a disk of 60 GB; Lightsail deletes no snapshot before it is complete\n",
		"keelbox: Snapshot "+name+" stays, billed from when the cloud completes it until it is deleted. Once it is complete, park again to replace it: keelbox park acme. Or delete it: "+fix+"\n",
		"starting it again failed: not signed in to AWS with the default profile",
		"Sign in with one of: aws login; aws sso login (after aws configure sso); aws configure (access keys). Start it: keelbox resume acme\n")
}
