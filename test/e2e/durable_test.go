//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestDurableInstall: a new keelbox binary is on the disk once the command
// that installs it says it is in place. Two installs, each followed by a
// power cut (lxc stop --force) at the moment the installer has finished
// with the binary, before the command has finished:
//
//   - apply: keelbox apply with a keelbox of other bytes; the cut comes
//     at the first run-log record after the keelbox-binary step's change
//     line. That line is printed before the step's Apply; the next one
//     only once Apply and the re-check have returned.
//   - installer: get.keelbox.dev's install.sh, from a snapshot release
//     served on the box's loopback (make snapshot), into a new directory
//     each round; the cut comes once it prints "Installed to".
//
// Two more subtests: admin keys cuts the power once apply has rewritten
// the admin's authorized_keys and checks the new key is there; account
// files empties or removes files apply wrote in the agent's home, which
// are not flushed, and checks that doctor names them and apply puts them
// back.
//
// After the restart the binary must be there with its checksum. Ubuntu's
// cloud image mounts / with commit=30, so ext4 may hold a rename that was
// not flushed for 30 seconds. KEELBOX_E2E_DURABLE_ROUNDS (default 1) runs
// each install that many times on the one VM.
func TestDurableInstall(t *testing.T) {
	ensureKey(t)
	build(t)
	rounds := 1
	if n, err := strconv.Atoi(os.Getenv("KEELBOX_E2E_DURABLE_ROUNDS")); err == nil && n > 0 {
		rounds = n
	}
	cfg, host := minimalBox(t, "", "")
	box := strings.TrimSuffix(filepath.Base(cfg), ".yaml")
	logf(t, "/ on %s: %s", box, strings.TrimSpace(must(t, host, "admin", "findmnt -no FSTYPE,OPTIONS /", "ext4")))

	// Writes as another account are not flushed (ADR 0109): after a power
	// cut a file apply wrote in the agent's home can be empty or missing.
	// Doctor must name it and a plain apply put back the same bytes.
	t.Run("account files", func(t *testing.T) {
		// Files keelbox writes whole come back byte for byte. In .bashrc,
		// which the agent shares, only keelbox's block can come back.
		files := map[string]string{ // path -> how it is lost
			"/home/agent/.config/tmux/keelbox.conf":             "empty",
			"/home/agent/.config/environment.d/99-keelbox.conf": "missing",
			"/home/agent/.config/mise/conf.d/keelbox.toml":      "missing",
		}
		sums := map[string]string{}
		for p, how := range files {
			sums[p] = strings.Fields(must(t, host, "admin", "sudo sha256sum -- "+p))[0]
			if how == "empty" {
				must(t, host, "admin", "sudo truncate -s 0 -- "+p+" && echo lost", "lost")
			} else {
				must(t, host, "admin", "sudo unlink -- "+p+" && echo lost", "lost")
			}
		}
		const bashrc = "/home/agent/.bashrc"
		must(t, host, "admin", "sudo truncate -s 0 -- "+bashrc+" && echo lost", "lost")
		out, _ := kb(t, "doctor", cfg)
		for _, p := range append(slices.Collect(maps.Keys(files)), bashrc) {
			if !strings.Contains(out, strings.TrimPrefix(p, "/home/agent/")) {
				t.Errorf("doctor does not name %s:\n%s", p, out)
			}
		}
		if out, err := kb(t, "apply", cfg); err != nil {
			t.Fatalf("apply: %v\n%s", err, out)
		}
		for p, how := range files {
			if got := strings.Fields(must(t, host, "admin", "sudo sha256sum -- "+p))[0]; got != sums[p] {
				t.Errorf("%s (%s) not put back: sha256 %s, want %s", p, how, got, sums[p])
			} else {
				logf(t, "PASS %s %s: named by doctor, put back by apply", p, how)
			}
		}
		must(t, host, "admin", "sudo grep -c '^# >>> keelbox ' -- "+bashrc)
		logf(t, "PASS %s empty: named by doctor, keelbox's blocks put back by apply", bashrc)
	})

	// The admin's authorized_keys, written as the admin, is flushed after
	// the write: lost, it would stop the SSH login apply needs. A second
	// key in the config makes apply rewrite it; the cut follows that step.
	t.Run("admin keys", func(t *testing.T) {
		extra := filepath.Join(workDir, "durable-e2e-extra")
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "durable-e2e-extra", "-f", extra).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen: %v\n%s", err, out)
		}
		pub, err := os.ReadFile(extra + ".pub")
		if err != nil {
			t.Fatal(err)
		}
		y, err := os.ReadFile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		one := "ssh_authorized_key_files: [" + keyPath + ".pub]"
		if !strings.Contains(string(y), one) {
			t.Fatalf("%s has no %q", cfg, one)
		}
		// The first is the admin's; the agent's stays as it is.
		y = []byte(strings.Replace(string(y), one, "ssh_authorized_key_files: ["+keyPath+".pub, "+extra+".pub]", 1))
		if err := os.WriteFile(cfg, y, 0o600); err != nil {
			t.Fatal(err)
		}
		cutAfter(t, box, host, exec.Command(keelbox, "apply", cfg), nil, afterStep(t, box, host, "admin-ssh-keys"))
		got := lxc(t, "exec", box, "--", "cat", "/home/admin/.ssh/authorized_keys")
		if key := strings.Fields(string(pub))[1]; !strings.Contains(got, key) {
			t.Errorf("/home/admin/.ssh/authorized_keys lacks the new key after a power cut:\n%s", got)
		} else {
			logf(t, "PASS /home/admin/.ssh/authorized_keys holds the new key after a power cut")
		}
		// The cut killed the laptop's apply, which may have finished on the
		// box first; the next apply would then only report that run.
		if out, err := kb(t, "apply", cfg); err != nil {
			t.Fatalf("apply after the cut: %v\n%s", err, out)
		}
	})

	t.Run("apply", func(t *testing.T) {
		failed := 0
		for r := 1; r <= rounds; r++ {
			other := filepath.Join(workDir, fmt.Sprintf("keelbox-%d", r))
			cmd := exec.Command("go", "build", "-ldflags", fmt.Sprintf("-X github.com/keelbox/keelbox/internal/version.Commit=durable-e2e-%d", r), "-o", other, "../../cmd/keelbox")
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			cutAfter(t, box, host, exec.Command(other, "apply", cfg), nil, afterStep(t, box, host, "keelbox-binary"))
			if !wholeAfterCut(t, host, fmt.Sprintf("apply round %d", r), "/usr/local/bin/keelbox", fileSum(t, other)) {
				failed++
			}
		}
		logf(t, "apply: %d of %d rounds lost the binary", failed, rounds)
	})

	t.Run("installer", func(t *testing.T) {
		if _, err := os.Stat("../../dist/release/metadata.json"); err != nil {
			t.Fatalf("no snapshot release for the installer: run make snapshot first (%v)", err)
		}
		rel := snapshotRelease(t)
		var bin string
		for _, f := range rel.files {
			lxc(t, "file", "push", "--create-dirs", f[0], box+"/opt/kb-rel/"+f[1])
			if strings.HasSuffix(f[1], "/keelbox-linux-"+runtime.GOARCH) {
				bin = f[0]
			}
		}
		// sync: the release files must outlast the power cuts too, or round
		// 2 fetches an empty install.sh and sh runs nothing.
		must(t, host, "admin", "sudo chmod -R a+rX /opt/kb-rel && sudo sync && sudo systemd-run --unit kb-e2e-rel -p DynamicUser=yes python3 -m http.server --bind 127.0.0.1 8765 --directory /opt/kb-rel/srv >/dev/null && sleep 2 && "+
			"curl -fsS -o /dev/null http://127.0.0.1:8765/stable.json && echo served", "served")
		want := fileSum(t, bin)
		failed := 0
		for r := 1; r <= rounds; r++ {
			// The service does not start again after the cut.
			must(t, host, "admin", "systemctl is-active --quiet kb-e2e-rel || sudo systemd-run --unit kb-e2e-rel -p DynamicUser=yes python3 -m http.server --bind 127.0.0.1 8765 --directory /opt/kb-rel/srv >/dev/null; sleep 1; "+
				"curl -fsS http://127.0.0.1:8765/install.sh | grep -q 'keelbox' && echo served", "served")
			dir := fmt.Sprintf("/home/admin/kb-%d", r)
			install := "curl -fsSL http://127.0.0.1:8765/install.sh | LANG=C.UTF-8 LC_ALL= KEELBOX_INDEX_URL=http://127.0.0.1:8765/stable.json " +
				"KEELBOX_RELEASE_URL=http://127.0.0.1:8765/dl KEELBOX_TEST_RELEASE_KEYS=/opt/kb-rel/test-keys sh -s -- --test --dir " + dir
			cutAfter(t, box, host, sshCmd(host, "admin", install), []byte("Installed to"), nil)
			if !wholeAfterCut(t, host, fmt.Sprintf("installer round %d", r), dir+"/keelbox", want) {
				failed++
			}
		}
		logf(t, "installer: %d of %d rounds lost the binary", failed, rounds)
	})
}

// afterStep is a cutAfter watch for the next apply: it returns at the first
// run-log record after step's change line. That line is printed before the
// step's Apply; the next one only once Apply and the re-check have
// returned.
func afterStep(t *testing.T, box, host, step string) func(context.Context) error {
	before := strings.TrimSpace(must(t, host, "admin", "cat /var/lib/keelbox/runs/current"))
	return func(ctx context.Context) error {
		return exec.CommandContext(ctx, "lxc", "exec", box, "--", "sh", "-c",
			`until c=$(cat /var/lib/keelbox/runs/current 2>/dev/null) && [ "$c" != "$1" ] && awk -v m="\"step\":\"$2\",\"word\":\"change\"" 'f { n = 1; exit } index($0, m) { f = 1 } END { exit !n }' "/var/lib/keelbox/runs/$c.jsonl" 2>/dev/null; do sleep 0.05; done`,
			"sh", before, step).Run()
	}
}

// cutAfter starts write and stops box hard at the cut point: when write
// prints mark, or when watch returns. Then it starts box again and waits
// for SSH. write is killed after the cut: it may be waiting on the box it
// lost.
func cutAfter(t *testing.T, box, host string, write *exec.Cmd, mark []byte, watch func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	var out bytes.Buffer
	var mu sync.Mutex
	seen := make(chan struct{})
	pr, pw := io.Pipe()
	write.Dir, write.Stdout, write.Stderr = workDir, pw, pw
	go func() {
		sc := bufio.NewScanner(pr)
		once := false
		for sc.Scan() {
			mu.Lock()
			out.Write(sc.Bytes())
			out.WriteByte('\n')
			mu.Unlock()
			if mark != nil && !once && bytes.Contains(sc.Bytes(), mark) {
				once = true
				close(seen)
			}
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	if err := write.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- write.Wait() }()
	watched := make(chan error, 1)
	if watch != nil {
		go func() { watched <- watch(ctx) }()
	}
	exited := false
	var err error
	select {
	case <-seen:
	case err = <-watched:
	case err = <-done:
		exited = true
		// Finished first: with a watch, the cut point may have passed
		// just before.
		if watch != nil {
			select {
			case err = <-watched:
			case <-time.After(10 * time.Second):
				err = fmt.Errorf("finished (%v) before the cut point", err)
			}
		} else {
			// Wait returns once the scanner has read the last line, which
			// may be before it has seen the mark in it.
			select {
			case <-seen:
				err = nil
			case <-time.After(5 * time.Second):
				err = fmt.Errorf("finished before %q: %v", mark, err)
			}
		}
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil {
		_ = write.Process.Kill()
		if !exited {
			<-done
		}
		_ = pw.Close()
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("waiting for the cut point on %s: %v\n%s", box, err, out.String())
	}
	start := time.Now()
	lxc(t, "stop", "--force", box)
	logf(t, "cut point reached; %s stopped hard %s later", box, time.Since(start).Round(time.Millisecond))
	_ = write.Process.Kill()
	if !exited {
		<-done
	}
	_ = pw.Close()
	mu.Lock()
	transcript.Write(out.Bytes())
	mu.Unlock()
	lxc(t, "start", box)
	for i := 0; i < 60; i++ {
		if _, err := sshRun(t, host, "admin", []string{"-o", "ConnectTimeout=5"}, "systemctl is-system-running --wait >/dev/null 2>&1; true"); err == nil {
			return
		}
		time.Sleep(5 * time.Second)
	}
	t.Fatalf("%s did not come back after the power cut", box)
}

// wholeAfterCut checks path on the box after the power cut. A failure is
// reported and the test goes on, so that one run counts every round.
func wholeAfterCut(t *testing.T, host, what, path, want string) bool {
	t.Helper()
	out, _ := sshRun(t, host, "admin", nil, "ls -l -- "+path+" 2>&1; sha256sum -- "+path+" 2>&1")
	if !strings.Contains(out, want) {
		t.Errorf("%s: %s is not the binary installed before the power cut:\n%s", what, path, out)
		return false
	}
	logf(t, "PASS %s: %s whole after a power cut", what, path)
	return true
}

// sshCmd is sshRun's command, not yet started.
func sshCmd(host, user, remote string) *exec.Cmd {
	return exec.Command("ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"-o", "ConnectTimeout=10", "-o", "LogLevel=ERROR", "-i", keyPath, "-o", "IdentitiesOnly=yes", user+"@"+host, "--", remote)
}

func fileSum(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
