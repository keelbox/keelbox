package modules

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// needrestart reads Perl fragments after its own defaults. Append just the
// transient apply units. Restarting one loses both the run and its config.
const needrestartPath = "/etc/needrestart/conf.d/keelbox.conf"
const needrestartConfig = `# Managed by keelbox. A detached apply must finish in its original process.
push @{$nrconf{blacklist_rc}}, qr(^keelbox-apply-[0-9]{8}-[0-9]{6}-[0-9a-f]{4}(?:\.service)?$);
`

// 0.8.0 is the first version with a fragment. When changing it, keep
// each earlier text byte for byte and append the new one to this list.
var needrestartConfigs = []string{needrestartConfig}

func needrestartStep() engine.Step {
	current := needrestartConfigs[len(needrestartConfigs)-1]
	s := engine.FileStep("needrestart", engine.File{Path: needrestartPath, Content: []byte(current), Mode: 0644})
	apply := s.Apply
	s.Apply = func(ctx context.Context, e *engine.Env) error {
		if st, err := e.X.Stat(needrestartPath); err != nil {
			return err
		} else if st.Exists {
			data, err := e.X.ReadFile(needrestartPath)
			if err != nil || !st.IsRegular || st.Owner != "root" || !contains(needrestartConfigs, string(data)) {
				return fmt.Errorf("keep your needrestart settings in another file. Run sudo mv -i %s /etc/needrestart/conf.d/local.conf and retry keelbox apply %s", needrestartPath, e.Cfg.Box)
			}
		}
		return apply(ctx, e)
	}
	return s
}

// WaitForUpgrades runs before starting a detached unit and again under
// the apply lock, before writing keys. The shutdown helper stays active
// even when idle. Check the daily job and the actual upgrade lock instead.
func WaitForUpgrades(ctx context.Context, e *engine.Env) error {
	return waitForUpgrades(ctx, e, 5*time.Second, 15*time.Minute)
}

func waitForUpgrades(ctx context.Context, e *engine.Env, poll, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	const unit = "apt-daily-upgrade.service"
	for first := true; ; first = false {
		state, err := system.Output(ctx, e.X, system.C("systemctl", "show", "-p", "ActiveState", "--value", unit))
		if err != nil || state == "" {
			return fmt.Errorf("cannot check automatic upgrades. Check systemctl status %s and retry keelbox apply %s", unit, e.Cfg.Box)
		}
		if state == "inactive" || state == "failed" {
			locks, err := system.Output(ctx, e.X, system.C("lslocks", "--raw", "--noheadings", "--notruncate", "--output", "PATH"))
			if err != nil {
				return fmt.Errorf("cannot check the upgrade lock. Check sudo lslocks and retry keelbox apply %s", e.Cfg.Box)
			}
			if !strings.Contains(locks, "/run/unattended-upgrades.lock") {
				return nil
			}
		}
		if first {
			e.Printf("Waiting for Ubuntu's automatic upgrades to finish.\n")
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for automatic upgrades: %w. Check systemctl status %s and retry keelbox apply %s", ctx.Err(), unit, e.Cfg.Box)
		case <-time.After(poll):
		}
	}
}
