// Package agentcli names the coding agents a box can run. Order here is
// the order in the menus and sign-ins, independent of the box's YAML.
package agentcli

const (
	ClaudeCode  = "claude-code"
	Codex       = "codex"
	Antigravity = "antigravity"
	OpenCode    = "opencode"
)

type Spec struct {
	ID, Bin, Title, Description string
	Default                     bool
	PrimerDir, Update           string
	Installer, Interpreter      string
	Env                         []string
	Login, Status, Purpose      string
}

// Status is empty where only the interactive login has a meaningful exit code.
// A missing installer means a checked archive in the release manifest.
var All = []Spec{
	{
		ID: ClaudeCode, Bin: "claude", Title: "Claude Code", Default: true,
		Description: "Anthropic's coding agent", Update: "claude update",
		Installer: "https://claude.ai/install.sh", Interpreter: "bash",
		Login: "claude auth login", Status: "claude auth status", Purpose: "your Claude account, for Claude Code",
	},
	{
		ID: Codex, Bin: "codex", Title: "Codex", Default: true,
		Description: "OpenAI's coding agent", PrimerDir: ".codex", Update: "codex update",
		Installer: "https://chatgpt.com/codex/install.sh", Interpreter: "sh", Env: []string{"CODEX_NON_INTERACTIVE=1"},
		Login: "codex login --device-auth", Status: "codex login status", Purpose: "your ChatGPT account or an OpenAI API key, for Codex",
	},
	{
		ID: Antigravity, Bin: "agy", Title: "Google Antigravity",
		Description: "Google's coding agent (agy)", PrimerDir: ".gemini", Update: "agy update",
		Login: "agy login --no-browser", Status: "agy login --status", Purpose: "your Google account, for Antigravity",
	},
	{
		ID: OpenCode, Bin: "opencode", Title: "OpenCode",
		Description: "a coding agent with a choice of providers", PrimerDir: ".config/opencode", Update: "opencode upgrade",
		Login: "opencode auth login", Purpose: "choose a provider in OpenCode, or skip if already connected",
	},
}

func IDs() []string {
	var ids []string
	for _, a := range All {
		ids = append(ids, a.ID)
	}
	return ids
}

func Defaults() []string {
	var ids []string
	for _, a := range All {
		if a.Default {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

// Lookup accepts command names too. Config files and events require exact IDs.
func Lookup(name string) (Spec, bool) {
	for _, a := range All {
		if name == a.ID || name == a.Bin {
			return a, true
		}
	}
	return Spec{}, false
}

func IsBin(name string) bool {
	a, ok := Lookup(name)
	return ok && a.Bin == name
}
