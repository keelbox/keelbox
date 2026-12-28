package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/manifest"
	"go.yaml.in/yaml/v3"
)

func TestWaiver(t *testing.T) {
	m, err := manifest.ForChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := yaml.Marshal(m)
	data := string(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		pin, version, expires, reason, want string
	}{
		{"node", "24.24.0", "2027-01-21", "Testing the fix", "waived"},
		{"node", "24.24.0", "2026-12-22", "Testing the fix", "waived"},
		{"node", "24.24.0", "2026-12-21", "Testing the fix", "expired"},
		{"node", "24.24.0", "2027-01-22", "Testing the fix", "invalid"},
		{"node", "24.24.0", "2026-13-01", "Testing the fix", "invalid"},
		{"node", "24.24.0", "2026-12-23", " ", "invalid"},
		{"node", "24.23.0", "2026-12-23", "Testing the fix", "unused"},
		{"node", "latest", "2026-12-23", "Testing the fix", "invalid"},
		{"docker", "29.0.0", "2026-12-23", "Testing the fix", "invalid"},
	} {
		line := fmt.Sprintf("# pin-waiver: {pin: %s, version: %s, reason: %q, expires: %s}\n", tt.pin, tt.version, tt.reason, tt.expires)
		b := []byte(line + data)
		if got, err := manifest.Parse(b); err != nil || !reflect.DeepEqual(got, m) {
			t.Fatal("waiver affected installer")
		}
		ws, err := parseWaivers(b, pins(m), today)
		if (err != nil) != (tt.want == "invalid") {
			t.Fatalf("%s: %v", line, err)
		}
		if err != nil {
			continue
		}
		age := 5
		p := pin{Name: "node", Newest: "24.24.0", Age: &age, Wait: 31, Security: "no"}
		p.gate(ws["node"], today)
		if !strings.HasPrefix(p.Waiver, tt.want) || p.Blocked != (tt.want != "waived") {
			t.Fatalf("%s: %+v", line, p)
		}
		p.Error = "source unavailable"
		p.gate(ws["node"], today)
		if !p.Blocked {
			t.Fatal("waived a failure")
		}
		if _, err := parseWaivers([]byte(line+line), pins(m), today); err == nil {
			t.Fatal("duplicate accepted")
		}
	}
}

func TestStatus(t *testing.T) {
	age := 2
	for _, tt := range []struct {
		p            pin
		normal, gate int
	}{
		{pin{}, 0, 0},
		{pin{Major: "3.0.0"}, 1, 0},
		{pin{Age: &age, Wait: 30}, 1, 0},
		{pin{Age: &age, Wait: 31}, 1, 1},
		{pin{Age: &age, Security: "yes"}, 1, 1},
		{pin{Error: "offline"}, 2, 2},
	} {
		tt.p.gate(waiver{}, today)
		r := report{Pins: []pin{tt.p}}
		if r.status(false) != tt.normal || r.status(true) != tt.gate {
			t.Fatal(tt)
		}
	}
	if (report{Error: "bad manifest"}).status(false) != 2 {
		t.Fatal("accepted invalid manifest")
	}
}

func TestRewrite(t *testing.T) {
	m, err := manifest.ForChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	m.Release = "2026.12.1"
	m.Node = "24.23.0"
	m.Mise.Version = "2026.12.14"
	m.Mise.SHA256 = map[string]string{"amd64": strings.Repeat("1", 64), "arm64": strings.Repeat("2", 64)}
	m.Pnpm = "12.30.1"
	m.Caddy.Version, m.Restic.Version = "2.11.9", "0.20.0"
	for _, sum := range []struct {
		vendor string
		sums   map[string]string
	}{{"lima", m.Lima.SHA256}, {imagePin, m.UbuntuImage.SHA256}} {
		data := strings.Fields(read(t, "testdata/"+sum.vendor+".txt"))
		for i, key := range (pin{Name: sum.vendor}).arches() {
			sum.sums[key] = data[2*i]
		}
	}
	m.Lima.Version, m.UbuntuImage.Version = "2.3.1", "20261213"
	for _, vendor := range []string{"caddy", "restic"} {
		sums := strings.Fields(read(t, "testdata/"+vendor+".txt"))
		checksums := map[string]string{"amd64": sums[0], "arm64": sums[2]}
		if vendor == "caddy" {
			m.Caddy.SHA512 = checksums
		} else {
			m.Restic.SHA256 = checksums
		}
	}
	raw, err := yaml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	original := "# Keep 24.23.0 here.\n" + strings.Replace(string(raw), "node: 24.23.0", "node:  '24.23.0'  # note", 1)
	for _, tt := range []struct {
		write, fail, mismatch bool
		status                int
	}{{false, false, false, 1}, {true, false, false, 1}, {true, true, false, 2}, {false, false, true, 2}} {
		original := original
		if tt.mismatch {
			original = strings.Replace(original, m.Caddy.SHA512["arm64"], strings.Repeat("f", 128), 1)
		}
		file := filepath.Join(t.TempDir(), "stable.yaml")
		if err := os.WriteFile(file, []byte(original), 0644); err != nil {
			t.Fatal(err)
		}
		c := fake(func(url string) string {
			switch {
			case url == nodeIndex:
				return read(t, "testdata/node.json")
			case strings.Contains(url, "security-advisories"):
				return "[]"
			case strings.Contains(url, "/jdx/mise/releases?"):
				return `[{"tag_name":"v2026.12.16","published_at":"2026-12-21T21:12:11Z"},
					{"tag_name":"v2026.12.15","published_at":"2026-12-19T12:00:00Z"},{"tag_name":"v2026.12.14"}]`
			case strings.Contains(url, "caddyserver/caddy/releases/download/"):
				return read(t, "testdata/caddy.txt")
			case strings.Contains(url, "restic/restic/releases/download/"):
				return read(t, "testdata/restic.txt")
			case strings.Contains(url, "lima-vm/lima/releases/download/"):
				return read(t, "testdata/lima.txt")
			case strings.HasSuffix(url, "releases/noble/"):
				return `<a href="release-20261213/">`
			case strings.Contains(url, "releases/noble/release-20261213/"):
				return read(t, "testdata/ubuntu_image.txt")
			case strings.Contains(url, "keyserver."):
				return url[len(url)-40:]
			case strings.Contains(url, "v2026.12.14/SHASUMS256.asc"):
				return m.Mise.SHA256["amd64"] + " mise-v2026.12.14-linux-x64.tar.gz\n" +
					m.Mise.SHA256["arm64"] + " mise-v2026.12.14-linux-arm64.tar.gz"
			case strings.HasSuffix(url, "SHASUMS256.asc"):
				return read(t, "testdata/mise.txt")
			}
			for _, p := range pins(m) {
				if p.repo != "" && strings.Contains(url, "/repos/"+p.repo+"/") {
					return fmt.Sprintf(`[{"tag_name":"v%s","sha":"%s"}]`, p.Current, p.Current)
				}
			}
			t.Fatalf("unexpected URL %s", url)
			return ""
		})
		c.run = func(dir, name string, args ...string) ([]byte, error) {
			if name == "cosign" {
				return nil, nil
			}
			key := read(t, filepath.Join(dir, "key"))
			if args[len(args)-1] == "key" {
				return []byte("[GNUPG:] IMPORT_OK 1 " + key), nil
			}
			if key != miseKey {
				return []byte("[GNUPG:] VALIDSIG " + key), nil
			}
			if tt.fail {
				return nil, errors.New("bad signature")
			}
			err := os.WriteFile(filepath.Join(dir, "sums"), []byte(read(t, filepath.Join(dir, "sums.asc"))), 0600)
			return []byte("[GNUPG:] VALIDSIG " + miseKey), err
		}
		r := c.refresh(file, tt.write)
		if r.status(false) != tt.status || r.Pins[0].Held != "2026.12.16" || r.Pins[0].Written != (tt.write && !tt.fail) || r.Pins[1].Written != tt.write {
			t.Fatalf("%+v: %+v", tt, r)
		}
		if tt.mismatch {
			p := &r.Pins[3]
			p.gate(waiver{Pin: p.Name, Version: p.Current, Expires: "2026-12-23"}, today)
			if !p.Blocked || p.Age != nil || !strings.Contains(p.Error, "manifest checksums") || r.status(true) != 2 {
				t.Fatal(p)
			}
		}
		want := original
		if tt.write {
			want = strings.NewReplacer("2026.12.1\n", "2026.12.2\n", "'24.23.0'", "'24.24.0'").Replace(want)
			if !tt.fail {
				f := strings.Fields(read(t, "testdata/mise.txt"))
				want = strings.NewReplacer("2026.12.14", "2026.12.15", m.Mise.SHA256["amd64"], f[2], m.Mise.SHA256["arm64"], f[0]).Replace(want)
				if again := c.refresh(file, true); again.status(false) != 0 {
					t.Fatalf("repeat: %+v", again)
				}
			}
		}
		if got := read(t, file); got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	}
}

func TestSecurityWaiver(t *testing.T) {
	const first = "GHSA-pr7v-3fmr-r8wp"
	const both = first + ", GHSA-aaaa-bbbb-cccc"
	age := 5
	for _, tt := range []struct {
		name, version, ids string
		blocked            bool
	}{
		{"node", "12.25.0", "node", false},
		{"node", "12.30.1", "node", false},
		{"pnpm", "12.25.0", first, true},
		{"pnpm", "12.30.1", first, true},
		{"pnpm", "12.25.0", both, false},
		{"pnpm", "12.30.1", both, false},
		{"pnpm", "12.30.2", both, true},
	} {
		p := pin{Name: tt.name, Current: "12.25.0", Newest: "12.30.1", Age: &age, Security: "yes", Advisories: strings.Split(both, ", ")}
		if p.Name == "node" {
			p.Advisories = []string{"node"}
		}
		data := fmt.Appendf(nil, "# pin-waiver: {pin: %s, version: %s, reason: testing, expires: 2026-12-23, advisories: [%s]}", p.Name, tt.version, tt.ids)
		ws, err := parseWaivers(data, []pin{p}, today)
		p.gate(ws[p.Name], today)
		if err != nil || p.Blocked != tt.blocked {
			t.Fatal(p, err)
		}
	}
}

func TestWaiveWithoutFix(t *testing.T) {
	for _, p := range []pin{
		{Name: "pnpm", Current: "12.30.1", repo: "pnpm/pnpm"},
		{Name: "tmux.resurrect", Current: strings.Repeat("a", 40), repo: "tmux-plugins/tmux-resurrect"},
	} {
		c := withAdvisory(fmt.Sprintf(`[{"tag_name":%q,"sha":%q}]`, p.Current, p.Current), p.Name, "unknown", "")
		c.check(&p)
		p.gate(waiver{}, today)
		if !p.Blocked || p.Security != "yes" || p.Error != "" || p.Age != nil || !strings.Contains(p.Source, p.repo+"/security/advisories/GHSA-") {
			t.Fatal(p)
		}
		data := fmt.Appendf(nil, "# pin-waiver: {pin: %s, version: %s, reason: testing, expires: 2026-12-23, advisories: [GHSA-8qx7-j2v2-x6q5]}", p.Name, p.Current)
		ws, err := parseWaivers(data, []pin{p}, today)
		p.gate(ws[p.Name], today)
		if err != nil || p.Blocked {
			t.Fatal(p, err)
		}
	}
}
