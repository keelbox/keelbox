package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/manifest"
	"go.yaml.in/yaml/v3"
)

// The v1 reader uses KnownFields. A one-line YAML mapping in a comment
// keeps release policy out of the installer's schema, including older builds.
type waiver struct {
	Pin, Version, Reason, Expires string
	Advisories                    []string
}

func parseWaivers(data []byte, pins []pin, now time.Time) (map[string]waiver, error) {
	ws := map[string]waiver{}
	for i, line := range strings.Split(string(data), "\n") {
		raw, ok := strings.CutPrefix(strings.TrimSpace(line), "# pin-waiver:")
		if !ok {
			continue
		}
		var w waiver
		d := yaml.NewDecoder(strings.NewReader(raw))
		d.KnownFields(true)
		err := d.Decode(&w)
		expiry, dateErr := time.Parse(time.DateOnly, w.Expires)
		known := slices.ContainsFunc(pins, func(p pin) bool { return p.Name == w.Pin })
		valid := version.MatchString(w.Version)
		if strings.HasPrefix(w.Pin, "tmux.") {
			valid = commit.MatchString(w.Version)
		} else if w.Pin == imagePin {
			valid = serial.MatchString(w.Version)
		}
		for _, id := range w.Advisories {
			valid = valid && ((w.Pin == "node" && id == "node") || (w.Pin != "node" && advisoryID.MatchString(id)))
		}
		if err != nil || !known || !valid || strings.TrimSpace(w.Reason) == "" || dateErr != nil || days(expiry, now) > 30 || ws[w.Pin].Pin != "" {
			return nil, fmt.Errorf("invalid or duplicate pin waiver on line %d: check pin, version, advisories, reason and expiry within 30 days", i+1)
		}
		ws[w.Pin] = w
	}
	return ws, nil
}

func (p *pin) gate(w waiver, now time.Time) {
	p.Blocked = p.Error != "" || p.Security == "yes" || p.Wait > 30
	if w.Pin == "" || p.Error != "" {
		return
	}
	proposed := p.Age != nil && w.Version == p.Newest
	switch {
	case w.Expires < now.UTC().Format(time.DateOnly):
		p.Waiver = "expired waiver for " + w.Version + " on " + w.Expires
	case !proposed && (w.Version != p.Current || len(p.Advisories) == 0):
		p.Waiver = "unused waiver for " + w.Version
	default:
		var missing []string
		for _, id := range p.Advisories {
			if !slices.Contains(w.Advisories, id) {
				missing = append(missing, id)
			}
		}
		if len(missing) != 0 {
			p.Waiver = "waiver does not cover " + strings.Join(missing, ", ")
			return
		}
		p.Waiver = "waived " + w.Version + " through " + w.Expires + ": " + w.Reason
		p.Blocked = p.Wait > 30 && !proposed
	}
}

func bump(old string, now time.Time) (string, error) {
	if !version.MatchString(old) {
		return "", errors.New("expected a year.month.sequence release")
	}
	prefix := fmt.Sprintf("%d.%d.", now.Year(), now.Month())
	if manifest.CompareReleases(prefix+"0", old) > 0 {
		return prefix + "0", nil
	}
	parts := strings.Split(old, ".")
	n, _ := strconv.Atoi(parts[2])
	return parts[0] + "." + parts[1] + "." + strconv.Itoa(n+1), nil
}

func rewrite(file string, data []byte, m *manifest.Manifest, pins []pin, now time.Time) error {
	changes := map[string]string{}
	for _, p := range pins {
		if p.Error != "" || p.Age == nil {
			continue
		}
		key := p.Name
		if p.currentSums != nil {
			if len(p.sums) != len(p.arches()) {
				return errors.New("expected checksums for " + strings.Join(p.arches(), " and "))
			}
			field := ".sha256."
			if key == "caddy" {
				field = ".sha512."
			}
			for arch, sum := range p.sums {
				changes[key+field+arch] = sum
			}
			key += ".version"
		}
		changes[key] = p.Newest
	}
	if len(changes) == 0 {
		return nil
	}
	release, err := bump(m.Release, now)
	if err != nil {
		return err
	}
	changes["release"] = release
	b, err := edit(data, changes)
	if err != nil {
		return err
	}
	if _, err = manifest.Parse(b); err != nil {
		return err
	}
	if err := durable.WriteFile(file, b, 0644); err != nil {
		return err
	}
	for i, p := range pins {
		pins[i].Written = p.Error == "" && p.Age != nil
	}
	return nil
}

// Use YAML positions to replace only single-line scalars. Serialising the
// document again would move comments and change quotes and indentation.
func edit(data []byte, changes map[string]string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	var walk func(*yaml.Node, string)
	walk = func(n *yaml.Node, prefix string) {
		for i := 0; i < len(n.Content); i += 2 {
			k, v := prefix+n.Content[i].Value, n.Content[i+1]
			if v.Kind == yaml.MappingNode {
				walk(v, k+".")
				continue
			}
			value, ok := changes[k]
			if !ok || v.Kind != yaml.ScalarNode {
				continue
			}
			line := lines[v.Line-1]
			pos := v.Column - 1
			if v.Style == yaml.DoubleQuotedStyle || v.Style == yaml.SingleQuotedStyle {
				pos++
			}
			if pos > len(line) || !strings.HasPrefix(line[pos:], v.Value) {
				continue
			}
			lines[v.Line-1] = line[:pos] + value + line[pos+len(v.Value):]
			delete(changes, k)
		}
	}
	walk(doc.Content[0], "")
	if len(changes) > 0 {
		return nil, errors.New("expected one plain or quoted scalar per pin and checksum")
	}
	return []byte(strings.Join(lines, "\n")), nil
}
