package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/manifest"
)

const (
	miseKey   = "24853EC9F655CE80B48E6C3A8B81C9D17413A06D"
	resticKey = "CF8F18F2844575973F79D4E191A6868BD3F7A907"
)

func command(dir, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GNUPGHOME=" + dir}
	return cmd.Output()
}

func (c checker) checksums(p pin) (map[string]string, error) {
	if p.Name != "mise" && p.Name != "restic" && p.Name != "caddy" {
		return nil, nil
	}
	dir, err := os.MkdirTemp("", "pinrefresh-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	download := func(url, name string) error {
		b, _, err := c.get(url)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, name), b, 0600)
	}
	base := "https://github.com/" + p.repo + "/releases/download/v" + p.Newest + "/"
	if p.Name == "caddy" {
		url := base + "caddy_" + p.Newest + "_checksums.txt"
		for _, ext := range []string{"", ".pem", ".sig"} {
			if err := download(url+ext, "sums"+ext); err != nil {
				return nil, err
			}
		}
		_, err = c.run(dir, "cosign", "verify-blob", "--certificate", "sums.pem", "--signature", "sums.sig",
			"--certificate-identity", "https://github.com/caddyserver/caddy/.github/workflows/release.yml@refs/tags/v"+p.Newest,
			"--certificate-oidc-issuer", "https://token.actions.githubusercontent.com", "sums")
		if err != nil {
			return nil, fmt.Errorf("cosign verification failed: %w", err)
		}
	} else {
		key := resticKey
		verify := []string{"--verify", "sums.asc", "sums"}
		if p.Name == "mise" {
			key = miseKey
			// Only read the plaintext emitted by GPG. Text outside the signed
			// message in the downloaded file is not covered by the signature.
			verify = []string{"--output", "sums", "--decrypt", "sums.asc"}
			err = download(base+"SHASUMS256.asc", "sums.asc")
		} else if err = download(base+"SHA256SUMS", "sums"); err == nil {
			err = download(base+"SHA256SUMS.asc", "sums.asc")
		}
		if err != nil {
			return nil, err
		}
		if err := download("https://keyserver.ubuntu.com/pks/lookup?op=get&search=0x"+key, "key"); err != nil {
			return nil, err
		}
		gpg := func(args ...string) ([]byte, error) {
			return c.run(dir, "gpg", append([]string{"--batch", "--no-auto-key-retrieve", "--status-fd", "1"}, args...)...)
		}
		status, err := gpg("--import", "key")
		if err != nil {
			return nil, fmt.Errorf("GPG import failed: %w", err)
		}
		if !primary(status, "IMPORT_OK", key) {
			return nil, errors.New("unexpected GPG key fingerprint")
		}
		status, err = gpg(verify...)
		if err != nil {
			return nil, fmt.Errorf("GPG verification failed: %w", err)
		}
		if !primary(status, "VALIDSIG", key) {
			return nil, errors.New("missing or unexpected GPG signer")
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "sums"))
	if err != nil {
		return nil, err
	}
	return extract(p, string(b))
}

// The last field of IMPORT_OK and VALIDSIG is the primary fingerprint,
// even when a subkey signed the release. Require exactly one of each.
func primary(status []byte, record, key string) bool {
	count := 0
	for line := range strings.SplitSeq(string(status), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "[GNUPG:]" {
			continue
		}
		switch f[1] {
		case "EXPKEYSIG", "EXPSIG", "REVKEYSIG", "BADSIG", "ERRSIG":
			return false
		case record:
			if f[len(f)-1] != key {
				return false
			}
			count++
		}
	}
	return count == 1
}

func extract(p pin, text string) (map[string]string, error) {
	sums := map[string]string{}
	// Use the installer's exact filenames, including mise's x64 spelling.
	var m manifest.Manifest
	m.Mise.Version, m.Caddy.Version, m.Restic.Version = p.Newest, p.Newest, p.Newest
	asset, size := m.MiseURL, 32
	switch p.Name {
	case "caddy":
		asset, size = m.CaddyURL, 64
	case "restic":
		asset = m.ResticURL
	}
	for _, arch := range []string{"amd64", "arm64"} {
		name := filepath.Base(asset(arch))
		for line := range strings.SplitSeq(text, "\n") {
			f := strings.Fields(line)
			if len(f) != 2 || strings.TrimPrefix(strings.TrimPrefix(f[1], "*"), "./") != name {
				continue
			}
			b, err := hex.DecodeString(f[0])
			if err != nil || len(b) != size || sums[arch] != "" {
				return nil, errors.New("invalid or repeated checksum for " + name)
			}
			sums[arch] = strings.ToLower(f[0])
		}
		if sums[arch] == "" {
			return nil, errors.New("missing checksum for " + name)
		}
	}
	return sums, nil
}
