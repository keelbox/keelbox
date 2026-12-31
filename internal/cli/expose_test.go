package cli

import (
	"bytes"
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/keelbox/keelbox/internal/previews"
	"github.com/keelbox/keelbox/internal/procnet"
)

// --list reads whether a dev server listens now, from the socket tables,
// not from the service's last run: a server started after expose, on [::1]
// as Vite does, is listening.
func TestExposeListReadsListenersNow(t *testing.T) {
	old := listeners
	t.Cleanup(func() { listeners = old })
	listeners = func() []procnet.Socket {
		return []procnet.Socket{{Local: netip.MustParseAddrPort("[::1]:5173"), Listen: true, UID: 1002}}
	}
	f := previews.File{Version: 1, Previews: []previews.Preview{{Name: "web", Port: 5173, HTTPSPort: 8401}, {Name: "api", Port: 3000, HTTPSPort: 8402}}}
	tn := previews.Tailnet{Connected: true, HTTPS: true, Name: "box.tail1.ts.net"}
	st := previews.Status{Tailnet: tn}
	for _, p := range f.Previews {
		// The service ran before either server started.
		st.Previews = append(st.Previews, previews.Published{Preview: p, URL: previews.URL(tn, p), Listening: false})
	}
	var out bytes.Buffer
	printPreviews(&out, f, st)
	lines := strings.Split(out.String(), "\n")
	if !strings.Contains(lines[1], "web") || !strings.Contains(lines[1], "https://box.tail1.ts.net:8401/") || !strings.HasSuffix(strings.TrimSpace(lines[1]), "listening") {
		t.Errorf("web on [::1] not listening:\n%s", out.String())
	}
	if !strings.Contains(lines[2], "api") || !strings.Contains(lines[2], "nothing on the port") {
		t.Errorf("api with nothing listening:\n%s", out.String())
	}
}

// The first preview waits for Tailscale's first certificate, longer than
// later ones, and says why; a service that never answers ends with the
// wait it gave.
func TestPublishWaitsForTheService(t *testing.T) {
	file := filepath.Join(t.TempDir(), "previews.json")
	start := time.Now()
	_, err := publish(context.Background(), file, previews.File{Version: 1}, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "within 300ms") {
		t.Fatalf("publish: %v", err)
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Error("gave up before its wait")
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("change not saved: %v", err)
	}
	if exposeFirstCertWait < time.Minute || exposeFirstCertWait <= exposeWait {
		t.Errorf("first certificate wait %s, later %s", exposeFirstCertWait, exposeWait)
	}
}

func TestExposeWithoutPreviews(t *testing.T) {
	const tunnel = "ssh -N -L 5173:127.0.0.1:5173 devbox.keelbox"
	const enable = "previews.enabled: true"
	for _, tc := range []struct {
		name, settings string
		age            time.Duration
		tunnel, enable bool
	}{
		{"no Tailscale", `,"tailscale_off":true`, 0, true, false},
		{"previews disabled", `,"previews_off":true`, 0, false, true},
		{"unknown", "", 0, true, true},
		{"stale", `,"previews_off":true`, time.Hour, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onBoxAs(t, "agent")
			if err := os.Remove(previewsStatusPath); err != nil {
				t.Fatal(err)
			}
			now := time.Now().Add(-tc.age).UTC().Format(time.RFC3339)
			snap := `{"status":1,"box":"devbox","agent":"agent","written":"` + now + `"` + tc.settings + `}`
			if err := os.WriteFile(snapshotPath, []byte(snap), 0o644); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			code := cmdExpose(t.Context(), options{}, []string{"5173"}, &out, &out)
			msg := out.String()
			if code != 1 || strings.Contains(msg, tunnel) != tc.tunnel || strings.Contains(msg, enable) != tc.enable ||
				tc.tunnel && (!strings.Contains(msg, "Tailscale") || !strings.Contains(msg, "keelbox ssh-config")) ||
				tc.enable && (!strings.Contains(msg, "previews.enabled: false") || !strings.Contains(msg, "keelbox apply devbox")) {
				t.Errorf("exit %d: %s", code, msg)
			}
		})
	}
}

func TestTunnelHintBeforeFirstSnapshot(t *testing.T) {
	oldBox, oldMode := onBox, installModePath
	t.Cleanup(func() { onBox, installModePath = oldBox, oldMode })
	onBox = func() (string, string, bool) { return "", "", false }
	installModePath = filepath.Join(t.TempDir(), "mode.json")
	if err := os.WriteFile(installModePath, []byte(`{"box":"work","agent":"coder","mode":"auto"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := tunnelHint(8080); !strings.HasSuffix(got, "ssh -N -L 8080:127.0.0.1:8080 work.keelbox") {
		t.Error(got)
	}
	oldSnap, oldPrev := snapshotPath, previewsStatusPath
	t.Cleanup(func() { snapshotPath, previewsStatusPath = oldSnap, oldPrev })
	snapshotPath, previewsStatusPath = installModePath+".snapshot", installModePath+".previews"
	var out bytes.Buffer
	if code := cmdExpose(t.Context(), options{}, []string{"8080"}, &out, &out); code != 1 ||
		!strings.Contains(out.String(), "keelbox apply work") || !strings.Contains(out.String(), "8080 work.keelbox") {
		t.Errorf("exit %d: %s", code, out.String())
	}
}

func TestExposeAfterDisablingPreviews(t *testing.T) {
	onBoxAs(t, "agent")
	// Disabling the module leaves the old previews status on disk.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	data := `{"status":1,"box":"devbox","agent":"agent","written":"` + now + `","previews_off":true}`
	if err := os.WriteFile(snapshotPath, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := cmdExpose(t.Context(), options{}, []string{"8080"}, &out, &out); code != 1 ||
		!strings.Contains(out.String(), "previews.enabled: true") || !strings.Contains(out.String(), "keelbox apply devbox") {
		t.Errorf("exit %d: %s", code, out.String())
	}
}

func TestExposeOnLaptop(t *testing.T) {
	oldSnap, oldPrev, oldMode := snapshotPath, previewsStatusPath, installModePath
	t.Cleanup(func() { snapshotPath, previewsStatusPath, installModePath = oldSnap, oldPrev, oldMode })
	dir := t.TempDir()
	snapshotPath, previewsStatusPath, installModePath = dir+"/status", dir+"/previews", dir+"/mode"
	var out bytes.Buffer
	if code := cmdExpose(t.Context(), options{}, []string{"3000"}, &out, &out); code != 1 || !strings.Contains(out.String(), "runs on the box") || !strings.Contains(out.String(), "keelbox ssh") || strings.Contains(out.String(), "previews.enabled") {
		t.Fatal(code, out.String())
	}
}
