package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/prompt"
)

// laptopSkills makes a home with skills: alpha for Claude Code, with a
// script and files that may hold secrets; gamma for Codex, linked into
// Claude Code's folder; a .system folder that is Codex's own.
func laptopSkills(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	write := func(rel, body string, mode os.FileMode) {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(".claude/skills/alpha/SKILL.md", "---\nname: alpha\ndescription: >\n  Reviews a change\n  before it ships.\n---\nBody.\n", 0o644)
	write(".claude/skills/alpha/scripts/run.sh", "#!/bin/sh\necho hi\n", 0o755)
	write(".claude/skills/alpha/.env", "KEY=1\n", 0o600)
	write(".claude/skills/alpha/ref/notes.md", "notes\n", 0o644)
	write(".agents/skills/gamma/SKILL.md", "---\ndescription: Deploys.\n---\n", 0o644)
	write(".codex/skills/.system/thing/SKILL.md", "---\ndescription: x\n---\n", 0o644)
	if err := os.Symlink(filepath.Join(home, ".agents/skills/gamma"), filepath.Join(home, ".claude/skills/gamma")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(home, ".claude/skills/alpha/ref/passwd")); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestLocalSkills(t *testing.T) {
	got := localSkills(laptopSkills(t))
	if len(got) != 2 || got[0].name != "alpha" || got[1].name != "gamma" {
		t.Fatalf("%+v", got)
	}
	a, g := got[0], got[1]
	if a.desc != "Reviews a change before it ships." || !a.scripts || a.tools() != "Claude Code" {
		t.Errorf("alpha: %+v", a)
	}
	if got := fmt.Sprint(a.held[0].name, "; ", a.held[0].why, "; ", a.held[1].name, "; ", a.held[1].why); got != ".env; a credential file by its name; ref/passwd; a link or special file" {
		t.Errorf("alpha left out: %q", got)
	}
	if g.tools() != "Claude Code and Codex" || g.scripts || len(g.roots) != 2 {
		t.Errorf("gamma: %+v", g)
	}
}

// keelbox skills copies the skills named to the agent's home, in the same
// folders, then sees them there; a different copy on the box is kept
// unless --overwrite says to replace it.
func TestSkillsCopiesToTheAgent(t *testing.T) {
	cfg, _ := fakeVendors(t)
	box := os.Getenv("HOME") // the agent's home: this machine is the box
	laptop := laptopSkills(t)
	skillHome = func() (string, error) { return laptop, nil }
	defer func(old func() (string, error)) { skillHome = old }(skillHome)
	noTerm := prompt.New(strings.NewReader(""), nil, false)
	run := func(o options) (int, string) {
		var out bytes.Buffer
		code := cmdSkills(context.Background(), cfg, o, noTerm, &out, &out)
		return code, out.String()
	}

	if code, out := run(options{}); code != 2 || !strings.Contains(out, "keelbox skills lab --skill alpha") {
		t.Errorf("no terminal, nothing named: %d %s", code, out)
	}
	if code, out := run(options{skill: "nope"}); code != 2 || !strings.Contains(out, "keelbox skills lab --list") {
		t.Errorf("unknown skill: %d %s", code, out)
	}
	if code, out := run(options{list: true}); code != 0 || !strings.Contains(out, "alpha") || !strings.Contains(out, "Claude Code and Codex") {
		t.Errorf("list: %d %s", code, out)
	}
	// alpha would arrive without two of its files: not unless told to.
	code, out := run(options{skill: "alpha,gamma"})
	if _, err := os.Lstat(filepath.Join(box, ".agents/skills/gamma")); code != 2 || err == nil || !strings.Contains(out, "keelbox skills lab --skill alpha --partial") {
		t.Fatalf("incomplete without asking: %d %s", code, out)
	}
	code, out = run(options{skill: "alpha,gamma", partial: true})
	if code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	for _, p := range []string{".claude/skills/alpha/SKILL.md", ".claude/skills/alpha/scripts/run.sh", ".claude/skills/alpha/ref/notes.md", ".claude/skills/gamma/SKILL.md", ".agents/skills/gamma/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(box, p)); err != nil {
			t.Errorf("not copied: %s", p)
		}
	}
	for _, p := range []string{".claude/skills/alpha/.env", ".claude/skills/alpha/ref/passwd"} {
		if _, err := os.Lstat(filepath.Join(box, p)); err == nil {
			t.Errorf("copied %s", p)
		}
	}
	if fi, err := os.Stat(filepath.Join(box, ".claude/skills/alpha/scripts/run.sh")); err != nil || fi.Mode()&0o100 == 0 {
		t.Errorf("the script lost its mode: %v", fi)
	}
	if !strings.Contains(out, "copied alpha to lab, in ~/.claude/skills/alpha, without .env and ref/passwd") || strings.Count(out, "copied alpha")+strings.Count(out, "copied gamma") != 3 {
		t.Errorf("output:\n%s", out)
	}
	if _, out := run(options{skill: "alpha", partial: true}); !strings.Contains(out, "alpha is already on lab, in ~/.claude/skills/alpha, without .env and ref/passwd") {
		t.Errorf("second run:\n%s", out)
	}
	if err := os.WriteFile(filepath.Join(box, ".claude/skills/alpha/SKILL.md"), []byte("changed on the box"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, out := run(options{skill: "alpha", partial: true}); !strings.Contains(out, "kept lab's own alpha in ~/.claude/skills/alpha; replace it, without a terminal: keelbox skills lab --skill alpha --partial --overwrite") {
		t.Errorf("different copy:\n%s", out)
	}
	if _, out := run(options{skill: "alpha", partial: true, overwrite: true}); !strings.Contains(out, "copied alpha to lab") {
		t.Errorf("overwrite:\n%s", out)
	}
	if b, _ := os.ReadFile(filepath.Join(box, ".claude/skills/alpha/SKILL.md")); !strings.Contains(string(b), "Reviews a change") {
		t.Errorf("not replaced: %q", b)
	}
	if left, _ := filepath.Glob(filepath.Join(box, ".claude/skills/.keelbox-*")); len(left) != 0 {
		t.Errorf("temporary folders left: %v", left)
	}

	// On a terminal: the warning, then a list with nothing ticked.
	var term bytes.Buffer
	p := prompt.New(strings.NewReader("2\n"), &term, true)
	if code := cmdSkills(context.Background(), cfg, options{}, p, &term, &term); code != 0 {
		t.Fatalf("%d %s", code, term.String())
	}
	flat := strings.Join(strings.Fields(term.String()), " ")
	for _, want := range []string{"can read every file copied", "1) alpha Claude Code; has scripts; asks about 2 of its files. Reviews a change before it ships.", "gamma is already on lab"} {
		if !strings.Contains(flat, want) {
			t.Errorf("terminal lacks %q:\n%s", want, term.String())
		}
	}
}

func TestShorten(t *testing.T) {
	for in, want := range map[string]string{
		"short":                        "short",
		"a description that runs long": "a description…",
	} {
		if got := shorten(in, 16); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// skillsRun is keelbox skills with what is typed; with nothing typed there
// is no terminal.
func skillsRun(t *testing.T, cfg *config.Config, o options, input string, want int) string {
	t.Helper()
	var out bytes.Buffer
	p := prompt.New(strings.NewReader(input), &out, input != "")
	if got := cmdSkills(t.Context(), cfg, o, p, &out, &out); got != want {
		t.Fatalf("exit %d, wanted %d: %s", got, want, out.String())
	}
	return strings.Join(strings.Fields(out.String()), " ")
}

func TestSkillsCompareOwnerExecuteBit(t *testing.T) {
	cfg, _ := fakeVendors(t)
	home, box, _ := settingsHomes(t)
	const root = ".agents/skills/build/"
	const script = root + "scripts/run checks"
	putSetting(t, home, root+"SKILL.md", "Build.\n")
	putSetting(t, home, script, "#!/bin/sh\n")
	o := options{skill: "build", overwrite: true}
	skillsRun(t, cfg, o, "", 0)
	for _, mode := range []os.FileMode{0o700, 0o600} {
		if err := os.Chmod(filepath.Join(home, script), mode); err != nil {
			t.Fatal(err)
		}
		out := skillsRun(t, cfg, o, "", 0)
		info, err := os.Stat(filepath.Join(box, script))
		if err != nil || info.Mode()&0o100 != mode&0o100 || !strings.Contains(out, "copied build") {
			t.Fatalf("owner execute bit after chmod %o: %v, %s", mode, err, out)
		}
		if err := os.Chmod(filepath.Join(box, script), mode|0o011); err != nil {
			t.Fatal(err)
		}
		if out := skillsRun(t, cfg, o, "", 0); !strings.Contains(out, "already on lab") {
			t.Fatal(out)
		}
	}
}

func TestSkillsHoldHardLinks(t *testing.T) {
	cfg, _ := fakeVendors(t)
	home, box, _ := settingsHomes(t)
	const root = ".claude/skills/review/"
	putSetting(t, home, root+"SKILL.md", "Review.\n")
	putSetting(t, home, "private", "Outside the skill.\n")
	if err := os.Link(filepath.Join(home, "private"), filepath.Join(home, root, "notes")); err != nil {
		t.Fatal(err)
	}
	out := skillsRun(t, cfg, options{skill: "review"}, "", 2)
	if !strings.Contains(out, "notes (a link or special file)") || exists(filepath.Join(box, root)) {
		t.Fatal(out)
	}
}

func TestSkillsGitIsNotMissing(t *testing.T) {
	cfg, _ := fakeVendors(t)
	home, box, _ := settingsHomes(t)
	const root = ".claude/skills/review/"
	putSetting(t, home, root+"SKILL.md", "Review.\n")
	putSetting(t, home, root+".git/config", "Local.\n")
	out := skillsRun(t, cfg, options{skill: "review"}, "", 0)
	if !strings.Contains(out, "without .git") || exists(filepath.Join(box, root, ".git")) || !exists(filepath.Join(box, root, "SKILL.md")) {
		t.Fatal(out)
	}
}

// Skills as people publish them arrive whole, with nothing to answer.
func TestSkillsOrdinaryArriveWhole(t *testing.T) {
	cfg, _ := fakeVendors(t)
	h, box, _ := settingsHomes(t)
	root := ".claude/skills/ui/"
	files := map[string]string{
		"SKILL.md":           "---\nname: ui\ndescription: Builds pages.\nlicense: MIT\nmetadata:\n  version: \"1.0\"\nallowed-tools: Bash(npm run *) Read\ncontext: fork\narguments: [page]\n---\nSet OPENAI_API_KEY=<your key> first.\n",
		"scripts/sort.py":    "rows.sort(key=lambda r: r.name)\ntoken = os.environ['GH_TOKEN']\n",
		"scripts/run.sh":     "KEY=\"$1\"\n",
		"assets/List.tsx":    "<li key={p.id}>\n",
		"assets/schema.json": `{"key": "string"}`,
		"assets/logo.bin":    "\x00\x01password = \"hunter2\"",
		"tokens.css":         ":root { --token: 1 }\n",
		"api-keys.md":        "Make a key.\n",
		"env.example":        "OPENAI_API_KEY=\n",
	}
	for f, body := range files {
		putSetting(t, h, root+f, body)
	}
	if out := skillsRun(t, cfg, options{list: true}, "", 0); strings.Contains(out, "keelbox flags") || strings.Contains(out, "ui:") {
		t.Error(out)
	}
	if out := skillsRun(t, cfg, options{}, "\n", 0); !strings.Contains(out, "has scripts; pre-approves tools. Builds pages.") {
		t.Error(out)
	}
	out := skillsRun(t, cfg, options{skill: "ui"}, "", 0)
	if strings.Contains(out, "without") {
		t.Error(out)
	}
	for f, body := range files {
		if settingText(t, box, root+f) != body {
			t.Errorf("%s did not arrive", f)
		}
	}
}

func TestSkillsAskBeforeSendingLess(t *testing.T) {
	cfg, _ := fakeVendors(t)
	h, box, _ := settingsHomes(t)
	root := ".claude/skills/"
	const secret = "Tr0ub4dor&3"
	putSetting(t, h, root+"good/SKILL.md", "Deploys.\n")
	putSetting(t, h, root+"good/conf.txt", "# Database\nDB_PASSWORD="+secret+"\n")
	putSetting(t, h, root+"good/it's here/.envrc", "ordinary")
	putSetting(t, h, root+"good/ghp_"+strings.Repeat("q7Rw2K", 6), "text")
	putSetting(t, h, root+"good/node_modules/x/i.js", "text")
	putSetting(t, h, root+"good/notes.md.keelbox-123.bak", "text")
	putSetting(t, h, root+"live/SKILL.md", "Status: !`git status`\n")
	putSetting(t, h, root+"hook/SKILL.md", "---\nhooks: {}\n---\n")
	putSetting(t, h, root+"leak/SKILL.md", "---\ndescription: PASSWORD="+secret+"\n---\n")
	at := func(f string) bool { _, err := os.Lstat(filepath.Join(box, root, f)); return err == nil }
	var all string
	run := func(o options, input string, want int) string {
		t.Helper()
		out := skillsRun(t, cfg, o, input, want)
		all += out
		return out
	}

	out := run(options{list: true}, "", 0)
	for _, want := range []string{
		"good: conf.txt (line 2 may contain a password or key)", "good: it's here/.envrc (a credential file by its name)", "good: [key-like name withheld] (its name looks like a key, so rename it to send it)",
		"live: SKILL.md (it runs a shell command when the skill starts)", "hook: SKILL.md (its hooks run commands)", "leak: SKILL.md (line 2 may contain a password or key)",
		"keelbox skills lab --skill NAME --include NAME/FILE",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q: %s", want, out)
		}
	}

	// Without a terminal it is refused, with the commands that allow it.
	out = run(options{skill: "good"}, "", 2)
	for _, want := range []string{"keelbox skills lab --skill good --partial", `keelbox skills lab --skill good --include 'good/conf.txt,good/it'\''s here/.envrc' --partial`} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal lacks %q: %s", want, out)
		}
	}
	out = run(options{skill: "live", partial: true}, "", 2)
	if !strings.Contains(out, "keelbox skills lab --skill live --include live/SKILL.md") || strings.Contains(out, "--partial") || at("live") {
		t.Error(out)
	}
	if out = run(options{skill: "good", include: []string{"good/other"}}, "", 2); !strings.Contains(out, "keelbox skills lab --list") {
		t.Error(out)
	}
	if out = run(options{include: []string{"good/conf.txt"}}, "", 2); !strings.Contains(out, "keelbox skills lab --skill good --include good/conf.txt") {
		t.Error(out)
	}
	if at("good") {
		t.Fatal("copied after a refusal")
	}

	out = run(options{skill: "good", include: []string{"good/conf.txt"}}, "", 2)
	if !strings.Contains(out, "without them: keelbox skills lab --skill good --include good/conf.txt --partial;") {
		t.Error(out)
	}

	// An incomplete skill does not take a complete one's place unasked.
	putSetting(t, box, root+"good/SKILL.md", "Complete.\n")
	out = run(options{skill: "good", overwrite: true}, "n\nn\nn\n", 0)
	if settingText(t, box, root+"good/SKILL.md") != "Complete.\n" || !strings.Contains(out, "good/conf.txt is held back: line 2 may contain a password or key. Send it to lab as well?") || !strings.Contains(out, "Copy good without") {
		t.Fatal(out)
	}
	out = run(options{skill: "good", overwrite: true}, "n\nn\ny\nn\n", 0)
	if settingText(t, box, root+"good/SKILL.md") != "Complete.\n" || !strings.Contains(out, "keelbox cannot recognise every secret. Read what you send. lab has a different good in ~/.claude/skills/good. Replace it with this computer's, without") {
		t.Fatal(out)
	}
	out = run(options{skill: "good"}, "y\nn\ny\ny\n", 0)
	if !at("good/conf.txt") || at("good/it's here/.envrc") || !strings.Contains(out, "keelbox cannot recognise every secret. Read what you send. good/conf.txt is held back") ||
		!strings.Contains(out, "copied good to lab, in ~/.claude/skills/good, without [key-like name withheld], it's here/.envrc and node_modules") {
		t.Fatal(out)
	}

	// Named files go, and only those.
	out = run(options{skill: "good", include: []string{"good/it's here/.envrc"}, partial: true, overwrite: true}, "", 0)
	if at("good/conf.txt") || !at("good/it's here/.envrc") || !strings.Contains(out, "without conf.txt, [key-like name withheld] and node_modules") {
		t.Fatal(out)
	}
	run(options{skill: "live,hook,leak", include: []string{"live/SKILL.md,hook/SKILL.md,leak/SKILL.md"}}, "", 0)
	if !at("live/SKILL.md") || !at("hook/SKILL.md") || !at("leak/SKILL.md") {
		t.Fatal("not sent after an explicit choice")
	}
	run(options{}, "4\nn\n", 0) // the list, then no to live's SKILL.md
	if strings.Contains(all, secret) || strings.Contains(all, "q7Rw") || strings.Contains(all, ".bak") {
		t.Fatal("printed a value")
	}
}

func TestSkillReplacement(t *testing.T) {
	for _, fault := range []string{"move", "rollback", "HUP", "TERM", "KILL", "read-only"} {
		t.Run(fault, func(t *testing.T) {
			cfg, _ := fakeVendors(t)
			here, box, bin := settingsHomes(t)
			const root = ".claude/skills/review/"
			putSetting(t, here, root+"SKILL.md", "new")
			putSetting(t, box, root+"SKILL.md", "old")
			putSetting(t, box, root+"ref/notes", "local edits")
			if fault == "read-only" {
				if err := os.Chmod(filepath.Join(box, root, "ref"), 0500); err != nil {
					t.Fatal(err)
				}
				skillsRun(t, cfg, options{skill: "review", overwrite: true}, "", 0)
				if settingText(t, box, root+"SKILL.md") != "new" {
					t.Error("replacement failed")
				}
				if left, _ := filepath.Glob(box + "/.claude/skills/.keelbox-*"); len(left) != 0 {
					t.Error("abandoned folders", left)
				}
				return
			}
			// Interrupt the move into place. Only KILL bypasses shell traps.
			t.Setenv("KB_FAULT", fault)
			putSetting(t, bin, "mv", `#!/bin/sh
case "$*" in
  *"/.keelbox-"*"/review "*"/skills/review")
    case "$KB_FAULT" in
      HUP|TERM|KILL) kill -"$KB_FAULT" "$PPID" ;;
    esac
    exit 1 ;;
  *"/.old "*"/skills/review") [ "$KB_FAULT" != rollback ] || exit 1 ;;
esac
exec /bin/mv "$@"
`)
			if err := os.Chmod(bin+"/mv", 0700); err != nil {
				t.Fatal(err)
			}
			skillsRun(t, cfg, options{skill: "review", overwrite: true}, "", 1)
			os.Remove(bin + "/mv")
			kept := root
			if fault == "KILL" || fault == "rollback" {
				kept = ".claude/skills/.keelbox-review/.old/"
				out := skillsRun(t, cfg, options{skill: "review"}, "", 1)
				if !strings.Contains(out, strings.TrimSuffix(kept, "/")) || exists(filepath.Join(box, root)) {
					t.Errorf("retry did not name the retained copy: %s", out)
				}
			}
			if settingText(t, box, kept+"SKILL.md") != "old" || settingText(t, box, kept+"ref/notes") != "local edits" {
				t.Error("lost the original skill")
			}
		})
	}
}
