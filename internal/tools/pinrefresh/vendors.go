package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/manifest"
)

const nodeIndex = "https://nodejs.org/dist/index.json"
const coolingOff = 72 * time.Hour

// imagePin is the Ubuntu cloud image, which is no GitHub release: its
// versions are the dated directories of a listing.
const imagePin = "ubuntu_image"

var (
	version  = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$`)
	serial   = regexp.MustCompile(`^20[0-9]{6}(\.[0-9]{1,3})?$`)
	imageDir = regexp.MustCompile(`href="release-([0-9.]+)/"`)
	commit   = regexp.MustCompile(`^[a-f0-9]{40}$`)
	repoPage = regexp.MustCompile(`^https://api[.]github[.]com/repositories/[0-9]+/([a-z-]+)$`)
	nextLink = regexp.MustCompile(`<([^>]+)>; rel="next"`)
)

type githubTransport struct{ http.RoundTripper }

// Add the token only to the outgoing copy. The client builds redirects
// from the original request, so even a subdomain cannot inherit it.
func (t githubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme == "https" && req.URL.Host == "api.github.com" {
		if token := cmp.Or(os.Getenv("GITHUB_TOKEN"), os.Getenv("GH_TOKEN")); token != "" {
			req = req.Clone(req.Context())
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	return t.RoundTripper.RoundTrip(req)
}

func (c checker) get(url string) ([]byte, string, error) {
	resp, err := c.client.Get(url) //nolint:gosec // Vendor endpoints are fixed and pagination stays on the same endpoint.
	if err != nil {
		return nil, "", fmt.Errorf("could not fetch %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		if resp.Request != nil && resp.Request.URL.Host == "api.github.com" &&
			(resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			if resp.StatusCode == http.StatusTooManyRequests || resp.Header.Get("X-RateLimit-Remaining") == "0" ||
				resp.Header.Get("Retry-After") != "" || strings.Contains(strings.ToLower(string(body)), "rate limit") {
				return nil, "", fmt.Errorf("%s returned HTTP %d: GitHub API rate limit exceeded", url, resp.StatusCode)
			}
		}
		return nil, "", fmt.Errorf("%s returned HTTP %d", url, resp.StatusCode)
	}
	const limit = 32 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(b) > limit {
		return nil, "", fmt.Errorf("could not read %s within 32 MiB", url)
	}
	link := nextLink.FindStringSubmatch(resp.Header.Get("Link"))
	if link != nil {
		return b, link[1], nil
	}
	return b, "", nil
}

// GitHub uses page numbers for releases and cursors for advisories.
func pages[T any](c checker, url string, visit func(T) bool) error {
	base, _, _ := strings.Cut(url, "?")
	numeric := ""
	for n := 0; url != ""; n++ {
		endpoint, _, _ := strings.Cut(url, "?")
		if endpoint != base && numeric == "" {
			if m := repoPage.FindStringSubmatch(endpoint); m != nil && strings.HasPrefix(base, "https://api.github.com/repos/") && strings.HasSuffix(base, "/"+m[1]) {
				numeric = endpoint
			}
		}
		if n >= 50 || endpoint == "" || (endpoint != base && endpoint != numeric) {
			return errors.New("unexpected pagination for " + base)
		}
		data, next, err := c.get(url)
		if err != nil {
			return err
		}
		var rows []T
		if err := json.Unmarshal(data, &rows); err != nil || rows == nil {
			return errors.New("invalid response from " + base)
		}
		done := false
		for _, row := range rows {
			if visit(row) {
				done = true
			}
		}
		if done {
			break
		}
		url = next
	}
	return nil
}

type release struct {
	Tag        string    `json:"tag_name"`
	Published  time.Time `json:"published_at"`
	Prerelease bool
	Draft      bool
	// Node publishes a date, an LTS codename (or false) and a security boolean.
	Version  string
	Date     string
	LTS      any
	Security *bool
}

type revision struct {
	SHA     string
	Commit  struct{ Committer struct{ Date time.Time } }
	Parents []struct{ SHA string }
}

// The first row is the default branch head. A merged branch can interleave
// with the first parents, even across page boundaries.
func (c checker) plugin(p *pin, api string) error {
	rows := map[string]revision{}
	next := ""
	var line []revision
	err := pages(c, api+"/commits?per_page=100", func(r revision) bool {
		if len(rows) == 0 && len(line) == 0 {
			next = r.SHA
		}
		rows[r.SHA] = r
		for next != p.Current {
			parent, ok := rows[next]
			if !ok || len(parent.Parents) == 0 {
				return false
			}
			delete(rows, next)
			line = append(line, parent)
			next = parent.Parents[0].SHA
		}
		_, seen := rows[next]
		return seen
	})
	if err != nil {
		return err
	}
	if _, ok := rows[p.Current]; !ok || next != p.Current {
		return errors.New("current pin missing from first-parent history at " + api)
	}
	p.Newest = p.Current
	for i, r := range line {
		date := r.Commit.Committer.Date
		if !commit.MatchString(r.SHA) || date.IsZero() || date.After(c.now) {
			return errors.New("invalid commit or date at " + api)
		}
		age := days(c.now, date)
		p.Wait = max(p.Wait, age)
		if c.now.Sub(date) >= coolingOff && p.Age == nil {
			p.Newest, p.Age = r.SHA, &age
		} else if i == 0 {
			p.hold(r.SHA, date)
		}
	}
	return c.advisories(api, p, nil)
}

func (p *pin) hold(v string, date time.Time) {
	p.Held = v
	p.HeldUntil = date.Add(coolingOff).UTC().Format(time.RFC3339)
}

func (p pin) suitable(v string) bool {
	major, _, _ := strings.Cut(p.Current, ".")
	return p.Name == "mise" || p.Name == imagePin || strings.HasPrefix(v, major+".")
}

func (p pin) images() string {
	return "https://cloud-images.ubuntu.com/releases/" + p.image.Codename + "/"
}

// images calls visit for each dated image of the pin's Ubuntu release.
func (c checker) images(p *pin, visit func(release) bool) error {
	page, _, err := c.get(p.images())
	if err != nil {
		return err
	}
	for _, m := range imageDir.FindAllStringSubmatch(string(page), -1) {
		if !serial.MatchString(m[1]) {
			return errors.New("unexpected image " + m[1] + " at " + p.images())
		}
		date, err := time.Parse("20060102", m[1][:8])
		if err != nil {
			return err
		}
		visit(release{Tag: m[1], Published: date})
	}
	return nil
}

func (c checker) discover(p *pin) error {
	api := "https://api.github.com/repos/" + p.repo
	if strings.HasPrefix(p.Name, "tmux.") {
		return c.plugin(p, api)
	}
	url := api + "/releases?per_page=100"
	if p.Name == "node" {
		url = nodeIndex
	}
	var missed []release
	found := false
	valid := version
	visit := func(r release) bool {
		if p.Name == "node" {
			codename, _ := r.LTS.(string)
			if codename == "" {
				return false
			}
			r.Tag = r.Version
			r.Published, _ = time.Parse(time.DateOnly, r.Date)
		}
		v := strings.TrimPrefix(r.Tag, "v")
		if r.Prerelease || r.Draft || !valid.MatchString(v) {
			return false
		}
		if v == p.Current {
			found = true
			return true
		}
		if manifest.CompareReleases(v, p.Current) <= 0 {
			return false
		}
		r.Tag = v
		missed = append(missed, r)
		return false
	}
	var err error
	if p.Name == imagePin {
		url, valid = p.images(), serial
		err = c.images(p, visit)
	} else {
		err = pages(c, url, visit)
	}
	if err != nil {
		return err
	}
	if !found {
		return errors.New("current pin missing from vendor history at " + url)
	}
	p.Newest = p.Current
	slices.SortFunc(missed, func(a, b release) int { return manifest.CompareReleases(a.Tag, b.Tag) })
	var newest release
	for _, r := range missed {
		if !p.suitable(r.Tag) {
			p.Major = r.Tag
			continue
		}
		newest = r
		if r.Published.IsZero() || r.Published.After(c.now) {
			return errors.New("invalid publication date at " + url)
		}
		age := days(c.now, r.Published)
		p.Wait = max(p.Wait, age)
		if c.now.Sub(r.Published) >= coolingOff {
			p.Newest, p.Age = r.Tag, &age
		}
		if p.Name == "node" {
			if r.Security == nil {
				return errors.New("missing Node security flag")
			}
			if *r.Security {
				p.record("node", r.Tag, age)
				p.Newest, p.Age = r.Tag, &age
			}
		}
	}
	if err := c.advisories(api, p, missed); err != nil {
		return err
	}
	if newest.Tag != "" && newest.Tag != p.Newest && c.now.Sub(newest.Published) < coolingOff {
		p.hold(newest.Tag, newest.Published)
	}
	return nil
}

func days(now, then time.Time) int {
	return int(now.UTC().Truncate(24*time.Hour).Sub(then.UTC().Truncate(24*time.Hour)) / (24 * time.Hour))
}
