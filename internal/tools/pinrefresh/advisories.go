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

// Pins are stable. A prerelease sorts below the corresponding stable tag.
const tag = `\s*(?:v\.?)?([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})(-[a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*)?`

var (
	advisoryID   = regexp.MustCompile(`^GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}$`)
	alternatives = regexp.MustCompile(`\|\||;`)
	upperComma   = regexp.MustCompile(`,\s*<`)
	interval     = regexp.MustCompile(`^(?:(>=?|=)?` + tag + `)?\s*(?:(<=?)` + tag + `)?$`)
)

func compare(v, other, pre string) int {
	n := manifest.CompareReleases(v, other)
	if n == 0 && pre != "" {
		return 1
	}
	return n
}

func below(v string, m []string) bool {
	n := compare(v, m[2], m[3])
	return n < 0 || n == 0 && m[1] == ">"
}

func above(v string, m []string) bool {
	n := compare(v, m[5], m[6])
	return n > 0 || n == 0 && m[4] == "<"
}

// A bounded patch line can identify an earlier fix. Otherwise require
// every readable threshold. A bare vulnerable tag gives no lower bound.
func affected(v, vulnerable, patched string) bool {
	patched = upperComma.ReplaceAllString(strings.TrimSpace(patched), " <")
	found, past := false, true
	for _, part := range alternatives.Split(strings.ReplaceAll(patched, ",", ";"), -1) {
		m := interval.FindStringSubmatch(strings.TrimSpace(part))
		if m == nil || m[2] == "" {
			continue
		}
		found = true
		if below(v, m) {
			past = false
		} else if m[4] != "" && !above(v, m) {
			return false
		}
	}
	if found && past {
		return false
	}
	for _, part := range alternatives.Split(upperComma.ReplaceAllString(vulnerable, " <"), -1) {
		m := interval.FindStringSubmatch(strings.TrimSpace(part))
		if m != nil && (strings.HasPrefix(m[1], ">") && below(v, m) ||
			patched == "" && m[4] != "" && above(v, m)) {
			continue
		}
		return true
	}
	return false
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
	source := nodeIndex
	if id != "node" {
		source = "https://github.com/" + p.repo + "/security/advisories/" + id
		p.Review = append(p.Review, id+" needs a look. "+source)
	}
	if !slices.Contains(p.Advisories, id) {
		p.Advisories = append(p.Advisories, id)
	}
	if p.Fix == "" || age > p.SecurityWait {
		p.Fix, p.SecurityWait, p.Source = fix, age, source
	}
}

func (a advisory) affects(name, version string) bool {
	if strings.HasPrefix(name, "tmux.") {
		return true
	}
	for _, entry := range a.Vulnerabilities {
		if relevant(name, entry.Package.Name) && affected(version, entry.Range, entry.Patched) {
			return true
		}
	}
	return false
}

// Releases are in increasing version order. All entries for the advisory
// must clear, including those for the standalone executable.
func (a advisory) fix(name string, releases []release) release {
	for _, r := range releases {
		if !a.affects(name, r.Tag) {
			return r
		}
	}
	return release{}
}

func (c checker) advisories(api string, p *pin, missed []release) error {
	var entries []advisory
	if p.Name != "node" {
		err := pages(c, api+"/security-advisories?state=published&per_page=100", func(a advisory) bool {
			if a.Withdrawn == nil {
				entries = append(entries, a)
			}
			return false
		})
		if err != nil {
			return err
		}
	}
	for _, a := range entries {
		if !advisoryID.MatchString(a.ID) || len(a.Vulnerabilities) == 0 || (a.State != "" && a.State != "published") {
			return errors.New("unrecognised advisory for " + p.Name)
		}
		if !a.affects(p.Name, p.Current) {
			continue
		}
		fix := a.fix(p.Name, missed)
		age := 0
		if fix.Tag == "" {
			p.FixNote = "No published fix was identified for " + a.ID + "."
		} else {
			if fix.Published.IsZero() || fix.Published.After(c.now) {
				return fmt.Errorf("invalid publication date for %s", fix.Tag)
			}
			if !p.suitable(fix.Tag) {
				p.FixNote = "The fix for " + a.ID + " needs a new major."
			}
			age = days(c.now, fix.Published)
		}
		p.record(a.ID, fix.Tag, age)
	}
	p.Security = "no"
	if len(p.Advisories) != 0 {
		p.Security = "yes"
	}
	// Recheck each candidate. An update may itself introduce an issue.
	for _, r := range missed {
		if !p.suitable(r.Tag) || manifest.CompareReleases(r.Tag, p.Newest) <= 0 {
			continue
		}
		for _, a := range entries {
			if a.affects(p.Name, p.Newest) && !a.affects(p.Name, r.Tag) {
				age := days(c.now, r.Published)
				p.Newest, p.Age = r.Tag, &age
				break
			}
		}
	}
	return nil
}
