package bring

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io/fs"
	"os"
	"testing"
)

// Linux openat uses the pinned directory even after its name is reused.
func TestOpenLinuxPinnedDirectory(t *testing.T) {
	dir := t.TempDir() + "/project"
	put(t, dir, "file", "original")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.Rename(dir, dir+"-opened"); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "file", "impostor")
	f := workFile{File: File{"file", 8}, Hash: sha256.Sum256([]byte("original"))}
	if err := f.verify(root); err != nil {
		t.Error("verified the wrong file", err)
	}
}

func TestPublishRace(t *testing.T) {
	_, b := prepare(t, repo(t))
	parent := box(t) + "/projects"
	err := Receive(t.Context(), parent, onEOF{bytes.NewReader(b), func() {
		if err := os.Mkdir(parent+"/shop", 0o700); err != nil {
			t.Fatal(err)
		}
	}})
	if !errors.Is(err, fs.ErrExist) {
		t.Fatal("race", err)
	}
	if entries, err := os.ReadDir(parent + "/shop"); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
