package modules

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

func processGroupIDs(ctx context.Context, x system.Executor, user string) (map[string]bool, bool) {
	// Keep the heading. With no matching processes ps prints just the
	// heading and exits 1. Request no process names or arguments.
	cmd := system.C("ps", "-ww", "-u", user, "-o", "supgid")
	cmd.Env = []string{"LC_ALL=C"}
	r, err := x.Run(ctx, cmd)
	header, rows, _ := strings.Cut(r.Stdout, "\n")
	if strings.TrimSpace(header) != "SUPGID" {
		return nil, false
	}
	if r.ExitCode == 1 && rows == "" && r.Stderr == "" {
		return nil, true
	}
	held := make(map[string]bool)
	complete := err == nil && r.Stderr == ""
	for row := range strings.FieldsSeq(rows) {
		if row == "-" { // No supplementary groups.
			continue
		}
		for gid := range strings.SplitSeq(row, ",") {
			if _, err := strconv.ParseUint(gid, 10, 32); err != nil {
				complete = false
				continue
			}
			held[gid] = true
		}
	}
	return held, complete
}

// sudo -l -U sees today's account. Classic sudo can still honour a group
// held by a process that started before the account lost it (ADR 0118).
func retainedGroups(ctx context.Context, e *engine.Env) (groups []string, complete bool) {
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
	watched := map[string]bool{"sudo": true}
	for _, subject := range sudoersSubjects(e.X) {
		if group, ok := strings.CutPrefix(subject.name, "%"); ok && simpleGroup.MatchString(group) {
			watched[group] = true
		}
	}
	watched["docker"] = e.Cfg.Docker()
	entries, err := system.Output(ctx, e.X, system.C("getent", "group"))
	if err != nil || entries == "" {
		return nil, false
	}
	for line := range strings.SplitSeq(entries, "\n") {
		fields := strings.SplitN(line, ":", 4)
		if len(fields) != 4 {
			complete = false
			continue
		}
		if watched[fields[0]] && held[fields[2]] {
			groups = append(groups, fields[0])
		}
	}
	slices.Sort(groups)
	return slices.Compact(groups), complete
}
