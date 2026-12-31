package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
)

// No command sent to this stand-in runs. Only the local ssh client writes
// its diagnostics to -E. A command on the box can write the same words to
// stderr and exit 255, even after starting an apply.
const upSSHStub = `#!/bin/sh
d=$KB_SSH_STUB
log=/dev/stderr
control=none
while [ $# -gt 0 ]; do
  case "$1" in
    -G|-O) exit 0 ;;
    -E) log=$2; shift ;;
    -o) case "$2" in ControlPath=*) control=${2#ControlPath=} ;; esac; shift ;;
    -p|-i) shift ;;
    --) shift; break ;;
    *@*) user=${1%%@*} ;;
  esac
  shift
done
case "$1" in
  *"/etc/os-release"*) step=inspect ;;
  "uname -m") step=arch ;;
  "mktemp -d") step=stage ;;
  *"plan --impact"*) step=review ;;
  *"keelbox status "*|*"keelbox doctor "*) step=report ;;
  *"keelbox network --open"*) exit 73 ;;
  *"keelbox network "*) echo '{"box":"lab","outbound":"internet-only","drift":true}'; exit 0 ;;
  *"KEELBOX_DETACH=1"*) step=apply ;;
  *"is-active"*) step=state ;;
  *"MainPID"*) step=follow ;;
  *"public-ssh.json"*) step=public ;;
  *"tailscale status"*'grep -q'*) step=signin ;;
  *"tailscale status"*) step=tailnet ;;
  *"auth status"*|*"login status"*) step=agent ;;
  *) echo "Unexpected command" >&2; exit 97 ;;
esac
case "$KB_REJOIN/$step" in
  state/state) echo '1762696862 20261230-010101-abcd active'; exit 0 ;;
  launch/apply) echo 'keelbox-run: running 20261230-010101-abcd'; exit 0 ;;
esac
[ ! -f "$d/signed" ] || step=last-$step
if [ "$step" = last-state ] && [ -f "$d/launched" ]; then step=last-clock; fi
echo "$user $step $control" >> "$d/calls"
refused="ssh: connect to host 192.0.2.10 port 22: Connection refused"
if [ "$step" = "$KB_STEP" ]; then
  case "$KB_ERROR" in
    started) echo 'keelbox-run: started 20261230-010101-abcd'; echo "$refused" >&2; exit 255 ;;
    remote) echo "$refused" >&2; exit 255 ;;
    lost) echo 'Connection to 192.0.2.10 lost.' >> "$log"; exit 255 ;;
    key) echo 'Permission denied (publickey).' >> "$log"; exit 255 ;;
    timeout) echo 'ssh: connect to host 192.0.2.10 port 22: Connection timed out' >> "$log"; exit 255 ;;
    always) echo "$refused" >> "$log"; exit 255 ;;
    once) if [ ! -f "$d/refused" ]; then touch "$d/refused"; echo "$refused" >> "$log"; exit 255; fi ;;
  esac
fi
case "${step#last-}" in
  inspect) printf 'os=ubuntu 24.04\nhostname=lab\nuser=ubuntu\nsudo=yes\n' ;;
  arch) echo x86_64 ;;
  stage) echo /tmp/fake ;;
  review) echo '{"impact":1,"box":"lab","first_apply":true}' ;;
  apply) [ "$step" != last-apply ] || touch "$d/launched"; echo 'keelbox-run: started 20261230-010101-abcd' ;;
  state|clock) echo '1762696862 - -' ;;
  follow) echo '{"kind":"end","result":"ok","code":0}' ;;
  public) echo '{"state":"open","ports":[22]}' ;;
  tailnet) echo '{"BackendState":"Stopped"}' ;;
  signin) touch "$d/signed"; exit 1 ;;
esac
`

type stopOnWait struct {
	bytes.Buffer
	cancel   context.CancelFunc
	waitedAt time.Time
}

func (w *stopOnWait) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("refused a new")) {
		w.waitedAt = time.Now()
		if w.cancel != nil {
			w.cancel()
		}
	}
	return w.Buffer.Write(b)
}

func TestUpSSHRefused(t *testing.T) {
	old := quietFor
	t.Cleanup(func() { quietFor = old })
	for _, tc := range []struct {
		name, step, failure string
		code, waits, tries  int
	}{
		{"after port and key scan", "inspect", "once", 0, 1, 2},
		{"after key scan alone", "state", "always", 1, 1, 2},
		{"after handover", "public", "once", 0, 1, 2},
		{"sign-in", "signin", "once", 0, 1, 2},
		{"last apply", "last-arch", "once", 0, 1, 2},
		{"launch", "last-apply", "once", 0, 1, 2},
		{"state still refused", "last-state", "always", 1, 1, 2},
		{"interrupted state check", "last-state", "cancel", exitInterrupted, 1, 1},
		{"interrupted after launch", "last-clock", "cancel", exitInterrupted, 1, 1},
		{"interrupted sign-in check", "signin", "cancel", exitInterrupted, 1, 1},
		{"interrupted final check", "last-tailnet", "cancel", exitInterrupted, 1, 1},
		{"first contact", "", "", 2, 0, 0},
		{"still refused", "last-arch", "always", 1, 1, 2},
		{"interrupted", "last-arch", "cancel", exitInterrupted, 1, 1},
		{"apply started", "last-apply", "started", 1, 0, 1},
		{"remote stderr", "last-arch", "remote", 1, 0, 1},
		{"connection lost", "last-arch", "lost", 1, 0, 1},
		{"authentication", "last-arch", "key", 1, 0, 1},
		{"timed out", "last-arch", "timeout", 1, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolate(t)
			key := laptopKey(t, home)
			stub := stubSSH(t)
			stub.write("ssh", upSSHStub, 0700)
			stub.write("scp", "#!/bin/sh\nexit 0\n", 0700)
			stub.write("ssh-keyscan", "#!/bin/sh\necho ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKeelbox\n", 0700)
			portAnswers(t, nil)
			if tc.step == "state" {
				// A config written by hand skips the wizard's port probe.
				register(t, config.Starter{Box: "lab", Provider: viaSSH, SSHHost: "192.0.2.10", HostKey: hostKeyFP, Keys: []string{labKey}})
			}
			if tc.step == "" {
				portAnswers(t, errors.New("connect: connection refused"))
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var out stopOnWait
			quietFor = 20 * time.Millisecond
			t.Setenv("KB_STEP", tc.step)
			t.Setenv("KB_ERROR", tc.failure)
			if tc.failure == "cancel" {
				quietFor = time.Second
				out.cancel = cancel
				t.Setenv("KB_ERROR", "always")
			}
			o, pos, err := parse("up", []string{"lab", "--provider", "ssh", "--host", "192.0.2.10", "--ssh-user", "ubuntu",
				"--host-key", hostKeyFP, "--ssh-key", key, "--outbound", "open", "--skip-sign-in", "--yes", "--git-name", "", "--git-email", ""}, &out)
			if err != nil {
				t.Fatal(err)
			}
			code := cmdUp(ctx, o, pos, prompt.New(strings.NewReader(""), &out, false), realRunner{}, &out, &out)
			elapsed := time.Since(out.waitedAt)
			calls, _ := os.ReadFile(filepath.Join(stub.dir, "calls"))
			if code != tc.code || strings.Count(out.String(), "refused a new") != tc.waits || strings.Count(string(calls), " "+tc.step+" ") != tc.tries {
				t.Fatalf("Exit %d.\n%s\n%s", code, calls, out.String())
			}
			if tc.failure == "cancel" && elapsed >= quietFor || tc.failure == "once" && elapsed < quietFor {
				t.Errorf("The wait took %s.", elapsed)
			}
			if tc.failure == "always" || tc.step == "" {
				if !strings.Contains(out.String(), "refuses SSH on port 22") || !strings.Contains(out.String(), "wait 35 seconds and try again") {
					t.Errorf("Missing advice.\n%s", out.String())
				}
			}
			if tc.step == "last-clock" {
				if _, ok := loadRunNote("lab"); !ok || strings.Contains(string(calls), "last-follow") {
					t.Errorf("The interrupted apply should be left for the next up.\n%s", calls)
				}
			}
			if tc.step == "inspect" {
				checkUpConnections(t, string(calls))
				// Start a new command with no in-memory contact from up.
				t.Setenv("KB_STEP", "last-state")
				_ = os.Remove(filepath.Join(stub.dir, "refused"))
				_ = os.Remove(filepath.Join(stub.dir, "launched"))
				if code, _, msg := run("apply", "lab"); code != 0 || strings.Count(msg, "refused a new") != 1 {
					t.Errorf("Apply immediately after up: exit %d, %s", code, msg)
				}
			}
			if tc.code == 0 && (!saysSetUp(out.String(), "lab") || strings.Contains(out.String(), "not checked")) {
				t.Errorf("Setup did not finish.\n%s", out.String())
			}
		})
	}
}

// The two state reads and launch use one login per apply. The follower,
// the next login after setup and the public SSH checks must start afresh.
func checkUpConnections(t *testing.T, calls string) {
	t.Helper()
	var paths []string
	for line := range strings.Lines(calls) {
		f := strings.Fields(line)
		switch f[1] {
		case "state", "last-state", "last-clock", "apply", "last-apply", "last-agent":
			paths = append(paths, f[2])
		case "follow", "last-follow", "public", "last-public":
			if f[2] != "none" {
				t.Errorf("%s used an earlier connection.", line)
			}
		}
	}
	// Bootstrap, admin, three agent checks, final admin apply.
	if len(paths) != 12 {
		t.Fatalf("Unexpected SSH commands.\n%s", calls)
	}
	seen := map[string]bool{"none": true}
	for i := 0; i < len(paths); i += 3 {
		if seen[paths[i]] || paths[i] != paths[i+1] || paths[i] != paths[i+2] {
			t.Errorf("Expected a separate shared connection for each group.\n%s", calls)
			break
		}
		seen[paths[i]] = true
	}
}

func TestSSHRetryOnlyForTheSameAddressAndPort(t *testing.T) {
	isolate(t)
	stub := stubSSH(t)
	stub.write("ssh", upSSHStub, 0700)
	t.Setenv("KB_STEP", "stage")
	t.Setenv("KB_ERROR", "always")
	var notices bytes.Buffer
	ctx := provider.WithSSHRetry(t.Context(), time.Millisecond, &notices)
	s := &provider.SSH{Host: "192.0.2.10", Port: 22, User: "ubuntu"}
	for _, a := range []addr{{"192.0.2.11", 22}, {"192.0.2.10", 2222}, {"192.0.2.10", 22}} {
		other := *s
		other.Host, other.Port = a.host, a.port
		if _, err := other.Output(ctx, "uname -m"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.As("admin").Output(ctx, "mktemp -d"); !errors.Is(err, provider.ErrSSHRefused) {
			t.Fatalf("Expected a refusal, got %v.", err)
		}
		if waited := notices.Len() != 0; waited != (a.host == s.Host && a.port == s.Port) {
			t.Fatalf("After connecting to %s, waited %t.", a, waited)
		}
	}
	// A second check in doctor should not wait again for a port still down.
	if _, err := s.Output(ctx, "mktemp -d"); !errors.Is(err, provider.ErrSSHRefused) || strings.Count(notices.String(), "refused a new") != 1 {
		t.Fatalf("Repeated refusal: %v, %s", err, notices.String())
	}
}

func TestBoxSSHRetry(t *testing.T) {
	old := quietFor
	quietFor = time.Millisecond
	t.Cleanup(func() { quietFor = old })
	for _, tc := range []struct {
		cmd, contact, step, failure string
		code, waits                 int
	}{
		{"apply", "recent", "state", "once", 0, 1},
		{"apply", "recent", "state", "always", 1, 1},
		{"apply", "recent", "apply", "remote", 1, 0},
		{"apply", "none", "arch", "once", 0, 1},
		{"doctor", "recent", "arch", "once", 0, 1},
		{"doctor", "none", "stage", "once", 0, 1},
		{"status", "recent", "arch", "once", 0, 1},
		{"status", "none", "stage", "once", 0, 1},
		{"status", "none", "arch", "always", 1, 0},
		{"status", "expired", "arch", "always", 1, 0},
		{"status", "future", "arch", "always", 1, 0},
		{"status", "other port", "arch", "always", 1, 0},
		{"status", "other host", "arch", "always", 1, 0},
		{"status", "recent", "arch", "timeout", 1, 0},
		{"status", "recent", "arch", "key", 1, 0},
	} {
		t.Run(strings.Join([]string{tc.cmd, tc.contact, tc.step, tc.failure}, "/"), func(t *testing.T) {
			cfg := setUpBox(t)
			register(t, config.Starter{Box: cfg.Box, Provider: viaSSH, SSHHost: cfg.Target.SSH.Host, Keys: []string{labKey}})
			stub := stubSSH(t)
			stub.write("ssh", upSSHStub, 0700)
			stub.write("scp", "#!/bin/sh\nexit 0\n", 0700)
			if tc.contact != "none" {
				if code, out, msg := run("apply", "lab"); code != 0 {
					t.Fatalf("First apply failed: %s %s", out, msg)
				}
				n, ok := loadAppliedNote(cfg.Box)
				if !ok {
					t.Fatal("No record of the successful apply.")
				}
				switch tc.contact {
				case "expired":
					n.At = n.At.Add(-3 * time.Minute)
				case "future":
					n.At = n.At.Add(time.Minute)
				case "other port":
					n.SSHPort++
				case "other host":
					n.SSHHost = "192.0.2.11"
				}
				n.save(cfg.Box)
			}
			stub.write("calls", "", 0600)
			t.Setenv("KB_STEP", tc.step)
			t.Setenv("KB_ERROR", tc.failure)
			code, out, msg := run(tc.cmd, "lab")
			calls, _ := os.ReadFile(filepath.Join(stub.dir, "calls"))
			want := 1 + tc.waits
			if tc.step == "state" && tc.code == 0 {
				want++ // The second state read follows launch.
			}
			if code != tc.code || strings.Count(msg, "refused a new") != tc.waits || strings.Count(string(calls), " "+tc.step+" ") != want {
				t.Errorf("Exit %d.\n%s\n%s\n%s", code, calls, out, msg)
			}
		})
	}
}
