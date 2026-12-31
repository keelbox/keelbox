package bring

import (
	"io"
	"os"
	"testing"
)

func TestOpenDarwinNoFollow(t *testing.T) {
	dir := t.TempDir()
	const name = "one/two/café"
	put(t, dir, name, "read me")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f, err := openNoFollow(root, name)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(f)
	f.Close()
	if err != nil || string(got) != "read me" {
		t.Fatalf("accented name: %q, %v", got, err)
	}

	// All three paths would open the same file if a link were followed.
	for _, tc := range []struct{ target, link, path string }{
		{"one", "first", "first/two/café"},
		{"two", "one/middle", "one/middle/café"},
		{"café", "one/two/last", "one/two/last"},
	} {
		if err := root.Symlink(tc.target, tc.link); err != nil {
			t.Fatal(err)
		}
		if f, err := openNoFollow(root, tc.path); err == nil {
			f.Close()
			t.Errorf("followed %q", tc.path)
		}
	}
}
