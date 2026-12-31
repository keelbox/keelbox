package bring

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	credentials = regexp.MustCompile(`(^|[._-])(credentials?|secrets?|tokens?|passwords?|service[-_]?account|client[-_]?secret|(api|access|private|signing|secret)[-_]?(keys?|tokens?))([._-]|$)`)
	genericKey  = regexp.MustCompile(`(^|[._-])(keys?|auth)([._-]|$)`)
	wireGuard   = regexp.MustCompile(`^wg[0-9]+\.conf$`)
)

// A generic folder name alone warrants review and exclusion of untracked
// files, but does not change the permissions of tracked files.
func sensitive(p string) string {
	return checkName(p, false, false)
}

// Source and documentation with a credential name go in the review even
// when untracked. Keep the existing exclusions for private tool directories.
func nameRisk(p string, reviewSource bool) string {
	return checkName(p, reviewSource, true)
}

func checkName(p string, reviewSource, checkFolders bool) string {
	p = strings.ToLower(p)
	privateDir := false
	for dir := range strings.SplitSeq(path.Dir(p), "/") {
		switch dir {
		case ".aws", ".ssh", ".gnupg", ".kube", ".docker":
			return "possible key or credentials"
		case ".azure":
			privateDir = true
		}
		switch strings.TrimPrefix(dir, ".") {
		case "secret", "secrets", "credential", "credentials", "token", "tokens", "password", "passwords", "private", "key", "keys":
			privateDir = privateDir || checkFolders
		}
	}
	if strings.HasSuffix("/"+p, "/.config/gh/hosts.yml") || strings.HasSuffix("/"+p, "/.claude/settings.local.json") ||
		strings.HasSuffix("/"+p, "/.vscode/sftp.json") {
		return "possible credentials"
	}
	name := path.Base(p)
	envDeclaration := name == "env.d.ts"
	switch path.Ext(name) {
	case ".example", ".sample", ".template":
		return ""
	case ".go", ".js", ".mjs", ".cjs", ".ts", ".jsx", ".tsx", ".rs", ".py", ".java", ".rb", ".php", ".cs", ".swift", ".kt", ".c", ".h", ".cpp", ".hpp", ".sh", ".vue", ".svelte",
		".md", ".mdx", ".rst", ".adoc":
		if !reviewSource {
			return ""
		}
		name = strings.TrimSuffix(name, path.Ext(name))
	}
	switch path.Ext(name) {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kdbx", ".p8", ".ppk", ".agekey", ".keytab", ".ovpn":
		return "possible private key"
	case ".tfvars", ".tfstate":
		return "possible credentials"
	}
	switch name {
	case ".netrc", "_netrc", ".npmrc", ".pypirc", ".git-credentials", "kubeconfig", ".pgpass", ".htpasswd", "secring.gpg", ".vault_pass",
		".s3cfg", ".boto", ".my.cnf", ".mylogin.cnf", ".pg_service.conf", ".mcp.json", ".yarnrc", ".yarnrc.yml",
		".dockercfg", ".curlrc", ".terraformrc", "terraform.rc", "serviceaccountkey.json", ".databrickscfg", "cookies.txt":
		return "possible key or credentials"
	}
	switch {
	case name == ".history", strings.HasSuffix(name, "_history"), strings.HasSuffix(name, "_history.txt"):
		return "command history"
	case strings.Contains(name, ".tfstate."), strings.HasSuffix(name, ".tfvars.json"),
		strings.Contains(name, "firebase-adminsdk-") && strings.HasSuffix(name, ".json"):
		return "possible credentials"
	case strings.HasPrefix(name, ".env"), strings.HasPrefix(name, "env.") && !envDeclaration, strings.HasSuffix(name, ".env"), strings.Contains(name, ".env."), strings.HasPrefix(name, ".dev.vars"):
		return "environment file"
	case strings.HasPrefix(name, "id_rsa"), strings.HasPrefix(name, "id_ed25519"), strings.HasPrefix(name, "id_ecdsa"), strings.HasPrefix(name, "id_dsa"), strings.HasSuffix(name, "_rsa"):
		return "possible SSH key"
	case privateDir, wireGuard.MatchString(name), credentials.MatchString(name), genericKey.MatchString(name):
		return "possible credentials"
	}
	return ""
}

func generated(p string) (reason, group string) {
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		switch strings.ToLower(path.Base(dir)) {
		case "node_modules", "dist", "build", "target", ".next", "coverage", "out", ".venv", "__pycache__":
			group = dir + "/"
		}
	}
	if group != "" {
		return "dependencies or build output", group
	}
	name := strings.ToLower(path.Base(p))
	if strings.HasSuffix(name, ".db") || strings.Contains(name, ".sqlite") {
		return "local database", ""
	}
	return "", ""
}

// A blob already in history or the index cannot be omitted while keeping
// the same Git state. Check every name (even renames and deleted secrets)
// and ask Git for sizes in one batch before building the pack.
func (s *snapshot) checkBlobs(g git) error {
	blobs := map[string]string{}
	current, old := map[string]bool{}, map[string]bool{}
	for _, e := range s.headerData.Index {
		if e.Mode != "160000" && !e.Intent {
			blobs[e.ID] = e.Path
			if nameRisk(e.Path, true) != "" {
				current[e.Path] = true
			}
		}
	}
	// A staged deletion still sends the version at HEAD.
	for name := range s.changes {
		if nameRisk(name, true) != "" {
			current[name] = true
		}
	}
	if s.Head != "" {
		raw, err := g.read("log", "--format=", "--raw", "--root", "-m", "-z", "--no-abbrev", "--no-renames", "--no-ext-diff", "--no-textconv", "--submodule=short", s.Head, "--")
		if err != nil {
			return err
		}
		for raw != "" {
			meta, rest, _ := strings.Cut(raw, "\x00")
			name, tail, _ := strings.Cut(rest, "\x00")
			raw = tail
			f := strings.Fields(meta)
			if len(f) != 5 || name == "" {
				return errors.New("cannot read Git history. Check git fsck")
			}
			if f[1] != "000000" && f[1] != "160000" {
				blobs[f[3]] = name
				if !current[name] && nameRisk(name, true) != "" {
					old[name] = true
				}
			}
		}
	}
	s.Sensitive = slices.Collect(maps.Keys(current)) // Sorted with untracked warnings after the walk.
	s.History = slices.Sorted(maps.Keys(old))
	var ids, out strings.Builder
	for id := range blobs {
		fmt.Fprintln(&ids, id)
	}
	if err := g.run(strings.NewReader(ids.String()), &out, "cat-file", "--batch-check"); err != nil {
		return err
	}
	for line := range strings.SplitSeq(out.String(), "\n") {
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 || f[1] != "blob" {
			return errors.New("a Git blob is missing. Check git fsck")
		}
		size, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil || size > maxFile {
			return fmt.Errorf("%q in history or the index exceeds 50 MiB. Bring a copy without that object", blobs[f[0]])
		}
	}
	return nil
}
