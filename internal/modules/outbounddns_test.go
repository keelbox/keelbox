package modules

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/logbook"
	"github.com/keelbox/keelbox/internal/system"
)

// Record the deadlines seen by the executor, without sleeping through them.
type dnsSim struct {
	*sim
	answers   []int
	delays    []time.Duration
	lookups   []system.Cmd
	deadlines []context.Context
	loads     int
	limits    []time.Duration
}

func (s *dnsSim) Run(ctx context.Context, c system.Cmd) (system.Result, error) {
	if c.String() == "ip -j address show" || c.Name == "apt-config" || c.Name == "/usr/bin/getent" {
		s.deadlines = append(s.deadlines, ctx)
	}
	if c.Name == "nft" && c.Args[0] == "-f" {
		s.loads++
	}
	if c.Name != "/usr/bin/getent" {
		return s.sim.Run(ctx, c)
	}
	deadline, _ := ctx.Deadline()
	s.limits = append(s.limits, time.Until(deadline))
	s.lookups = append(s.lookups, c)
	if len(s.delays) > 0 {
		time.Sleep(s.delays[0])
		s.delays = s.delays[1:]
	}
	if len(s.answers) == 0 {
		return s.sim.Run(ctx, c)
	}
	code := s.answers[0]
	s.answers = s.answers[1:]
	switch code {
	case 0:
		return res("192.0.2.8")
	case -1:
		return system.Result{ExitCode: -1}, context.DeadlineExceeded
	case -2:
		return system.Result{ExitCode: -1}, errors.New("cannot start")
	}
	r := system.Result{ExitCode: code}
	return r, &system.ExitError{Cmd: c, Result: r}
}

func TestInternetOnlyDNSAccount(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"ordinary", "_apt"}, {"excepted", "daemon"}, {"previously excepted", "daemon"},
		{"agent uid", "daemon"}, {"subordinate uid", "daemon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box, e := networkBox(t)
			switch tc.name {
			case "excepted":
				e.Cfg.Host.Firewall.LinkLocalAccounts = []string{"_apt"}
			case "previously excepted":
				e.Cfg.Host.Firewall.LinkLocalAccounts = []string{"_apt"}
				if err := ApplyNetwork(t.Context(), e); err != nil {
					t.Fatal(err)
				}
				e.Cfg.Host.Firewall.LinkLocalAccounts = nil
			case "agent uid":
				box.AddUser("_apt", e.AgentUser().UID)
			case "subordinate uid":
				box.AddFile(subUIDPath, "agent:42:1\n", 0644)
			}
			s := &dnsSim{sim: box}
			e.X = s
			s.netDNS = "Global: 10.2.3.4"
			if _, err := agentNetRulesStep("agent").Check(t.Context(), e); err != nil || len(s.lookups) != 0 {
				t.Fatal("check ran DNS", err)
			}
			if err := ApplyNetwork(t.Context(), e); err != nil || len(s.lookups) != 2 {
				t.Fatal(err, s.lookups)
			}
			// The second name must differ, or a forwarder on the box answers
			// it from the cache the first one filled.
			names := []string{"ahosts archive.ubuntu.com.", "ahosts security.ubuntu.com."}
			for i, c := range s.lookups {
				if c.User != tc.want || c.Dir != "/" || strings.Join(c.Args, " ") != names[i] {
					t.Errorf("lookup: %+v dir=%q", c, c.Dir)
				}
			}
			for _, dst := range []string{"10.2.3.4:53", "10.2.3.5:53", "169.254.169.254:53", "[fe80::1]:53"} {
				p := packet{owned: true, uid: uint32(s.Users[tc.want].UID), proto: "udp", dst: netip.MustParseAddrPort(dst)}
				got := verdict(t, s.nftLoaded, p)
				p.uid = uint32(e.AgentUser().UID)
				if got != verdict(t, s.nftLoaded, p) {
					t.Errorf("different resolver access for %s to %s", tc.want, dst)
				}
			}
		})
	}
}

func TestInternetOnlyDNSRollback(t *testing.T) {
	for _, previous := range []string{"open", "internet-only", "absent", "restore failed"} {
		t.Run(previous, func(t *testing.T) {
			box, e := networkBox(t)
			ctx := t.Context()
			e.SSHAddrs = "203.0.113.7:2222"
			if previous != "internet-only" {
				e.Cfg.Host.Firewall.Outbound = config.OutboundOpen
			}
			if err := ApplyNetwork(ctx, e); err != nil {
				t.Fatal(err)
			}
			before := box.content(agentNetRules)
			if previous == "absent" {
				box.nftLoaded = ""
				delete(box.Files, agentNetRules)
			}
			if previous == "restore failed" {
				box.Fail("nft -f -")
			}
			e.Cfg.Host.Firewall.Outbound = config.InternetOnly
			e.Cfg.Host.Firewall.OutboundAllow = nil
			s := &dnsSim{sim: box, answers: []int{0, 2}}
			e.X = s
			err := ApplyNetwork(ctx, e)
			if err == nil || !strings.Contains(err.Error(), "DNS") {
				t.Fatalf("rollback: %v", err)
			}
			if previous == "restore failed" {
				if !strings.Contains(err.Error(), "failed") || !strings.Contains(err.Error(), "internet-only") || !strings.Contains(s.nftLoaded, "jump outbound") {
					t.Fatalf("failed restore: %v", err)
				}
				return
			}
			checkDNSFix(t, err, "", "--open")
			if netListing(s, s.nftLoaded) != netListing(s, before) {
				t.Fatalf("wrong live table after rollback: %s", s.nftLoaded)
			}
			if previous == "absent" {
				if !strings.Contains(err.Error(), "base") || !strings.Contains(refreshFailure(err), "open") || s.has(agentNetRules) {
					t.Fatal(err)
				}
			} else if !strings.Contains(err.Error(), "restored") || !strings.Contains(err.Error(), previous) || s.content(agentNetRules) != before {
				t.Fatal(err)
			}
		})
	}
}

func checkDNSFix(t *testing.T, err error, warnings, fix string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected DNS recovery")
	}
	msg := warnings + err.Error()
	if !strings.HasSuffix(msg, "keelbox network testbox "+fix) || strings.Count(msg, "keelbox network ") != 1 || strings.Contains(msg, "keelbox apply") {
		t.Errorf("want one recovery command, got %s", msg)
	}
}

func TestInternetOnlyDNSRecoveryCommand(t *testing.T) {
	for _, tc := range []struct{ name, upstream, fix string }{
		{"unknown", "", "--open"},
		{"ambiguous", "192.168.1.1\nserver=192.168.1.2", "--open"},
		{"forwarder", "192.168.1.4#5353", "--allow 192.168.1.4:5353"},
		{"IPv6", "fd00::4", "--allow '[fd00::4]:53'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box, e := networkBox(t)
			box.AddFile(resolvConfPath, "nameserver 127.0.0.2\n", 0644)
			box.netDNS = ""
			box.AddFile("/etc/dnsmasq.conf", "server="+tc.upstream+"\n", 0644)
			// A private apt mirror is never the fix for a DNS failure.
			box.AddFile("/etc/apt/sources.list", "deb http://10.3.4.5/ubuntu noble main\n", 0644)
			var out strings.Builder
			e.X, e.Log = &dnsSim{sim: box, answers: []int{0, 2}}, &out
			err := ApplyNetwork(t.Context(), e)
			checkDNSFix(t, err, out.String(), tc.fix)
			if strings.Count(out.String()+err.Error(), "DNS stopped working") != 1 || strings.Contains(refreshFailure(err), "--allow") {
				t.Errorf("recovery: %s %v, snapshot: %s", out.String(), err, refreshFailure(err))
			}
		})
	}
}

func TestInternetOnlyDNSIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []int
		loads   int
		want    string
	}{
		{"no account", nil, 0, "neither _apt nor daemon"},
		{"unknown baseline", []int{1, 1}, 0, "unchanged"},
		{"timeout before", []int{-1, -1}, 0, "unchanged"},
		{"killed", []int{0, 137, 137}, 2, "restored the previous live rules"},
		{"timeout after", []int{0, -1, -1}, 2, "restored the previous live rules"},
		{"missing then incomplete", []int{2, -1, -1}, 2, "restored the previous live rules"},
		{"could not start", []int{0, -2, -2}, 2, "restored the previous live rules"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box, e := networkBox(t)
			before, applied := box.content(agentNetRules), box.content(ConfigPath)
			s := &dnsSim{sim: box, answers: tc.answers}
			e.X = s
			e.Cfg.Host.Firewall.OutboundAllow = nil
			if tc.answers == nil {
				e.Cfg.Host.Firewall.LinkLocalAccounts = []string{"_apt", "daemon"}
			}
			err := ApplyNetwork(t.Context(), e)
			if err == nil || !strings.Contains(err.Error(), "DNS") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("incomplete check: %v", err)
			}
			if tc.loads > 0 {
				checkDNSFix(t, err, "", "--open")
			} else if err == nil || !strings.Contains(err.Error(), "keelbox apply testbox") {
				t.Errorf("unfinished baseline: %v", err)
			}
			if len(s.lookups) != len(tc.answers) || s.loads != tc.loads || s.content(agentNetRules) != before || s.content(ConfigPath) != applied || netListing(s, s.nftLoaded) != netListing(s, before) {
				t.Fatalf("network changed or wrong retry count: %d loads, %v", s.loads, s.lookups)
			}
		})
	}
}

func TestInternetOnlyDNSWarnings(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []int
		warn    string
	}{
		{"already broken", []int{2, 2}, "before and after"},
		{"recovered", []int{2, 0}, ""},
		{"retry succeeds", []int{0, 137, 0}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box, e := networkBox(t)
			s := &dnsSim{sim: box, answers: tc.answers}
			var out strings.Builder
			e.X, e.Log = s, &out
			e.Cfg.Host.Firewall.OutboundAllow = nil
			if err := ApplyNetwork(t.Context(), e); err != nil || len(s.lookups) != len(tc.answers) || strings.Contains(s.nftLoaded, "10.1.1.4") || s.nftLoaded != s.content(agentNetRules) {
				t.Fatalf("rules or retries: %v %v", err, s.lookups)
			}
			msg := out.String()
			if tc.warn == "" {
				if strings.Contains(msg, "warning") {
					t.Fatal(msg)
				}
				return
			}
			for _, want := range []string{"warning", "DNS", tc.warn, "internet-only", "keelbox doctor testbox"} {
				if !strings.Contains(msg, want) {
					t.Errorf("missing %q in %s", want, msg)
				}
			}
		})
	}
}

func TestInternetOnlyDNSDoctor(t *testing.T) {
	box, e := networkBox(t)
	s := &dnsSim{sim: box, answers: []int{2, 0, 2, 2, 2, 137, 137}}
	e.X = s
	verify := func() []engine.Finding { return (Host{}).Verify(t.Context(), e) }
	doctorRow(t, verify(), "host", "outbound-dns", engine.LevelOK, "_apt")
	doctorRow(t, verify(), "host", "outbound-dns", engine.LevelWarn, "resolve", "keelbox doctor testbox")
	doctorRow(t, verify(), "host", "outbound-dns", engine.LevelWarn, "check", "keelbox doctor testbox")
	e.Cfg.Host.Firewall.LinkLocalAccounts = []string{"_apt", "daemon"}
	doctorRow(t, verify(), "host", "outbound-dns", engine.LevelWarn, "_apt", "daemon", "keelbox doctor testbox")
	e.Cfg.Host.Firewall.Outbound = config.OutboundOpen
	if fs := findingsOf(t, t.Context(), e, "outbound-dns"); len(fs) != 0 || len(s.lookups) != 7 {
		t.Fatal(fs, s.lookups)
	}
}

func TestInternetOnlyDNSDoctorCache(t *testing.T) {
	const slow = 10 * time.Second
	for _, tc := range []struct {
		name    string
		answers []int
		delays  []time.Duration
		fresh   int
		level   engine.Level
	}{
		{"quick negative", []int{2, 0}, nil, 1, engine.LevelOK},
		{"slow network", []int{2, 0}, []time.Duration{6 * time.Second}, 1, engine.LevelOK},
		{"wildcard still needs mirror", []int{0, 2, 2}, nil, 1, engine.LevelWarn},
		{"mirror retry", []int{2, 2, 0}, nil, 1, engine.LevelOK},
		{"silent upstream and cached mirror", []int{2, 2}, []time.Duration{slow, slow}, 2, engine.LevelWarn},
		{"second attempt answers", []int{2, 2, 0}, []time.Duration{slow}, 2, engine.LevelOK},
		{"killed twice", []int{137, 137}, nil, 2, engine.LevelWarn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				box, e := networkBox(t)
				s := &dnsSim{sim: box, answers: tc.answers, delays: tc.delays}
				e.X = s
				got := verifyOutboundDNS(t.Context(), e)
				if got.Level != tc.level || len(s.lookups) != len(tc.answers) {
					t.Fatalf("finding %+v, lookups %v", got, s.lookups)
				}
				if got.Level == engine.LevelWarn && (!got.Flaky || !strings.HasSuffix(got.Detail, "keelbox doctor testbox")) {
					t.Errorf("warning: %+v", got)
				}
				seen := map[string]bool{}
				for i, c := range s.lookups {
					name := c.Args[1]
					if c.User != "_apt" || c.Dir != "/" || c.Args[0] != "ahosts" {
						t.Errorf("resolver path: %+v", c)
					}
					if i >= tc.fresh {
						if name != "archive.ubuntu.com." {
							t.Errorf("mirror: %s", name)
						}
						continue
					}
					label, domain, _ := strings.Cut(name, ".")
					if seen[name] || label == "" || domain != "archive.ubuntu.com." || strings.Contains(got.Detail, label) {
						t.Errorf("fresh name: %s, finding: %+v", name, got)
					}
					seen[name] = true
				}
			})
		})
	}
}

func TestInternetOnlyDNSDeadlines(t *testing.T) {
	box, e := networkBox(t)
	s := &dnsSim{sim: box, answers: []int{0, -1, 0}}
	var out strings.Builder
	e.X, e.Log = s, &out
	s.netDNS = "Global: 10.2.3.4"
	if err := logbook.Append(s, logbook.Record{Box: e.Cfg.Box, Release: e.M.Release, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := RefreshOutbound(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	// Check, apply and re-check each discover the network. Warnings,
	// both lookups and the retry must each get a fresh time limit too.
	for _, limit := range s.limits {
		if limit < 14*time.Second || limit > 15*time.Second {
			t.Errorf("getent limit %v, want 15s", limit)
		}
	}
	seen := map[context.Context]bool{}
	for _, d := range s.deadlines {
		if _, bounded := d.Deadline(); !bounded || seen[d] {
			t.Fatal("unbounded or shared deadline", s.deadlines)
		}
		seen[d] = true
	}
	if len(seen) != 7 {
		t.Fatal(s.deadlines)
	}
}
