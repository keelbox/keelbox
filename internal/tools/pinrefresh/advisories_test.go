package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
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
		{">= 2.7.0, <= 2.10.2", "v2.11.5", "yes"},
		{">= 2.11.5, <= 2.12.0", "v2.12.1", "no"},
		{"< 2.11.0", "unreadable", "yes"},
		{"2.11.x", "", "yes"},
		{"< 2.12", "", "yes"},
		{"affected until further notice", "", "yes"},
		{"unreadable", ">=2.11.4 <3.0.0 || >=3.0.1", "no"},
		{"v2.4.0 and later", "v2.11.3", "no"},
		{"v2.4.0 and later", "v2.11.5", "yes"},
		{"0.0.0", ">0.0.0", "no"},
		{"= 1.2.3 || = 2.11.4", "v2.11.5", "yes"},
		{"< 2.0.0; >1.2.3", ">2.11.4", "yes"},
		{">=2.11.4-alpha.0 <2.11.4-alpha.5", ">=2.11.4-alpha.5", "no"},
		{">=2.11.4-alpha.0 <2.11.5-alpha.5", ">=2.11.5-alpha.5", "yes"},
		{"(confirmed on main @ e0f8d9b2047af417d8faf354b675941f3dac9891)", "v2.11.0", "no"},
		{"unreadable", "v2.11.4 || v3.0.0", "yes"},
		{"unreadable", "v2.11.3, unknown, v2.11.5", "yes"},
		{"unreadable", "v2.11.3, unknown", "yes"},
		{"unreadable", ">=2.11.3 <3.0.0, unknown", "yes"},
		{"unreadable", ">=1.1.0 <2.0.0", "yes"},
		{"<=v2.11.4", "v1.11.0, v2.11.5", "yes"},
		{"unreadable", "v2.11.3; v2.11.4", "no"},
		{"unreadable", "n/a", "yes"},
		{"unreadable", "", "yes"},
		{"<=v2.11.4", "", "yes"},
	} {
		t.Run(tt.vulnerable+"/"+tt.patched, func(t *testing.T) {
			c := withAdvisory(history, "github.com/caddyserver/caddy/v2", tt.vulnerable, tt.patched)
			p := pin{Name: "caddy", Current: "2.11.4", Security: "unknown"}
			err := c.discover(&p)
			p.gate(waiver{}, today)
			if err != nil || p.Security != tt.want || p.Blocked != (tt.want == "yes") {
				t.Fatalf("%+v %v", p, err)
			}
			if p.Blocked && (len(p.Review) != 1 || !strings.Contains(p.Review[0], "needs a look") || !strings.HasSuffix(p.Review[0], "/GHSA-8qx7-j2v2-x6q5")) {
				t.Fatal(p)
			}
			if p.Fix != "" && (p.Newest != "2.11.6" || p.Held != "2.11.7" || p.SecurityWait != 1) {
				t.Fatal(p)
			}
		})
	}
}

func TestPatchLines(t *testing.T) {
	const split = "<7.33.4 || >=8.0.0 <8.6.8"
	for _, tt := range []struct {
		pin, vulnerable, patched string
		want                     bool
	}{
		{"8.5.0", split, ">=7.33.4 <8.0.0", true},
		{"8.5.0", split, ">=7.33.4 <9.0.0", true},
		{"7.33.4", split, ">=7.33.4 <8.0.0 || >=8.6.8", false},
		{"8.6.8", split, ">=7.33.4 <8.0.0 || >=8.6.8", false},
		{"11.28.7", "<10.34.8 || >=11.0.0 <11.28.8", "10.34.8", true},
		{"11.28.7", "<=11.28.7", "10.34.8, 11.x", true},
		{"12.30.1", ">=11.0.0 <11.28.8", ">=11.28.8 <12.0.0", false},
		{"2.11.9", "v2.4.0 and later", "v2.11.3", false},
	} {
		if got := affected(tt.pin, tt.vulnerable, tt.patched); got != tt.want {
			t.Errorf("%+v: affected = %t", tt, got)
		}
	}
}

func TestVendorAdvisories(t *testing.T) {
	const caddy = `[{"tag_name":"v2.11.3","published_at":"2026-05-12T15:18:58Z"},
		{"tag_name":"v2.11.2","published_at":"2026-03-06T02:43:43Z"},{"tag_name":"v2.11.1"}]`
	const mise = `[{"tag_name":"v2026.9.7","published_at":"2026-09-13T23:42:17Z"},{"tag_name":"v2026.9.5"}]`
	for _, tt := range []struct{ name, fixture, date, history, pin, want, ids string }{
		{"caddy", "caddy-advisories", "2026-05-20", caddy, "2.11.1", "2.11.3", "GHSA-m675-2p33-xv9g GHSA-wwhq-w58m-w29c"},
		{"caddy", "caddy-advisories", "2026-05-20", caddy, "2.11.2", "2.11.3", "GHSA-m675-2p33-xv9g GHSA-wwhq-w58m-w29c"},
		{"caddy", "caddy-advisories", "2026-05-20", caddy, "2.11.3", "2.11.3", ""},
		{"mise", "mise-advisories", "2026-09-14", mise, "2026.9.5", "2026.9.7", "GHSA-6986-cq7v-7cj9"},
		{"mise", "mise-advisories", "2026-09-14", mise, "2026.9.7", "2026.9.7", ""},
		{"mise", "mise-june", "2026-06-30", `[{"tag_name":"v2026.6.4"}]`, "2026.6.4", "2026.6.4", ""},
	} {
		c := fake(func(url string) string {
			if strings.Contains(url, "security-advisories") {
				return read(t, "testdata/"+tt.fixture+".json")
			}
			return tt.history
		})
		c.now, _ = time.Parse(time.DateOnly, tt.date)
		p := pin{Name: tt.name, Current: tt.pin}
		if err := c.discover(&p); err != nil {
			t.Fatal(err)
		}
		p.gate(waiver{}, c.now)
		if p.Newest != tt.want || strings.Join(p.Advisories, " ") != tt.ids ||
			p.Blocked != (tt.ids != "") || (p.Security == "yes") != p.Blocked {
			t.Fatal(p)
		}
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
	if err != nil || !p.Blocked || p.Security != "yes" || p.Error != "" || p.SecurityWait != 12 || p.Newest != "11.28.4" || !strings.Contains(string(report), "new major") {
		t.Fatal(p)
	}
}

func TestProposalIntroducesAdvisory(t *testing.T) {
	const history = `[{"tag_name":"v12.30.2","published_at":"2026-12-22T11:00:00Z"},
		{"tag_name":"v12.30.1","published_at":"2026-12-21T12:00:00Z"},
		{"tag_name":"v12.30.0","published_at":"2026-12-17T12:00:00Z"},{"tag_name":"v12.25.0"}]`
	for _, tt := range []struct{ lower, patched, security, want string }{
		{">=12.30.0", "12.30.1", "no", "12.30.1"},
		{"unreadable", "", "yes", "12.30.0"},
	} {
		c := withAdvisory(history, "pnpm", tt.lower, tt.patched)
		p := pin{Name: "pnpm", Current: "12.25.0"}
		c.check(&p)
		if p.Error != "" || p.Security != tt.security || p.Newest != tt.want || p.Held != "12.30.2" {
			t.Fatal(p)
		}
	}
}

func TestProposalWithoutFix(t *testing.T) {
	const history = `[{"tag_name":"v2.11.12","published_at":"2026-12-18T12:00:00Z"},
		{"tag_name":"v2.11.11","published_at":"2026-12-19T12:00:01Z"},
		{"tag_name":"v2.11.10","published_at":"2026-12-19T12:00:00Z"},{"tag_name":"v2.11.9"}]`
	for _, tt := range []struct{ lower, want string }{
		{">=2.11.10", "2.11.9"},
		{">=2.11.12", "2.11.10"},
	} {
		c := withAdvisory(history, "github.com/caddyserver/caddy/v2", tt.lower, "")
		p := pin{Name: "caddy", Current: "2.11.9", repo: "caddyserver/caddy"}
		if err := c.discover(&p); err != nil {
			t.Fatal(err)
		}
		if p.Newest != tt.want || (p.Age == nil) != (tt.want == p.Current) || p.Age != nil && *p.Age != 3 ||
			p.Security != "no" || p.Held != "" || len(p.Review) != 1 ||
			!strings.Contains(p.Review[0], "2.11.12") || !strings.Contains(p.Review[0], "GHSA-8qx7-j2v2-x6q5") {
			t.Fatal(p)
		}
	}
}

func TestMultipleAdvisories(t *testing.T) {
	c := fake(func(url string) string {
		if strings.Contains(url, "security-advisories") {
			return `[
				{"ghsa_id":"GHSA-aaaa-bbbb-cccc","vulnerabilities":[{"patched_versions":"12.26.0"}]},
				{"ghsa_id":"GHSA-dddd-eeee-ffff","vulnerabilities":[{"vulnerable_version_range":"in all releases"}]},
				{"ghsa_id":"GHSA-gggg-hhhh-iiii","vulnerabilities":[{"patched_versions":"12.27.0"}]}]`
		}
		return `[{"tag_name":"v12.28.0","published_at":"2026-12-22T11:00:00Z"},
			{"tag_name":"v12.27.0","published_at":"2026-12-21T12:00:00Z"},
			{"tag_name":"v12.26.0","published_at":"2026-12-20T12:00:00Z"},{"tag_name":"v12.25.0"}]`
	})
	p := pin{Name: "pnpm", Current: "12.25.0", repo: "pnpm/pnpm"}
	c.check(&p)
	if p.Error != "" || p.Newest != "12.27.0" || p.Held != "12.28.0" || p.Fix != "12.26.0" ||
		p.SecurityWait != 2 || len(p.Review) != 3 || len(p.Advisories) != 3 {
		t.Fatal(p)
	}
}
