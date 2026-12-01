package cli

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/ui"
)

// addPackageLines adds to host.packages in each form a config may hold it,
// and changes no other line.
func TestAddPackageLines(t *testing.T) {
	pkgs := []string{"libgbm1", "libxrandr2"}
	for _, c := range []struct{ name, in, want string }{
		{"the commented example keelbox writes",
			"host:\n  swap: 2G\n  # packages: [postgresql-client]      # extra apt packages\n  unattended_upgrades: true\nusers:\n  admin:\n",
			"host:\n  swap: 2G\n  packages:                            # extra apt packages\n    - libgbm1\n    - libxrandr2\n  unattended_upgrades: true\nusers:\n  admin:\n"},
		{"a one-line list",
			"host:\n  packages: [htop]  # tools\n  swap: 2G\n",
			"host:\n  packages: [htop, libgbm1, libxrandr2]  # tools\n  swap: 2G\n"},
		{"an empty one-line list",
			"host:\n  packages: []\n",
			"host:\n  packages: [libgbm1, libxrandr2]\n"},
		{"a list in lines, with a comment in it",
			"host:\n  packages:\n    - htop\n    # for psycopg\n    - libpq-dev\n  swap: 2G\n",
			"host:\n  packages:\n    - htop\n    # for psycopg\n    - libpq-dev\n    - libgbm1\n    - libxrandr2\n  swap: 2G\n"},
		{"a list at host's indent",
			"host:\n  packages:\n  - htop\n  swap: 2G\n",
			"host:\n  packages:\n  - htop\n  - libgbm1\n  - libxrandr2\n  swap: 2G\n"},
		{"a key with nothing under it",
			"host:\n  packages:\n  swap: 2G\n",
			"host:\n  packages:\n    - libgbm1\n    - libxrandr2\n  swap: 2G\n"},
		{"no packages key",
			"box: acme\nhost:  # the machine\n    swap: 2G\nusers: {}\n",
			"box: acme\nhost:  # the machine\n    packages:\n      - libgbm1\n      - libxrandr2\n    swap: 2G\nusers: {}\n"},
		{"no host",
			"box: acme",
			"box: acme\nhost:\n  packages:\n    - libgbm1\n    - libxrandr2\n"},
		{"a list in lines with no newline at the end of the file",
			"host:\n  packages:\n    - git",
			"host:\n  packages:\n    - git\n    - libgbm1\n    - libxrandr2\n"},
		{"host last, with no newline",
			"box: a\nhost:",
			"box: a\nhost:\n  packages:\n    - libgbm1\n    - libxrandr2\n"},
		{"Windows line ends",
			"host:\r\n  packages:\r\n    - git\r\n  swap: 2G\r\n",
			"host:\r\n  packages:\r\n    - git\r\n    - libgbm1\r\n    - libxrandr2\r\n  swap: 2G\r\n"},
		{"a nested packages key is not host's",
			"host:\n  swap: 2G\n  apt:\n    packages: [x]\n",
			"host:\n  packages:\n    - libgbm1\n    - libxrandr2\n  swap: 2G\n  apt:\n    packages: [x]\n"},
	} {
		got, err := addPackageLines(c.in, pkgs)
		if err != nil || got != c.want {
			t.Errorf("%s: %v\n%s\nwant:\n%s", c.name, err, got, c.want)
		}
	}
	for _, in := range []string{"host: {swap: 2G}\n", "host:\n  packages: htop\n"} {
		if got, err := addPackageLines(in, pkgs); err == nil {
			t.Errorf("%q: no error, got\n%s", in, got)
		}
	}
}

// After an apply that named packages the config does not list, keelbox
// asks to add them, edits the file only on a yes, and without a terminal
// prints the YAML.
func TestKeepPackagesAsksAndEditsTheConfig(t *testing.T) {
	names := []string{"libgbm1", "htop", "libxrandr2", "--evil", "libgbm1"}
	run := func(t *testing.T, answers string, terminal bool) (string, string, string) {
		t.Helper()
		path, cfg := addConfig(t)
		cfg.Host.Packages = []string{"htop"}
		before, _ := os.ReadFile(path)
		var out bytes.Buffer
		var p *prompt.Prompter
		if terminal {
			p = prompt.New(strings.NewReader(answers), &out, true)
		}
		keepPackages(cfg, path, names, ui.Style{}, p, &out)
		after, _ := os.ReadFile(path)
		if string(after) == string(before) {
			return out.String(), "", path
		}
		return out.String(), string(after), path
	}
	note := "keelbox: the agent installed 2 packages that lab's config does not list: libgbm1, libxrandr2. A box rebuilt from the config would not have them unless host.packages lists them.\n"

	out, edited, path := run(t, "\n", true)
	if !strings.Contains(out, note) || !strings.Contains(out, "keelbox: added to host.packages in "+path+". The box already has them.") {
		t.Errorf("yes:\n%s", out)
	}
	if c, err := config.Load(path); err != nil || !slices.Contains(c.Host.Packages, "libgbm1") || !slices.Contains(c.Host.Packages, "libxrandr2") {
		t.Errorf("the config after yes: %v\n%s", err, edited)
	}
	if strings.Contains(edited, "# packages: [postgresql-client]") || !strings.Contains(edited, "  packages:                            # extra apt packages\n    - libgbm1\n    - libxrandr2\n") {
		t.Errorf("the edit:\n%s", edited)
	}

	out, edited, _ = run(t, "n\n", true)
	if edited != "" || !strings.Contains(out, "keelbox: left out of the config; keelbox status lab lists them") {
		t.Errorf("no: edited %v\n%s", edited != "", out)
	}

	out, edited, _ = run(t, "", false)
	want := note + "To keep them, lab's config should read:\n    host:\n      packages:\n        - htop\n        - libgbm1\n        - libxrandr2\n"
	if edited != "" || !strings.HasSuffix(out, want) {
		t.Errorf("without a terminal: edited %v\n%s\nwant:\n%s", edited != "", out, want)
	}

	// Nothing left once the config lists them all.
	_, cfg := addConfig(t)
	cfg.Host.Packages = []string{"libgbm1", "libxrandr2"}
	var quiet bytes.Buffer
	keepPackages(cfg, "", []string{"libgbm1", "libxrandr2"}, ui.Style{}, nil, &quiet)
	if quiet.String() != "" {
		t.Errorf("with every package listed: %q", quiet.String())
	}
}
