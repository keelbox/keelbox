package provider

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/keelbox/keelbox/internal/release"
	"github.com/keelbox/keelbox/internal/version"
)

// otherArch is the box architecture this test binary does not fit, so that
// a Linux machine running the tests looks beside itself too.
func otherArch() string {
	if runtime.GOARCH == "amd64" {
		return "arm64"
	}
	return "amd64"
}

// Build small programs with real Go version-control metadata. Keep the
// binaries outside the checkout so writing one does not dirty the next.
func linuxBuilds(t *testing.T) (string, map[string]string) {
	t.Helper()
	dir, out := t.TempDir(), t.TempDir()
	goos, arch := "linux", otherArch()
	do := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+arch, "GOFLAGS=", "GOWORK=off",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	source := func(name, body string) {
		path := filepath.Join(dir, "cmd", name)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "main.go"), []byte("package main\n\nfunc main() {"+body+"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{}
	build := func(name, command string) {
		p := filepath.Join(out, name)
		do("go", "build", "-trimpath", "-buildvcs=true", "-o", p, "./cmd/"+command)
		files[name] = p
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module github.com/keelbox/keelbox\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source("keelbox", "")
	source("other", "")
	do("git", "init", "-q")
	do("git", "add", ".")
	do("git", "commit", "-q", "-m", "one")
	commit := do("git", "rev-parse", "HEAD")
	build("clean", "keelbox")
	build("other", "other")
	arch = "amd64"
	if otherArch() == arch {
		arch = "arm64"
	}
	build("wrongArch", "keelbox")
	goos, arch = "darwin", otherArch()
	build("mac", "keelbox")
	goos = "linux"
	source("keelbox", " println() ")
	build("modified", "keelbox")
	do("git", "commit", "-q", "-a", "-m", "two")
	build("later", "keelbox")
	return commit, files
}

// Set up an empty cache and a place beside keelbox for a Linux binary.
func setupBinaryFor(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("KEELBOX_RELEASE_URL", "")
	t.Setenv("KEELBOX_INDEX_URL", "")
	exe := filepath.Join(home, "bin", "keelbox")
	sibling := filepath.Join(home, "bin", release.AssetName(otherArch()))
	if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
		t.Fatal(err)
	}
	ov, oc, oe := version.Version, version.Commit, selfExe
	t.Cleanup(func() { version.Version, version.Commit, selfExe = ov, oc, oe })
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	selfExe = func() (string, error) { return exe, nil }
	return sibling
}

// A release uploads the keelbox-linux-<arch> beside it only when it is of
// the same build. A file left there by another version is passed over for
// this version's own, and a development build takes what is there.
func TestBinaryForTakesOnlyItsOwnBuildFromBeside(t *testing.T) {
	commit, files := linuxBuilds(t)
	sibling := setupBinaryFor(t)

	// This version's own binary is in the cache, so nothing is downloaded.
	f, err := release.NewFetcher()
	if err != nil {
		t.Fatal(err)
	}
	cached := f.CachedPath("v1.2.3", otherArch())
	if err := os.MkdirAll(filepath.Dir(cached), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cached, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	notKeelbox := filepath.Join(t.TempDir(), "text")
	if err := os.WriteFile(notKeelbox, []byte("not a binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, version, beside, want string }{
		{"the same build", "v1.2.3", files["clean"], sibling},
		{"another command", "v1.2.3", files["other"], cached},
		{"another CPU", "v1.2.3", files["wrongArch"], cached},
		{"a Mac binary", "v1.2.3", files["mac"], cached},
		{"the same commit, changed", "v1.2.3", files["modified"], cached},
		{"another commit", "v1.2.3", files["later"], cached},
		{"no Go binary", "v1.2.3", notKeelbox, cached},
		{"nothing", "v1.2.3", "", cached},
		{"a development build and another commit", "dev", files["later"], sibling},
	} {
		version.Version, version.Commit = c.version, commit
		_ = os.Remove(sibling)
		if c.beside != "" {
			if err := os.Link(c.beside, sibling); err != nil {
				t.Fatal(err)
			}
		}
		var notes strings.Builder
		if got, err := (&SSH{Stderr: &notes}).binaryFor(t.Context(), otherArch()); err != nil || got != c.want {
			t.Errorf("beside it %s: %q, %v; want %q", c.name, got, err, c.want)
		}
		wantNote := ""
		if c.beside != "" && c.want == cached {
			wantNote = "keelbox: note: skipped " + sibling + " (could not confirm a matching build for linux/" + otherArch() + "). Using the official v1.2.3 release.\n"
		}
		if notes.String() != wantNote {
			t.Errorf("beside it %s: got %q, want %q", c.name, notes.String(), wantNote)
		}
	}
}

func TestBinaryForDevelopmentBuild(t *testing.T) {
	sibling := setupBinaryFor(t)
	version.Version = "dev"
	_, err := (&SSH{}).binaryFor(t.Context(), otherArch())
	if err == nil || !strings.Contains(err.Error(), "make build") || !strings.Contains(err.Error(), sibling) || strings.Contains(err.Error(), "--binary") {
		t.Errorf("development build: %v", err)
	}
}

func TestBinaryForReleaseErrors(t *testing.T) {
	sibling := setupBinaryFor(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"version":"v1.2.3","releases":%q}`, release.ReleaseHosts[0])
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KEELBOX_INDEX_URL", srv.URL)
	http.DefaultTransport = srv.Client().Transport

	var notes strings.Builder
	s := &SSH{Stderr: &notes}
	arch := otherArch()
	version.Version = "v1.2.3-rc.1"
	for _, skipped := range []bool{false, true} {
		why := ""
		if skipped {
			if err := os.WriteFile(sibling, []byte("another build"), 0o600); err != nil {
				t.Fatal(err)
			}
			why = "Skipped " + sibling + " (could not confirm a matching build for linux/" + arch + "). "
		}
		want := "the box needs keelbox v1.2.3-rc.1 for linux/" + arch + ", and the stable channel does not list that version (it lists no release candidates). " +
			why + "To use a local copy, download " + release.AssetName(arch) + " from https://github.com/keelbox/keelbox/releases/tag/v1.2.3-rc.1, " +
			"check it (https://github.com/keelbox/keelbox/blob/v1.2.3-rc.1/docs/reference/release.md#verifying-a-download-by-hand) and save it as " + sibling
		if _, err := s.binaryFor(t.Context(), arch); err == nil || err.Error() != want {
			t.Errorf("got  %v\nwant %s", err, want)
		}
	}

	version.Version = "v1.2.3"
	const checksumFix = "Open an issue at https://github.com/keelbox/keelbox/issues/new"
	if _, err := s.binaryFor(t.Context(), arch); err == nil || !strings.HasSuffix(err.Error(), checksumFix) ||
		!strings.Contains(err.Error(), "Skipped "+sibling) || strings.Contains(err.Error(), "self-update") || strings.Contains(err.Error(), "connection") {
		t.Errorf("missing checksum: %v", err)
	}
	srv.Close()
	if _, err := s.binaryFor(t.Context(), arch); err == nil || !strings.Contains(err.Error(), "Skipped "+sibling) ||
		!strings.Contains(err.Error(), "run the command again") || strings.Contains(err.Error(), "--binary") {
		t.Errorf("offline: %v", err)
	}
	if notes.Len() != 0 {
		t.Errorf("unexpected note on failure: %q", notes.String())
	}
}

type indexReply struct {
	resp *http.Response
	err  error
}

func (r indexReply) RoundTrip(*http.Request) (*http.Response, error) { return r.resp, r.err }

func TestBinaryForDownloadErrors(t *testing.T) {
	sibling := setupBinaryFor(t)
	version.Version = "1.2.3"
	want := "A company proxy may block downloads. Check HTTPS_PROXY on this computer, then run the command again. Alternatively, download " +
		release.AssetName(otherArch()) + " from https://github.com/keelbox/keelbox/releases/tag/v1.2.3, " +
		"check it (https://github.com/keelbox/keelbox/blob/v1.2.3/docs/reference/release.md#verifying-a-download-by-hand) and save it as " + sibling
	for name, reply := range map[string]indexReply{
		"TLS timeout": {err: errors.New("net/http: TLS handshake timeout")},
		"EOF":         {err: io.EOF},
		"cut body":    {resp: &http.Response{StatusCode: 200, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}},
		"certificate": {err: x509.UnknownAuthorityError{}},
		"407":         {resp: &http.Response{StatusCode: 407, Status: "407 Proxy Authentication Required"}},
		"403":         {resp: &http.Response{StatusCode: 403, Status: "403 Forbidden"}},
		"503":         {resp: &http.Response{StatusCode: 503, Status: "503 Service Unavailable"}},
	} {
		t.Run(name, func(t *testing.T) {
			http.DefaultTransport = reply
			_, err := (&SSH{}).binaryFor(t.Context(), otherArch())
			if !errors.Is(err, release.ErrDownload) || !strings.HasSuffix(err.Error(), want) || strings.Contains(err.Error(), "--binary") {
				t.Errorf("download advice: %v", err)
			}
		})
	}
}

// Ctrl-C is not a connection problem.
func TestBinaryForCancelled(t *testing.T) {
	setupBinaryFor(t)
	version.Version = "1.2.3"
	http.DefaultTransport = indexReply{err: context.Canceled}
	if _, err := (&SSH{}).binaryFor(t.Context(), otherArch()); !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "connection") {
		t.Errorf("cancelled download: %v", err)
	}
}

func TestBinaryForUnreadableFile(t *testing.T) {
	sibling := setupBinaryFor(t)
	if err := os.WriteFile(sibling, nil, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(sibling); err == nil {
		t.Skip("can read a file with mode 000")
	}
	version.Version = "v1.2.3-rc.1"
	index := fmt.Sprintf(`{"version":"v1.2.3","releases":%q}`, release.ReleaseHosts[0])
	for _, reply := range []indexReply{
		{resp: &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(index))}},
		{err: io.EOF},
	} {
		http.DefaultTransport = reply
		_, err := (&SSH{}).binaryFor(t.Context(), otherArch())
		if err == nil || !strings.Contains(err.Error(), sibling) || !strings.Contains(err.Error(), "permission") ||
			strings.Contains(err.Error(), "another build") || strings.Contains(err.Error(), "save it as") {
			t.Errorf("unreadable file: %v", err)
		}
	}
}
