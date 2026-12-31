package settings

import (
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/keelbox/keelbox/internal/plain"
)

var (
	nameRE    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,79}$`)
	hexKey    = regexp.MustCompile(`(?i)[a-f0-9]{16,}`)
	mixed     = regexp.MustCompile(`[a-zA-Z].*[0-9]|[0-9].*[a-zA-Z]`)
	opaque    = regexp.MustCompile(`[a-zA-Z0-9_-]{32,}|[a-z0-9]{8}-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{12}`)
	sensitive = regexp.MustCompile(`(?i)key|auth|secret|token|pass|cookie|header|credential|bearer|session|pwd|signature|dsn`)
	mac       = regexp.MustCompile(`/(?:Users|Applications|Volumes|System/Library|Library|opt/homebrew|private/var|usr/local/Cellar)/`)
	plainWord = regexp.MustCompile(`^[a-zA-Z0-9_./@:+~-]+$`)
	variable  = regexp.MustCompile(`[^A-Z0-9]+`)
)

func suspect(s string) bool {
	if formatIn(s) >= 0 || keyLike.MatchString(s) || hexKey.MatchString(s) || awsSecret.MatchString(s) {
		return true
	}
	for _, word := range opaque.FindAllString(s, -1) {
		if strings.ContainsAny(word, "0123456789") {
			return true
		}
	}
	return false
}

func name(s string) bool { return nameRE.MatchString(s) && !suspect(s) }

var preferences = map[string][]string{
	"claude": {"alwaysThinkingEnabled", "language", "model"},
	"codex":  {"model", "model_reasoning_effort", "model_verbosity", "personality"},
}

func preference(tool, k string, v any) bool {
	s, _ := v.(string)
	_, boolean := v.(bool)
	if !clean(s) || !plain.Safe(s) {
		return false
	}
	if tool == "claude" {
		switch k {
		case "alwaysThinkingEnabled":
			return boolean
		case "language":
			return len(s) > 0 && len(s) <= 64 && nameRE.MatchString(strings.ReplaceAll(s, " ", "-")) && !sensitive.MatchString(s)
		case "model":
			return name(strings.TrimSuffix(s, "[1m]")) && !sensitive.MatchString(s)
		}
	} else {
		switch k {
		case "model":
			return name(s) && !sensitive.MatchString(s)
		case "model_reasoning_effort":
			return slices.Contains([]string{"none", "minimal", "low", "medium", "high", "xhigh"}, s)
		case "model_verbosity":
			return slices.Contains([]string{"low", "medium", "high"}, s)
		case "personality":
			return slices.Contains([]string{"none", "friendly", "pragmatic"}, s)
		}
	}
	return false
}

func (i *Item) warn(s string) {
	if !slices.Contains(i.Notes, s) {
		i.Notes = append(i.Notes, s)
	}
}

func (i *Item) placeholder(field string) string {
	id := "KEELBOX_" + variable.ReplaceAllString(strings.ToUpper(i.Name+"_"+field), "_")
	i.Needs = append(i.Needs, field+" ("+id+")")
	return id
}

// A marketplace must be usable as printed. A server can instead
// carry placeholders for individual segments or for the entire URL.
func (i *Item) endpoint(s, field string) string {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || net.ParseIP(host).IsLoopback() || net.ParseIP(host).IsUnspecified() {
		i.warn("This server points to localhost on the box.")
	}
	if u.User != nil || strings.ContainsAny(s, "?#%\\") || !plain.Safe(s) || !clean(s) || sensitive.MatchString(u.Path) || suspect(host) {
		return ""
	}
	parts := strings.Split(u.Path, "/")
	for n, part := range parts {
		if mixed.MatchString(part) || suspect(part) {
			if field == "" {
				return ""
			}
			parts[n] = i.placeholder(fmt.Sprintf("%s.path.%d", field, n))
		}
	}
	return strings.TrimSuffix(s, u.Path) + strings.Join(parts, "/")
}

var plainFlags = []string{"-i", "--rm", "-y", "--yes", "--stdio", "--verbose", "--port", "--host", "--transport", "--url", "--directory", "--path", "--package", "-m"}
var portNumber = regexp.MustCompile(`^[0-9]{1,5}$`)
var option = regexp.MustCompile(`^(?:--[a-zA-Z][a-zA-Z0-9_-]*|-[a-zA-Z])$`)
var versionedPackage = regexp.MustCompile(`^[a-zA-Z0-9_.-]+@[a-zA-Z0-9_.~-]+$`)
var hostName = regexp.MustCompile(`^(?:[a-zA-Z0-9-]+\.)+[a-zA-Z]{2,}$`)
var packageName = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[-_][a-z][a-z0-9]*)+$`)
var pythonCommand = regexp.MustCompile(`^python(?:3(?:\.[0-9]+)?)?$`)
var shortHost = regexp.MustCompile(`^[a-z][a-z0-9-]{0,14}$`)

func (i *Item) namedArgument(args []any, n int, arg string) bool {
	if n > 0 && args[n-1] == "--host" {
		return shortHost.MatchString(arg)
	}
	if !packageName.MatchString(arg) {
		return false
	}
	cmd := path.Base(i.Command)
	if n == 0 {
		return cmd == "npx" || cmd == "uvx" || cmd == "bunx"
	}
	prev, _ := args[n-1].(string)
	if cmd == "uvx" {
		return prev == "--from" || n > 1 && args[n-2] == "--from" && !strings.HasPrefix(prev, "-")
	}
	switch prev {
	case "-y", "--yes", "--package":
		return cmd == "npx" || cmd == "bunx"
	case "-m":
		return pythonCommand.MatchString(cmd)
	case "dlx":
		return cmd == "pnpm" && n == 1
	}
	return false
}

// Even a familiar flag can take a private value. Keep recognisable paths,
// versioned packages and addresses, including IPv6 literals.
func opaqueArgument(arg string) bool {
	return mixed.MatchString(arg) && !strings.Contains(arg, "/") && !versionedPackage.MatchString(arg) &&
		!hostName.MatchString(arg) && net.ParseIP(arg) == nil
}

func (i *Item) arguments(args []any, home, dest string) ([]string, bool) {
	result := []string{}
	hide := false
	for n, x := range args {
		arg, ok := x.(string)
		if !ok {
			return nil, false
		}
		field := fmt.Sprintf("arg_%d", n+1)
		key, _, joined := strings.Cut(arg, "=")
		switch {
		case option.MatchString(key) && !suspect(key):
			// A flag starts the next option even if the previous one was unknown.
			known := slices.Contains(plainFlags, key) || key == "--from" && path.Base(i.Command) == "uvx"
			hide = !joined && !known
			if joined {
				arg = key + "=" + i.placeholder(field)
			}
		case len(arg) > 2 && option.MatchString(arg[:2]):
			arg = arg[:2] + i.placeholder(field)
			hide = false
		default:
			isURL := strings.Contains(arg, "://")
			switch {
			case hide || strings.HasPrefix(arg, "-") || n > 0 && args[n-1] == "--port" && !portNumber.MatchString(arg):
				arg = i.placeholder(field)
			case isURL:
				if arg = i.endpoint(arg, field); arg == "" {
					arg = i.placeholder(field)
				}
			case strings.Contains(arg, "/") && strings.Index(arg, "@") > strings.Index(arg, "/"):
				arg = i.placeholder(field)
			case !clean(arg) || suspect(arg) || !plainWord.MatchString(arg) || sensitive.MatchString(arg) || strings.Contains(arg, ":") && net.ParseIP(arg) == nil ||
				opaqueArgument(arg) && !i.namedArgument(args, n, arg):
				arg = i.placeholder(field)
			default:
				if arg == "localhost" || net.ParseIP(arg).IsLoopback() {
					i.warn("This server points to localhost on the box.")
				}
				arg = i.rewrite(arg, home, dest)
				if path.IsAbs(arg) || strings.HasPrefix(arg, "~/") {
					i.Paths = append(i.Paths, arg)
				}
			}
			hide = false
		}
		result = append(result, arg)
	}
	return result, true
}

// Redact before constructing any item that can leave the machine. In
// particular, never serialise the source object or report a parse error.
func (i *Item) server(src object, home, dest string) bool {
	out := object{}
	cmd, stdio := src["command"].(string)
	address, http := src["url"].(string)
	if stdio == http {
		return false
	}
	if t, ok := src["type"]; ok {
		if stdio && t != "stdio" || http && t != "http" && t != "sse" {
			return false
		}
		if i.Tool == "claude" {
			out["type"] = t
		}
	}
	if stdio {
		if strings.ContainsAny(cmd, ":@") || !plainWord.MatchString(cmd) || !clean(cmd) || suspect(cmd) || strings.HasPrefix(cmd, "-") || sensitive.MatchString(cmd) {
			cmd = i.placeholder("command")
		} else {
			cmd = i.rewrite(cmd, home, dest)
			i.Command = cmd
		}
		out["command"] = cmd
		if a, ok := src["args"]; ok {
			args, ok := a.([]any)
			if !ok {
				return false
			}
			result, ok := i.arguments(args, home, dest)
			if !ok {
				return false
			}
			out["args"] = result
		}
	} else {
		if address = i.endpoint(address, "url"); address == "" {
			address = i.placeholder("url")
		}
		out["url"] = address
	}
	for _, k := range sorted(src) {
		switch k {
		case "command", "type", "args", "url":
		case "env", "headers", "http_headers", "env_http_headers":
			m, ok := src[k].(object)
			if !ok {
				return false
			}
			values := object{}
			for _, key := range sorted(m) {
				if !name(key) {
					i.warn("A field with an unreadable or key-like name was left out.")
					continue
				}
				values[key] = i.placeholder(k + "." + key)
			}
			if len(values) > 0 || len(m) == 0 {
				out[k] = values
			}
		case "bearer_token_env_var":
			out[k] = i.placeholder(k)
		case "token", "bearer_token", "apiKey", "api_key", "access_token", "key", "password":
			i.warn("Supply " + k + " manually in the server's authentication settings.")
			i.placeholder(k)
		default:
			if sensitive.MatchString(k) {
				i.placeholder(fmt.Sprintf("field_%d", len(i.Needs)+1))
			}
			i.warn("Unsupported MCP fields were left out.")
		}
	}
	i.Value = encode(out)
	return true
}

// Only a complete path or a path component exactly under the actual
// home qualifies. Do not substitute usernames, URL paths or prose fragments.
func (i *Item) rewrite(s, home, dest string) string {
	if home != dest && home != "/" && (s == home || strings.HasPrefix(s, home+"/")) && path.Clean(s) == s {
		s = dest + s[len(home):]
	}
	if mac.MatchString(s) {
		i.warn("A macOS path may be missing on the box.")
	}
	return s
}
