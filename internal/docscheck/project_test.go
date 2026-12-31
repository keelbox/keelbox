package docscheck

import (
	"strings"
	"testing"
)

// The Git round trips live in internal/bring. Both sets of instructions
// should lead the reader through the same review before any transfer.
func TestBringYourProject(t *testing.T) {
	for _, file := range []string{docsDir + "/guides/bring-your-project.md", "../cli/agentskill.md"} {
		doc := read(t, file)
		for _, term := range []string{"keelbox bring", "--dry-run", "--name", "--branch", "--include", "git fetch --unshallow", "submodule", "Git LFS", "databases"} {
			if !strings.Contains(doc, term) {
				t.Errorf("%s omits %q", file, term)
			}
		}
		if strings.Contains(doc, "git bundle create") || strings.Contains(doc, "git apply") {
			t.Errorf("%s still teaches the old transfer", file)
		}
	}
}
