package manifest

import (
	"strings"
	"testing"
)

func TestStableIsValid(t *testing.T) {
	m, err := ForChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Supports("26.04", "amd64") || !m.Supports("24.04", "arm64") || m.Supports("22.04", "amd64") || m.Supports("26.04", "riscv64") {
		t.Error("support matrix wrong")
	}
	if got := m.MiseURL("amd64"); !strings.HasSuffix(got, "/v"+m.Mise.Version+"/mise-v"+m.Mise.Version+"-linux-x64.tar.gz") {
		t.Errorf("mise url %s", got)
	}
}

func TestUnknownChannel(t *testing.T) {
	if _, err := ForChannel("edge"); err == nil {
		t.Error("edge accepted")
	}
}

func TestInvalidPinsRejected(t *testing.T) {
	bad := strings.Replace(string(stable), "node: ", "node: v", 1)
	bad = strings.Replace(bad, "series: \"29\"", "series: latest", 1)
	_, err := Parse([]byte(bad))
	if err == nil || !strings.Contains(err.Error(), "node") || !strings.Contains(err.Error(), "docker.series") {
		t.Fatalf("got %v", err)
	}
	if _, err := Parse([]byte(string(stable) + "\nextra: 1\n")); err == nil {
		t.Error("unknown field accepted")
	}
}

func TestCompareReleases(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"2026.11.0", "2026.11.0", 0},
		{"2026.11.0", "2026.11.1", -1},
		{"2026.12.0", "2026.11.9", 1},
		{"2026.9.0", "2026.10.0", -1},
		{"2026.11", "2026.11.1", -1},
	} {
		if got := CompareReleases(c.a, c.b); got != c.want {
			t.Errorf("CompareReleases(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestVMPlatforms(t *testing.T) {
	m, err := ForChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	for key, suffix := range map[string]string{"darwin-arm64": "Darwin-arm64", "linux-amd64": "Linux-x86_64", "linux-arm64": "Linux-aarch64"} {
		if url := m.LimaURL(key); !strings.HasSuffix(url, "/lima-"+m.Lima.Version+"-"+suffix+".tar.gz") {
			t.Error(url)
		}
		sum := m.Lima.SHA256[key]
		delete(m.Lima.SHA256, key)
		if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "lima.sha256."+key) {
			t.Errorf("missing %s: %v", key, err)
		}
		m.Lima.SHA256[key] = sum
	}
	for _, arch := range []string{"amd64", "arm64"} {
		sum := m.UbuntuImage.SHA256[arch]
		delete(m.UbuntuImage.SHA256, arch)
		if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "ubuntu_image.sha256."+arch) {
			t.Errorf("missing %s: %v", arch, err)
		}
		m.UbuntuImage.SHA256[arch] = sum
	}
}

func TestGitHubCLIKeyPins(t *testing.T) {
	m, err := ForChannel("stable")
	if err != nil {
		t.Fatal(err)
	}
	if m.GitHubCLI.PreviousGPGFingerprint == "" {
		t.Fatal("missing rollover key")
	}
	for _, v := range []string{"invalid", m.GitHubCLI.GPGFingerprint} {
		m.GitHubCLI.PreviousGPGFingerprint = v
		if err := m.Validate(); err == nil {
			t.Errorf("accepted previous key %q", v)
		}
	}
	m.GitHubCLI.PreviousGPGFingerprint = ""
	if err := m.Validate(); err != nil {
		t.Errorf("without rollover: %v", err)
	}
}
