package cli

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/runlock"
)

// A missing pin alone proves nothing. An explicit config file stays in
// place, so unlike a registered box it may have no archive to show success.
// Keep only a receipt for this SSH target, never a key or a route.
func uninstallReceipt(cfg *config.Config) string {
	key := cfg.Box + "\x00" + knownHostsName(publicAddr(cfg, "")) + "\x00" + knownHosts(cfg)
	return filepath.Join(configDir(), "uninstalled", fmt.Sprintf("%x", sha256.Sum256([]byte(key))))
}

func uninstalled(cfg *config.Config) bool {
	b, err := os.ReadFile(uninstallReceipt(cfg))
	return err == nil && string(b) == "keelbox uninstall\n"
}

type laptopRemoval struct {
	summary string
	pinLock string
	edits   []func() error
}

func (l *laptopRemoval) finish() error {
	if l.pinLock != "" {
		lock, err := runlock.Own(l.pinLock, 10*time.Second)
		if err != nil {
			return err
		}
		defer lock.Unlock()
	}
	for _, edit := range l.edits {
		if err := edit(); err != nil {
			return err
		}
	}
	return nil
}

// Keep an edited file intact if it changed while the box was being removed.
func (l *laptopRemoval) edit(file, description string, change func(string) string) error {
	file = linkTarget(file)
	read := func() (string, os.FileMode, error) {
		f, err := os.Open(file)
		if err != nil {
			return "", 0, err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return "", 0, err
		}
		b, err := io.ReadAll(f)
		return string(b), st.Mode().Perm(), err
	}
	old, mode, err := read()
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	next := change(old)
	if next == old {
		return nil
	}
	l.summary += "  Remove " + description + " from " + file + ".\n"
	l.edits = append(l.edits, func() error {
		now, perm, err := read()
		if err != nil {
			return err
		}
		if now != old || perm != mode {
			return fmt.Errorf("%s changed during uninstall", file)
		}
		return durable.WriteFile(file, []byte(next), mode)
	})
	return nil
}

// planLaptopRemoval changes nothing, and fails before the box is touched if
// the last steps here could not finish.
func planLaptopRemoval(cfg *config.Config, source string) (*laptopRemoval, error) {
	l := &laptopRemoval{summary: "On this computer\n"}
	box := cfg.Box
	pending := boxConfigPath(box) + ".uninstalling"
	archive := boxConfigPath(box) + ".uninstalled"
	resuming := source == pending
	registered := boxRef(cfg, source) == box || resuming
	if registered {
		if _, err := os.Lstat(archive); !os.IsNotExist(err) {
			return nil, fmt.Errorf("move the existing archive aside with mv -i %s %s.old", archive, archive)
		}
		// One left by an earlier run would stop the last step, after the
		// box has changed.
		if _, err := os.Lstat(pending); !resuming && !os.IsNotExist(err) {
			return nil, fmt.Errorf("an earlier uninstall of a box named %s left %s. Move it aside with mv -i %s %s.old", box, pending, pending, pending)
		}
		l.summary += "  Keep the config at " + archive + ".\n"
	} else {
		l.summary += "  Keep " + source + ".\n"
	}
	if registered && !resuming && cfg.Target.Provider != config.ProviderLocal {
		if err := l.removeAlias(box); err != nil {
			return nil, err
		}
	}
	// Once the last pin goes, the laptop cannot reconnect. A pending
	// config records success on the box and lets a retry finish locally.
	if registered && !resuming {
		l.rename(source, pending)
	}
	if cfg.Target.Provider != config.ProviderLocal {
		// Record the box's success before removing the pin. Even if local
		// cleanup stops here, a pending archive takes precedence on retry.
		receipt := uninstallReceipt(cfg)
		l.summary += "  Record the completed uninstall in " + receipt + ".\n"
		l.edits = append(l.edits, func() error {
			if err := os.MkdirAll(filepath.Dir(receipt), 0700); err != nil {
				return err
			}
			return durable.WriteFile(receipt, []byte("keelbox uninstall\n"), 0600)
		})
		if err := l.removePins(cfg, registered); err != nil {
			return nil, err
		}
	}
	if registered {
		l.removeNotes(cfg)
		l.rename(pending, archive)
	}
	l.nameCredentials(cfg)
	return l, nil
}

// removeNotes drops what keelbox keeps about the box beside its config, as
// forget does.
func (l *laptopRemoval) removeNotes(cfg *config.Config) {
	files := append(boxNotes(cfg.Box), recordPath(cfg), filepath.Join(boxesDir(), cfg.Box+".lock"))
	if lastBox() == cfg.Box {
		files = append(files, lastBoxPath())
	}
	for _, f := range files {
		if _, err := os.Lstat(f); err != nil {
			continue
		}
		l.summary += "  Remove " + f + ".\n"
		l.edits = append(l.edits, func() error {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				return err
			}
			return nil
		})
	}
}

// nameCredentials lists the key files this computer keeps. Other boxes may
// use them, so uninstall never deletes one.
func (l *laptopRemoval) nameCredentials(cfg *config.Config) {
	seen := map[string]bool{}
	for _, f := range []string{filepath.Join(configDir(), "tailscale.authkey"), config.ExpandHome(cfg.Access.Tailscale.AuthKeyFile)} {
		if st, err := os.Stat(f); f == "" || seen[f] || err != nil || st.IsDir() {
			continue
		}
		seen[f] = true
		l.summary += "  Keep the credential " + f + ". Other boxes may use it.\n"
	}
}

func (l *laptopRemoval) rename(from, to string) {
	l.edits = append(l.edits, func() error {
		if _, err := os.Lstat(to); !os.IsNotExist(err) {
			return fmt.Errorf("cannot replace %s", to)
		}
		return durable.Rename(from, to)
	})
}

func (l *laptopRemoval) removeAlias(box string) error {
	generated := sshConfigText()
	rest := sshConfigExcept(box)
	last := !strings.Contains(rest, "\nHost ")
	err := l.edit(sshConfigPath(), box+sshConfigAlias, func(old string) string {
		if old == rest {
			return old
		}
		if old != generated {
			l.summary += "  Leave " + sshConfigPath() + " (edited).\n"
			last = false
			return old
		}
		return rest
	})
	if err != nil {
		return err
	}
	if last {
		err = l.edit(userSSHConfig(), "the keelbox Include line", func(s string) string {
			var b strings.Builder
			for line := range strings.SplitAfterSeq(s, "\n") {
				if strings.TrimRight(line, "\r\n") != sshConfigInclude() {
					b.WriteString(line)
				}
			}
			return b.String()
		})
	}
	return err
}

func (l *laptopRemoval) removePins(cfg *config.Config, registered bool) error {
	pins := map[string]bool{}
	addrs := func(c *config.Config) []addr {
		a := []addr{publicAddr(c, "")}
		if t, ok := tailnetAddr(c); ok {
			a = append(a, t)
		}
		return a
	}
	for _, a := range addrs(cfg) {
		if a.host != "" {
			pins[knownHostsName(a)] = true
		}
	}
	for _, other := range registeredBoxes() {
		if registered && other == cfg.Box {
			continue
		}
		c, err := loadConfig(boxConfigPath(other))
		if err != nil || knownHosts(c) != knownHosts(cfg) {
			continue
		}
		for _, a := range addrs(c) {
			delete(pins, knownHostsName(a))
		}
	}
	// keelbox writes one literal host per line. Leave patterns, hashed
	// entries, lines shared by several names and other boxes untouched.
	kh := knownHosts(cfg)
	n := len(l.edits)
	err := l.edit(kh, "the box's host keys", func(s string) string {
		var b strings.Builder
		for line := range strings.SplitAfterSeq(s, "\n") {
			f := strings.Fields(line)
			if len(f) != 3 || !pins[f[0]] {
				b.WriteString(line)
			}
		}
		return b.String()
	})
	if len(l.edits) > n {
		l.pinLock = kh + ".lock"
	}
	return err
}
