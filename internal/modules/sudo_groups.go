package modules

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// Match system-managed cgroup roots only. A delegated user slice can
// contain the same names. The pod root fits even when ps clips a long
// kubepods path before the container ID.
var systemContainerCgroup = regexp.MustCompile(`^0::/(?:` +
	`(?:system|machine)\.slice/(?:docker|libpod|cri-containerd|containerd)-[0-9a-f]{64}\.scope|` +
	`(?:docker|libpod|containerd)/[0-9a-f]{64}|` +
	`(?:system\.slice/(?:k3s|k3s-agent)\.service/)?kubepods(?:\.slice)?|` +
	`system\.slice/containerd\.service/(?:k8s\.io|default|moby)/[0-9a-f]{64}` +
	`)(?:/|$)`)

func processGroupIDs(ctx context.Context, x system.Executor, user string) (map[string]bool, bool) {
	// Keep the heading. With no matching processes ps prints just the
	// heading and exits 1. ps truncates non-final columns even with -ww.
	// 128 covers the system scope prefixes. Leave the group list last.
	cmd := system.C("ps", "-ww", "-u", user, "-o", "cgroup:128,supgid")
	cmd.Env = []string{"LC_ALL=C.UTF-8", "LANGUAGE="}
	r, err := x.Run(ctx, cmd)
	header, rows, _ := strings.Cut(r.Stdout, "\n")
	if strings.Join(strings.Fields(header), " ") != "CGROUP SUPGID" {
		return nil, false
	}
	if r.ExitCode == 1 && rows == "" && r.Stderr == "" {
		return nil, true
	}
	held := make(map[string]bool)
	complete := err == nil && r.Stderr == "" && rows != ""
	for row := range strings.Lines(rows) {
		// A cgroup name can contain spaces. Read the IDs from the right.
		row = strings.TrimSpace(row)
		i := strings.LastIndexAny(row, " \t")
		if i < 0 || !strings.HasPrefix(row, "0::/") {
			complete = false
			continue
		}
		ids := row[i+1:]
		if ids == "-" { // No supplementary groups.
			continue
		}
		container := systemContainerCgroup.MatchString(strings.TrimSpace(row[:i]))
		for gid := range strings.SplitSeq(ids, ",") {
			if _, err := strconv.ParseUint(gid, 10, 32); err != nil {
				complete = false
			} else if !container {
				held[gid] = true
			}
		}
	}
	return held, complete
}

// sudo -l -U sees today's account. Classic sudo can still honour a group
// held by a process that started before the account lost it (ADR 0118).
func retainedGroups(ctx context.Context, e *engine.Env, subjects []sudoSubject) (groups []string, complete bool) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	user := e.Cfg.Users.Agent.Name
	held, complete := processGroupIDs(ctx, e.X, user)
	if len(held) == 0 {
		return nil, complete
	}
	current, err := system.Output(ctx, e.X, system.C("id", "-G", user))
	if err != nil || current == "" {
		return nil, false
	}
	for gid := range strings.FieldsSeq(current) {
		if _, err := strconv.ParseUint(gid, 10, 32); err != nil {
			return nil, false
		}
		delete(held, gid)
	}
	if len(held) == 0 {
		return nil, complete
	}

	// Rootless containers can have the agent's UID and unrelated mapped
	// GIDs. Only report groups named in policy or managed by keelbox.
	watched := map[string]bool{}
	for _, g := range privilegedGroups {
		watched[g] = true
	}
	numeric := make(map[string]bool)
	for _, subject := range subjects {
		if gid, ok := strings.CutPrefix(subject.name, "%#"); ok && held[gid] {
			numeric[gid] = true
		} else if group, ok := strings.CutPrefix(subject.name, "%"); ok {
			watched[group] = true
		}
	}
	entries, err := system.Output(ctx, e.X, system.C("getent", "group"))
	if err != nil || entries == "" {
		complete = false
	}
	for line := range strings.Lines(entries) {
		fields := strings.SplitN(line, ":", 4)
		if len(fields) != 4 {
			complete = false
			continue
		}
		name, gid := fields[0], fields[2]
		if held[gid] && (watched[name] || numeric[gid]) && simpleGroup.MatchString(name) {
			groups = append(groups, name)
			delete(numeric, gid)
		}
	}
	// A numeric rule still names the GID if the group was deleted.
	for gid := range numeric {
		groups = append(groups, "GID "+gid)
	}
	slices.Sort(groups)
	return slices.Compact(groups), complete
}
