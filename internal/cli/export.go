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
	if err != nil {
		failf(stderr, "%v. Correct %s, then run keelbox export %s", err, tildePath(path), shellWords(pos))
		return 2
	}
	if boxNameRe.MatchString(pos[0]) && pos[0] != c.Box {
		failf(stderr, "check the config and box name in %s. List boxes with keelbox ls", tildePath(path))
		return 2
	}
	ref := boxRef(c, path)
	st, ready := exportState(c.Box)
	if !ready {
		failf(stderr, "finish setting up %s before exporting it. Run keelbox up %s", c.Box, c.Box)
		return 1
	}
	b, err := exportBox(ctx, c, st)
	if err != nil {
		failf(stderr, "%v. Check the box on this computer with keelbox doctor %s", err, ref)
		return 1
	}
	if b == nil {
		if isCloud(c.Target.Provider) {
			failf(stderr, "no address for %s. Set target.ssh.host in %s to the server's address, then run keelbox export %s", c.Box, tildePath(path), shellWords(pos))
			return 1
		}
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
		err = durable.CreateDirect(file, data, 0600)
	}
	if err != nil {
		failf(stderr, "%v. Use a new file with keelbox export %s %s-copy.keelbox", err, ref, c.Box)
		return 1
	}
	fmt.Fprintf(out, "The box file shows addresses, settings and public keys. Send it directly to the other computer and run keelbox import %s there.\n", shellWords([]string{file}))
	if field, omitted := cloudAccountField(c); omitted {
		fmt.Fprintf(out, "Export left out %s. Set it on the other computer if it needs a named profile or context.\n", field)
	}
	if c.Target.Provider != b.Config.Target.Provider {
		fmt.Fprintf(out, "%s arrives as provider ssh over the tailnet. Only its host can start, stop, resize or delete it.\n", c.Box)
	}
	return 0
}

func exportState(box string) (upState, bool) {
	raw, readErr := os.ReadFile(upStatePath(box))
	st, ok := decodeUpState(raw, readErr)
	if !errors.Is(readErr, os.ErrNotExist) && (!ok || st.Stage != stageReady) {
		return upState{}, false
	}
	return st, true
}

// cloudAccountField names the setting to check on the second computer
// and reports whether export omitted a choice made on the first.
func cloudAccountField(c *config.Config) (string, bool) {
	switch c.Target.Provider {
	case viaAWS:
		return "target.aws.profile", c.Target.AWS.Profile != ""
	case viaDO:
		return "target.digitalocean.context", c.Target.DigitalOcean.Context != ""
	case viaHetzner:
		return "target.hetzner.hcloud_context", c.Target.Hetzner.HcloudContext != ""
	case viaGCP:
		return "target.gcp.project", false // the project travels with the box
	}
	return "", false
}

// tailnetSelf asks this computer's own tailscaled. Tests replace it.
var tailnetSelf = func(ctx context.Context) modules.TailnetSelf {
	return modules.ReadTailnetSelf(ctx, &system.Real{})
}

// exportBox only reads this computer's files. For a local box its own
// tailscaled and public host key files are also local.
func exportBox(ctx context.Context, cfg *config.Config, st upState) (*boxFile, error) {
	c, err := cfg.Resolve()
	if err != nil {
		return nil, err
	}
	b := &boxFile{Version: boxFileVersion, Box: c.Box, Config: *c, Address: c.Target.SSH.Host, Left: st.Left}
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
		if st.Address != "" {
			b.Address = st.Address
		}
		if mark, ok := loadParkMark(c.Box); ok {
			b.Parked = &mark
			b.Address = firstNonEmpty(mark.Address, b.Address)
		}
	}
	if c.Target.Provider == config.ProviderLocal && c.Tailscale() && b.Tailnet == nil {
		b.Tailnet = selfRecord(tailnetSelf(ctx), c.Target.SSH.Port)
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
	if len(names) == 0 {
		return nil, nil
	}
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
