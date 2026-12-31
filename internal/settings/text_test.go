package settings

import (
	"strings"
	"testing"
)

func TestCredentialBlocksAndTables(t *testing.T) {
	const login = "{\n  \"user\": \"bob\",\n  \"login\": \"Hunter2024x\"\n}"
	const array = "[\n  \"Hunter2024x\"\n]"
	for _, tc := range []struct {
		text string
		flag bool
	}{
		{"Password:\nHunter2024x", true},
		{"Password:\n\nHunter2024x", true},
		{"Password:\n```\nHunter2024x\n```", true},
		{"Password:\n~~~\nHunter2024x\n~~~", true},
		{"Password:\n```sh\n# staging login\nHunter2024x\n```", true},
		{"Password:\n~~~\n// staging login\nHunter2024x\n~~~", true},
		{"Password:\n- Hunter2024x", true},
		{"Password:\n1. Hunter2024x", true},
		{"Password:\n> Hunter2024x", true},
		{"Password:\n**Hunter2024x**", true},
		{"Password:\nhunter2 # staging", true},
		{"Password:\nhunter2 (staging)", true},
		{"Password:\nHunter2024x.", true},
		{"Password:\nHUNTER2024X", true},
		{"Password:\n> - **planted**", true},
		{"Staging credentials:\n" + login, true},
		{"Staging credentials:\n```json\n" + login + "\n```", true},
		{"Staging credentials:\n" + array, true},
		{"Staging credentials:\n~~~json\n" + array + "\n~~~", true},
		{"Required secrets:\n- GITHUB_TOKEN\n- Hunter2024x", true},
		{"Required secrets:\n- GITHUB_TOKEN\n- `STRIPE_KEY`", false},
		{"## Auth:\nUse the account on the box.", false},
		{"**Tokens:**\nThese control the colour.", false},
		{"## Auth:\nUse Node 22 and OAuth2 for sign-in.", false},
		{"**Tokens:**\nUse Node 22 and OAuth2 for sign-in.", false},
		{"Press a Key:", false},
		{"Password:", false},

		{"| Password | Hunter2024x |", true},
		{"| Password | Hunter2024x |\n|---|---|", true},
		{"| User | Password |\n|---|---|\n| admin | Hunter2024x |", true},
		{"| Token | Description | Hunter2024x |\n|---|---|---|", true},
		{"| Token | Description |\n|---|---|\n| Colour | Toolbar |", false},
		{"| API key | Owner |\n|---|---|\n| Primary | Admin |", false},
		{"| Secret | Where |\n|---|---|\n| R2_SECRET_KEY | Vercel |\n| AWS_S3_KEY | CI |", false},
		{"| Token | Value |\n|---|---|\n| space-4 | 16px |", false},
		{"| Token | Use |\n|---|---|\n| `--color-blue-500` | links |", false},

		{"Password:\n- GITHUB_TOKEN\n- planted", true},
		{"Password:\n\"correct horse\"", true},
		{"Password:\n~~~\n# staging login\nplanted\n~~~", true},
		{"Password:\n- `--use-v2`", false},
		{"Password:\nUse the login below.\nplanted", false},
		{"Password:\nUse the login below.\n\nHunter2024x", false},
		{"Password:\n```\nUse the login below.\n\nHunter2024x\n```", true},
		{"Password:\n~~~\nUse the login below.\n~~~\nHunter2024x", false},
		{"Password:\n" + strings.Repeat("GITHUB_TOKEN\n", 19) + "Hunter2024x", true},
		{"Password:\n" + strings.Repeat("GITHUB_TOKEN\n", 20) + "Hunter2024x", false},
		{"Password:\n```\n" + strings.Repeat("GITHUB_TOKEN\n", 20) + "Hunter2024x\n```", false},
		{"Staging credentials:\n{\n  \"user\": \"bob\"\n}", false},
		{"| API_KEY | Owner |\n|---|---|\n| Hunter2024x | admin |", true},
		{"| Token | Use |\n|---|---|\n| Use Node 22 and OAuth2 | login |", false},
		{"| Token | Use |\n|---|---|\n| login: \"Hunter2024x\" | staging |", true},
		{"| Token | Use |\n|---|---|\n| > - **Hunter2024x** | staging |", true},
		{"| Token | Use |\n|---|---|\n| `--use-v2` | links |", false},
	} {
		want := ""
		if tc.flag {
			want = "line 1 may contain a credential assignment"
		}
		if got := TextProblem(tc.text); got != want {
			t.Errorf("TextProblem(%q) = %q, want %q", tc.text, got, want)
		}
	}
}
