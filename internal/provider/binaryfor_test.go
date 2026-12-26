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

// A release uploads the keelbox-linux-<arch> beside it only when it is of
// the same build. A file left there by another version is passed over for
// this version's own, and a development build takes what is there.
func TestBinaryForTakesOnlyItsOwnBuildFromBeside(t *testing.T) {
	commit, files := linuxBuilds(t)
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
		"check it (https://github.com/keelbox/keelbox/blob/v1.2.3-rc.1/docs/reference/release.md#verifying-a-download-by-hand) and save it as " + beside
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
