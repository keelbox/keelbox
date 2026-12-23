package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/manifest"
)

var today = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Fixtures retain only the fields the tool reads, from the vendor URLs in
// vendors.go and verify.go. The transport never opens a socket.
type transport func(string) string

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) {
	body := f(req.URL.String())
	status := 200
	if body == "" {
		status = 503
	}
	header := http.Header{}
	if first, link, ok := strings.Cut(body, "\nLink: "); ok {
		body = first
		header.Set("Link", link)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func fake(f transport) checker {
	return checker{client: &http.Client{Transport: f}, now: today}
}

func TestVersionsAndSecurity(t *testing.T) {
	node := read(t, "testdata/node.json")
	pnpm := read(t, "testdata/pnpm.json")
	adv := read(t, "testdata/advisories.json")
	add := func(rows, extra string) string { return "[" + extra + "," + rows[1:] }
	for _, tt := range []struct {
		name, current, releases, advisories, newest, major, security string
		wait, securityWait                                           int
	}{
		{"node", "24.22.2", add(node, `{"version":"v26.1.0","lts":"Other"},{"version":"v24.25.0","lts":false},{"version":"v24.26.0-rc.1","lts":"Krypton"}`), "", "24.24.0", "26.1.0", "yes", 42, 42},
		{"node", "24.22.3", strings.Replace(node, "true", "false", 1), "", "24.24.0", "", "no", 22, 0},
		{"node", "24.23.0", strings.Replace(node, "security", "absent", 1), "", "24.24.0", "", "unknown", 15, 0},
		{"pnpm", "12.25.0", add(pnpm, `{"tag_name":"v12.30.2","published_at":"2026-12-22T11:00:00Z"}`), adv, "12.30.1", "", "yes", 23, 20},
		{"pnpm", "12.25.0", add(pnpm, `{"tag_name":"v13.0.0"},{"tag_name":"v12.40.0","draft":true},{"tag_name":"v12.39.0","prerelease":true}`), adv, "12.30.1", "13.0.0", "yes", 23, 20},
		{"pnpm", "12.26.0", pnpm, adv, "12.30.1", "", "no", 6, 0},
		{"pnpm", "12.25.0", pnpm, strings.Replace(adv, "null", "`DATE`", 1), "12.30.1", "", "unknown", 23, 0},
		{"pnpm", "12.25.0", pnpm, strings.Replace(adv, "null", "\"2026-12-03\"", 1), "12.30.1", "", "no", 23, 0},
		{"pnpm", "12.25.0", pnpm, "", "12.30.1", "", "unknown", 23, 0},
		{"pnpm", "12.25.0", pnpm, "[{}]", "12.30.1", "", "unknown", 23, 0},
		{"pnpm", "12.25.0", "", "", "", "", "unknown", 0, 0},
		{"restic", "0.9.1", `[{"tag_name":"v1.0.0"},{"tag_name":"v0.10.1","published_at":"2026-12-19T12:00:00Z"},{"tag_name":"v0.9.1"}]`, "[]", "0.10.1", "1.0.0", "no", 3, 0},
		{"caddy", "2.11.8", `[{"tag_name":"v2.11.9","published_at":"2026-12-01T00:00:00Z"},{"tag_name":"v2.11.8"}]`, strings.NewReplacer(">= 12.25.0, <= 12.25.1", "< v2.11.9", ">=12.26.0", "v2.11.9").Replace(adv), "2.11.9", "", "yes", 21, 21},
	} {
		t.Run(tt.name+"/"+tt.current, func(t *testing.T) {
			c := fake(func(url string) string {
				if strings.Contains(url, "security-advisories") {
					return tt.advisories
				}
				return tt.releases
			})
			p := pin{Name: tt.name, Current: tt.current, Security: "unknown", repo: "owner/repo"}
			err := c.discover(&p)
			if (err != nil) != (tt.security == "unknown") || p.Newest != tt.newest || p.Major != tt.major || p.Security != tt.security || p.Wait != tt.wait || p.SecurityWait != tt.securityWait {
				t.Fatalf("got %+v, %v", p, err)
			}
			if strings.Contains(tt.releases, "12.30.2") && p.Held != "12.30.2" {
				t.Fatal(p)
			}
			if tt.name == "pnpm" && tt.security == "yes" && (!strings.HasSuffix(p.Source, "/GHSA-pr7v-3fmr-r8wp") || *p.Age != 5) {
				t.Fatal(p)
			}
		})
	}
}

func TestImages(t *testing.T) {
	for _, tt := range []struct {
		name, current, listing, newest, held string
		wait                                 int
		fails                                bool
	}{
		{"newest", "20261213", `<a href="release-20261017/"><a href="release-20261213/">`, "20261213", "", 0, false},
		{"behind", "20261017", `<a href="release-20261017/"><a href="release-20261221/"><a href="release-20261213/">`, "20261213", "20261221", 9, false},
		{"pin gone", "20260101", `<a href="release-20261213/">`, "", "", 0, true},
		{"odd name", "20261213", `<a href="release-20261213/"><a href="release-24.04/">`, "", "", 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := fake(func(url string) string {
				if url != "https://cloud-images.ubuntu.com/releases/noble/" {
					t.Fatal(url)
				}
				return tt.listing
			})
			p := pin{Name: imagePin, Current: tt.current, image: manifest.UbuntuImage{Codename: "noble"}}
			if err := c.discover(&p); (err != nil) != tt.fails || p.Newest != tt.newest || p.Held != tt.held || p.Wait != tt.wait {
				t.Fatalf("got %+v, %v", p, err)
			}
		})
	}
}

func TestPluginHeadAndPagination(t *testing.T) {
	current := strings.Repeat("a", 40)
	c := fake(func(url string) string {
		switch {
		case strings.Contains(url, "security-advisories"):
			return "[]"
		case strings.HasSuffix(url, "?page=2"):
			return fmt.Sprintf(`[{"sha":%q}]`, current)
		case strings.Contains(url, "/commits?per_page="):
			return read(t, "testdata/commits.json") + "\nLink: <https://api.github.com/repos/tmux-plugins/tmux-resurrect/commits?page=2>; rel=\"next\""
		}
		return ""
	})
	p := pin{Name: "tmux.resurrect", repo: "tmux-plugins/tmux-resurrect", Current: current}
	c.check(&p)
	if p.Error != "" || p.Newest != "cff343cf9e81983d3da0c8562b01616f12e8d548" || p.Age == nil || *p.Age < 30 || p.Security != "no" {
		t.Fatal(p)
	}
}

func TestCoolingOffBoundary(t *testing.T) {
	head, older, current := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	for _, tt := range []struct{ name, current, older, newest, history string }{
		{"mise", "2026.12.1", "2026.12.2", "2027.1.1", `[
			{"tag_name":"v2027.1.2","prerelease":true},
			{"tag_name":"v2027.1.1","published_at":"2027-01-01T12:00:00Z"},
			{"tag_name":"v2026.12.2","published_at":"2026-12-04T12:00:00Z"},
			{"tag_name":"v2026.12.1"}]`},
		{"tmux.continuum", current, older, head, fmt.Sprintf(`[
			{"sha":%q,"parents":[{"sha":%q}],"commit":{"committer":{"date":"2027-01-01T12:00:00Z"}}},
			{"sha":%q,"parents":[{"sha":%q}],"commit":{"committer":{"date":"2026-12-04T12:00:00Z"}}},
			{"sha":%q}]`, head, older, older, current, current)},
	} {
		c := fake(func(url string) string {
			if strings.Contains(url, "security-advisories") {
				return "[]"
			}
			return tt.history
		})
		for _, before := range []time.Duration{time.Second, 0} {
			c.now = time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC).Add(-before)
			p := pin{Name: tt.name, Current: tt.current}
			if err := c.discover(&p); err != nil {
				t.Fatal(err)
			}
			p.gate(waiver{}, c.now)
			if p.Major != "" || p.Wait != 31 || !p.Blocked || p.Age == nil || p.Security != "no" {
				t.Fatal(p)
			}
			if before > 0 {
				if p.Newest != tt.older || *p.Age != 31 || p.Held != tt.newest || p.HeldUntil != "2027-01-04T12:00:00Z" {
					t.Fatal(p)
				}
			} else if p.Newest != tt.newest || *p.Age != 3 || p.Held != "" || p.HeldUntil != "" {
				t.Fatal(p)
			}
		}
	}
}

func TestCoolingOffAndDeadlines(t *testing.T) {
	for _, tt := range []struct {
		current, newest, security string
		wait, securityWait        int
		blocked                   bool
	}{
		{"24.24.0", "24.24.0", "no", 1, 0, false},
		{"24.23.0", "24.24.0", "yes", 2, 2, true},
		{"24.22.3", "24.24.0", "yes", 22, 2, true},
		{"24.22.2", "24.24.0", "yes", 42, 42, true},
	} {
		c := fake(func(string) string {
			node := strings.Replace(read(t, "testdata/node.json"), "2026-12-07", "2026-12-20", 1)
			return `[{"version":"v24.25.0","date":"2026-12-21","lts":"Krypton","security":false},` + node[1:]
		})
		p := pin{Name: "node", Current: tt.current}
		c.check(&p)
		p.gate(waiver{}, c.now)
		if p.Error != "" || p.Newest != tt.newest || (p.Age == nil) != (tt.current == tt.newest) ||
			p.Held != "24.25.0" || p.HeldUntil != "2026-12-24T00:00:00Z" ||
			p.Security != tt.security || p.Wait != tt.wait || p.SecurityWait != tt.securityWait || p.Blocked != tt.blocked {
			t.Fatal(p)
		}
	}
}

func TestOnlyExemptTheFix(t *testing.T) {
	c := fake(func(url string) string {
		if strings.Contains(url, "security-advisories") {
			return read(t, "testdata/advisories.json")
		}
		return `[{"tag_name":"v12.26.1","published_at":"2026-12-22T01:00:00Z"},
			{"tag_name":"v12.26.0","published_at":"2026-12-21T01:00:00Z"},
			{"tag_name":"v12.25.0"}]`
	})
	p := pin{Name: "pnpm", Current: "12.25.0"}
	c.check(&p)
	p.gate(waiver{}, c.now)
	if p.Error != "" || p.Newest != "12.26.0" || p.Held != "12.26.1" || p.Security != "yes" || p.SecurityWait != 1 || !p.Blocked {
		t.Fatal(p)
	}
}

type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	resp := f(req)
	resp.Request = req
	return resp, nil
}

func TestGitHubToken(t *testing.T) {
	const api = "https://api.github.com/repos/test"
	for _, tt := range []struct{ github, gh, want string }{
		{"first", "second", "Bearer first"},
		{"", "second", "Bearer second"},
		{"", "", ""},
	} {
		t.Setenv("GITHUB_TOKEN", tt.github)
		t.Setenv("GH_TOKEN", tt.gh)
		for _, other := range []string{"https://github.com/download", nodeIndex, "https://sub.api.github.com/", "http://api.github.com/", "https://api.github.com:8443/"} {
			calls := 0
			tr := roundTrip(func(req *http.Request) *http.Response {
				calls++
				if req.URL.String() == api {
					if req.Header.Get("Authorization") != tt.want {
						t.Fatal("unexpected GitHub authorisation")
					}
					return &http.Response{StatusCode: 302, Header: http.Header{"Location": {other}}}
				}
				if req.URL.String() != other || req.Header.Get("Authorization") != "" {
					t.Fatalf("unexpected request or authorisation for %s", other)
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}
			})
			c := checker{client: &http.Client{Transport: githubTransport{tr}}}
			for _, url := range []string{api, other} {
				if _, _, err := c.get(url); err != nil {
					t.Fatal(err)
				}
			}
			if calls != 3 {
				t.Fatal("missing redirect or direct request")
			}
		}
	}
}

func TestGitHubRateLimit(t *testing.T) {
	for _, tt := range []struct {
		status             int
		remaining, message string
		limited            bool
	}{
		{403, "0", "", true},
		{403, "5", "You have exceeded a secondary rate limit.", true},
		{403, "5", "Forbidden", false},
		{429, "", "", true},
	} {
		tr := roundTrip(func(req *http.Request) *http.Response {
			h := http.Header{}
			h.Set("X-RateLimit-Remaining", tt.remaining)
			return &http.Response{StatusCode: tt.status, Header: h, Body: io.NopCloser(strings.NewReader(tt.message + " private"))}
		})
		c := checker{client: &http.Client{Transport: tr}}
		_, _, err := c.get("https://api.github.com/repos/test")
		if err == nil || strings.Contains(err.Error(), "rate limit") != tt.limited || strings.Contains(err.Error(), "private") {
			t.Fatalf("unexpected error for HTTP %d", tt.status)
		}
	}
}

func TestReleaseLinks(t *testing.T) {
	const next = "https://api.github.com/repositories/29207621/releases?per_page=100&page=2"
	for _, link := range []string{next, strings.Replace(next, "releases", "commits", 1),
		strings.Replace(next, "29207621", "foo", 1), strings.Replace(next, ".com", ".com.evil", 1),
		strings.Replace(next, "https:", "http:", 1), strings.Replace(next, "releases", "releases/other", 1)} {
		c := fake(func(url string) string {
			switch url {
			case "https://api.github.com/repos/caddyserver/caddy/releases?per_page=100":
				return "[]\nLink: <" + link + `>; rel="next", <https://api.github.com/repositories/29207621/releases?per_page=100&page=2>; rel="last"`
			case next:
				return `[{"tag_name":"v2.11.4"}]`
			case "https://api.github.com/repos/caddyserver/caddy/security-advisories?state=published&per_page=100":
				return "[]"
			default:
				t.Fatalf("unexpected URL %s", url)
				return ""
			}
		})
		p := pin{Name: "caddy", repo: "caddyserver/caddy", Current: "2.11.4"}
		if err := c.discover(&p); (err == nil) != (link == next) {
			t.Fatalf("%s: %v", link, err)
		}
	}
}

func TestFirstParents(t *testing.T) {
	head, side, parent, base := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	c := fake(func(url string) string {
		if strings.Contains(url, "security-advisories") {
			return "[]"
		}
		return fmt.Sprintf(`[
		{"sha":%q,"parents":[{"sha":%q},{"sha":%q}],"commit":{"committer":{"date":"2026-12-22T01:00:00Z"}}},
		{"sha":%q,"parents":[{"sha":%q}],"commit":{"committer":{"date":"2026-12-01T01:00:00Z"}}},
		{"sha":%q,"parents":[{"sha":%q}],"commit":{"committer":{"date":"2026-12-02T01:00:00Z"}}},
		{"sha":%q}]`, head, parent, side, side, base, parent, base, base)
	})
	for _, current := range []string{base, side} {
		p := pin{Name: "tmux.continuum", Current: current}
		c.check(&p)
		if current == side && p.Error == "" || current == base && (p.Error != "" || p.Newest != parent || p.Wait != 20 || p.Held != head) {
			t.Fatal(p)
		}
	}
}
