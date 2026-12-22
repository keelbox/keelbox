package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/manifest"
)

type advisory struct {
	ID              string  `json:"ghsa_id"`
	Withdrawn       *string `json:"withdrawn_at"`
	State           string
	Vulnerabilities []struct {
		Package struct{ Name string }
		Range   string `json:"vulnerable_version_range"`
		Patched string `json:"patched_versions"`
	}
}

var (
	advisoryID   = regexp.MustCompile(`^GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}$`)
	alternatives = regexp.MustCompile(`\|\||;`)
	term         = regexp.MustCompile(`^(<=?|>=?|=)?\s*(?:v\.?)?([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})(-[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*)?($|\s*,\s*|\s+)`)
)

// Only stable pins and releases are compared. A prerelease sorts below
// the stable version with the same three numbers.
type bound struct {
	op, version string
	pre         bool
}

func (b bound) matches(v string) bool {
	n := manifest.CompareReleases(v, b.version)
	if n == 0 && b.pre {
		n = 1
	}
	switch b.op {
	case ">":
		return n > 0
	case ">=":
		return n >= 0
	case "<":
		return n < 0
	case "<=":
		return n <= 0
	default:
		return n == 0
	}
}

func bounds(s string) ([]bound, bool) {
	s = strings.TrimSpace(s)
	if before, ok := strings.CutSuffix(s, " and later"); ok {
		s = ">=" + before
	}
	var out []bound
	for s != "" {
		m := term.FindStringSubmatch(s)
		if m == nil {
			return out, false
		}
		out = append(out, bound{m[1], m[2], m[3] != ""})
		s = s[len(m[0]):]
		if s == "" && strings.Contains(m[4], ",") {
			return out, false
		}
	}
	return out, len(out) > 0
}

// Patched versions are lower bounds even when given as bare tags.
// Some entries list separate fixes for several supported lines.
func patches(s string) [][]bound {
	var out [][]bound
	for _, part := range alternatives.Split(s, -1) {
		start := len(out)
		for field := range strings.SplitSeq(part, ",") {
			terms, ok := bounds(field)
			if !ok {
				continue
			}
			for _, b := range terms {
				if strings.HasPrefix(b.op, "<") {
					if len(out) > start {
						out[len(out)-1] = append(out[len(out)-1], b)
					}
					continue
				}
				if b.op != ">" {
					b.op = ">="
				}
				out = append(out, []bound{b})
			}
		}
	}
	return out
}

func matches(v string, terms []bound) bool {
	for _, b := range terms {
		if !b.matches(v) {
			return false
		}
	}
	return true
}

func affected(v, raw string, fixes [][]bound) (bool, bool) {
	past := len(fixes) > 0
	for _, line := range fixes {
		past = past && line[0].matches(v)
	}
	known, hit := true, false
	for _, part := range alternatives.Split(raw, -1) {
		terms, ok := bounds(part)
		known = known && ok
		if ok && matches(v, terms) {
			// Some ranges give only the version that introduced the issue.
			open := len(terms) == 1 && strings.HasPrefix(terms[0].op, ">")
			hit = hit || !open || !past
		}
	}
	if !known {
		return false, past
	}
	return hit, true
}

func relevant(name, pkg string) bool {
	if pkg == "" {
		return true
	}
	switch name {
	case "pnpm":
		return pkg == "pnpm" || pkg == "@pnpm/exe" || pkg == "@pnpm/linux-x64" ||
			pkg == "@pnpm/linux-arm64" || strings.HasPrefix(pkg, "@pnpm/linuxstatic-")
	case "mise":
		return pkg == "mise" || pkg == "jdx/mise"
	}
	return true
}

func (p *pin) record(id, fix string, age int) {
	if !slices.Contains(p.Advisories, id) {
		p.Advisories = append(p.Advisories, id)
	}
	if p.Fix == "" || age > p.SecurityWait {
		p.Fix, p.SecurityWait = fix, age
		if id != "node" {
			p.Source = "https://github.com/" + p.repo + "/security/advisories/" + id
		}
	}
}

func (c checker) checkAdvisory(p *pin, a advisory, missed map[string]release) error {
	if a.Withdrawn != nil {
		return nil
	}
	if !advisoryID.MatchString(a.ID) || len(a.Vulnerabilities) == 0 || (a.State != "" && a.State != "published") {
		return errors.New("unrecognised advisory for " + p.Name)
	}
	if missed == nil {
		return errors.New("cannot map a plugin advisory to a commit")
	}
	for _, v := range a.Vulnerabilities {
		if !relevant(p.Name, v.Package.Name) {
			continue
		}
		lines := patches(v.Patched)
		hit, known := affected(p.Current, v.Range, lines)
		if !known {
			return fmt.Errorf("unrecognised vulnerable range in %s", a.ID)
		}
		if !hit {
			continue
		}
		fix := ""
		for _, line := range lines {
			if line[0].matches(p.Current) {
				continue // A threshold already passed cannot fix this pin.
			}
			for tag := range missed {
				if matches(tag, line) && (fix == "" || manifest.CompareReleases(tag, fix) < 0) {
					fix = tag
				}
			}
		}
		if fix == "" {
			p.FixNote = "No published fix was identified."
			p.record(a.ID, "", 0)
			continue
		}
		date := missed[fix].Published
		if date.IsZero() || date.After(c.now) {
			return fmt.Errorf("invalid publication date for %s", fix)
		}
		if !p.suitable(fix) {
			p.FixNote = "The fix needs a new major."
		}
		p.record(a.ID, fix, days(c.now, date))
	}
	return nil
}

func (c checker) advisories(api string, p *pin, missed map[string]release) error {
	if p.Name != "node" {
		var invalid error
		err := pages(c, api+"/security-advisories?state=published&per_page=100", func(a advisory) bool {
			if invalid == nil {
				invalid = c.checkAdvisory(p, a, missed)
			}
			return invalid != nil
		})
		if err != nil || invalid != nil {
			return errors.Join(err, invalid)
		}
	}
	p.Security = "no"
	if len(p.Advisories) != 0 {
		p.Security = "yes"
	}
	return nil
}
