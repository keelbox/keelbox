package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/system"
)

func cmdExport(ctx context.Context, pos []string, stdout, stderr io.Writer) int {
	if len(pos) < 1 || len(pos) > 2 {
		failf(stderr, "give a box and an optional file. See keelbox help export")
		return 2
	}
	path, err := resolveConfig("export", pos[:1], nil)
	if err != nil {
		failf(stderr, "%v. List boxes with keelbox ls", err)
		return 2
	}
	c, err := loadConfig(path)
	if err != nil || boxNameRe.MatchString(pos[0]) && pos[0] != c.Box {
		failf(stderr, "check the config and box name in %s. List boxes with keelbox ls", tildePath(path))
		return 2
	}
	ref := boxRef(c, path)
	b, err := exportBox(ctx, c)
	if err != nil {
		failf(stderr, "%v. Check the box on this computer with keelbox doctor %s", err, ref)
		return 1
	}
	if b == nil {
		failf(stderr, "%s needs a tailnet address. Run keelbox login %s tailscale", c.Box, ref)
		return 1
	}
	data, err := b.marshal()
	if err != nil {
		failf(stderr, "%v. Check the config and pins with keelbox doctor %s", err, ref)
		return 1
	}
	file := c.Box + ".keelbox"
	if len(pos) == 2 {
		file = pos[1]
	}
	out := stdout
	if file == "-" {
		_, err = stdout.Write(data)
		out = stderr
	} else {
		err = durable.CreateFile(file, data, 0600)
	}
	if err != nil {
		failf(stderr, "%v. Use a new file with keelbox export %s %s-copy.keelbox", err, ref, c.Box)
		return 1
	}
	fmt.Fprintf(out, "%s is not secret. It shows addresses, settings and public keys. It contains no private keys, tokens or secret files. On the other computer run keelbox import %s\n", file, shellWords([]string{file}))
	if c.Target.Provider != b.Config.Target.Provider {
		fmt.Fprintf(out, "%s arrives as provider ssh over the tailnet. Only its host can start, stop, resize or delete it.\n", c.Box)
	}
	return 0
}

// exportBox only reads this computer's files. For a local box its own
// tailscaled and public host key files are also local.
func exportBox(ctx context.Context, cfg *config.Config) (*boxFile, error) {
	c, err := cfg.Resolve()
	if err != nil {
		return nil, err
	}
	// These settings belong to the box. A file must not be able to
	// choose paths or supply instructions for a later apply.
	if c.Backup.Paths != nil || c.Backup.Exclude != nil || c.Sessions.RemoteControl.Directory != "" || c.Primer.Notes != "" {
		c.KeepOnBox = true
	}
	b := &boxFile{Version: boxFileVersion, Box: c.Box, Config: *c, Address: c.Target.SSH.Host}
	if t, ok := loadRecord(c); ok && c.Tailscale() {
		b.Tailnet = &t
	}
	if h, p := c.TailnetHostPort(); h != "" && b.Tailnet == nil {
		b.Tailnet = &boxRecord{TailnetHost: h, TailnetPort: p}
	}
	if t := b.Tailnet; t != nil && t.TailnetPort == 0 {
		t.TailnetPort = c.Target.SSH.Port
	}
	if isCloud(c.Target.Provider) {
		if st, ok := loadUpState(c); ok && st.Address != "" {
			b.Address = st.Address
		}
		if mark, ok := loadParkMark(c.Box); ok {
			b.Parked = &mark
			b.Address = firstNonEmpty(mark.Address, b.Address)
		}
	}
	if c.Target.Provider == config.ProviderLocal && c.Tailscale() && b.Tailnet == nil {
		b.Tailnet = selfRecord(modules.ReadTailnetSelf(ctx, &system.Real{}), c.Target.SSH.Port)
	}
	if c.Target.Provider == config.ProviderLocal || c.Target.Provider == config.ProviderVM {
		if b.Tailnet == nil {
			return nil, nil
		}
		b.Address = b.Tailnet.TailnetHost
		b.Config.Target = config.Target{Provider: config.ProviderSSH, SSH: config.SSH{
			Host: b.Address, Port: b.Tailnet.TailnetPort, User: c.Users.Admin.Name,
		}}
	}
	names := b.names()
	if r, err := vmOf(c); err != nil {
		return nil, err
	} else if r != nil {
		names = append([]string{r.Alias()}, names...)
	}
	var keys []provider.HostKey
	for _, name := range names {
		keys, err = provider.FromConfig(c).Pins(name)
		if err != nil {
			return nil, err
		}
		if len(keys) > 0 {
			break
		}
	}
	if len(keys) != 0 {
		if err := provider.FromConfig(c).CheckPins(names, keys); err != nil {
			return nil, err
		}
	} else if c.Target.Provider == config.ProviderLocal {
		files, _ := filepath.Glob("/etc/ssh/ssh_host_*_key.pub")
		for _, p := range files {
			if data, err := os.ReadFile(p); err == nil {
				keys = append(keys, provider.ParseHostKeys(string(data))...)
			}
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("no pinned SSH host keys for " + c.Box)
	}
	for _, k := range keys {
		line := k.Type + " " + k.Blob
		if !slices.Contains(b.HostKeys, line) {
			b.HostKeys = append(b.HostKeys, line)
		}
	}
	return b, nil
}

func selfRecord(self modules.TailnetSelf, port int) *boxRecord {
	ip := pickTailnetIP(self.IPs)
	if self.BackendState != "Running" || ip == "" {
		return nil
	}
	return &boxRecord{TailnetHost: ip, TailnetName: strings.TrimSuffix(self.DNSName, "."), TailnetPort: port}
}
