// Command pinrefresh checks the exact pins in the embedded release manifest.
// Run from the repository root. See docs/adr/0110-keeping-pins-fresh.md.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/manifest"
)

const path = "internal/manifest/stable.yaml"

type checker struct {
	client *http.Client
	run    func(dir, name string, args ...string) ([]byte, error)
	now    time.Time
}

type pin struct {
	Name         string   `json:"pin"`
	Current      string   `json:"current"`
	Newest       string   `json:"newest"`
	Held         string   `json:"held,omitempty"`
	HeldUntil    string   `json:"held_until,omitempty"`
	Major        string   `json:"newer_major,omitempty"`
	Age          *int     `json:"age_days"`
	Wait         int      `json:"waiting_days"`
	Security     string   `json:"security"`
	Advisories   []string `json:"advisories,omitempty"`
	Review       []string `json:"review,omitempty"`
	Fix          string   `json:"fix,omitempty"`
	FixNote      string   `json:"fix_note,omitempty"`
	SecurityWait int      `json:"security_days,omitempty"`
	Source       string   `json:"source"`
	Error        string   `json:"error,omitempty"`
	Waiver       string   `json:"waiver,omitempty"`
	Blocked      bool     `json:"blocked"`
	Written      bool     `json:"written"`

	repo              string
	image             manifest.UbuntuImage
	currentSums, sums map[string]string
}

func pins(m *manifest.Manifest) []pin {
	return []pin{
		{Name: "mise", Current: m.Mise.Version, currentSums: m.Mise.SHA256, repo: "jdx/mise"},
		{Name: "node", Current: m.Node},
		{Name: "pnpm", Current: m.Pnpm, repo: "pnpm/pnpm"},
		{Name: "caddy", Current: m.Caddy.Version, currentSums: m.Caddy.SHA512, repo: "caddyserver/caddy"},
		{Name: "restic", Current: m.Restic.Version, currentSums: m.Restic.SHA256, repo: "restic/restic"},
		{Name: "lima", Current: m.Lima.Version, currentSums: m.Lima.SHA256, repo: "lima-vm/lima"},
		{Name: imagePin, Current: m.UbuntuImage.Version, currentSums: m.UbuntuImage.SHA256, image: m.UbuntuImage},
		{Name: "tmux.resurrect", Current: m.Tmux.Resurrect, repo: "tmux-plugins/tmux-resurrect"},
		{Name: "tmux.continuum", Current: m.Tmux.Continuum, repo: "tmux-plugins/tmux-continuum"},
	}
}

func (c checker) check(p *pin) {
	p.Security = "unknown"
	p.Source = "https://github.com/" + p.repo + "/security/advisories"
	switch p.Name {
	case "node":
		p.Source = nodeIndex
	case imagePin:
		p.Source = p.images()
	}
	err := c.discover(p)
	if p.currentSums != nil {
		sums, checkErr := c.checksums(*p, p.Current)
		if checkErr == nil && !maps.Equal(sums, p.currentSums) {
			checkErr = fmt.Errorf("manifest checksums for %s %s differ from the signed list", p.Name, p.Current)
		}
		err = errors.Join(err, checkErr)
		if err == nil && p.Age != nil {
			p.sums, err = c.checksums(*p, p.Newest)
		}
	}
	if err != nil {
		p.Error = err.Error()
	}
}

type report struct {
	Pins  []pin  `json:"pins"`
	Error string `json:"error,omitempty"`
}

func (c checker) refresh(file string, write bool) report {
	data, err := os.ReadFile(file)
	if err != nil {
		return report{Error: err.Error()}
	}
	m, err := manifest.Parse(data)
	if err != nil {
		return report{Error: err.Error()}
	}
	r := report{Pins: pins(m)}
	waivers, err := parseWaivers(data, r.Pins, c.now)
	if err != nil {
		r.Error = err.Error()
	}
	for i := range r.Pins {
		p := &r.Pins[i]
		c.check(p)
		p.gate(waivers[p.Name], c.now)
	}
	if write && r.Error == "" {
		if err := rewrite(file, data, m, r.Pins, c.now); err != nil {
			r.Error = err.Error()
		}
	}
	return r
}

func (r report) status(gate bool) int {
	if r.Error != "" {
		return 2
	}
	code := 0
	for _, p := range r.Pins {
		if p.Error != "" {
			return 2
		}
		if p.Blocked || (!gate && (p.Age != nil || p.Major != "")) {
			code = 1
		}
	}
	return code
}

func (r report) print() {
	for _, p := range r.Pins {
		newest := p.Newest
		if newest == "" {
			newest = "unknown"
		}
		fmt.Printf("%s  %s -> %s", p.Name, p.Current, newest)
		if p.Age != nil {
			fmt.Printf("  age %dd, waiting %dd", *p.Age, p.Wait)
		}
		if p.Held != "" {
			fmt.Printf("  holding %s until %s", p.Held, p.HeldUntil)
		}
		if p.Major != "" {
			fmt.Printf("  newer major %s", p.Major)
		}
		if p.Written {
			fmt.Print("  updated")
		}
		fmt.Printf("  security %s", p.Security)
		if p.Security == "yes" {
			fmt.Print(" ", strings.Join(p.Advisories, ", "))
			if p.Fix != "" {
				fmt.Printf(" (fix %s, %dd)", p.Fix, p.SecurityWait)
			}
		}
		fmt.Print("  ", p.Source)
		if p.Blocked {
			fmt.Print("  BLOCKED")
		}
		fmt.Println()
		for _, s := range append(p.Review, p.FixNote, p.Error, p.Waiver) {
			if s != "" {
				fmt.Println("  ", s)
			}
		}
	}
	if r.Error != "" {
		fmt.Println(r.Error)
	}
	if r.status(true) == 0 {
		fmt.Println("Release gate passed.")
	} else {
		fmt.Println("Release blocked.")
	}
}

func main() {
	write := flag.Bool("write", false, "update checked pins in stable.yaml")
	asJSON := flag.Bool("json", false, "print JSON")
	gate := flag.Bool("gate", false, "exit 1 only for updates that block a release")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	client := &http.Client{Timeout: 45 * time.Second, Transport: githubTransport{http.DefaultTransport}}
	c := checker{client, command, time.Now().UTC()}
	r := c.refresh(path, *write)
	if *asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	} else {
		r.print()
	}
	os.Exit(r.status(*gate))
}
