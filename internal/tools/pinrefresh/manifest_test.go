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
	raw, err := yaml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	original := "# Keep 24.23.0 here.\n" + strings.Replace(string(raw), "node: 24.23.0", "node:  '24.23.0'  # note", 1)
	for _, tt := range []struct {
		write, fail bool
		status      int
	}{{false, false, 1}, {true, false, 1}, {true, true, 2}} {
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
			case strings.Contains(url, "keyserver."), strings.HasSuffix(url, "SHASUMS256.asc"):
				return "signed data"
			}
			for _, p := range pins(m) {
				if strings.Contains(url, "/repos/"+p.repo+"/") {
					return fmt.Sprintf(`[{"tag_name":"v%s","sha":"%s"}]`, p.Current, p.Current)
				}
			}
			t.Fatalf("unexpected URL %s", url)
			return ""
		})
		c.run = func(dir, name string, args ...string) ([]byte, error) {
			if args[len(args)-1] == "key" {
				return []byte("[GNUPG:] IMPORT_OK 1 " + miseKey), nil
			}
			if tt.fail {
				return nil, errors.New("bad signature")
			}
			err := os.WriteFile(filepath.Join(dir, "sums"), []byte(read(t, "testdata/mise.txt")), 0600)
			return []byte("[GNUPG:] VALIDSIG " + miseKey), err
		}
		r := c.refresh(file, tt.write)
		if r.status(false) != tt.status || r.Pins[0].Held != "2026.12.16" || r.Pins[0].Written != (tt.write && !tt.fail) || r.Pins[1].Written != tt.write {
			t.Fatalf("%+v: %+v", tt, r)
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
	for _, tt := range []struct{ name, id, current, target string }{
		{"node", "node", "24.23.0", "24.24.0"},
		{"pnpm", "GHSA-pr7v-3fmr-r8wp", "12.25.0", "12.30.1"},
	} {
		extra := false
		c := fake(func(url string) string {
			if strings.Contains(url, "security-advisories") {
				rows := read(t, "testdata/advisories.json")
				if extra {
					return strings.TrimSuffix(strings.TrimSpace(rows), "]") + "," + strings.Replace(rows[1:], tt.id, "GHSA-aaaa-bbbb-cccc", 1)
				}
				return rows
			}
			return read(t, "testdata/"+tt.name+".json")
		})
		for _, suffix := range []string{"", ", advisory: " + tt.id} {
			p := pin{Name: tt.name, Current: tt.current}
			data := fmt.Appendf(nil, "# pin-waiver: {pin: %s, version: %s, reason: testing, expires: 2026-12-23%s}", p.Name, tt.target, suffix)
			ws, err := parseWaivers(data, []pin{p}, today)
			if err != nil {
				t.Fatal(err)
			}
			c.check(&p)
			p.gate(ws[p.Name], today)
			if p.Error != "" || p.Security != "yes" || p.Blocked != (suffix == "") || p.Blocked && !strings.Contains(p.Waiver, "does not cover") {
				t.Fatal(p)
			}
			if p.Name == "pnpm" && suffix != "" {
				extra = true
				p = pin{Name: tt.name, Current: tt.current}
				c.check(&p)
				p.gate(ws[p.Name], today)
				if p.Error != "" || !p.Blocked {
					t.Fatal("waived another advisory", p)
				}
			}
		}
	}
}
