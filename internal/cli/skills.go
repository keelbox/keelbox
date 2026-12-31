package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/settings"
)

// skillRoot is a folder the agent CLIs read a user's skills from, relative
// to the home folder. A skill is a folder in one with a SKILL.md.
type skillRoot struct{ rel, tool string }

var skillRoots = []skillRoot{
	{".claude/skills", "Claude Code"},
	{".agents/skills", "Codex"},
	{".codex/skills", "Codex"},
}

// skillHome is the home folder skills are read from; tests replace it.
var skillHome = os.UserHomeDir

// maxSkillBytes bounds one skill's files: a skill is instructions and a few
// scripts, and a folder larger than this is more likely something else.
const maxSkillBytes = 20 << 20

// skillName is the shape of a skill folder keelbox copies: it goes into a
// remote shell command and a path, so it is held to plain characters.
var skillName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// localSkill is one skill on this computer, in each root it is in with the
// same files.
type localSkill struct {
	name, desc string
	roots      []string // skillRoot.rel
	files      []skillFile
	held       []heldFile // not sent, or not unless chosen
	sent       []string   // held files chosen after all, as NAME/FILE
	noStart    string     // why SKILL.md cannot be sent at all
	scripts    bool       // has files the agent might run
	grants     bool       // its allowed-tools run without a question
	sum        string     // what the box's copy is compared with (skillSum)
}

// heldFile is a file or folder that stays here. With a file, it can be
// sent by an explicit choice.
type heldFile struct {
	name, why string // name is what to print
	file      *skillFile
	extra     bool // not part of the skill, which is whole without it
}

type skillFile struct {
	rel  string // slash-separated, under the skill's folder
	mode fs.FileMode
	data []byte
}

// tools names the CLIs that read the skill.
func (s localSkill) tools() string {
	var out []string
	for _, r := range skillRoots {
		for _, have := range s.roots {
			if have == r.rel && !contains(out, r.tool) {
				out = append(out, r.tool)
			}
		}
	}
	return strings.Join(out, " and ")
}

// localSkills reads the skills under home. A skill in two roots with the
// same files (one often links to the other) is one skill.
func localSkills(home string) []localSkill { return scanSkills(home, io.Discard) }

func scanSkills(home string, report io.Writer) []localSkill {
	var out []localSkill
	for _, r := range skillRoots {
		entries, err := os.ReadDir(filepath.Join(home, r.rel))
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !skillName.MatchString(name) {
				continue // .system and the like: the CLI's own
			}
			if settings.KeyName(name) {
				fmt.Fprintf(report, "Left out a skill in ~/%s because its name looks like a key. Rename its folder to copy it.\n", r.rel)
				continue
			}
			s, ok := readSkill(filepath.Join(home, r.rel, name))
			if !ok {
				continue
			}
			if s.noStart != "" {
				fmt.Fprintf(report, "Left out ~/%s/%s (%s).\n", r.rel, name, s.noStart)
				continue
			}
			s.roots = []string{r.rel}
			merged := false
			for i := range out {
				if out[i].name == name && out[i].sum == s.sum {
					out[i].roots = append(out[i].roots, r.rel)
					merged = true
				}
			}
			if !merged {
				out = append(out, s)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// readSkill reads a skill's folder: files only, no links inside it (one
// could point anywhere on this computer). Files that seem to hold a secret
// are held for the user to choose. It is false for a folder with no
// SKILL.md.
func readSkill(dir string) (localSkill, bool) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return localSkill{}, false
	}
	start, err := os.Lstat(filepath.Join(real, "SKILL.md"))
	if errors.Is(err, fs.ErrNotExist) {
		return localSkill{}, false
	}
	s := localSkill{name: filepath.Base(dir)}
	if err != nil || !ownFile(start) {
		s.noStart = "its SKILL.md is a link or special file, so put a copy of the file in its place"
		return s, true
	}
	// Files are read through the folder itself, so a link put in place
	// during the walk cannot lead outside it.
	root, err := os.OpenRoot(real)
	if err != nil {
		s.noStart = "its folder cannot be opened, so check its permissions"
		return s, true
	}
	defer func() { _ = root.Close() }()
	total := 0
	err = filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(real, p)
		rel = filepath.ToSlash(rel)
		if rel == "." || settings.BackupName(d.Name()) {
			return nil
		}
		h := heldFile{name: plain.Line(rel)}
		switch {
		case settings.KeyName(d.Name()):
			h.name, h.why = "[key-like name withheld]", "its name looks like a key, so rename it to send it"
		case d.IsDir() && notSkill[strings.ToLower(d.Name())]:
			h.why, h.extra = "not part of the skill", true
		case strings.ContainsAny(rel, "\n\r\\"):
			h.why = "a line break or backslash in its name"
		}
		if h.why != "" {
			s.held = append(s.held, h)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !ownFile(info) {
			h.why = "a link or special file"
			s.held = append(s.held, h)
			return nil
		}
		total += int(info.Size())
		if total > maxSkillBytes {
			return errTooBig
		}
		data, err := root.ReadFile(rel)
		if err != nil {
			return err
		}
		f := skillFile{rel: rel, mode: info.Mode().Perm() & 0o755, data: data}
		h.why = settings.SkillProblem(data)
		if rel == "SKILL.md" && h.why == "" {
			s.desc, s.grants = skillFront(data)
			h.why = settings.SkillInstructions(string(data))
		}
		if settings.CredentialFile(d.Name(), data) {
			h.why = "a credential file by its name"
		}
		if h.why != "" {
			h.file = &f
			s.held = append(s.held, h)
			return nil
		}
		s.add(f)
		return nil
	})
	if err != nil {
		s.noStart = "one of its files cannot be read, so check their permissions"
		if errors.Is(err, errTooBig) {
			s.noStart = "its folder exceeds 20 MiB, so move large files out of it"
		}
		return s, true
	}
	// Two copies are one skill only if what is held is the same too.
	all := slices.Clone(s.files)
	for _, h := range s.held {
		f := skillFile{rel: h.name, data: []byte(h.why)}
		if h.file != nil {
			f = *h.file
		}
		all = append(all, f)
	}
	s.sum = skillSum(all)
	return s, true
}

// ownFile is a regular file with no other name.
func ownFile(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && info.Sys().(*syscall.Stat_t).Nlink == 1
}

func (s *localSkill) add(f skillFile) {
	s.files = append(s.files, f)
	s.scripts = s.scripts || f.mode&0o111 != 0 || isScript(f.rel)
}

// missing is what the agent would lack: held files, not the folders that
// are no part of the skill.
func (s localSkill) missing() []heldFile {
	return slices.DeleteFunc(slices.Clone(s.held), func(h heldFile) bool { return h.extra })
}

// without names what stays here, for a result line.
func (s localSkill) without() string {
	if len(s.held) == 0 {
		return ""
	}
	return ", without " + heldNames(s.held)
}

func heldNames(held []heldFile) string {
	names := make([]string, len(held))
	for i, h := range held {
		names[i] = h.name
	}
	if last := len(names) - 1; last > 0 {
		return strings.Join(names[:last], ", ") + " and " + names[last]
	}
	return names[0]
}

var errTooBig = errors.New("larger than a skill")

// notSkill are folders a tool made, by lower-case name.
var notSkill = map[string]bool{".claude-plugin": true, ".git": true, "node_modules": true, "__pycache__": true, ".venv": true}

func isScript(rel string) bool {
	if strings.HasPrefix(rel, "scripts/") {
		return true
	}
	switch path.Ext(rel) {
	case ".sh", ".bash", ".py", ".js", ".mjs", ".cjs", ".ts", ".rb", ".pl", ".ps1":
		return true
	}
	return false
}

// skillFront is the description in SKILL.md's front matter, on one line,
// and whether it approves tools in advance.
func skillFront(md []byte) (string, bool) {
	text := strings.ReplaceAll(string(md), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return "", false
	}
	front, _, ok := strings.Cut(text[4:], "\n---")
	if !ok {
		return "", false
	}
	var m struct {
		Description string `yaml:"description"`
		Allowed     any    `yaml:"allowed-tools"`
	}
	if yaml.Unmarshal([]byte(front), &m) != nil {
		return "", false
	}
	return plain.Line(m.Description), m.Allowed != nil
}

// skillSum matches skillState. Sort a sha256sum line for every file and
// an extra path line for each file the owner can execute.
func skillSum(files []skillFile) string {
	lines := make([]string, 0, len(files))
	for _, f := range files {
		h := sha256.Sum256(f.data)
		lines = append(lines, hex.EncodeToString(h[:])+"  ./"+f.rel)
		if f.mode&0o100 != 0 {
			lines = append(lines, "./"+f.rel)
		}
	}
	sort.Strings(lines)
	h := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n"))
	return hex.EncodeToString(h[:])
}

// skillState is the box's copy of a skill, by exit code only: 0 the same
// files, 3 none, 4 different, 5 another or interrupted copy.
func skillState(root, name, sum string) string {
	return fmt.Sprintf(`d="$HOME/%s"; t="$d/.keelbox-%s"; if [ -e "$t" ] || [ -L "$t" ]; then exit 5; fi; `+
		`cd "$d/%s" 2>/dev/null || exit 3; `+
		`h=$(find . -type f -exec sha256sum {} + -perm -0100 -print | LC_ALL=C.UTF-8 LANGUAGE='' sort | sha256sum); [ "${h%%%% *}" = %s ] || exit 4`, root, name, name, sum)
}

// skillCopy reads a skill's tar from its input into root, as the account
// that runs it, replacing what was there only once the new copy is whole.
func skillCopy(root, name string) string {
	// An exclusive directory gives a retry a known place to look even
	// after SIGKILL. Never remove it if restoring the old skill fails.
	return fmt.Sprintf(`set -e
d="$HOME/%s"
name=%s
t="$d/.keelbox-$name"
dest="$d/$name"
installed=no
present() { [ -e "$1" ] || [ -L "$1" ]; }
move() {
  mv -Tn "$1" "$2" || exit 1
  if present "$1"; then exit 1; fi
}
finish() {
  trap '' HUP INT TERM
  if [ "$installed" = no ] && present "$t/.old"; then
    move "$t/.old" "$dest"
  fi
  find "$t" -type d ! -perm -u+w -exec chmod u+w {} +
  rm -rf "$t"
}
mkdir -p "$d"
mkdir -m 700 "$t"
trap finish EXIT
trap 'exit 1' HUP INT TERM
tar -xzf - -C "$t" --no-same-owner --no-same-permissions
if present "$dest"; then move "$dest" "$t/.old"; fi
move "$t/$name" "$dest"
installed=yes`, root, name)
}

// skillTar is the skill's files under its name, as a gzipped tar.
func skillTar(s localSkill) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	dirs := map[string]bool{}
	for _, f := range s.files {
		// Each folder before its files, so tar makes it with its mode.
		for d := path.Dir(f.rel); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	names := make([]string, 0, len(dirs))
	for d := range dirs {
		names = append(names, d)
	}
	sort.Strings(names)
	if err := tw.WriteHeader(&tar.Header{Name: s.name + "/", Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
		return nil, err
	}
	for _, d := range names {
		if err := tw.WriteHeader(&tar.Header{Name: s.name + "/" + d + "/", Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
			return nil, err
		}
	}
	for _, f := range s.files {
		if err := tw.WriteHeader(&tar.Header{Name: s.name + "/" + f.rel, Mode: int64(f.mode), Size: int64(len(f.data)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// skillsWarning goes before the choice: what copying a skill gives the agent.
func skillsWarning(box string) string {
	return "The agent on " + box + " can read every file copied and send it anywhere it can reach, and can run a skill's scripts. " + readWhatYouSend
}

// readWhatYouSend is repeated beside the last question before a copy.
const readWhatYouSend = "keelbox cannot recognise every secret. Read what you send."

// remind puts it there.
func remind(p *prompt.Prompter, out io.Writer) {
	st := p.Style()
	sayAsIs(out, st, st.Bang(), readWhatYouSend)
}

// cmdSkills is keelbox skills BOX: copy skills from this computer to the
// agent's account on the box, chosen from a list or named with --skill.
func cmdSkills(ctx context.Context, cfg *config.Config, o options, p *prompt.Prompter, stdout, stderr io.Writer) int {
	home, err := skillHome()
	if err != nil {
		fail(stderr, err)
		return 1
	}
	if include := strings.Join(o.include, ","); include != "" && o.skill == "" {
		name, _, _ := strings.Cut(include, "/")
		failf(stderr, "--include goes with --skill: %s", shellWords([]string{"keelbox", "skills", cfg.Box, "--skill", name, "--include", include}))
		return 2
	}
	skills := scanSkills(home, stdout)
	if len(skills) == 0 && o.skill == "" {
		fmt.Fprintf(stdout, "No skills on this computer: keelbox looks in ~/%s, ~/%s and ~/%s, for a folder with a SKILL.md.\n", skillRoots[0].rel, skillRoots[1].rel, skillRoots[2].rel)
		return 0
	}
	if o.list {
		var rows [][]string
		for _, s := range skills {
			scripts := ""
			if s.scripts {
				scripts = "yes"
			}
			rows = append(rows, []string{s.name, s.tools(), scripts, shorten(s.desc, 60)})
		}
		fmt.Fprint(stdout, o.style.Table([]string{"SKILL", "FOR", "SCRIPTS", "DESCRIPTION"}, rows))
		asks := false
		for _, s := range skills {
			for _, h := range s.held {
				fmt.Fprintf(stdout, "%s: %s (%s)\n", s.name, h.name, h.why)
				asks = asks || !h.extra
			}
		}
		if asks {
			fmt.Fprintf(stdout, "The files above stay here unless you choose otherwise. To send one after reading it: keelbox skills %s --skill NAME --include NAME/FILE. To copy a skill without them: keelbox skills %s --skill NAME --partial\n", cfg.Box, cfg.Box)
		}
		return 0
	}
	picked, code := pickSkills(cfg, o, p, skills, stdout, stderr)
	if code != 0 || len(picked) == 0 {
		return code
	}
	picked, code = settleSkills(cfg, o, p, picked, stdout, stderr)
	if code != 0 || len(picked) == 0 {
		return code
	}
	return copySkills(ctx, cfg, o, p, picked, stdout, stderr)
}

// settleSkills decides about each held file before anything is sent. One
// goes only if --include or an answer names it, and a skill that would
// arrive incomplete goes only with --partial or a yes.
func settleSkills(cfg *config.Config, o options, p *prompt.Prompter, skills []localSkill, stdout, stderr io.Writer) ([]localSkill, int) {
	// Names may hold a comma, so take each known one out of the list.
	chosen := map[string]bool{}
	left := "," + strings.Join(o.include, ",") + ","
	for _, s := range skills {
		for _, h := range s.held {
			if id := s.name + "/" + h.name; h.file != nil && strings.Contains(left, ","+id+",") {
				chosen[id] = true
			}
		}
	}
	for id := range chosen {
		left = strings.ReplaceAll(left, ","+id+",", ",")
	}
	if strings.Trim(left, ", ") != "" {
		failf(stderr, "--include takes flagged files of the skills named by --skill, as NAME/FILE; list them: keelbox skills %s --list", cfg.Box)
		return nil, 2
	}

	var out []localSkill
	refused := false
	for _, s := range skills {
		ask := p.Interactive() && !o.partial
		var held []heldFile
		asked := false
		for _, h := range s.held {
			id := s.name + "/" + h.name
			send := chosen[id]
			if !send && ask && h.file != nil {
				remind(p, stdout)
				asked = true
				yes, err := p.Confirm(fmt.Sprintf("%s is held back: %s. Send it to %s as well?", id, h.why, cfg.Box), false)
				if err != nil {
					return nil, promptFailed(stderr, err)
				}
				send = yes
			}
			if send {
				s.add(*h.file)
				s.sent = append(s.sent, id)
			} else {
				held = append(held, h)
			}
		}
		s.held = held
		s.sum = skillSum(s.files)
		missing := s.missing()
		starts := !slices.ContainsFunc(missing, func(h heldFile) bool { return h.name == "SKILL.md" })
		switch {
		case len(missing) == 0 || starts && o.partial:
		case ask && starts:
			for _, h := range missing {
				if h.file == nil || !asked {
					fmt.Fprintf(stdout, "%s: %s (%s)\n", s.name, h.name, h.why)
				}
			}
			remind(p, stdout)
			yes, err := p.Confirm(fmt.Sprintf("Copy %s without %s? It may not work.", s.name, heldNames(missing)), false)
			if err != nil {
				return nil, promptFailed(stderr, err)
			}
			if !yes {
				continue
			}
		case ask:
			fmt.Fprintf(stdout, "%s stays here: a skill needs its SKILL.md.\n", s.name)
			continue
		default:
			refused = true
			refuseIncomplete(cfg, s, starts, stderr)
			continue
		}
		out = append(out, s)
	}
	if refused {
		return nil, 2
	}
	return out, 0
}

// refuseIncomplete names each held file, and the commands that copy the
// skill with it or without it.
func refuseIncomplete(cfg *config.Config, s localSkill, starts bool, stderr io.Writer) {
	var why []string
	all := s
	all.sent = slices.Clone(s.sent)
	all.held = nil
	for _, h := range s.missing() {
		why = append(why, h.name+" ("+h.why+")")
		if h.file != nil {
			all.sent = append(all.sent, s.name+"/"+h.name)
		} else {
			all.held = append(all.held, h)
		}
	}
	var ways []string
	if starts {
		ways = append(ways, "to copy it without them: "+again(cfg.Box, s))
	}
	if len(all.sent) > len(s.sent) {
		ways = append(ways, "to send what is flagged, read it first, then: "+again(cfg.Box, all))
	}
	failf(stderr, "%s was not copied, as it would arrive without %s; %s", s.name, strings.Join(why, ", "),
		orOwner(strings.Join(ways, "; "), "keelbox skills "+cfg.Box+" --skill "+s.name))
}

// promptFailed is the exit code for a question that got no answer.
func promptFailed(stderr io.Writer, err error) int {
	if errors.Is(err, prompt.ErrInterrupted) {
		return exitInterrupted
	}
	fail(stderr, err)
	return 1
}

// pickSkills is the skills named by --skill, or chosen on the terminal.
func pickSkills(cfg *config.Config, o options, p *prompt.Prompter, skills []localSkill, stdout, stderr io.Writer) ([]localSkill, int) {
	if o.skill != "" {
		var out []localSkill
		for _, n := range strings.Split(o.skill, ",") {
			n = strings.TrimSpace(n)
			found := false
			for _, s := range skills {
				if s.name == n { // each, where Claude Code's and Codex's differ
					out, found = append(out, s), true
				}
			}
			if !found {
				if settings.KeyName(n) {
					n = "[key-like name withheld]"
				}
				failf(stderr, "no skill named %s on this computer; list them: keelbox skills %s --list", n, cfg.Box)
				return nil, 2
			}
		}
		st := p.Style()
		sayAsIs(stdout, st, st.Bang(), skillsWarning(cfg.Box))
		return out, 0
	}
	if !p.Interactive() {
		failf(stderr, "skills asks which to copy and needs a terminal; or name them: keelbox skills %s --skill %s", cfg.Box, skills[0].name)
		return nil, 2
	}
	st := p.Style()
	fmt.Fprintln(stdout)
	sayAsIs(stdout, st, st.Bang(), skillsWarning(cfg.Box))
	choices := make([]prompt.Choice, len(skills))
	for i, s := range skills {
		detail := s.tools()
		if s.scripts {
			detail += "; has scripts"
		}
		if s.grants {
			detail += "; pre-approves tools"
		}
		if n := len(s.missing()); n > 0 {
			detail += fmt.Sprintf("; asks about %d of its files", n)
		}
		if s.desc != "" {
			detail += ". " + shorten(s.desc, 70)
		}
		label := s.name
		for j, o := range skills {
			if j != i && o.name == s.name {
				label += " (" + s.tools() + ")" // two of that name, with different files
			}
		}
		choices[i] = prompt.Choice{Label: label, Detail: detail}
	}
	idx, err := p.MultiChoose("Copy which skills to "+cfg.Box+"?", choices)
	if err != nil {
		return nil, promptFailed(stderr, err)
	}
	out := make([]localSkill, len(idx))
	for i, j := range idx {
		out[i] = skills[j]
	}
	return out, 0
}

// copySkills puts each skill in the agent's home on the box, in the same
// folders it is in here, as the agent. A different skill of the same name
// there is replaced only after a yes, or with --overwrite.
func copySkills(ctx context.Context, cfg *config.Config, o options, p *prompt.Prompter, skills []localSkill, stdout, stderr io.Writer) int {
	sh, err := boxShell(ctx, cfg, o, cfg.Users.Agent.Name, stdout, stderr)
	if err != nil {
		fail(stderr, err)
		return 1
	}
	st := p.Style()
	copied, failed := 0, 0
	for _, s := range skills {
		data, err := skillTar(s)
		if err != nil {
			fail(stderr, err)
			return 1
		}
		for _, root := range s.roots {
			where := "~/" + root + "/" + s.name
			code, err := sh.checkExit(ctx, skillState(root, s.name, s.sum))
			if problem := sh.connectionError(ctx, cfg, err); problem != nil {
				fail(stderr, problem)
				return 1
			}
			switch code {
			case 0:
				say(stdout, st, st.Tick(), fmt.Sprintf("%s is already on %s, in %s", s.name, cfg.Box, where)+s.without())
				continue
			case 3:
			case 5:
				failed++
				tmp := root + "/.keelbox-" + s.name
				failf(stderr, "A copy of %s is running or stopped early. If the skill is missing, look for it in ~/%s/.old. Check with keelbox ssh %s -- ls -la %s", where, tmp, cfg.Box, tmp)
				continue
			case 4:
				// --overwrite alone does not put an incomplete copy
				// over one that may be whole.
				less := ""
				if missing := s.missing(); len(missing) > 0 {
					less = ", without " + heldNames(missing)
				}
				replace := o.overwrite && (less == "" || o.partial)
				if !replace && p.Interactive() {
					remind(p, stdout)
					replace, err = p.Confirm(fmt.Sprintf("%s has a different %s in %s. Replace it with this computer's%s?", cfg.Box, s.name, where, less), false)
					if errors.Is(err, prompt.ErrInterrupted) {
						return exitInterrupted
					}
				}
				if !replace {
					say(stdout, st, st.Faint(st.Bullet()), fmt.Sprintf("kept %s's own %s in %s; replace it, %s", cfg.Box, s.name, where,
						orOwner("without a terminal: "+again(cfg.Box, s)+" --overwrite", "keelbox skills "+cfg.Box+" --skill "+s.name)))
					continue
				}
			default:
				failed++
				failf(stderr, "could not check %s on %s; check the box answers: keelbox doctor %s", where, cfg.Box, cfg.Box)
				continue
			}
			if err := sh.pipe(ctx, skillCopy(root, s.name), bytes.NewReader(data)); err != nil {
				if problem := sh.connectionError(ctx, cfg, err); problem != nil {
					fail(stderr, problem)
					return 1
				}
				failed++
				failf(stderr, "copying %s to %s: %v. Then: %s", s.name, cfg.Box, err, again(cfg.Box, s))
				continue
			}
			copied++
			say(stdout, st, st.Tick(), fmt.Sprintf("copied %s to %s, in %s", s.name, cfg.Box, where)+s.without())
		}
	}
	if copied > 0 {
		fmt.Fprintf(stdout, "Claude Code and Codex on %s read new skills when a session starts.\n", cfg.Box)
	}
	if failed > 0 {
		return 1
	}
	return 0
}

// again is the command that makes the same choice about one skill.
func again(box string, s localSkill) string {
	cmd := []string{"keelbox", "skills", box, "--skill", s.name}
	if len(s.sent) > 0 {
		cmd = append(cmd, "--include", strings.Join(s.sent, ","))
	}
	if len(s.missing()) > 0 {
		cmd = append(cmd, "--partial")
	}
	return shellWords(cmd)
}

// shorten cuts s to n characters at a word, with an ellipsis.
func shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n-1])
	if i := strings.LastIndexByte(cut, ' '); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,.;:") + "…"
}
