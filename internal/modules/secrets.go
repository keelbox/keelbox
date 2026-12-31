package modules

import (
	"bytes"
	"fmt"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/provider"
)

// CheckOnBoxSecrets runs before starting an apply and again under its lock.
// A missing copy must stop the whole run, even when the module is late in it.
func CheckOnBoxSecrets(e *engine.Env) error {
	for _, f := range provider.BoxSecrets(e.Cfg) {
		if !f.OnBox() {
			continue
		}
		st, err := e.X.Stat(f.Installed)
		if err != nil || !st.Exists || st.IsDir || st.IsSymlink || st.Owner != "root" || st.Mode != 0600 || st.Size == 0 {
			return fmt.Errorf("%s is on-box but %s has no usable root copy at %s. Set %s to the path of the original mode 600 file and run keelbox apply %s", f.Field, e.Cfg.Box, f.Installed, f.Field, e.Cfg.Box)
		}
	}
	return nil
}

const appliedHeader = "# Applied by keelbox; edit the source config and re-apply.\n"

// appliedCopy keeps the installed YAML when the only differences are
// key formatting and references to the same installed secrets. No old
// path is ever used as input to a step.
func appliedCopy(e *engine.Env) []byte {
	// Approval is local to first use. Root now has the account records.
	cfg := *e.Cfg
	cfg.Users.Admin.ReuseExisting, cfg.Users.Agent.ReuseExisting = "", ""
	data, _ := cfg.Marshal()
	formatted := append([]byte(appliedHeader), data...)
	raw, err := e.X.ReadFile(ConfigPath)
	if err != nil || bytes.Equal(raw, formatted) {
		return formatted
	}
	old, err := config.Parse(raw, ConfigPath)
	if err != nil {
		return formatted
	}
	// An unchanged second apply may refer to root's copy instead of
	// the source used to install it. Never write an old path to a step.
	reused := make(map[string]bool)
	for _, f := range provider.BoxSecrets(e.Cfg) {
		reused[f.Installed] = *f.Path == f.Installed
	}
	for _, f := range provider.BoxSecrets(old) {
		if f.OnBox() {
			return formatted // replace a pre-release copy that rollback cannot read
		}
		if reused[f.Installed] {
			*f.Path = f.Installed
		}
	}
	if previous, err := old.Marshal(); err == nil && bytes.Equal(previous, data) {
		// An explicit default still prevents rollback to a release that
		// predates the network command.
		mode, allow, _, _ := config.RollbackKeys(raw)
		if mode && old.Host.Firewall.Outbound == config.OutboundOpen || allow && len(old.Host.Firewall.OutboundAllow) == 0 {
			return formatted
		}
		return raw
	}
	return formatted
}
