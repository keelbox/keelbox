package bring

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/keelbox/keelbox/internal/testguard"
)

func TestMain(m *testing.M) {
	// On macOS /var and /tmp are links. Use the same resolved paths as
	// Git and Prepare, including for tests that call openNoFollow directly.
	dir, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("TMPDIR", dir); err != nil {
		panic(err)
	}
	testguard.Main(m)
}
