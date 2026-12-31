package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/provider"
	"go.yaml.in/yaml/v3"
)

const (
	boxFileVersion = 1
	maxBoxFile     = 512 << 10
)

// A box file carries one set of public host keys. The names under which
// they are pinned are derived from the addresses shown at confirmation.
type boxFile struct {
	Version  int           `yaml:"version"`
	Box      string        `yaml:"box"`
	Address  string        `yaml:"address,omitempty"`
	HostKeys []string      `yaml:"host_keys"`
	Tailnet  *boxRecord    `yaml:"tailnet,omitempty"`
	Left     []string      `yaml:"sign_ins_left,omitempty"`
	Parked   *parkMark     `yaml:"parked,omitempty"`
	Config   config.Config `yaml:"config"`
}

// Both directions use this allow-list. Names are YAML keys, including
// inside lists. Only the provider label maps take arbitrary scalar keys.
var boxFields = map[string]string{
	"":                               "version box address host_keys tailnet parked sign_ins_left config",
	"tailnet":                        "tailnet_host tailnet_port tailnet_name reached",
	"parked":                         "since address snapshot server",
	"config":                         "version box channel target host users runtime agents sessions access primer previews backup notify doctor reports",
	"config.target":                  "provider ssh hetzner aws digitalocean gcp",
	"config.target.ssh":              "host port user host_key tailnet_host",
	"config.target.hetzner":          "server_type location image ssh_keys labels",
	"config.target.aws":              "region bundle blueprint availability_zone tags",
	"config.target.digitalocean":     "region size image tags",
	"config.target.gcp":              "project zone machine_type disk_gb labels",
	"config.host":                    "hostname timezone locale swap packages unattended_upgrades auto_reboot firewall power disk",
	"config.host.firewall":           "enabled public_ssh allow link_local_accounts outbound outbound_allow",
	"config.host.firewall.allow":     "name service port proto from",
	"config.host.power":              "sleep",
	"config.host.disk":               "warn_percent fail_percent",
	"config.users":                   "admin agent lock_cloud_user",
	"config.users.admin":             "name ssh_authorized_keys sudo",
	"config.users.agent":             "name ssh_authorized_keys sudo permissions limits git",
	"config.users.agent.limits":      "cpu memory cpu_weight io_weight",
	"config.users.agent.git":         "name email",
	"config.runtime":                 "dev_tools docker node gh",
	"config.sessions":                "tmux recovery start_on_boot watchdog welcome remote_control",
	"config.sessions.remote_control": "enabled spawn",
	"config.access":                  "tailscale",
	"config.access.tailscale":        "enabled hostname",
	"config.primer":                  "enabled",
	"config.previews":                "enabled ports",
	"config.backup":                  "repository schedule keep stale_after",
	"config.backup.keep":             "daily weekly monthly",
	"config.notify":                  "channels mute quiet_hours quiet_hours_urgent agent_text",
	"config.notify.channels":         "name type level server chat_id format",
	"config.doctor":                  "schedule notify_warnings",
	"config.reports":                 "enabled",

	"config.host.firewall.outbound_allow": "to port why",
}

var boxSecrets = map[string]string{
	"config.backup":          "credentials_file password_file",
	"config.notify.channels": "topic_file token_file user_file bot_token_file url_file header_file",
}

func boxField(list map[string]string, section, name string) bool {
	return slices.Contains(strings.Fields(list[section]), name)
}

// Work on the YAML tree before decoding anything from another computer.
// In particular a merge, tag or alias must never supply a second value
// behind the field check. On export only approved fields enter the result.
func filterBox(n *yaml.Node, section string, exporting bool) error {
	if n.Anchor != "" || n.Style&yaml.TaggedStyle != 0 || n.Tag == "!!binary" ||
		!plain.Safe(n.Value) || privateKey(n.Value) {
		return errors.New("box files take plain, printable values only")
	}
	switch n.Kind {
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if err := filterBox(item, section, exporting); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		if len(n.Content) > 2048 {
			return errors.New("too many fields in box file")
		}
		var via string
		if section == "config.target" {
			for i := 0; i < len(n.Content); i += 2 {
				if n.Content[i].Value == "provider" {
					via = n.Content[i+1].Value
				}
			}
		}
		keep := n.Content[:0]
		labels := section == "config.target.hetzner.labels" || section == "config.target.aws.tags" || section == "config.target.gcp.labels"
		for i := 0; i < len(n.Content); i += 2 {
			key, v := n.Content[i], n.Content[i+1]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || !plain.Safe(key.Value) || key.Anchor != "" || key.Style&yaml.TaggedStyle != 0 || privateKey(key.Value) {
				return errors.New("invalid field name in box file")
			}
			path := strings.TrimPrefix(section+"."+key.Value, ".")
			switch {
			case section == "config.target" && isCloud(key.Value) && key.Value != via:
				if exporting {
					continue
				}
				return errors.New("unexpected provider settings in box file")
			case boxField(boxSecrets, section, key.Value):
				if exporting {
					v = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: config.OnBox}
				} else if v.Kind != yaml.ScalarNode || v.Value != config.OnBox {
					return fmt.Errorf("%s must be on-box", path)
				}
			case labels && v.Kind == yaml.ScalarNode, boxField(boxFields, section, key.Value):
			case exporting:
				continue
			default:
				return fmt.Errorf("field %q is not allowed in a box file", path)
			}
			if err := filterBox(v, path, exporting); err != nil {
				return err
			}
			keep = append(keep, key, v)
		}
		n.Content = keep
	case yaml.ScalarNode:
	default:
		return errors.New("invalid box file")
	}
	return nil
}

func (b *boxFile) marshal() ([]byte, error) {
	var n yaml.Node
	if err := n.Encode(b); err != nil {
		return nil, err
	}
	if err := filterBox(&n, "", true); err != nil {
		return nil, err
	}
	data, err := yaml.Marshal(&n)
	if err != nil {
		return nil, err
	}
	// Never produce a file this version would refuse on the other end.
	_, err = readBoxFile(bytes.NewReader(data))
	return data, err
}

func readBoxFile(r io.Reader) (*boxFile, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBoxFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBoxFile {
		return nil, errors.New("box file exceeds 512 KiB")
	}
	if !plain.Safe(strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n", "")) {
		return nil, errors.New("unexpected control character in box file")
	}
	var doc, extra yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || dec.Decode(&extra) != io.EOF {
		return nil, errors.New("expected one YAML box file")
	}
	if err := filterBox(doc.Content[0], "", false); err != nil {
		return nil, err
	}
	var b boxFile
	if doc.Decode(&b) != nil || b.Version != boxFileVersion {
		return nil, errors.New("invalid box file or unsupported version")
	}
	c := &b.Config
	if !boxNameRe.MatchString(b.Box) || c.Box != b.Box {
		return nil, errors.New("invalid or mismatched box name")
	}
	c.ApplyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if err := b.validate(); err != nil {
		return nil, err
	}
	// Paths and notes belong to the box, even if first set after export.
	c.KeepOnBox = true
	// Leave the choice of credential to this computer at load time.
	c.Target.Hetzner.Credential = ""
	return &b, nil
}

var boxSSHUser = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,30}$`)

func boxHost(s string) bool {
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip.Zone() == ""
	}
	if len(s) > 253 {
		return false
	}
	for part := range strings.SplitSeq(strings.TrimSuffix(strings.ToLower(s), "."), ".") {
		if !boxNameRe.MatchString(part) {
			return false
		}
	}
	return true
}

func (b *boxFile) validate() error {
	c := &b.Config
	s := c.Target.SSH
	cloud := isCloud(c.Target.Provider)
	if !cloud && c.Target.Provider != config.ProviderSSH {
		return errors.New("a box file must name a remote box")
	}
	if !boxSSHUser.MatchString(s.User) || s.Host != "" && !boxHost(s.Host) || b.Address != "" && !boxHost(b.Address) {
		return errors.New("invalid SSH user or address")
	}
	if !cloud && b.Address != s.Host {
		return errors.New("SSH address does not match the box")
	}
	if b.Parked != nil && (!cloud || b.Parked.Since.IsZero() || b.Parked.Address != "" && b.Parked.Address != b.Address) {
		return errors.New("invalid parked box")
	}
	for i, name := range b.Left {
		canonical, ok := signInName(name)
		if name != "remote-control" && (!ok || name != canonical) || slices.Contains(b.Left[:i], name) {
			return errors.New("invalid or repeated sign-in in sign_ins_left")
		}
	}
	if t := b.Tailnet; t != nil {
		if !c.Tailscale() || !boxHost(t.TailnetHost) || t.TailnetName != "" && !boxHost(t.TailnetName) || t.TailnetPort < 1 || t.TailnetPort > 65535 {
			return errors.New("invalid tailnet record")
		}
	}
	if h, p := c.TailnetHostPort(); s.TailnetHost != "" && (!boxHost(h) ||
		s.TailnetHost != h && s.TailnetHost != net.JoinHostPort(h, strconv.Itoa(p)) && s.TailnetHost != "["+h+"]") {
		return errors.New("invalid tailnet address")
	}
	if len(b.names()) == 0 || len(b.HostKeys) == 0 || len(b.HostKeys) > 16 {
		return errors.New("expected an address and 1 to 16 pinned SSH host keys")
	}
	match := s.HostKey == ""
	for i, line := range b.HostKeys {
		if slices.Contains(b.HostKeys[:i], line) || !validKeyLine(line) || keyBlob(line) != line {
			return errors.New("invalid SSH host key")
		}
		if _, err := publicLine(line); err != nil {
			return errors.New("invalid SSH host key data")
		}
		match = match || keyInfo(line).Fingerprint == s.HostKey
	}
	if !match {
		return errors.New("target.ssh.host_key differs from the pinned host keys")
	}
	return nil
}

func (b *boxFile) pins() []provider.HostKey {
	return provider.ParseHostKeys(strings.Join(b.HostKeys, "\n"))
}

func (b *boxFile) names() []string {
	var names []string
	add := func(host string, port int) {
		name := knownHostsName(addr{host, port})
		if host != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	s := b.Config.Target.SSH
	add(b.Address, s.Port)
	add(s.Host, s.Port)
	add(b.Config.TailnetHostPort())
	if t := b.Tailnet; t != nil {
		add(t.TailnetHost, t.TailnetPort)
	}
	return names
}
