package watch

import (
	"context"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/snapshot"
	"github.com/keelbox/keelbox/internal/system"
)

// Refusals reads only kernel messages with the table's prefix. Keep at
// most 128 groups from the latest 512 sampled packets of this boot.
func Refusals(ctx context.Context, x system.Executor) ([]snapshot.Refusal, bool) {
	cmd := system.C("journalctl", "-k", "--quiet", "--no-pager", "--since=-1h", "--grep=^kb-refused ", "-n", "512", "-o", "short-unix")
	cmd.Timeout = 3 * time.Second
	r, err := x.Run(ctx, cmd)
	// journalctl --grep exits 1 with no matches.
	noMatches := r.ExitCode == 1 && r.Stderr == "" && r.Stdout == ""
	if err != nil && !noMatches {
		return nil, false
	}
	passwd, _ := x.ReadFile("/etc/passwd")
	return refusals(r.Stdout, string(passwd)), true
}

// A 15-byte process name can start a kernel message with "kb-refused IN=x".
// Require the interface pair too. Host output has an empty input interface.
var refusalLine = regexp.MustCompile(`^([0-9]+)\.[0-9]+ +[^ ]+ kernel: kb-refused (IN=[\w.-]{0,15} OUT=[\w.-]{1,15} .*)$`)

func refusals(log, passwd string) []snapshot.Refusal {
	names := map[string]string{}
	for line := range strings.SplitSeq(passwd, "\n") {
		if f := strings.Split(line, ":"); len(f) >= 3 {
			names[f[2]] = plain.Line(f[0])
		}
	}
	type key struct {
		to, account string
		port        int
	}
	rows := map[key]snapshot.Refusal{}
	for line := range strings.SplitSeq(log, "\n") {
		m := refusalLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		msg := m[2]
		unix, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || unix <= 0 {
			continue
		}
		var k key
		var proto string
		for _, field := range strings.Fields(msg) {
			name, value, _ := strings.Cut(field, "=")
			switch name {
			case "DST":
				if a, err := netip.ParseAddr(value); err == nil && a.Zone() == "" {
					k.to = a.String()
				}
			case "DPT":
				if n, err := strconv.ParseUint(value, 10, 16); err == nil {
					k.port = int(n)
				}
			case "PROTO":
				proto = value
			case "IN":
				if value != "" {
					k.account = "forwarded"
				}
			case "UID":
				if _, err := strconv.ParseUint(value, 10, 32); err == nil {
					k.account = names[value]
					if k.account == "" {
						k.account = "uid " + value
					}
				}
			}
		}
		// TCP port zero is doctor's loopback-only probe.
		if k.to == "" || k.account == "" || ((proto == "TCP" || proto == "UDP") && k.port == 0) {
			continue
		}
		row := rows[k]
		row.Destination, row.Port, row.Account = k.to, k.port, k.account
		row.Count++
		if last := time.Unix(unix, 0).UTC(); last.After(row.Last) {
			row.Last = last
		}
		rows[k] = row
	}
	out := make([]snapshot.Refusal, 0, len(rows))
	for _, r := range rows {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b snapshot.Refusal) int {
		if c := b.Last.Compare(a.Last); c != 0 {
			return c
		}
		if c := strings.Compare(a.Destination, b.Destination); c != 0 {
			return c
		}
		if a.Port != b.Port {
			return a.Port - b.Port
		}
		return strings.Compare(a.Account, b.Account)
	})
	return out[:min(len(out), 128)]
}
