package modules

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"strings"
	"text/template"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
)

// These are defaults for the agent account. The account can change them.
// Keep them out of the vendors' settings files, which may hold sign-in data.
const agyDir = "/.local/share/keelbox/antigravity"

// Pass settings only to sessions. In particular, sign-in goes straight to
// Google's unmodified CLI. Keep the argument compact for watch/resume.go.
func agyLauncher(settings string) string {
	return `#!/bin/sh
# Managed by keelbox.
bin="$HOME` + agyDir + `/agy"
session() {
  while [ "$#" -gt 0 ]; do
    case ${1%%=*} in
      agentview|--|-r|--resume|[!-]*[[:space:]]*) return 0 ;;
      -c|--continue|--no-server|--server|--new-project|--remote-agent|--remote-control|--sandbox|--disable-slash-commands) ;;
      -p|-i|--prompt|--print|--prompt-interactive|--conversation|--model|--mode|--effort|--agent|--project|--add-dir|--output-format|--input-format|--json-schema|--print-timeout|--log-file)
        if [ "$1" = "${1%%=*}" ]; then
          [ "$#" -ge 2 ] || return 1
          shift
        fi ;;
      *) return 1 ;;
    esac
    shift
  done
}
if session "$@"; then
  exec "$bin" --settings '` + settings + `' "$@"
fi
exec "$bin" "$@"
`
}

const (
	agyHooksPath       = "/.gemini/config/hooks.json"
	agyHookKey         = "Managed by keelbox"
	agyLauncherPath    = "/.local/bin/agy"
	openCodePluginPath = "/.config/opencode/plugins/keelbox.js"
	agyHooksLimit      = 1 << 20
)

var agyHook = json.RawMessage(`{"Stop":[{"type":"command","command":"/usr/local/bin/keelbox event --from antigravity; printf '{}'", "timeout":10}]}`)

// Decode only the managed hook to compare JSON independently of formatting.
func hookValue(raw json.RawMessage) any {
	var v any
	_ = json.Unmarshal(raw, &v)
	return v
}

// Google's /hooks edits the same object. Compare just our entry, and
// keep other hooks as raw JSON so their numbers lose no precision.
func agyHooksStep(u system.User, enabled bool) engine.Step {
	const rel = agyHooksPath
	path := u.Home + rel
	want := agyHook
	// nil means no change. An empty slice means remove the file.
	merge := func(e *engine.Env) ([]byte, fs.FileMode, error) {
		f := e.FS(u.Name)
		hooks := map[string]json.RawMessage{}
		st, err := f.Stat(path)
		if err != nil {
			return nil, 0, err
		}
		if st.IsSymlink {
			if !enabled {
				return nil, 0, nil
			}
			return nil, 0, fmt.Errorf("~%s is a symlink. Run keelbox ssh %s and mv -n ~%s ~%s.before-keelbox, then run keelbox apply %s", rel, e.Cfg.Box, rel, rel, e.Cfg.Box)
		}
		mode := fs.FileMode(0o600)
		var indent string
		if st.Exists {
			mode = st.Mode
			data, err := system.ReadData(f, path, agyHooksLimit)
			if len(bytes.TrimSpace(data)) == 0 {
				data = []byte("{}")
			}
			if err != nil || json.Unmarshal(data, &hooks) != nil || hooks == nil {
				if !enabled {
					return nil, 0, nil
				}
				return nil, 0, fmt.Errorf("keelbox needs a JSON object in ~%s. Run keelbox ssh %s and editor ~%s, then run keelbox apply %s", rel, e.Cfg.Box, rel, e.Cfg.Box)
			}
			indent = hooksIndent(data)
		}
		got, present := hooks[agyHookKey]
		if enabled {
			if present && reflect.DeepEqual(hookValue(got), hookValue(want)) {
				return nil, 0, nil
			}
			hooks[agyHookKey] = want
		} else if present {
			delete(hooks, agyHookKey)
		} else {
			return nil, 0, nil
		}
		if len(hooks) == 0 {
			return []byte{}, 0, nil
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", indent)
		if err := enc.Encode(hooks); err != nil || buf.Len() > agyHooksLimit {
			return nil, 0, fmt.Errorf("the updated ~%s must fit in 1 MiB. Run keelbox ssh %s and shorten ~%s, then run keelbox apply %s", rel, e.Cfg.Box, rel, e.Cfg.Box)
		}
		return buf.Bytes(), mode, nil
	}
	return engine.Step{Name: "antigravity-hooks", User: u.Name, AgentCLI: config.AgentAntigravity,
		Check: func(_ context.Context, e *engine.Env) (engine.Status, error) {
			hooks, _, err := merge(e)
			if err != nil || hooks == nil {
				return engine.Converged(), err
			}
			st := engine.Pending("update the keelbox hook in %s", path)
			if enabled {
				st.Failure = "the keelbox Stop hook in " + path + " is missing or has changed"
			}
			return st, nil
		},
		Apply: func(_ context.Context, e *engine.Env) error {
			hooks, mode, err := merge(e)
			if err != nil || hooks == nil {
				return err
			}
			f := e.FS(u.Name)
			if len(hooks) == 0 {
				err = f.Remove(path)
			} else {
				err = f.WriteFile(path, hooks, mode, u.Name, u.Name)
			}
			if err != nil {
				return fmt.Errorf("%w. Check ~%s as %s and run keelbox apply %s", err, rel, u.Name, e.Cfg.Box)
			}
			return nil
		}}
}

// Use the indentation of the first key. Keep single-line objects compact.
func hooksIndent(data []byte) string {
	before, _, hasKey := bytes.Cut(bytes.TrimSpace(data), []byte{'"'})
	if i := bytes.LastIndexByte(before, '\n'); hasKey && i >= 0 {
		return string(before[i+1:])
	}
	return ""
}

//go:embed opencode.js.tmpl
var openCodeJS string

var pluginTemplate = template.Must(template.New("opencode").Parse(openCodeJS))

func openCodePlugin(mode string, notify bool) string {
	rule := map[string]string{
		config.PermissionsManual: `event.effect = "ask"`,
		config.PermissionsFull:   `event.effect = "allow"`,
	}[mode]
	var js strings.Builder
	if err := pluginTemplate.Execute(&js, struct {
		Rule   string
		Notify bool
	}{rule, notify}); err != nil {
		panic(err) // the embedded template only uses the fields above
	}
	return js.String()
}

func agentDefaults(e *engine.Env) []engine.Step {
	u := e.AgentUser()
	mode := e.Cfg.AgentPermissions()
	notifications := len(e.Cfg.Notify.Channels) > 0
	var steps []engine.Step
	var plugin string
	agy := e.Cfg.HasAgent(config.AgentAntigravity)
	if agy {
		steps = append(steps, forCLI(config.AgentAntigravity, agentFile(u, "antigravity-launcher", agyLauncherPath, agyLauncher(e.Cfg.AntigravitySettings()), "#!/bin/sh\n# Managed by keelbox.\n", 0o755)))
	}
	if e.Cfg.HasAgent(config.AgentOpenCode) {
		plugin = openCodePlugin(mode, notifications)
	}
	return append(steps,
		agyHooksStep(u, agy && notifications),
		forCLI(config.AgentOpenCode, agentFile(u, "opencode-plugin", openCodePluginPath, plugin, "// Managed by keelbox.\n", 0o644)))
}

// agentFile owns a dedicated file only. A collision stops that CLI's
// installer so it cannot start with different defaults.
func agentFile(u system.User, name, rel, want, marker string, mode fs.FileMode) engine.Step {
	path := u.Home + rel
	check := func(e *engine.Env) (engine.Status, error) {
		f := e.FS(u.Name)
		st, err := f.Stat(path)
		if err != nil {
			return engine.Status{}, err
		}
		if st.Exists {
			data, err := system.ReadData(f, path, 64<<10)
			if err != nil || !bytes.HasPrefix(data, []byte(marker)) {
				if want == "" {
					return engine.Converged(), nil
				}
				return engine.Status{}, fmt.Errorf("keelbox will not replace ~%s. Run keelbox ssh %s and mv -n ~%s ~%s.before-keelbox, then run keelbox apply %s", rel, e.Cfg.Box, rel, rel, e.Cfg.Box)
			}
			if want != "" && string(data) == want && st.Mode == mode {
				return engine.Converged(), nil
			}
		} else if want == "" {
			return engine.Converged(), nil
		}
		if want == "" {
			return engine.Pending("remove %s", path), nil
		}
		stale := engine.Pending("set %s for %s", path, u.Name)
		stale.Failure = "the tool permission defaults in " + path + " are missing or have changed"
		return stale, nil
	}
	file := engine.File{Path: path, Content: []byte(want), Mode: mode, Owner: u.Name}
	return engine.Step{Name: name, User: u.Name, File: &file,
		Check: func(_ context.Context, e *engine.Env) (engine.Status, error) { return check(e) },
		Apply: func(ctx context.Context, e *engine.Env) error {
			if st, err := check(e); err != nil || st.OK {
				return err
			}
			f := e.FS(u.Name)
			var err error
			if want == "" {
				err = f.Remove(path)
			} else {
				err = engine.FileStep(name, file).Apply(ctx, e)
			}
			if err != nil {
				return fmt.Errorf("%w. Check ~%s as %s and run keelbox apply %s", err, rel, u.Name, e.Cfg.Box)
			}
			return nil
		}}
}
