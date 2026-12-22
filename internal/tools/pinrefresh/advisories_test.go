package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func withAdvisory(history, pkg, vulnerable, patched string) checker {
	return fake(func(url string) string {
		if strings.Contains(url, "security-advisories") {
			return fmt.Sprintf(`[{"ghsa_id":"GHSA-8qx7-j2v2-x6q5","vulnerabilities":[{"package":{"name":%q},"vulnerable_version_range":%q,"patched_versions":%q}]}]`, pkg, vulnerable, patched)
		}
		return history
	})
}

func TestVulnerableRanges(t *testing.T) {
	const history = `[{"tag_name":"v2.11.7","published_at":"2026-12-22T01:00:00Z"},
		{"tag_name":"v2.11.6","published_at":"2026-12-21T01:00:00Z"},
		{"tag_name":"v2.11.5-beta.1","prerelease":true},{"tag_name":"v2.11.4"}]`
	for _, tt := range []struct{ vulnerable, patched, want string }{
		{"<=v2.11.4", "v2.11.5", "yes"},
		{"< v2.11.5", "v.2.11.5", "yes"},
		{"<=2.11.2", "", "no"},
		{">= 2.7.0, <= 2.10.2", "v2.11.5", "no"},
		{"v2.4.0 and later", "v2.11.3", "no"},
		{"v2.4.0 and later", "v2.11.5", "yes"},
		{"0.0.0", ">0.0.0", "no"},
		{"= 1.2.3 || = 2.11.4", "v2.11.5", "yes"},
		{"< 2.0.0; >1.2.3", ">2.11.4", "yes"},
		{">=2.11.4-alpha.0 <2.11.4-alpha.5", ">=2.11.4-alpha.5", "no"},
		{">=2.11.4-alpha.0 <2.11.5-alpha.5", ">=2.11.5-alpha.5", "yes"},
		{"(confirmed on main @ e0f8d9b2047af417d8faf354b675941f3dac9891)", "v2.11.0", "no"},
		{"unreadable", "v2.11.4 || v3.0.0", "unknown"},
		{"unreadable", "v2.11.3, unknown, v2.11.5", "unknown"},
		{"unreadable", "v2.11.3, unknown", "no"},
		{"<=v2.11.4", "v1.11.0, v2.11.5", "yes"},
		{"unreadable", "v2.11.3; v2.11.4", "no"},
		{"unreadable", "n/a", "unknown"},
		{"unreadable", "", "unknown"},
		{"<=v2.11.4", "", "yes"},
	} {
		t.Run(tt.vulnerable+"/"+tt.patched, func(t *testing.T) {
			c := withAdvisory(history, "github.com/caddyserver/caddy/v2", tt.vulnerable, tt.patched)
			p := pin{Name: "caddy", Current: "2.11.4", Security: "unknown"}
			err := c.discover(&p)
			p.gate(waiver{}, today)
			if (err != nil) != (tt.want == "unknown") || p.Security != tt.want ||
				tt.want == "yes" && (!p.Blocked || tt.patched != "" && (p.Newest != "2.11.7" || p.SecurityWait != 1) || tt.patched == "" && p.Age != nil) {
				t.Fatalf("%+v %v", p, err)
			}
		})
	}
}

func TestStandalonePackages(t *testing.T) {
	const history = `[{"tag_name":"v11.28.8","published_at":"2026-12-22T01:00:00Z"},{"tag_name":"v11.28.7"}]`
	for _, pkg := range []string{"pnpm", "@pnpm/exe", "@pnpm/linux-x64", "@pnpm/linux-arm64", "@pnpm/linuxstatic-arm64", "@pnpm/linuxstatic-x64", "@pnpm/cafs", "@pnpm/macos-arm64"} {
		c := withAdvisory(history, pkg, ">=11.0.0 <11.28.8", ">=11.28.8 <12.0.0")
		p := pin{Name: "pnpm", Current: "11.28.7"}
		c.check(&p)
		want := pkg != "@pnpm/cafs" && pkg != "@pnpm/macos-arm64"
		if p.Error != "" || (p.Security == "yes") != want || (p.Newest == "11.28.8") != want {
			t.Fatal(pkg, p)
		}
	}
}

func TestOnlyNewMajorFix(t *testing.T) {
	c := withAdvisory(`[{"tag_name":"v12.0.1","published_at":"2026-12-10T01:00:00Z"},{"tag_name":"v11.28.4","published_at":"2026-12-01T01:00:00Z"},{"tag_name":"v11.28.3"}]`,
		"pnpm", ">= 11.5.3 < 11.28.5", ">=12.0.0")
	p := pin{Name: "pnpm", Current: "11.28.3"}
	c.check(&p)
	p.gate(waiver{}, today)
	report, err := json.Marshal(p)
	if err != nil || !p.Blocked || p.Security != "yes" || p.Error != "" || p.SecurityWait != 12 || p.Age != nil || !strings.Contains(string(report), "new major") {
		t.Fatal(p)
	}
}
