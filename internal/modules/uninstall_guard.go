package modules

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

const (
	dockerMarker4 = "/run/keelbox-iptables-docker-user"
	dockerMarker6 = "/run/keelbox-ip6tables-docker-user"
)

func guardState(file string) bool {
	return file == dockerBridges || file == dockerMarker4 || file == dockerMarker6
}

// The guard writes these itself, without a file step or receipt.
func validGuardState(f removal) bool {
	const header = "# Managed by keelbox.\n"
	body, ok := strings.CutPrefix(string(f.before), header)
	if !ok || !f.info.IsRegular || f.info.Owner != "root" || f.info.Mode != 0600 {
		return false
	}
	if f.path != dockerBridges || body == "" {
		return body == ""
	}
	return body == strings.Join(customBridges(body), "\n")+"\n"
}

func (p *RemovalPlan) unverifiedGuardState(file string) error {
	return fmt.Errorf("unverified Docker guard state. Inspect sudo ls -l %s and move the file aside before retrying keelbox uninstall %s", file, p.box)
}

// Disable both ways Docker can reinstall the rules before lifting the
// guard. Neither unit's stop propagates to Docker. Keep the files for a
// retry until the kernel confirms the removal.
func (p *RemovalPlan) removeDockerGuard(ctx context.Context, e *engine.Env) error {
	for _, f := range p.files {
		if f.phase != guard {
			continue
		}
		if !f.stopOnly {
			if err := f.unchanged(e); err != nil {
				return err
			}
		}
		if isUnit(f.path) {
			if err := stopUnit(ctx, e, f); err != nil {
				return err
			}
		}
	}
	if !p.removeGuard {
		return nil
	}
	// The script also removes its cache and markers. Never let it remove
	// an unverified file or one that appeared after confirmation.
	for _, file := range []string{dockerBridges, dockerMarker4, dockerMarker6} {
		st, err := e.X.Stat(file)
		if err != nil {
			return err
		}
		if st.Exists && !slices.ContainsFunc(p.files, func(f removal) bool { return f.path == file }) {
			return p.unverifiedGuardState(file)
		}
	}
	// Never execute the installed script. In 0.7.0 it would ignore
	// "remove" and install the blanket drop again.
	cmd := system.C("sh", "-s", "--", "remove")
	cmd.Stdin = []byte(dockerGuardScriptText(e.Cfg))
	if _, err := e.X.Run(ctx, cmd); err != nil {
		return err
	}
	// A missing chain is expected. Native rules can make an unrelated
	// FORWARD probe fail even after successful removal.
	for _, ipt := range []string{"iptables", "ip6tables"} {
		cmd := system.C(ipt, "-w", "10", "-S", "KEELBOX-DOCKER")
		r, err := e.X.Run(ctx, cmd)
		switch {
		case err == nil:
			return fmt.Errorf("the Docker guard remains. Check sudo %s -w 10 -S DOCKER-USER and retry keelbox uninstall %s", ipt, p.box)
		case r.ExitCode == 4 || strings.Contains(r.Stderr, "incompatible"):
			return fmt.Errorf("could not verify Docker guard removal. Check sudo %s and retry keelbox uninstall %s", cmd, p.box)
		case r.ExitCode < 0 || r.ExitCode == 127:
			e.Printf("  warning  %s unavailable. Docker guard rules may last until the next reboot.\n", ipt)
		}
	}
	for _, f := range p.files {
		if f.phase == guard && !guardState(f.path) {
			if err := f.change(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// Compare the exact 0.7.0 files, including both families' exceptions.
// 0.7.1 uses the current script and units.
func legacyGuardFile(e *engine.Env, f removal) bool {
	switch f.path {
	case dockerGuardUnit:
		return string(f.before) == strings.Replace(dockerGuardUnitText, "TimeoutStartSec=140\n", "", 1)
	case dockerGuardScript:
		return string(f.before) == legacyGuardScript(e.Cfg)
	}
	return false
}

func legacyGuardScript(c *config.Config) string {
	v4, v6 := dockerGuardAllow(c.AllowRules())
	branch := func(lines []string) string {
		if len(lines) == 0 {
			return "\t\t:\n"
		}
		return "\t\t$ipt " + strings.Join(lines, "\n\t\t$ipt ") + "\n"
	}
	allow := ""
	if len(v4)+len(v6) != 0 {
		allow = "\t# host.firewall.allow\n\tif [ \"$ipt\" = iptables ]; then\n" + branch(v4) + "\telse\n" + branch(v6) + "\tfi\n"
	}
	return `#!/bin/sh
# Managed by keelbox. Drops new connections forwarded to system Docker
# containers unless they arrive on the tailnet or a Docker bridge, or are
# to a port host.firewall.allow keeps open.
set -eu
for ipt in iptables ip6tables; do
	$ipt -n -L DOCKER-USER >/dev/null 2>&1 || continue
	$ipt -N KEELBOX-DOCKER 2>/dev/null || $ipt -F KEELBOX-DOCKER
	$ipt -A KEELBOX-DOCKER -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN
	$ipt -A KEELBOX-DOCKER -i tailscale0 -j RETURN
	$ipt -A KEELBOX-DOCKER -i docker0 -j RETURN
	$ipt -A KEELBOX-DOCKER -i br-+ -j RETURN
` + allow + `	$ipt -A KEELBOX-DOCKER -m conntrack --ctstate NEW -j DROP
	$ipt -C DOCKER-USER -j KEELBOX-DOCKER 2>/dev/null || $ipt -I DOCKER-USER 1 -j KEELBOX-DOCKER
done
`
}
