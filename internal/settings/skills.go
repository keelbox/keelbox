package settings

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

// A skill is code and documentation, where key=, token: and password are
// ordinary words. Its files are matched on known key formats, private keys,
// logins in URLs and literal values that look like a secret, never on the
// name of a variable alone.
var (
	// keyFormat captures what follows the fixed part of a vendor's key.
	keyFormat = regexp.MustCompile(`\b(?:` +
		`gh[pousr]_([A-Za-z0-9]{10,})|github_pat_([A-Za-z0-9_]{16,})|glpat-([A-Za-z0-9_-]{16,})|` +
		`(?:ATATT3x|glrt-|doo_v1_|sbp_|PMAK-)([A-Za-z0-9_-]{16,})|` +
		`sk-(?:ant|proj|svcacct|admin|or)-([A-Za-z0-9_-]{12,})|sk-([A-Za-z0-9]{20,})|[sr]k_(?:live|test)_([A-Za-z0-9]{10,})|whsec_([A-Za-z0-9+/]{16,})|` +
		`xox[a-z]-([A-Za-z0-9-]{10,})|xapp-[0-9]-([A-Za-z0-9-]{10,})|hooks\.slack\.com/services/T[A-Z0-9]+/B[A-Z0-9]+/([A-Za-z0-9]{16,})|` +
		`discord(?:app)?\.com/api/(?:v[0-9]+/)?webhooks/[0-9]{10,}/([A-Za-z0-9_-]{30,})|[0-9]{8,10}:(AA[A-Za-z0-9_-]{30,})|` +
		`(?:AKIA|ASIA)([A-Z0-9]{16})\b|AIza([A-Za-z0-9_-]{30,})|ya29\.([A-Za-z0-9_-]{20,})|[A-Za-z0-9_~.-]{3}[0-9]Q~([A-Za-z0-9_~.-]{20,})|` +
		`npm_([A-Za-z0-9]{30,})|pypi-([A-Za-z0-9_-]{30,})|hf_([A-Za-z0-9]{20,})|dop_v1_([a-f0-9]{32,})|tskey-[a-z]+-([A-Za-z0-9-]{10,})|` +
		`hvs\.([A-Za-z0-9_-]{20,})|SG\.([A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,})|dp\.[a-z]+\.([A-Za-z0-9_.-]{20,})|lin_api_([A-Za-z0-9]{20,})|sntrys_([A-Za-z0-9_=+/-]{20,})|` +
		`AGE-SECRET-KEY-1([A-Z0-9]{20,})|eyJ[A-Za-z0-9_-]{10,}\.eyJ([A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}))`)

	privateKey = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
	keyBody    = regexp.MustCompile(`[A-Za-z0-9+/]{20,}`)
	urlLogin   = regexp.MustCompile("://([^/\\s?#@:\"'<>`]*)(?::([^/\\s?#@\"'<>`]*))?@")

	// Capture the credential word before any suffix so DB_PASSWORD_PROD
	// gets the same checks as DB_PASSWORD. The match ends at the value.
	assigned = regexp.MustCompile("(?i)((?:token|secret|password|passwd|passphrase|passcode|passwort|pass|pwd|pw|key|credential|authorization|auth|bearer|cookie)s?)(?:_[a-z0-9]+)*" +
		"[\"'`*_]{0,3}\\]?[ \\t]*(?::[ \\t]*[a-z_][a-z0-9_.|\\[\\] ]{0,30}=|:=|=>|[:=])\\s*")
	scheme = regexp.MustCompile(`(?i)^(bearer|basic|token)\s+`)

	wordlike  = regexp.MustCompile(`^(?:[A-Za-z]+[0-9]{0,2}|[vV]?[0-9]+)$`)
	hexRun    = regexp.MustCompile(`^(?:[a-f0-9]{16,}|[A-F0-9]{16,})$`)
	awsValue  = regexp.MustCompile(`^[A-Za-z0-9+/]{40}$`)
	separator = regexp.MustCompile(`[^A-Za-z0-9]+`)
	// standIn marks a value as an example wherever it occurs.
	standIn = regexp.MustCompile(`(?i)example|your|xxxx|placeholder|change.?me|replace|redacted|dummy|insert|todo|fake|sample|\.\.\.|…|\*\*\*|ixmjm0nty3odkw`)
	// filler words carry nothing: password123 is no more a secret than password.
	filler = regexp.MustCompile(`(?i)p[a@]ssw[o0]rd|super|secure|strong|new|passwd|secret|token|string|value|staging|admin|user|pass|test|demo|here|hello|world|qwerty|foo|bar|baz|key|api|my`)

	shellStart = regexp.MustCompile("(?:^|\\s)!`[^`\\n]+`|(?:`{3,}|~{3,})[ \\t]*!")
	hooksLine  = regexp.MustCompile(`(?m)^["']?hooks["']?[ \t]*:`)
)

// KeyName reports a file or skill name that is itself a key, and so cannot
// be printed.
func KeyName(base string) bool { return formatIn(base) >= 0 }

// CredentialFile reports the names that hold a credential by convention.
// tokens.css and api-keys.md are ordinary files: their text is what counts.
func CredentialFile(base string, data []byte) bool {
	n := strings.ToLower(base)
	if credentialJSON(n) {
		return true
	}
	switch n {
	case ".envrc", ".git-credentials", ".pgpass", ".netrc", "_netrc", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "kubeconfig":
		return true
	}
	switch path.Ext(n) {
	case ".env", ".kubeconfig", ".ppk", ".p8", ".p12", ".pfx", ".jks", ".keystore":
		return n != "example.env" && n != "sample.env" && n != "template.env"
	case ".key":
		return !bytes.HasPrefix(data, []byte("PK")) // a Keynote document is an archive
	case ".yaml", ".yml":
		return strings.TrimSuffix(n, path.Ext(n)) == "kubeconfig"
	}
	if kind, ok := strings.CutPrefix(n, ".env."); ok {
		return !slices.Contains([]string{"example", "sample", "template", "dist", "defaults"}, kind[strings.LastIndexByte(kind, '.')+1:])
	}
	return false
}

// SkillInstructions says what a SKILL.md runs without the agent choosing
// to. Every other field is the skill's own business, known here or not.
func SkillInstructions(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if front, ok := strings.CutPrefix(strings.TrimPrefix(s, "\ufeff"), "---\n"); ok {
		front, _, _ = strings.Cut(front, "\n---")
		var fields object
		if yaml.Unmarshal([]byte(front), &fields) != nil {
			fields = object{} // the CLIs read front matter that is not quite YAML
			if hooksLine.MatchString(front) {
				fields["hooks"] = true
			}
		}
		if _, ok := fields["hooks"]; ok {
			return "its hooks run commands"
		}
	}
	if shellStart.MatchString(s) {
		return "it runs a shell command when the skill starts"
	}
	return ""
}

// SkillProblem checks every file for known key formats. Only text gets
// the additional checks for logins, assignments and decoded JSON.
func SkillProblem(data []byte) string {
	s := string(data)
	at, what := formatIn(s), "a key"
	if at < 0 {
		kind := http.DetectContentType(data)
		if strings.Contains(kind, "utf-16") {
			s = strings.ReplaceAll(s, "\x00", "")
			at = formatIn(s)
		} else if !strings.HasPrefix(kind, "text/") || bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			return ""
		}
	}
	if at < 0 {
		at, what = secretIn(s)
		if at < 0 && json.Valid(data) {
			at, what = secretInJSON(s, false)
		}
	}
	if at < 0 {
		return ""
	}
	return fmt.Sprintf("line %d may contain %s", 1+strings.Count(s[:at], "\n"), what)
}

func secretIn(s string) (int, string) {
	for _, m := range privateKey.FindAllStringIndex(s, -1) {
		// Code that looks for this line has no key after it.
		body, _, _ := strings.Cut(s[m[1]:min(len(s), m[1]+400)], "-----END")
		if slices.ContainsFunc(keyBody.FindAllString(body, -1), func(run string) bool { return !example(run) }) {
			return m[0], "a private key"
		}
	}
	for _, m := range urlLogin.FindAllStringSubmatchIndex(s, -1) {
		user, pass := s[m[2]:m[3]], ""
		if m[4] >= 0 {
			pass = s[m[4]:m[5]]
		}
		if secretToken(user) || urlPassword(user, pass) {
			return m[0], "a login in a URL"
		}
	}
	for _, m := range assigned.FindAllStringSubmatchIndex(s, -1) {
		if v, quoted := valueAt(s[m[1]:]); v != "" && secretValue(nameBefore(s, m[2], m[3]), v, quoted) {
			return m[0], "a password or key"
		}
	}
	return -1, ""
}

// Check decoded names and values. Either can contain escapes, and a
// password may be on a different line from the name of its field.
func secretInJSON(s string, prose bool) (int, string) {
	d := json.NewDecoder(strings.NewReader(s))
	field := ""
	for {
		token, err := d.Token()
		if err != nil {
			return -1, ""
		}
		v, ok := token.(string)
		if !ok {
			continue
		}
		at := int(d.InputOffset())
		isName := strings.HasPrefix(strings.TrimLeft(s[at:], " \t\r\n"), ":")
		if prose {
			part := v
			if isName {
				part += ": value"
			}
			if kind := secretKind(part); kind != "" {
				return at, kind
			}
		} else if formatIn(v) >= 0 {
			return at, "a key"
		}
		if isName {
			field = v
			continue
		}
		if m := assigned.FindStringSubmatchIndex(field + ":"); m != nil && m[1] == len(field)+1 && secretValue(nameBefore(field, m[2], m[3]), v, true) {
			return at, "a password or key"
		}
	}
}

// keyParts has a part of every keyFormat. Include the digit before Q~
// because two bytes alone trigger a full scan of most large binary files.
var keyParts = []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "sk-", "k_live_", "k_test_", "whsec_", "xox", "xapp-", "hooks.slack", "webhooks/", ":AA",
	"ATATT3x", "glrt-", "doo_v1_", "sbp_", "PMAK-",
	"0Q~", "1Q~", "2Q~", "3Q~", "4Q~", "5Q~", "6Q~", "7Q~", "8Q~", "9Q~",
	"AKIA", "ASIA", "AIza", "ya29.", "npm_", "pypi-", "hf_", "dop_v1_", "tskey-", "hvs.", "SG.", "dp.", "lin_api_", "sntrys_", "AGE-SECRET", "eyJ"}

func formatIn(s string) int {
	if !slices.ContainsFunc(keyParts, func(part string) bool { return strings.Contains(s, part) }) {
		return -1
	}
	for _, m := range keyFormat.FindAllStringSubmatchIndex(s, -1) {
		for i := 2; i < len(m); i += 2 {
			if m[i] >= 0 && !example(s[m[i]:m[i+1]]) {
				return m[0]
			}
		}
	}
	return -1
}

// valueAt is the literal that starts s, and whether it is quoted. An
// expression, a variable and a placeholder are no literal.
func valueAt(s string) (string, bool) {
	s = strings.TrimLeft(s, "[ \t\n")
	s = scheme.ReplaceAllString(s, "")
	if len(s) > 1 && strings.ContainsRune("rbfuRBFU@", rune(s[0])) && strings.ContainsRune("\"'", rune(s[1])) {
		s = s[1:]
	}
	if s == "" {
		return "", false
	}
	if q := s[0]; q == '"' || q == '\'' || q == '`' {
		s = strings.TrimLeft(s, string(q))
		v, _, closed := strings.Cut(s, string(q))
		if !closed || strings.Contains(v, "\n") || strings.HasPrefix(v, "$") || strings.HasPrefix(v, "%") || strings.HasPrefix(v, "<") ||
			strings.Contains(v, "${") || strings.Contains(v, "$(") || strings.Contains(v, "{{") || strings.HasPrefix(v, "{") {
			return "", false
		}
		return v, true
	}
	end := strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("\"'`,;&", r) })
	if end >= 0 {
		s = s[:end]
	}
	if strings.ContainsAny(s, "(){}[]<>$|*") || strings.HasPrefix(s, "!") || strings.HasPrefix(s, "=") {
		return "", false
	}
	return strings.TrimRight(s, `.\`), false
}

// nameBefore is the words of the name that ends in the match at from.
func nameBefore(s string, from, to int) []string {
	for from > 0 && to-from < 100 && (s[from-1] == '_' || s[from-1] == '-' || s[from-1] < 0x80 && (unicode.IsLetter(rune(s[from-1])) || unicode.IsDigit(rune(s[from-1])))) {
		from--
	}
	var words []string
	word := ""
	flush := func() {
		if word != "" {
			words = append(words, strings.ToLower(word))
		}
		word = ""
	}
	for i := from; i < to; i++ {
		c := rune(s[i])
		switch {
		case unicode.IsUpper(c) && i > from && unicode.IsLower(rune(s[i-1])):
			flush()
			word = string(c)
		case c < 0x80 && (unicode.IsLetter(c) || unicode.IsDigit(c)):
			word += string(c)
		case c == '_' || c == '-':
			flush()
		default:
			flush()
			return words
		}
	}
	flush()
	return words
}

var joinedPasswordName = regexp.MustCompile("^" + joinedNamePattern + "$")

var passwords = []string{"password", "passwords", "passwd", "passphrase", "passcode", "passwort", "pass", "pwd", "pw", "secret", "secrets"}

// notSecret are the words that make a key or a token an identifier.
var notSecret = []string{"public", "publishable", "primary", "foreign", "partition", "sort", "cache", "storage", "object", "idempotency", "query", "row", "group",
	"dedup", "lookup", "next", "page", "continuation", "pagination", "cursor", "sync", "request", "design", "colour", "color"} //nolint:misspell // CSS spells it so.

func secretValue(name []string, v string, quoted bool) bool {
	if len(name) == 0 || len(name) > 1 && slices.Contains(notSecret, name[len(name)-2]) {
		return false
	}
	last := name[len(name)-1]
	if m := scheme.FindStringSubmatch(v); m != nil {
		v = v[len(m[0]):]
	}
	if login, err := base64.StdEncoding.DecodeString(v); err == nil && last == "authorization" {
		if user, pass, ok := strings.Cut(string(login), ":"); ok && printable(string(login)) {
			return urlPassword(user, pass)
		}
	}
	if strings.HasPrefix(last, "cookie") {
		v, _, _ = strings.Cut(v, ";")
		v = v[strings.IndexByte(v, '=')+1:]
	}
	if strings.ContainsAny(v, " \t") || strings.Contains(v, "://") || strings.HasPrefix(v, "arn:") || strings.HasPrefix(v, "/") || strings.HasPrefix(v, "./") || strings.HasPrefix(v, "~/") {
		return false
	}
	if ordinaryPass(last) {
		return false
	}
	if slices.Contains(passwords, last) || joinedPasswordName.MatchString(last) {
		return secretPassword(v, quoted, last) || secretToken(v)
	}
	if len(name) == 1 && strings.HasPrefix(last, "key") && strings.ContainsAny(v, "/.") {
		return false // the name of an object or a translation
	}
	return secretToken(v)
}

const symbols = "!@#%^&?+="

// secretPassword is a short literal with more to it than a word.
func secretPassword(v string, quoted bool, name string) bool {
	if example(v) || strings.Contains(v, "|") {
		return false
	}
	words := separator.Split(v, -1)
	if atLeast := map[bool]int{true: 2, false: 3}[strings.HasPrefix(name, "secret")]; len(words) >= atLeast && !slices.ContainsFunc(words, func(w string) bool { return w != "" && !wordlike.MatchString(w) }) &&
		!strings.ContainsAny(v, symbols) {
		return false // words joined up, such as db-creds-v2
	}
	rest := separator.ReplaceAllString(filler.ReplaceAllString(plainRuns(v), ""), "")
	need := 8
	if quoted {
		need = 6
	}
	return len(v) >= need && len(rest) >= 5 && strings.ContainsFunc(rest, unicode.IsLetter) && (strings.ContainsFunc(rest, unicode.IsDigit) || quoted && strings.ContainsAny(v, symbols))
}

// secretToken is a long value made of more than words and version numbers.
func secretToken(v string) bool {
	if example(v) {
		return false
	}
	if awsValue.MatchString(v) && strings.ContainsFunc(v, unicode.IsUpper) && strings.ContainsFunc(v, unicode.IsLower) && strings.ContainsFunc(v, unicode.IsDigit) {
		return true
	}
	long := 0
	for _, w := range separator.Split(v, -1) {
		if len(w) >= 16 && scrambled(w) {
			long += len(w)
			continue
		}
		if len(w) < 4 || wordlike.MatchString(w) {
			continue
		}
		if turns := digitTurns(w); hexRun.MatchString(w) || turns >= 3 || len(w) < 13 && turns > 0 {
			long += len(w)
		}
	}
	return long >= 16
}

// scrambled tells random letters from words run together: getUserSession
// changes case about once in three letters, a random string more often than
// every other one.
func scrambled(w string) bool {
	class := func(b byte) int {
		switch {
		case b <= '9':
			return 0
		case b <= 'Z':
			return 1
		}
		return 2
	}
	turns := 0
	for i := 1; i < len(w); i++ {
		if class(w[i]) != class(w[i-1]) {
			turns++
		}
	}
	return turns*20 >= len(w)*9
}

// digitTurns counts the changes between letters and digits. A name such as
// sha256Digest has one or two and a random string many.
func digitTurns(w string) int {
	n := 0
	for i := 1; i < len(w); i++ {
		if (w[i] <= '9') != (w[i-1] <= '9') {
			n++
		}
	}
	return n
}

// urlPassword is looser than an assignment: nothing else goes there. The
// usual stand-ins and a password equal to its user are left alone.
func urlPassword(user, pass string) bool {
	if strings.ContainsAny(pass, "${}()[]%*") || strings.EqualFold(user, pass) || example(pass) {
		return false
	}
	if user == "" {
		return len(pass) >= 4
	}
	rest := separator.ReplaceAllString(filler.ReplaceAllString(plainRuns(pass), ""), "")
	return len(rest) >= 4 && !slices.Contains([]string{"root", "postgres", "mysql", "redis", "guest", "default", "port", "host", "oauth", "xoauthbasic"}, strings.ToLower(rest))
}

// example is a value that says it is one, or that only counts up.
func example(v string) bool {
	return standIn.MatchString(v) || len(separator.ReplaceAllString(plainRuns(v), "")) < min(len(v), 6)
}

// plainRuns takes out runs such as 1234, abcdef, 0000 and a1b2c3.
func plainRuns(v string) string {
	low := strings.ToLower(v)
	var kept strings.Builder
	for i := 0; i < len(low); {
		end := i + 1
		for stride := 1; stride <= 2; stride++ {
			for step := range 2 {
				j := i + stride
				for j < len(low) && int(low[j])-int(low[j-stride]) == step {
					j++
				}
				if j-i >= 4*stride {
					end = max(end, j)
				}
			}
		}
		if end == i+1 {
			kept.WriteByte(v[i])
		}
		i = end
	}
	return kept.String()
}
