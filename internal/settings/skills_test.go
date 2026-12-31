package settings

import (
	"bytes"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// made is n characters no pattern can call a word or a placeholder. Keys
// are put together at run time so that no scanner takes this file for one.
func made(n int) string {
	return strings.Repeat("q7Rw2Kz9Xb4Tn6Vj8Lm3Hd5Pf", n/25+1)[:n]
}

func TestSkillFilesOrdinaryText(t *testing.T) {
	for _, s := range []string{
		"rows.sort(key=lambda r: r.name)",
		"token = os.environ['GH_TOKEN']",
		`token = os.environ.get("GH_TOKEN", "")`,
		`KEY="$1"`,
		`PASSWORD="${2:-}"`,
		"PASSWORD=$(op read op://vault/item/password)",
		"<li key={p.id}>",
		"<Row key={`${p.id}-2`} token={token2} />",
		`{"key": "string"}`,
		`{"type": "object", "properties": {"token": {"type": "string"}, "password": {"type": "string"}}}`,
		"OPENAI_API_KEY=<your key>",
		"OPENAI_API_KEY=your-key-here",
		"OPENAI_API_KEY=sk-...",
		"API_KEY_PROD=$API_KEY",
		"DB_PASSWORD_PROD=os.environ['DB_PASSWORD']",
		"SECRET_KEY_BASE=your-key-here",
		"AccountKey=<your key>",
		"redis://:$REDIS_PASSWORD@host",
		`cache_key_prod = "` + made(32) + `"`,
		"export ANTHROPIC_API_KEY=sk-ant-api03-xxxxxxxxxxxxxxxxxxxxxxxx",
		"GITHUB_TOKEN=ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
		"GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}",
		"aws_access_key_id = AKIA" + "IOSFODNN7EXAMPLE",
		"aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"const token = await getToken2(request, 'v2')",
		`token: "getUserSessionTokenFromRequestCookieV2"`,
		"const apiKey = process.env.API_KEY_V2",
		"api_key: str = Field(default=None)",
		`password = getpass.getpass("Password 2: ")`,
		"password: z.string().min(8)",
		"--color-token: #1a2b3c;",
		"const run = { pass: !fails.length, key: r.id2 }",
		"arn:aws:secretsmanager:eu-west-1:111122223333:secret:bedrock-agentcore-identity*",
		`{"password": "SuperSecret123!"} or password: 'newSecurePassword123'`,
		"?token=abc&page=2",
		"key: value\ntoken: tiny\nsecret: true\npassword: password123",
		`"primary_key": "customer_id_2024"`,
		`"nextToken": "` + made(40) + `"`,
		`cache_key = "user-profile-cache-v2-eu-west-1"`,
		`key: "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab"`,
		`Key: "uploads/` + made(24) + `.png"`,
		`if token == "" { return errors.New("no token") }`,
		"The staging password is hunter2 in this story. Never commit a secret.",
		"postgres://user:password@localhost:5432/app",
		"postgresql://postgres:postgres@db/app and redis://default:<password>@host",
		"mongodb+srv://${USER}:${PASS}@cluster.example.net",
		"https://user@github.com/a/b and git@github.com:a/b.git and ssh://git@github.com/a/b",
		"if '-----BEGIN PRIVATE KEY-----' in text: refuse()",
		"-----BEGIN PRIVATE KEY-----\n...\n-----END PRIVATE KEY-----",
		"-----BEGIN CERTIFICATE-----\n" + made(64) + "\n-----END CERTIFICATE-----",
		"-----BEGIN PUBLIC KEY-----\n" + made(64) + "\n-----END PUBLIC KEY-----",
		"actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683",
		`integrity="sha384-` + made(64) + `"`,
		"/Users/al/Documents/Projects/Foo1/src/bar",
		"sk-loading-spinner-inline and task-ant-something-long-here",
	} {
		if why := SkillProblem([]byte(s)); why != "" {
			t.Errorf("%q: %s", s, why)
		}
	}
}

func TestSettingsAndSkillSecrets(t *testing.T) {
	secrets := []string{
		"ghp_" + made(36), "github_pat_" + made(40), "sk-ant-api03-" + made(40), "sk-proj-" + made(40), "sk-" + made(40),
		"xoxb-" + made(30), "sk_live_" + made(24), "rk_live_" + made(24), "whsec_" + made(32), "glpat-" + made(20), "npm_" + made(36),
		"hf_" + made(34), "AIza" + made(35), "AKIA" + "Q7RW2KZ9XB4TN6VJ", "abc8Q~" + made(34),
		"AGE-SECRET-KEY-1" + strings.ToUpper(made(58)),
		"xoxc-" + made(32), "xoxd-" + made(32), "xoxe-1-" + made(32),
		"ATATT3x" + made(48), "glrt-" + made(20), "doo_v1_" + made(64),
		"sbp_" + made(40), "PMAK-" + made(24) + "-" + made(34),
		"DefaultEndpointsProtocol=https;AccountName=store;AccountKey=" + made(86) + "==;EndpointSuffix=core.windows.net",
		"SECRET_KEY_BASE=" + made(64), "export API_KEY_PROD=" + made(32),
		"DB_PASSWORD_PROD=Tr0ub4dor", `{"db_pass\u0077ord_eu_west":"hunter2"}`,
		"redis://:PASSWORD@host", "rediss://:PASSWORD@host", "redis://:swordfish@localhost:6379/0",
		"eyJ" + made(20) + ".eyJ" + made(30) + "." + made(40),
		"https://hooks.slack.com/services/T0Q7RW2KZ/B0XB4TN6V/" + made(24),
		"-----BEGIN PRIVATE KEY-----\n" + made(64) + "\n-----END PRIVATE KEY-----",
		`"key": "-----BEGIN RSA PRIVATE KEY-----\n` + made(64) + `\n"`,
		"-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0011\n\n" + made(64),
		"postgres://admin:sw0rdfish@db.internal/app", "postgres://admin:swordfish@db.internal/app", "https://" + made(30) + "@git.internal/a",
		`password = "hunter2"`, "DB_PASSWORD=Tr0ub4dor&3", "password: 'c0rrect!horse'", `const dbPassword = "tr0ub4dor9";`,
		`API_KEY = "` + made(32) + `"`, "export SERVICE_TOKEN=" + made(32), "x-api-key: " + made(32),
		`curl -H "Authorization: Bearer ` + made(32) + `"`, `headers = {"Authorization": "Bearer ` + made(32) + `"}`,
		`os.environ["API_KEY"] = "` + made(32) + `"`, `api_key: str = "` + made(32) + `"`, `tokens = ["` + made(32) + `"]`,
		"token: qRwKzXbTnVjLmHdPfQrWk",
		"aws_secret_access_key = " + made(20) + "/" + made(19),
		"client_secret: 3f2b8c1a-9d4e-4f6a-8b7c-1e2d3c4b5a69",
		"{\n  \"api_key\":\n    \"" + made(32) + "\"\n}",
		`{"\u0074oken": "` + made(32) + `"}`, `{"tokens": ["` + made(32) + `"]}`, `{"text": "gh\u0070_` + made(36) + `"}`,
		`{"gh\u0070_` + made(36) + `": "notes"}`,
	}
	for filter, check := range map[string]func(string) string{
		"settings": TextProblem,
		"skills":   func(s string) string { return SkillProblem([]byte(s)) },
	} {
		for n, s := range secrets {
			if !strings.HasPrefix(s, "{") {
				s = "First\n" + s + "\n"
			}
			if why := check(s); !strings.HasPrefix(why, "line ") || strings.Contains(why, "q7Rw") {
				t.Errorf("%s case %d: %q", filter, n, why)
			}
		}
		for _, s := range []string{
			"sk-your-key-here", "glrt-xxxxxxxxxxxxxxxxxxxx", "ATATT3x...", "Use SECRET_KEY_BASE and API_KEY_PROD.",
			"API_KEY_PROD=sk-your-key-here", "DB_PASSWORD_PROD=$DB_PASSWORD", "redis://:$REDIS_PASSWORD@host", "key_name=profile",
		} {
			if why := check(s); why != "" {
				t.Errorf("%s flagged %q: %s", filter, s, why)
			}
		}
	}
	if why := SkillProblem([]byte("a\nb\nDB_PASSWORD=Tr0ub4dor&3\n")); !strings.HasPrefix(why, "line 3 ") {
		t.Error(why)
	}
}

func TestSettingsAndSkillKeyNames(t *testing.T) {
	key := "glrt-" + made(20)
	if !KeyName(key) || name(key) {
		t.Fatal("accepted a key as a skill or server name")
	}
}

func TestSkillKeyInNonTextFile(t *testing.T) {
	for _, start := range []string{"\x01log\n", "\x89PNG\r\n\x1a\n\x00", "%PDF-1.7\n", "\xff\xfeA\x00"} {
		if why := SkillProblem([]byte(start + "ghp_" + made(36))); !strings.HasSuffix(why, "may contain a key") {
			t.Errorf("missed a key after %q: %s", start, why)
		}
	}
}

func TestSkillUTF16(t *testing.T) {
	data := []byte{0xff, 0xfe}
	for _, b := range []byte("Header\nDB_PASSWORD=Tr0ub4dor\n") {
		data = append(data, b, 0)
	}
	if why := SkillProblem(data); !strings.HasPrefix(why, "line 2 ") {
		t.Errorf("UTF-16 password: %q", why)
	}
}

// Data is not text: no file of random bytes, picture or archive is flagged.
func TestSkillFilesBinary(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: test data.
	for n := range 300 {
		data := make([]byte, 1+r.IntN(200_000))
		for i := range data {
			data[i] = byte(r.Uint32())
		}
		if n%3 == 1 {
			data = append([]byte("%PDF-1.7\n"), data...)
		}
		if why := SkillProblem(data); why != "" {
			t.Fatalf("file %d: %s", n, why)
		}
	}
	if SkillProblem(append([]byte("\x89PNG\r\n\x1a\n\x00\x00"), "password = \"hunter2\""...)) != "" {
		t.Error("read a picture as text")
	}
	if SkillProblem(bytes.Join([][]byte{[]byte("caf\xe9"), []byte("DB_PASSWORD=Tr0ub4dor&3")}, []byte("\n"))) == "" {
		t.Error("Latin-1 text was not read")
	}
}

func TestSkillCredentialNames(t *testing.T) {
	for _, name := range []string{"auth.json", "Credentials.JSON"} {
		if !PrivateFile(name) || !CredentialFile(name, []byte("{}")) {
			t.Errorf("missed %s", name)
		}
	}
	var got []string
	names := []string{
		".env", ".ENV", ".env.local", ".env.production", "prod.env", ".envrc", ".git-credentials", ".pgpass", ".netrc", "_netrc",
		"kubeconfig", "kubeconfig.yaml", "prod.kubeconfig", "id_rsa", "id_ed25519", "deploy.ppk", "cert.p12", "cert.pfx", "AuthKey.p8", "server.key",
		".env.example", ".env.sample", ".env.template", "env.example", "example.env", "sample.env", "environment.md", "env.md",
		"tokens.css", "design-tokens.json", "api-keys.md", "auth.py", "secrets.md", "password-reset.tsx", "key.go", "keys.ts",
		"cookies.md", "id_rsa.pub", "ca.pem", "service-account.md", "credentials.md", "session.go",
	}
	for _, n := range names {
		if CredentialFile(n, nil) {
			got = append(got, n)
		}
	}
	if !slices.Equal(got, names[:20]) {
		t.Errorf("credential files: %q", got)
	}
	if CredentialFile("talk.key", []byte("PK\x03\x04rest")) {
		t.Error("a Keynote file is not a key")
	}
}

func TestSkillInstructions(t *testing.T) {
	for _, field := range []string{
		"license: MIT", "metadata:\n  author: me\n  version: \"1.0\"", "allowed-tools: Bash(git add *) Read", "allowed-tools: [Read, Grep]",
		"disallowed-tools: Write", "context: fork", "agent: Explore", "background: false", "arguments: [issue, branch]", "argument-hint: \"[issue]\"",
		"compatibility: Requires git", "paths: \"**/*.ts\"", "shell: bash", "model: inherit", "effort: high", "when_to_use: Often",
		"user-invocable: false", "something-new: 1", "description: Use when: a colon breaks YAML", "description: Use for hooks: yes",
	} {
		if why := SkillInstructions("---\nname: a\n" + field + "\n---\nUse `!` to negate. Run!\n"); why != "" {
			t.Errorf("%s: %s", field, why)
		}
	}
	for text, want := range map[string]string{
		"---\nhooks:\n  Stop: []\n---\n":                            "hooks",
		"---\n\"hooks\": {}\n---\n":                                 "hooks",
		"---\ndescription: Use when: broken\nhooks:\n  a: b\n---\n": "hooks",
		"---\nname: a\n---\nChanges: !`git diff`\n":                 "shell command",
		"Text\n```!\nid\n```\n":                                     "shell command",
	} {
		if why := SkillInstructions(text); !strings.Contains(why, want) {
			t.Errorf("%q: %q", text, why)
		}
	}
}

func TestSettingsPasswordProse(t *testing.T) {
	for _, s := range []string{
		"The staging password is hunter2", "The password is `hunter2`.", "The admin password is **hunter2**, for now", "Password was tr0ub4dor.",
		"The password `swordfish` opens it", "Use password `correct horse`", "passphrase `abc`", "The PIN password is 90210.",
		"The secret is abc8Q~" + made(34), "abc8Q~" + made(12),
	} {
		if TextProblem(s) == "" {
			t.Errorf("passed: %q", s)
		}
	}
	for _, s := range []string{
		"The password is 12 characters long", "The password is stored elsewhere", "The password is base64 encoded", "The password is sha256-hashed",
		"The password is 8-character text", "The password field `name` is required", "Read the password from `pass show db`",
		"Set the password `DB_PASSWORD` in the shell", "The password `$DB_PASS` comes from the vault", "Pass --password `<value>`",
	} {
		if why := TextProblem(s); why != "" {
			t.Errorf("%q: %s", s, why)
		}
	}
}

func TestSettingsImportsOnlyPaths(t *testing.T) {
	h := t.TempDir()
	put(t, h, instructions, "Use @types/node, @jane, @acme/ui and @vitejs/plugin-react. Aliases such as @/components/Button too.\n"+
		"See @lib/rules.md, @./here, @../up/there, @~/notes, @/opt/shared/rules.md and @/home/jane/x.\nMail jane@example.org/a.md about @team.\n")
	want := "@lib/rules.md @./here @../up/there @~/notes @/opt/shared/rules.md @/home/jane/x"
	if got := strings.Join(Read(h, h, false).Items["claude:instructions"].Paths, " "); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestJoinedPasswordNames(t *testing.T) {
	for _, name := range []string{"PGPASSWORD", "SSHPASS", "DBPASSWORD", "dbpasswd", "keyPassphrase", "GPGPASSPHRASE"} {
		if TextProblem("export "+name+"=short") == "" {
			t.Errorf("settings missed %s", name)
		}
		if SkillProblem([]byte(name+"=Tr0ub4dor")) == "" {
			t.Errorf("skill missed %s", name)
		}
	}
	for _, name := range []string{"BYPASS", "COMPASS", "proxy_bypass", "overpass"} {
		s := name + "=Tr0ub4dor"
		if TextProblem(s) != "" || SkillProblem([]byte(s)) != "" {
			t.Errorf("flagged %s", name)
		}
	}
	if TextProblem("BYPASS=yes PGPASSWORD=short") == "" || SkillProblem([]byte("SSHPASS=$value")) != "" {
		t.Error("missed the second assignment or flagged a variable")
	}
}
