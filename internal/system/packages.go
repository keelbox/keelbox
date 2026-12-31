package system

import (
	"context"
	"fmt"
	"strings"
)

// InstalledPackages returns which of pkgs dpkg reports as installed.
func InstalledPackages(ctx context.Context, x Executor, pkgs []string) (map[string]bool, error) {
	return packagesInState(ctx, x, pkgs, "ii")
}

func packagesInState(ctx context.Context, x Executor, pkgs []string, state string) (map[string]bool, error) {
	args := append([]string{"-W", "-f=${Package} ${db:Status-Abbrev}\n"}, pkgs...)
	// dpkg-query exits 1 when any package is unknown; stdout still lists the
	// known ones, other failures leave the state unknown.
	r, err := x.Run(ctx, C("dpkg-query", args...))
	if err != nil && r.ExitCode != 1 {
		return nil, fmt.Errorf("cannot check installed packages (%w). Run dpkg-query -W %s", err, strings.Join(pkgs, " "))
	}
	out := map[string]bool{}
	for _, line := range strings.Split(r.Stdout, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && strings.HasPrefix(f[1], state) {
			out[strings.Split(f[0], ":")[0]] = true
		}
	}
	return out, nil
}
