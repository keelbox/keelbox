package testguard

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) { Main(m) }

const childEnv = "KEELBOX_TESTGUARD_CHILD"

func TestRefuse(t *testing.T) {
	for _, tc := range []struct {
		args []string
		euid int
		want string
	}{
		{[]string{"cli.test", "-test.v"}, 1000, ""},
		{[]string{"cli.test"}, 1000, ""},
		{[]string{"cli.test", "__keys", "{}"}, 1000, "__keys"},
		{[]string{"cli.test", "-test.v"}, 0, "do not run as root"},
		{[]string{"cli.test", "__keys", "{}"}, 0, "__keys"},
	} {
		if got := refuse(tc.args, tc.euid); (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%v as %d: %q", tc.args, tc.euid, got)
		}
	}
}

// The binary itself, started as keelbox starts its own.
func TestBinaryRefusesInternalCommand(t *testing.T) {
	if os.Getenv(childEnv) != "" {
		t.Skip("the child runs no child")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "__keys", "{}")
	cmd.Env = append(os.Environ(), childEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "does not run __keys") || strings.Contains(string(out), "PASS") {
		t.Fatalf("%v %s", err, out)
	}
}

func TestStandIns(t *testing.T) {
	t.Setenv("PATH", os.Getenv("PATH")) // put back what run changes
	for _, name := range standIns {
		found := ""
		if code := run(func() int { found, _ = exec.LookPath(name); return 0 }); code != 0 || !strings.Contains(found, "kb-testguard-") {
			t.Errorf("%s resolves to %q, exit %d", name, found, code)
		}
		// The test ignores the failure. The run does not.
		if code := run(func() int { _ = exec.Command(name, "x").Run(); return 0 }); code == 0 {
			t.Errorf("a test started %s and passed", name)
		}
	}
	if code := run(func() int { return 3 }); code != 3 {
		t.Errorf("lost the tests' exit code: %d", code)
	}
}

// A new package's tests are covered from the start. test/e2e works on real
// machines and has its own build tag.
func TestEveryPackageIsGuarded(t *testing.T) {
	guarded := map[string]bool{}
	err := filepath.WalkDir("../..", func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "e2e") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s := string(b)
		main := strings.Contains(s, "func TestMain(") && (strings.Contains(s, "testguard.Main(m") || filepath.Base(filepath.Dir(p)) == "testguard")
		guarded[filepath.Dir(p)] = guarded[filepath.Dir(p)] || main
		return nil
	})
	if err != nil || len(guarded) < 30 {
		t.Fatal(err, len(guarded))
	}
	for dir, ok := range guarded {
		if !ok {
			t.Errorf("%s has tests without the guard. Add main_test.go with func TestMain(m *testing.M) { testguard.Main(m) }", dir)
		}
	}
}
