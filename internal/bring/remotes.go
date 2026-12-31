package bring

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var (
	remoteName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	repoPath   = regexp.MustCompile(`^/[A-Za-z0-9._~/ -]+$`)
	token      = regexp.MustCompile(`(?i)(token|password|gh[pousr]_|github_pat_|glpat-|xox[baprs]-|AKIA[A-Z0-9]{16})`)
)

// Read raw config, never "remote get-url" (which expands insteadOf).
// Keep one fetch URL per remote. Drop local paths, helpers, credentials,
// query strings and anything we cannot recognise as a repository URL.
func cleanURL(raw string) string {
	scp := !strings.Contains(raw, "://")
	if scp {
		host, repo, ok := strings.Cut(raw, ":")
		if !ok || strings.ContainsAny(host, "/?#") || strings.HasPrefix(repo, ":") || repo == "" {
			return ""
		}
		raw = "ssh://" + host + "/" + repo
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || strings.HasPrefix(u.Host, "-") || !repoPath.MatchString(u.Path) || strings.Contains(u.Path, "/../") {
		return ""
	}
	switch u.Scheme {
	case "ssh", "https", "http", "git":
	default:
		return ""
	}
	host := u.Host
	if user := u.User.Username(); u.Scheme == "ssh" && remoteName.MatchString(user) && !token.MatchString(user) {
		host = user + "@" + host
	}
	p := u.EscapedPath()
	clean := u.Scheme + "://" + host + p
	if scp {
		clean = host + ":" + strings.TrimPrefix(u.Path, "/")
	}
	if strings.ContainsAny(host, "%\"\\") || strings.Contains(strings.ReplaceAll(p, "%20", ""), "%") || token.MatchString(clean) {
		return ""
	}
	return clean
}

func (s *snapshot) localConfig(config string) error {
	s.headerData.Remotes = map[string]string{}
	report := func(name, status string) { s.Remotes = append(s.Remotes, Remote{name, status}) }
	for line := range strings.SplitSeq(config, "\x00") {
		key, value, _ := strings.Cut(line, "\n")
		if key == "user.name" || key == "user.email" {
			s.LocalIdentity = true
		}
		remote, ok := strings.CutPrefix(key, "remote.")
		if key == "extensions.partialclone" || ok && strings.HasSuffix(key, ".promisor") && value != "false" {
			return errors.New("a partial clone may lack blobs or trees. Make a full clone with git clone --no-local . ../full and bring that copy after moving your edits")
		}
		if !ok {
			continue
		}
		name, fetch := strings.CutSuffix(remote, ".url")
		if !fetch {
			if strings.HasSuffix(remote, ".pushurl") {
				report("remote push URL", "only fetch URLs go")
			}
			continue
		}
		if !remoteName.MatchString(name) || token.MatchString(name) || strings.Contains(name, "..") {
			report("remote", "unrecognised or sensitive name")
			continue
		}
		clean := cleanURL(value)
		switch {
		case clean == "" || s.headerData.Remotes[name] != "":
			report(name, "local, sensitive, unsupported or extra remote URL")
		default:
			s.headerData.Remotes[name] = clean
			if clean != value {
				report(name, "fetch URL cleaned")
			} else {
				report(name, "fetch URL kept")
			}
		}
	}
	return nil
}
