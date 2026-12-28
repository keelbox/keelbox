package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/keelbox/keelbox/internal/manifest"
)

func TestVerification(t *testing.T) {
	for _, vendor := range []struct{ name, version, key string }{
		{"mise", "2026.12.15", "24853EC9F655CE80B48E6C3A8B81C9D17413A06D"},
		{"restic", "0.20.0", "CF8F18F2844575973F79D4E191A6868BD3F7A907"},
		{"lima", "2.3.1", "C020EA876CE4E06C7AB95AEF49524C6F9F638F1A"},
		{"ubuntu_image", "20261213", "D2EB44626FDDC30B513D5BB71A5D6C4C7DB87C81"},
		{"caddy", "2.11.9", ""},
	} {
		cases := []string{"ok", "signature", "missing", "duplicate", "bad hex", "wrong size", "download"}
		if vendor.key != "" {
			cases = append(cases, "wrong key", "wrong signer", "expired", "unsigned")
		}
		for _, failure := range cases {
			t.Run(vendor.name+"/"+failure, func(t *testing.T) {
				text := read(t, "testdata/"+vendor.name+".txt")
				p := pin{Name: vendor.name, repo: "vendor/tool", image: manifest.UbuntuImage{Ubuntu: "24.04", Codename: "noble"}}
				switch failure {
				case "missing":
					text = strings.Join(strings.Split(text, "\n")[:len(p.arches())-1], "\n") + "\n"
				case "duplicate":
					text += text
				case "bad hex":
					text = "z" + text[1:]
				case "wrong size":
					text = text[2:]
				}
				gotKey, imported, verified := false, false, false
				c := fake(func(url string) string {
					switch {
					case failure == "download":
						return ""
					case vendor.key != "" && strings.HasSuffix(url, "0x"+vendor.key):
						gotKey = true
						return "public key"
					case strings.HasSuffix(url, "SHA256SUMS"), strings.HasSuffix(url, "checksums.txt"):
						return text
					case strings.HasSuffix(url, ".asc"), strings.HasSuffix(url, "/noble/release-20261213/SHA256SUMS.gpg"), strings.HasSuffix(url, ".sig"), strings.HasSuffix(url, ".pem"):
						return "signature material"
					}
					t.Fatalf("unexpected download %s", url)
					return ""
				})
				c.run = func(dir, name string, args ...string) ([]byte, error) {
					cmd := name + " " + strings.Join(args, " ")
					if vendor.name == "caddy" {
						if cmd != "cosign verify-blob --certificate sums.pem --signature sums.sig --certificate-identity https://github.com/caddyserver/caddy/.github/workflows/release.yml@refs/tags/v2.11.9 --certificate-oidc-issuer https://token.actions.githubusercontent.com sums" {
							t.Fatal(cmd)
						}
					} else {
						if name != "gpg" || !gotKey {
							t.Fatal(cmd)
						}
						if strings.HasSuffix(cmd, "--import key") {
							imported = true
							if failure == "wrong key" {
								return []byte("[GNUPG:] IMPORT_OK 1 other"), nil
							}
							return []byte("[GNUPG:] IMPORT_OK 1 " + vendor.key), nil
						}
						if !imported {
							t.Fatal("no import")
						}
						if vendor.name == "mise" {
							if !strings.HasSuffix(cmd, "--output sums --decrypt sums.asc") {
								t.Fatal(cmd)
							}
							if err := os.WriteFile(filepath.Join(dir, "sums"), []byte(text), 0600); err != nil {
								t.Fatal(err)
							}
						} else if !strings.HasSuffix(cmd, "--verify sums.asc sums") {
							t.Fatal(cmd)
						}
					}
					verified = true
					status := "[GNUPG:] VALIDSIG subkey 2026-11-19 1795087821 0 4 0 1 10 00 " + vendor.key
					switch failure {
					case "signature":
						return []byte(status), errors.New("verification failed")
					case "wrong signer":
						status += "0"
					case "expired":
						status += "\n[GNUPG:] EXPKEYSIG key"
					case "unsigned":
						status = ""
					}
					return []byte(status), nil
				}
				sums, err := c.checksums(p, vendor.version)
				if failure == "ok" {
					if err != nil || !verified || len(sums) != len(p.arches()) {
						t.Fatalf("%v %v", sums, err)
					}
					for _, key := range p.arches() {
						if sums[key] == "" || !strings.Contains(text, sums[key]) {
							t.Fatal(key, sums)
						}
					}
				} else if err == nil || sums != nil {
					t.Fatalf("accepted %s", failure)
				}
			})
		}
	}
}
