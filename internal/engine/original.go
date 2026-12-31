package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"github.com/keelbox/keelbox/internal/system"
)

const Originals = "/var/lib/keelbox/originals"

// ErrDamagedRecord is a record that cannot be trusted. Uninstall treats the
// file as unverified. The next apply that writes the file replaces it.
var ErrDamagedRecord = errors.New("damaged record")

// Original is the receipt for one file keelbox wrote, kept by root. Saved
// marks a copy of somebody else's version of a Shared file. Nothing puts it
// back automatically: uninstall names it for the owner.
type Original struct {
	Installed      [32]byte
	InstalledMode  fs.FileMode
	InstalledGroup string
	Saved          bool
	Data           []byte
	Mode           fs.FileMode
	Owner, Group   string
}

// OriginalPath is where the receipt for path is kept.
func OriginalPath(path string) string {
	return fmt.Sprintf("%s/%x.json", Originals, sha256.Sum256([]byte(path)))
}

func ReadOriginal(x system.FS, path string) (Original, bool, error) {
	var r Original
	p := OriginalPath(path)
	st, err := x.Stat(p)
	if err != nil || !st.Exists {
		return r, false, err
	}
	if !st.IsRegular || st.Owner != "root" || st.Mode != 0o600 {
		return r, false, fmt.Errorf("%w %s", ErrDamagedRecord, p)
	}
	b, err := x.ReadFile(p)
	if err != nil {
		return r, false, err
	}
	if json.Unmarshal(b, &r) != nil {
		return Original{}, false, fmt.Errorf("%w %s", ErrDamagedRecord, p)
	}
	return r, true, nil
}

// Save before replacement so a stopped apply cannot lose somebody's file.
// Only a Shared path can hold one. At any other path the previous content
// came from an earlier keelbox, whatever its bytes look like.
func remember(e *Env, f File, st system.FileInfo, prev []byte) error {
	marker := []byte("Managed by keelbox")
	if !bytes.Contains(f.Content, marker) {
		return nil
	}
	r, _, err := ReadOriginal(e.X, f.Path)
	if errors.Is(err, ErrDamagedRecord) {
		if f.Shared {
			return nil // It may hold the only copy of the owner's file.
		}
		err = nil
	}
	if err != nil {
		return err
	}
	if !f.Shared {
		r = Original{}
	} else if st.IsRegular && !bytes.Contains(prev, marker) {
		r = Original{Saved: true, Data: prev, Mode: st.Mode, Owner: st.Owner, Group: st.Group}
	}
	r.Installed = sha256.Sum256(f.Content)
	r.InstalledMode = f.Mode
	_, r.InstalledGroup = f.owner()
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err = e.X.MkdirAll(Originals, 0o700, "root", "root"); err != nil {
		return err
	}
	return e.X.WriteFile(OriginalPath(f.Path), b, 0o600, "root", "root")
}
