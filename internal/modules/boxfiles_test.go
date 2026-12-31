package modules

import (
	"maps"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/engine"
)

// The removal checklist follows the reference. Check the other half of
// that chain against what a fresh box actually gains, including empty
// directories and services that come from packages.
func TestBoxFilesReferenceCoversApply(t *testing.T) {
	s := newSim(t)
	stageNotify(s)
	s.AddFile("/run/keelbox/backup.credentials", credsSecret, 0o600)
	s.AddFile("/run/keelbox/backup.password", passSecret, 0o600)
	e := simEnv(t, s, testConfig(t, gitYAML+`    limits: {cpu: 75%, memory: 70%}
agents: [claude-code, codex, antigravity, opencode]
host: {power: {sleep: never}}
sessions: {remote_control: {enabled: true}}
`+backupYAML+notifyConfig))
	before, units := maps.Clone(s.Files), maps.Clone(s.units)
	if res, err := engine.Apply(t.Context(), e, All()); err != nil || len(res.Failed) > 0 {
		t.Fatalf("apply: %v, %v", err, res.Failed)
	}

	data, err := os.ReadFile("../../docs/reference/box-files.md")
	if err != nil {
		t.Fatal(err)
	}
	// Only a named path (or one of its parents) counts. Listing a
	// directory never covers arbitrary files underneath it.
	listed := map[string]bool{}
	doc := strings.ReplaceAll(string(data), "UID", strconv.Itoa(e.AgentUser().UID))
	for _, span := range regexp.MustCompile("`([^`\n ]+)`").FindAllStringSubmatch(doc, -1) {
		for _, slice := range []string{"app", "background", "user"} {
			name := strings.ReplaceAll(span[1], "{app,background,user}", slice)
			listed[path.Clean(name)] = true
			if strings.HasPrefix(name, "/") || strings.HasPrefix(name, "~/") {
				for dir := path.Dir(name); dir != "/" && dir != "."; dir = path.Dir(dir) {
					listed[dir] = true
				}
			}
		}
	}
	rules := removalRules(e)
	// Include the cache and markers the script creates outside file steps.
	for _, file := range []string{unitDir + dockerGuardEarly, dockerBridges, dockerMarker4, dockerMarker6} {
		if !s.has(file) || !listed[file] || rules[file] != guard {
			t.Errorf("guard file %s missing from apply, box-files.md or guard cleanup", file)
		}
	}
	for _, p := range s.Paths() {
		if before[p] != nil {
			continue
		}
		name := strings.Replace(p, "/home/agent", "~", 1)
		if p == "/home/admin" || strings.HasPrefix(p, "/home/admin/.ssh") {
			name = strings.Replace(p, "/home/admin", "~", 1)
		}
		// The sim represents a clone by its .git directory and vendor
		// installs by a link to a synthetic version of each executable.
		switch name {
		case "~/.tmux/plugins/tmux-resurrect/.git":
			name = path.Dir(name)
		case "~/.local/bin/versions/claude", "~/.local/bin/versions/codex":
			name = "~/.local/bin/" + path.Base(name)
		case "/etc/keelbox/notify/phone.topic", "/etc/keelbox/notify/phone.token", "/etc/keelbox/notify/ha.url":
			name = "/etc/keelbox/notify/<channel>.<key>"
		}
		if path.Dir(name) == "~/.config/systemd/user/default.target.wants" && s.Files[p].Target == "../"+path.Base(name) {
			name = path.Join(path.Dir(name), s.Files[p].Target)
		}
		if path.Dir(name) == engine.Originals {
			name = engine.Originals + "/<hash>.json"
		}
		if _, covered := rules[p]; !covered && !s.Files[p].Dir {
			switch name {
			case "~/.ssh/authorized_keys", "~/.bashrc", "~/.tmux.conf", "~/.claude/CLAUDE.md", "~/.codex/AGENTS.md", "~/.gemini/AGENTS.md", "~/.config/opencode/AGENTS.md":
				// Only matching blocks, lines and the primer link go.
			case "~/.config/systemd/user/keelbox-claude-remote-control.service", "~/.config/systemd/user/keelbox-tmux.service":
				// The matching enablement links go with each unit.
			case "/etc/apt/keyrings/docker.asc", "/etc/apt/keyrings/githubcli-archive-keyring.gpg", "/usr/share/keyrings/tailscale-archive-keyring.gpg",
				"/etc/default/locale", dockerDaemon, "/etc/subuid", "/etc/subgid", "/etc/terminfo/x/xterm-ghostty", "/swapfile",
				"/usr/local/bin/caddy", "/usr/local/bin/mise", "/usr/local/bin/restic", "/var/lib/systemd/linger/agent",
				"~/.config/docker/daemon.json", "~/.config/systemd/user/docker.service", "~/.local/bin/claude", "~/.local/bin/codex",
				"~/.local/bin/opencode", "~/.opencode/bin/opencode", "~/.local/share/keelbox/antigravity/agy":
				// Keep packages, tools, Docker and shared settings.
			case "/etc/keelbox/backup/restic.password", "/etc/keelbox/backup/s3.credentials", "/etc/keelbox/notify/<channel>.<key>",
				"/var/lib/keelbox/previews/status.json", "/var/lib/keelbox/public-ssh.json", BeforePath, engine.Originals + "/<hash>.json":
				// Keep credentials and records.
			case "/run/user/1002/systemd/user.control/app.slice.d/50-MemoryHigh.conf",
				"/run/user/1002/systemd/user.control/background.slice.d/50-MemoryHigh.conf",
				"/run/user/1002/systemd/user.control/user.slice.d/50-MemoryHigh.conf":
				// Runtime limits expire on reboot.
			default:
				t.Errorf("no uninstall rule for new file %s", name)
			}
		}
		if !listed[name] {
			t.Errorf("box-files.md omits %s (%s)", p, name)
		}
	}
	for key := range s.units {
		if _, exists := units[key]; exists {
			continue
		}
		kind, unit, ok := strings.Cut(key, ":")
		if !ok {
			unit = key
		}
		dir := "/etc/systemd/system/"
		if kind == "user" {
			dir = "~/.config/systemd/user/"
		}
		if !listed[unit] && !listed[dir+unit] {
			t.Errorf("box-files.md omits unit %s", key)
		}
	}
}
