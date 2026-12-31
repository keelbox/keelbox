package settings

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/keelbox/keelbox/internal/plain"
	"go.yaml.in/yaml/v3"
)

const joinedNamePattern = `[a-z0-9]+pass(?:word|wd|phrase)?`
const proseKey = `(?:(?:api|access|account|private)[ _-]?key|(?:access|api|refresh|auth|bearer|session)?token|secret)`
const variablePattern = `[A-Z][A-Z0-9]*_[A-Z0-9_]+`

// Keep the tests for prose distinct from those for machine values. A long
// identifier, a commit ID or a documentation link is ordinary in instructions.
var (
	keyLike   = regexp.MustCompile(`\b(?:sk[-_]|gh[pousr]_|github_pat_|xox[baprs]-|AIza|glpat-|eyJ|pypi-|xapp-|tskey-|hf_|ya29\.|rk_live_|whsec_|hvs\.|dop_v1_|SG\.|dp\.st\.|lin_api_|sntrys_)([a-zA-Z0-9_.-]{4,})|\b[a-zA-Z0-9_~.-]{3,}Q~[a-zA-Z0-9_~.-]{8,}|\b(?:AKIA|ASIA)[A-Z0-9]{16}\b|\bnpm_[a-zA-Z0-9]{20,}`)
	awsSecret = regexp.MustCompile(`(?:^|[^A-Za-z0-9+/])([A-Za-z0-9+/]{40})(?:$|[^A-Za-z0-9+/])`)
	// A value can start on the next line. Stop at the label in diagnostics too.
	assignment   = regexp.MustCompile(`(?i)(?:\b|_)(?:(` + joinedNamePattern + `)|(?:access|api|refresh|auth|bearer|session)?tokens?|(?:client)?secrets?|pass(?:words?|wort|wd|phrases?|codes?)?|(?:api|access|account|private)[_-]?keys?|credentials?|authorization|bearer|cookies?|auth|pwd|pw|key)["'\x60*_]*\s*[:=]`)
	valuePrefix  = regexp.MustCompile(`^(?:[\s>*_#]|//|(?:[-+]|[0-9]+[.)])\s)+`)
	mixedWord    = regexp.MustCompile(`(?i)(?:^|["'\x60])[^\s"'\x60]*(?:[a-z][0-9]|[0-9][a-z])[^\s"'\x60]*`)
	loneValue    = regexp.MustCompile(`^(?:\S+|"[^"]+"|'[^']+'|\x60[^\x60]+\x60)$`)
	tableLabel   = regexp.MustCompile(`(?i)^[\s\x60*_]*(?:` + proseKey + `|pass(?:word|wd|phrase|code))[\s\x60*_]*$`)
	tableDivider = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)*\|?\s*$`)
	keyIs        = regexp.MustCompile(`(?i)\b` + proseKey + `\b["'\x60*_]*\s+(?:is|was)\s+["'\x60*_]*([^\s"'\x60*]+)`)
	loginURL     = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^/\s?#@]+:[^/\s?#@]*@|https?://[^/\s?#@]+@|jdbc:oracle:thin:[^\s/@]+/[^\s@]+@`)
	webhook      = regexp.MustCompile(`(?i)https?://(?:hooks\.slack\.com/services/|(?:\w+\.)?discord(?:app)?\.com/api/(?:v[0-9]+/)?webhooks/|api\.telegram\.org/bot)|\b(?:bot\s*)?[0-9]{6,}:[a-z0-9_-]{15,}`)
	commandLogin = regexp.MustCompile(`\bcurl\b.*\s(?:-u\s*|--user[= ]+)\S+:\S+|\bmysql\b.*\s-p[^-\s]\S*`)
	passwordIs   = regexp.MustCompile("(?i)\\bpass(?:word|wd|phrase|code)s?\\b[\"'`*_]*\\s+(?:is|was)\\s+[\"'`*_]*([^\\s\"'`*]*[0-9][^\\s\"'`*]*)")
	passwordTick = regexp.MustCompile("(?i)\\bpass(?:word|wd|phrase|code)s?\\b[\"'*_]*:?\\s+`([^`]+)`")
	notPassword  = regexp.MustCompile(`(?i)^(?:base(?:32|58|64)|md5|sha-?[0-9]+|argon2(?:id|i|d)?|pbkdf2|utf-?(?:8|16)|aes-?[0-9]+|[0-9]+-[a-z]+)\b`)
	nonValue     = regexp.MustCompile(`^(?:` + variablePattern + `|[\[\]{}])$`)
	fieldName    = regexp.MustCompile(`^(?:` + variablePattern + `$|[$<{%-])|\(\)$|\.[a-z]{1,4}$`)
	pem          = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+-----`)
	injection    = regexp.MustCompile("(^|[[:space:]\\p{Z}])!`|(?:`{3,}|~{3,})[ \t]*!")
	privateFile  = regexp.MustCompile(`(?i)(?:^|[._-])(?:tokens?|secrets?|credentials?|passwords?|keys?|cookies?|kubeconfig|service[_-]account|env|envrc|pgpass|netrc|npmrc|pypirc)(?:$|[._-])`)
)

// WithholdName also applies to diagnostics. A filename can be a key.
func WithholdName(base string) bool { return suspect(base) || secretKind(base) != "" }

// PrivateFile checks a single name. An auth directory can hold ordinary
// commands, whereas auth.json and similar files hold sign-in data.
func PrivateFile(base string) bool {
	n := strings.ToLower(base)
	switch path.Ext(n) {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore":
		return true
	}
	return credentialJSON(n) || privateFile.MatchString(n) || strings.TrimSuffix(n, path.Ext(n)) == "auth" || strings.HasPrefix(n, "id_rsa") || strings.HasPrefix(n, "id_ed25519") || strings.HasPrefix(n, "id_ecdsa") || WithholdName(base)
}

// The same names warrant a check even in a skill full of code examples.
func credentialJSON(lower string) bool {
	return lower == "auth.json" || lower == "credentials.json"
}

// Ordinary words ending in "pass" also occur as setting names.
func ordinaryPass(word string) bool {
	switch word {
	case "bypass", "compass", "encompass", "overpass", "underpass", "trespass":
		return true
	}
	return false
}

func assignmentTail(s string) (string, bool) {
	s = strings.ReplaceAll(s, "=file:", " ")
	for _, m := range assignment.FindAllStringSubmatchIndex(s, -1) {
		if m[2] >= 0 && ordinaryPass(strings.ToLower(s[m[2]:m[3]])) {
			continue
		}
		return strings.Trim(s[m[1]:], " \t\r*_`"), true
	}
	return "", false
}

func valueText(s string) string {
	s = strings.Trim(valuePrefix.ReplaceAllString(s, ""), " \t\r*_")
	if word := strings.Trim(s, "`'\""); nonValue.MatchString(word) || option.MatchString(word) {
		return ""
	}
	return s
}

// Only the first word and quoted values count. A hyphen separates words.
func mixedValue(s string) bool {
	return slices.ContainsFunc(mixedWord.FindAllString(s, -1), func(word string) bool { return valueText(word) != "" })
}

func hasAssignment(s, rest string) bool {
	tail, found := assignmentTail(s)
	if !found || tail != "" {
		return found
	}
	rest = strings.TrimLeft(rest, " \t\r\n")
	fence := ""
	if strings.HasPrefix(rest, "```") || strings.HasPrefix(rest, "~~~") {
		fence = rest[:3]
		_, rest, _ = strings.Cut(rest, "\n")
	}
	first := true
	for n := 0; n < 20 && rest != ""; n++ {
		s, rest, _ = strings.Cut(rest, "\n")
		s = strings.TrimSpace(s)
		if fence == "" && s == "" || fence != "" && strings.HasPrefix(s, fence) {
			break
		}
		value := valueText(s)
		if mixedValue(value) || first && loneValue.MatchString(value) {
			return true
		}
		first = first && (value == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "//"))
	}
	return false
}

func tableCells(row string) []string {
	row = strings.TrimSpace(row)
	return strings.Split(strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|"), "|")
}

func tableAssignment(s, rest string) bool {
	if !strings.Contains(s, "|") {
		return false
	}
	next, rows, _ := strings.Cut(rest, "\n")
	header := strings.Contains(next, "|") && tableDivider.MatchString(next)
	// Without a divider, a label and its value share a row.
	var columns []int
	for i, cell := range tableCells(s) {
		value := valueText(cell)
		if len(columns) > 0 && value != "" && (!header || mixedValue(value)) {
			return true
		}
		if tableLabel.MatchString(cell) {
			columns = append(columns, i)
		}
	}
	for row := range strings.SplitSeq(rows, "\n") {
		if !header || len(columns) == 0 || !strings.Contains(row, "|") {
			break
		}
		cells := tableCells(row)
		if slices.ContainsFunc(columns, func(i int) bool { return i < len(cells) && mixedValue(valueText(cells[i])) }) {
			return true
		}
	}
	return false
}

func secretKind(s string) string {
	return lineSecret(s, "")
}

func lineSecret(s, rest string) string {
	switch {
	case pem.MatchString(s):
		return "a PEM block"
	case formatIn(s) >= 0 || keyPrefixIn(s):
		return "a key prefix"
	case webhook.MatchString(s):
		return "a webhook or bot token"
	case loginURL.MatchString(s):
		return "a login in a URL"
	case commandLogin.MatchString(s):
		return "a command with a login"
	case hasAssignment(s, rest), tableAssignment(s, rest):
		return "a credential assignment"
	case passwordInProse(s):
		return "a password"
	}
	for _, m := range keyIs.FindAllStringSubmatch(s, -1) {
		word := strings.TrimRight(m[1], ".,;:!?)")
		if !notPassword.MatchString(word) && !fieldName.MatchString(word) && (len(word) >= 16 || len(word) >= 8 && mixed.MatchString(word)) {
			return "a possible key or token"
		}
	}
	for _, m := range awsSecret.FindAllStringSubmatch(s, -1) {
		if strings.ContainsAny(m[1], "/+") && strings.ContainsAny(m[1], "ABCDEFGHIJKLMNOPQRSTUVWXYZ") && strings.ContainsAny(m[1], "abcdefghijklmnopqrstuvwxyz") {
			return "a possible AWS secret"
		}
	}
	if at, kind := secretIn(s); at >= 0 {
		return kind
	}
	return ""
}

// Personal notes can also contain shortened keys. Leave an explicit
// stand-in just after a prefix, such as sk-your-key-here, alone.
func keyPrefixIn(s string) bool {
	for _, m := range keyLike.FindAllStringSubmatch(s, -1) {
		if at := standIn.FindStringIndex(m[1]); at == nil || at[0] != 0 {
			return true
		}
	}
	return false
}

// passwordInProse finds "the password is hunter2" and a password in
// backticks. The name of a variable, flag, function or file is neither.
func passwordInProse(s string) bool {
	for _, m := range passwordIs.FindAllStringSubmatch(s, -1) {
		word := strings.TrimRight(m[1], ".,;:!?)")
		// 12 characters is a rule. 90210 is a password.
		if !notPassword.MatchString(word) && (len(word) >= 4 || strings.ContainsFunc(word, func(r rune) bool { return r < '0' || r > '9' })) {
			return true
		}
	}
	return slices.ContainsFunc(passwordTick.FindAllStringSubmatch(s, -1), func(m []string) bool { return !fieldName.MatchString(m[1]) })
}

// PluginReason keeps a short, printable vendor explanation. Stop before
// any suspected value, including the start of a multiline credential.
func PluginReason(output string) string {
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		if _, label := assignmentTail(line); label || TextProblem(line) != "" || suspect(line) || strings.Contains(strings.ToLower(line), "bearer ") {
			break
		}
		if line = plain.Line(line); line != "" {
			lines = append(lines, line)
		}
		if len(lines) == 3 {
			break
		}
	}
	return strings.Join(lines, " ")
}

// TextProblem returns only a location and category, never matched input.
func TextProblem(s string) string {
	for n, rest := 1, s; rest != ""; n++ {
		var line string
		line, rest, _ = strings.Cut(rest, "\n")
		if kind := lineSecret(line, rest); kind != "" {
			return fmt.Sprintf("line %d may contain %s", n, kind)
		}
	}
	if start := strings.TrimSpace(s); strings.HasPrefix(start, "{") || strings.HasPrefix(start, "[") {
		if at, kind := secretInJSON(s, true); at >= 0 {
			return fmt.Sprintf("line %d may contain %s", 1+strings.Count(s[:at], "\n"), kind)
		}
	}
	return ""
}

func printable(s string) bool {
	s = strings.ReplaceAll(s, "\u00a0", " ")
	return utf8.ValidString(s) && plain.Text(s) == s
}

func clean(s string) bool { return printable(s) && TextProblem(s) == "" }

// MarkdownProblem rejects active content even when the user selects a
// file individually. YAML keys can be quoted or introduced by a merge.
func MarkdownProblem(s string, subagent bool) string {
	switch {
	case strings.HasPrefix(s, "\ufeff") || !printable(s):
		return "it contains a non-printing character"
	case injection.MatchString(s):
		return "it contains a shell substitution"
	case strings.Contains(s, "# >>> keelbox ") || strings.Contains(s, "# <<< keelbox "):
		return "it contains a keelbox marker"
	}
	start := strings.TrimSpace(s)
	first, rest, _ := strings.Cut(start, "\n")
	if strings.TrimSpace(first) != "---" {
		return ""
	}
	body, _, ok := strings.Cut(rest, "\n---")
	var fields object
	if !ok || yaml.Unmarshal([]byte(body), &fields) != nil {
		return "it has unreadable front matter"
	}
	for k, v := range fields {
		switch k {
		case "name", "description", "model", "color", "argument-hint", "when_to_use", "effort": //nolint:misspell // Claude Code names the field this way.
			if val, ok := v.(string); ok && clean(val) {
				continue
			}
		case "disable-model-invocation", "user-invocable", "keep-coding-instructions":
			if _, ok := v.(bool); ok {
				continue
			}
		case "tools", "disallowedTools":
			if subagent && toolList(v) {
				continue
			}
		case "hooks", "permissionMode", "mcpServers", "allowed-tools":
			return "the front matter sets " + k
		}
		return "it has unsupported front matter"
	}
	return ""
}

func toolList(v any) bool {
	list, _ := v.([]any)
	if s, ok := v.(string); ok {
		for part := range strings.SplitSeq(s, ",") {
			list = append(list, strings.TrimSpace(part))
		}
	}
	for _, part := range list {
		if s, ok := part.(string); !ok || !name(s) {
			return false
		}
	}
	return len(list) > 0
}
