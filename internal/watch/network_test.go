package watch

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/system"
)

func TestRefusalJournal(t *testing.T) {
	x := system.NewFake()
	x.Fail("journalctl")
	if rows, ok := Refusals(t.Context(), x); !ok || len(rows) != 0 {
		t.Fatal("an empty journal should show no refusals")
	}
	want := []string{"-k", "--quiet", "--no-pager", "--since=-1h", "--grep=^kb-refused ", "-n", "512", "-o", "short-unix"}
	if len(x.Calls) != 1 || x.Calls[0].Name != "journalctl" || !slices.Equal(x.Calls[0].Args, want) {
		t.Fatalf("unbounded journal query: %v", x.Commands())
	}
	x.On("journalctl", system.Result{ExitCode: 1, Stderr: "cannot read journal"})
	if _, ok := Refusals(t.Context(), x); ok {
		t.Fatal("a failed journal query should be reported")
	}
}

func TestRecentRefusals(t *testing.T) {
	rows := refusals(`1790000010.123456 box kernel: kb-refused IN= OUT=eth0 DST=10.1.1.1 PROTO=TCP DPT=80 UID=1001
1790000009.123456 box kernel: kb-refused IN= OUT=eth0 DST=10.1.1.1 PROTO=TCP DPT=80 UID=1001
1790000008.123456 box kernel: kb-refused IN=br-123 OUT=eth0 DST=fd00:0000::1 DPT=53 PROTO=UDP
1790000007.123456 box kernel: kb-refused IN= OUT=eth0 DST=10.1.1.1 PROTO=TCP DPT=80 UID=100008
1790000011.123456 box kernel: kb-refused IN= OUT=lo DST=10.1.1.1 DPT=0 PROTO=TCP UID=1001
1790000012.123456 box kernel: kb-refused IN= OUT=lo DST=broken DPT=20 PROTO=TCP UID=1001
1790000013.123456 box kernel: elsewhere IN= OUT=lo DST=10.1.1.1 DPT=99 UID=1001`, "agent:x:1001:1001::/home/agent:/bin/bash")
	if len(rows) != 3 || rows[0].Count != 2 || rows[0].Last.Unix() != 1790000010 || rows[0].Account != "agent" || rows[0].Port != 80 || rows[1].Account != "forwarded" || rows[1].Destination != "fd00::1" || rows[2].Account != "uid 100008" {
		t.Fatalf("%+v", rows)
	}
	var b strings.Builder
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&b, "%d.0 box kernel: kb-refused IN= OUT=eth0 DST=10.0.0.1 PROTO=UDP DPT=%d UID=1\n", i, i)
	}
	if r := refusals(b.String(), ""); len(r) != 128 || r[0].Port != 200 || r[127].Port != 73 {
		t.Fatal(r)
	}
}

func TestRefusalsRequireKernelPrefix(t *testing.T) {
	const forged = "1790000010.123456 box kernel: audit: comm=\"kernel: kb-refused IN= OUT=eth0 DST=10.1.1.1 PROTO=TCP DPT=80 UID=1001 \""
	for _, s := range []string{forged, strings.Replace(forged, "audit: comm", "path", 1), strings.Replace(forged, "kernel: audit: comm", "other", 1)} {
		if got := refusals(s, ""); len(got) != 0 {
			t.Errorf("accepted %s", s)
		}
	}
}

func TestRefusalsRequireInterfaces(t *testing.T) {
	const prefix = "1790000010.123456 box kernel: kb-refused "
	const fields = " DST=10.1.1.1 PROTO=TCP DPT=80 UID=1001"
	for _, pair := range []string{
		"IN=x[123]: segfault at 0", "IN= bad OUT=eth0", "IN= OUT=",
		"IN=x[1] OUT=lo", "IN= OUT=eth0:", "IN= OUT=0123456789abcdef",
	} {
		if got := refusals(prefix+pair+fields, ""); len(got) != 0 {
			t.Errorf("accepted %q", pair)
		}
	}
	if got := refusals(prefix+"IN=br-123456abcdef OUT=eth0.2 DST=10.1.1.1", ""); len(got) != 1 || got[0].Account != "forwarded" {
		t.Errorf("lost a bridge refusal: %+v", got)
	}
}
