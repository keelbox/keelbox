package agentcli

import (
	"slices"
	"testing"
)

func TestAgentTable(t *testing.T) {
	if !slices.Equal(Defaults(), []string{ClaudeCode, Codex}) {
		t.Fatalf("unexpected defaults: %v", Defaults())
	}
	for _, a := range All {
		if a.ID == "" || a.Bin == "" || a.Title == "" || a.Update == "" || a.Login == "" || a.Purpose == "" {
			t.Errorf("incomplete entry for %q", a.ID)
		}
		for _, name := range []string{a.ID, a.Bin} {
			if got, ok := Lookup(name); !ok || got.ID != a.ID || got.Bin != a.Bin {
				t.Errorf("%q does not resolve to %s (%s)", name, a.ID, a.Bin)
			}
		}
		if (a.Status == "") != (a.ID == OpenCode) {
			t.Errorf("unexpected sign-in check for %s", a.ID)
		}
	}
}
