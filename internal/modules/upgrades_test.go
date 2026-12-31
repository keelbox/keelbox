package modules

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/runs"
	"github.com/keelbox/keelbox/internal/system"
)

func TestAutomaticUpgradesBeforeApply(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	checks, locks := 0, 0
	const check = "systemctl show -p ActiveState --value apt-daily-upgrade.service"
	s.OnFunc(check, func(system.Cmd) (system.Result, error) {
		checks++
		if checks == 1 {
			return res("activating")
		}
		return res("inactive")
	})
	s.OnFunc("lslocks ", func(system.Cmd) (system.Result, error) {
		locks++
		if locks == 1 {
			return res("/run/unattended-upgrades.lock\n")
		}
		return res("")
	})
	if err := waitForUpgrades(t.Context(), e, time.Millisecond, time.Second); err != nil || checks != 3 || locks != 2 || s.has(needrestartPath) {
		t.Fatalf("before changes: %v, %d checks, %d lock checks", err, checks, locks)
	}
	s.OK(check, "active")
	if err := waitForUpgrades(t.Context(), e, time.Second, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "keelbox apply testbox") {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(WaitForUpgrades(ctx, e), context.Canceled) {
		t.Error("ignored cancellation")
	}
	s.Fail(check)
	if WaitForUpgrades(t.Context(), e) == nil {
		t.Fatal("unknown state allowed changes")
	}
}

func TestNeedrestartUpgrade(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	// Simulate a future release without changing the installed text today.
	previous := needrestartConfigs
	defer func() { needrestartConfigs = previous }()
	const next = "# Managed by keelbox. New fragment.\n"
	needrestartConfigs = append(previous, next)
	for _, old := range previous {
		s.AddFile(needrestartPath, old, 0644)
		if _, err := engine.ApplyStep(t.Context(), e, "host", needrestartStep()); err != nil || s.content(needrestartPath) != next {
			t.Fatalf("did not replace the old fragment: %v", err)
		}
		edited := old + "# local edit\n"
		s.AddFile(needrestartPath, edited, 0644)
		if _, err := engine.ApplyStep(t.Context(), e, "host", needrestartStep()); err == nil || s.content(needrestartPath) != edited {
			t.Fatal("overwrote an edited fragment with the managed header")
		}
	}
}

func TestNeedrestartExcludesOnlyDetachedApply(t *testing.T) {
	s := newSim(t)
	e := simEnv(t, s, testConfig(t, ""))
	s.OnFunc("apt-get ", func(c system.Cmd) (system.Result, error) {
		if !s.has(needrestartPath) {
			t.Fatal("package change before needrestart exclusion")
		}
		return s.run(c)
	})
	if _, err := engine.Apply(t.Context(), e, All()); err != nil {
		t.Fatal(err)
	}
	fragment := s.content(needrestartPath)
	_, expr, ok := strings.Cut(fragment, "push @{$nrconf{blacklist_rc}}, qr(")
	if !ok || !strings.HasSuffix(expr, ");\n") || !s.Ran("apt-get ") {
		t.Fatal(fragment)
	}
	match := regexp.MustCompile(strings.TrimSuffix(expr, ");\n")).MatchString
	id, err := runs.NewID(time.Now())
	if err != nil || !match(runs.Unit(id)) || match("other-"+runs.Unit(id)) || match("keelbox-watch.service") || match("apt-daily-upgrade.service") {
		t.Fatalf("%v: %s", err, fragment)
	}
	s.AddFile(needrestartPath, "# mine\n", 0644)
	if _, err := engine.ApplyStep(t.Context(), e, "host", needrestartStep()); err == nil || s.content(needrestartPath) != "# mine\n" {
		t.Fatal("overwrote local settings")
	}
}
