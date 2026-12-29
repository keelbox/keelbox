package modules

import (
	"bytes"
	"fmt"

	"github.com/keelbox/keelbox/internal/backup"
	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/notify"
)

// CheckOnBoxSecrets runs before starting an apply and again under its lock.
// A missing copy must stop the whole run, even when the module is late in it.
func CheckOnBoxSecrets(e *engine.Env) error {
	check := func(field, src, dst string) error {
		if src != config.OnBox {
			return nil
		}
		st, err := e.X.Stat(dst)
		if err != nil || !st.Exists || st.IsDir || st.IsSymlink || st.Owner != "root" || st.Mode != 0600 || st.Size == 0 {
			return fmt.Errorf("%s is on-box but %s has no usable root copy at %s. Set %s to the path of the original mode 600 file and run keelbox apply %s", field, e.Cfg.Box, dst, field, e.Cfg.Box)
		}
		return nil
	}
	b := e.Cfg.Backup
	if err := check("backup.credentials_file", b.CredentialsFile, backup.CredentialsPath); err != nil {
		return err
	}
	if err := check("backup.password_file", b.PasswordFile, backup.PasswordPath); err != nil {
		return err
	}
	for i, ch := range e.Cfg.Notify.Channels {
		for _, f := range ch.SecretFiles() {
			if err := check(fmt.Sprintf("notify.channels[%d].%s", i, f.Key), *f.Path, notify.SecretPath(ch.Name, f.Key)); err != nil {
				return err
			}
		}
	}
	return nil
}

// appliedCopy keeps the installed YAML when the only differences are
// key formatting (keys add quotes the public lines), a spent join key
// and references to the same installed secrets. No old path is ever used
// as input to a step.
func appliedCopy(e *engine.Env) []byte {
	data, _ := e.Cfg.Marshal()
	formatted := append([]byte("# Applied by keelbox; edit the source config and re-apply.\n"), data...)
	raw, err := e.X.ReadFile(ConfigPath)
	if err != nil || bytes.Equal(raw, formatted) {
		return formatted
	}
	old, err := config.Parse(raw, ConfigPath)
	if err != nil {
		return formatted
	}
	if e.Cfg.Access.Tailscale.AuthKeyFile == "" {
		old.Access.Tailscale.AuthKeyFile = ""
	}
	if e.Cfg.Backup.CredentialsFile == config.OnBox {
		old.Backup.CredentialsFile = config.OnBox
	}
	if e.Cfg.Backup.PasswordFile == config.OnBox {
		old.Backup.PasswordFile = config.OnBox
	}
	for i, ch := range e.Cfg.Notify.Channels {
		if i >= len(old.Notify.Channels) || old.Notify.Channels[i].Name != ch.Name {
			return formatted
		}
		for _, f := range ch.SecretFiles() {
			if *f.Path != config.OnBox {
				continue
			}
			for _, was := range old.Notify.Channels[i].SecretFiles() {
				if was.Key == f.Key {
					*was.Path = config.OnBox
				}
			}
		}
	}
	if previous, err := old.Marshal(); err == nil && bytes.Equal(previous, data) {
		return raw
	}
	return formatted
}
