package provider

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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

// linuxBuilds builds a small Linux program three times in a repository of
// its own: from its first commit, from that commit with a change, and from
// a second commit. It returns the first commit and the three files.
func linuxBuilds(t *testing.T) (commit, clean, modified, later string) {
	t.Helper()
	dir, out := t.TempDir(), t.TempDir()
	do := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+otherArch(), "GOFLAGS=", "GOWORK=off",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	source := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {"+body+"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	build := func(name string) string {
		p := filepath.Join(out, name)
		do("go", "build", "-trimpath", "-buildvcs=true", "-o", p, ".")
		return p
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/t\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source("")
	do("git", "init", "-q")
	do("git", "add", ".")
	do("git", "commit", "-q", "-m", "one")
	commit, clean = do("git", "rev-parse", "HEAD"), build("clean")
	source(" println() ")
	modified = build("modified")
	do("git", "commit", "-q", "-a", "-m", "two")
	return commit, clean, modified, build("later")
}

// A release uploads the keelbox-linux-<arch> beside it only when it is of
// the same build. A file left there by another version is passed over for
// this version's own, and a development build takes what is there.
func TestBinaryForTakesOnlyItsOwnBuildFromBeside(t *testing.T) {
	commit, clean, modified, later := linuxBuilds(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	exe := filepath.Join(home, "bin", "keelbox")
	sibling := filepath.Join(home, "bin", release.AssetName(otherArch()))
	if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
		t.Fatal(err)
	}
	ov, oc, oe := version.Version, version.Commit, selfExe
	t.Cleanup(func() { version.Version, version.Commit, selfExe = ov, oc, oe })
	selfExe = func() (string, error) { return exe, nil }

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
	notKeelbox := filepath.Join(home, "text")
	if err := os.WriteFile(notKeelbox, []byte("not a binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, version, beside, want string }{
		{"the same build", "v1.2.3", clean, sibling},
		{"the same commit, changed", "v1.2.3", modified, cached},
		{"another commit", "v1.2.3", later, cached},
		{"no Go binary", "v1.2.3", notKeelbox, cached},
		{"nothing", "v1.2.3", "", cached},
		{"a development build and another commit", "dev", later, sibling},
	} {
		version.Version, version.Commit = c.version, commit
		_ = os.Remove(sibling)
		if c.beside != "" {
			if err := os.Link(c.beside, sibling); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := (&SSH{}).binaryFor(context.Background(), otherArch()); err != nil || got != c.want {
			t.Errorf("beside it %s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

// The stable channel lists no release candidate, so keelbox cannot fetch
// one's Linux binary: it says where that is, how to check it and where it
// goes.
func TestNotListedSaysWhereTheBinaryGoes(t *testing.T) {
	const beside = "/home/sam/.local/bin/keelbox-linux-arm64"
	got := notListed("v1.2.3-rc.1", "arm64", beside).Error()
	want := "the box needs keelbox v1.2.3-rc.1 for linux/arm64, and the stable channel does not list that version (it lists no release candidates). " +
		"Download keelbox-linux-arm64 from https://github.com/keelbox/keelbox/releases/tag/v1.2.3-rc.1, " +
		"check it (https://keelbox.dev/docs/reference/release#verifying-a-download-by-hand) and save it as " + beside
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
