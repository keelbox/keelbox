package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/modules"
	"go.yaml.in/yaml/v3"
)

func keyEditFailure(stderr io.Writer, cfg *config.Config, path string, r keyResult, err error, warning string) {
	failf(stderr, "confirmed the key record on %s, but could not update %s (%v). Edit it by hand.\n%s%s", cfg.Box, displayPath(path), err, keyEditAdvice(cfg, r), warning)
}

// Use the local comments for removals. Another computer may have
// recorded the same key with a different label.
func keyEditAdvice(cfg *config.Config, r keyResult) string {
	local, err := configKeys(cfg)
	var b strings.Builder
	if r.Removed != "" {
		kept := keysOnBox{
			Admin: withoutSSHKey(slices.Clone(local.Admin), r.Removed),
			Agent: withoutSSHKey(slices.Clone(local.Agent), r.Removed),
		}
		remove := takenOff(local, kept)
		if err != nil {
			remove = []accountKey{{"users.admin", r.Removed}, {"users.agent", r.Removed}}
		}
		if len(remove) > 0 {
			b.WriteString("Remove these lines wherever present, including references in ssh_authorized_key_files. Keep any other keys from those files.\n")
			b.WriteString(keepKeysYAML(remove))
		}
	}
	if add := takenOff(r.Managed, local); len(add) > 0 {
		b.WriteString("Add the missing lines.\n")
		b.WriteString(keepKeysYAML(add))
	}
	if b.Len() == 0 {
		b.WriteString("Check the key lists against keelbox keys " + cfg.Box)
	}
	return b.String()
}

// The only addition approved before the box replies is the joining key.
func joiningKey(key string) keyResult {
	keys := []string{key}
	return keyResult{Changed: true, Managed: keysOnBox{keys, keys}}
}

// Try the invitation's two edits without publishing them.
func checkGrantConfig(path string, q keyRequest) error {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real == modules.ConfigPath {
		return err // root updates the applied copy
	}
	if _, err := editedKeyConfig(real, q, joiningKey(q.Add)); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(real), durable.TempPrefix(real)+"*")
	if err != nil {
		return err
	}
	defer tmp.Close()
	return os.Remove(tmp.Name())
}

// editKeyConfig follows the same read, check and durable replace as
// addPackagesToConfig.
func editKeyConfig(path string, q keyRequest, r keyResult) ([]accountKey, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real == modules.ConfigPath {
		return nil, err // root updates the applied copy
	}
	edit, err := editedKeyConfig(real, q, r)
	if err != nil || edit.data == nil {
		return nil, err
	}
	fi, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if err := replaceFile(real, edit.data, fi); err != nil {
		return nil, err
	}
	return edit.recovered, nil
}

type keyConfigEdit struct {
	data      []byte // nil if no write is needed
	cfg       *config.Config
	recovered []accountKey
}

// Resolve old file references here so that copying the edited config to
// another computer cannot change which key it means.
func editedKeyConfig(real string, q keyRequest, r keyResult) (*keyConfigEdit, error) {
	data, err := os.ReadFile(real)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Parse(data, real)
	if err != nil {
		return nil, err
	}
	if cfg.Box != q.Box {
		return nil, errors.New("the box name changed")
	}
	k, err := configKeys(cfg)
	if err != nil {
		return nil, err
	}
	if !r.Changed && len(takenOff(r.Managed, k)) == 0 &&
		(r.Removed == "" || !hasSSHKey(k.Admin, r.Removed) && !hasSSHKey(k.Agent, r.Removed)) {
		return &keyConfigEdit{cfg: cfg}, nil
	}
	if r.Removed != "" {
		k.Admin = withoutSSHKey(k.Admin, r.Removed)
		k.Agent = withoutSSHKey(k.Agent, r.Removed)
	}
	// This computer may have missed a key added from another one. Keep
	// those grants as well as any local edits waiting to be applied.
	local := k
	for _, key := range r.Managed.Admin {
		k.Admin = addSSHKey(k.Admin, key)
	}
	for _, key := range r.Managed.Agent {
		k.Agent = addSSHKey(k.Agent, key)
	}
	doc := string(data)
	for _, a := range []struct {
		name string
		old  config.Account
		keys []string
	}{
		{"admin", cfg.Users.Admin, k.Admin}, {"agent", cfg.Users.Agent.Account, k.Agent},
	} {
		if len(a.old.SSHAuthorizedKeyFiles) == 0 && slices.Equal(a.old.SSHAuthorizedKeys, a.keys) {
			continue
		}
		doc, err = keyListEdit(doc, a.name, a.keys)
		if err != nil {
			return nil, err
		}
	}
	if doc == string(data) {
		return &keyConfigEdit{cfg: cfg}, nil
	}
	next, err := config.Parse([]byte(doc), real)
	if err != nil {
		return nil, err
	}
	got, err := configKeys(next)
	if err != nil || !sameKeys(got, k) {
		return nil, errors.New("the edited file would give different keys")
	}
	// Compare the actual edit per account, ignoring changes of comment.
	recovered := slices.DeleteFunc(takenOff(got, local), func(k accountKey) bool {
		return keyBlob(k.key) == keyBlob(q.Add) && (!q.AgentOnly || k.account == "users.agent")
	})
	return &keyConfigEdit{[]byte(doc), next, recovered}, nil
}

func yamlPair(m *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	if m != nil && m.Kind == yaml.MappingNode {
		for i := 0; i < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				return m.Content[i], m.Content[i+1]
			}
		}
	}
	return nil, nil
}

// A one-line list of scalar values. A bracket inside quotes or in
// the trailing comment is not the end of the list.
var flowKeys = regexp.MustCompile(`^\[(?:[^"'\]\n]|"(?:[^"\\]|\\.)*"|'(?:[^']|'')*')*\]`)

// Use YAML positions to edit just the affected lists. Keep the quoting,
// indentation and comments of existing lines, including CRLF files.
func keyListEdit(doc, role string, want []string) (string, error) {
	var tree yaml.Node
	if err := yaml.Unmarshal([]byte(doc), &tree); err != nil {
		return "", err
	}
	userKey, users := yamlPair(tree.Content[0], "users")
	roleKey, acct := yamlPair(users, role)
	if userKey == nil || users.Kind != yaml.MappingNode {
		return "", errNotBlock
	}
	eol := "\n"
	if strings.Contains(doc, "\r\n") {
		eol = "\r\n"
	}
	lines := strings.SplitAfter(doc, "\n")
	if roleKey == nil {
		if users.Style&yaml.FlowStyle != 0 {
			return "", errNotBlock
		}
		lines[userKey.Line-1] += strings.Repeat(" ", users.Column-1) + role + ":" + eol
		return keyListEdit(strings.Join(lines, ""), role, want)
	}
	const inline = "ssh_authorized_keys"
	const paths = "ssh_authorized_key_files"
	name, list := yamlPair(acct, inline)
	files, refs := yamlPair(acct, paths)
	if files != nil && name == nil {
		name, list = files, refs
		i := files.Line - 1
		l := []rune(lines[i])
		lines[i] = string(l[:files.Column-1]) + strings.Replace(string(l[files.Column-1:]), paths+":", inline+":", 1)
	} else if files != nil {
		// Leave the original paths visible as comments alongside the lines.
		for _, n := range append([]*yaml.Node{files}, refs.Content...) {
			i := n.Line - 1
			if n != files && i == files.Line-1 {
				continue
			}
			lines[i] = strings.Repeat(" ", files.Column-1) + "# " + strings.TrimSpace(lines[i]) + eol
		}
	}
	quoted := make([]string, len(want))
	for i, key := range want {
		quoted[i] = strconv.Quote(key)
	}
	if list != nil && list.Style&yaml.FlowStyle != 0 {
		i := name.Line - 1
		l := lines[i]
		start := list.Column - 1
		if name == files {
			start += len(inline) - len(paths)
		}
		runes := []rune(l)
		if start < 0 || start >= len(runes) {
			return "", errNotBlock
		}
		tail := string(runes[start:])
		raw := flowKeys.FindString(tail)
		if raw == "" {
			return "", errNotBlock
		}
		// Keep each surviving scalar as written, including its quotes.
		if name != files {
			for j, item := range list.Content {
				if at := slices.Index(want, item.Value); at >= 0 {
					end := start + len([]rune(raw)) - 1
					if j+1 < len(list.Content) {
						end = list.Content[j+1].Column - 1
					}
					quoted[at] = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(string(runes[item.Column-1:end])), ","))
				}
			}
		}
		lines[i] = string(runes[:start]) + "[" + strings.Join(quoted, ", ") + "]" + tail[len(raw):]
		return strings.Join(lines, ""), nil
	}
	indent := roleKey.Column + 1
	if acct.Kind == yaml.MappingNode {
		indent = acct.Column - 1
	}
	last := roleKey.Line - 1
	if name == nil {
		if !strings.HasSuffix(lines[last], "\n") {
			lines[last] += eol
		}
		lines[last] += strings.Repeat(" ", indent) + inline + ":" + eol
	} else {
		last = name.Line - 1
		if list.Kind != yaml.SequenceNode && list.Tag != "!!null" {
			return "", errNotBlock
		}
	}
	itemIndent := strings.Repeat(" ", indent+2)
	if list != nil {
		for _, item := range list.Content {
			last = item.Line - 1
			m := listItem.FindStringSubmatch(lines[last])
			if m == nil {
				return "", errNotBlock
			}
			itemIndent = m[1]
			if i := slices.Index(want, item.Value); i >= 0 {
				quoted[i] = ""
				continue
			}
			lines[last] = ""
			if item.LineComment != "" {
				lines[last] = itemIndent + item.LineComment + eol
			}
		}
	}
	for _, v := range quoted {
		if v == "" {
			continue
		}
		if lines[last] != "" && !strings.HasSuffix(lines[last], "\n") {
			lines[last] += eol
		}
		lines[last] += itemIndent + "- " + v + eol
	}
	return strings.Join(lines, ""), nil
}
