package vm

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/keelbox/keelbox/internal/durable"
	"github.com/keelbox/keelbox/internal/provider"
	"github.com/keelbox/keelbox/internal/runlock"
)

// What keelbox fetches for a VM: Lima's limactl, kept in Dir, and the
// Ubuntu image, kept in Cache. Both are pinned in the release manifest and
// checked against its SHA-256 before they are used.

func (v *VMs) platform() string { return v.OS + "-" + v.Arch }

// Progress is told how much of a download is here, and with no total what it
// waits for.
type Progress func(what string, done, total int64)

func (v *VMs) limactl() string {
	// keelbox 0.6.0 writes the Mac binary to limactl even on Linux.
	if v.OS == "linux" {
		return filepath.Join(v.Dir, "limactl-linux")
	}
	return filepath.Join(v.Dir, "limactl")
}

// limaStamp holds the checksum of the release limactl was taken from. On
// Linux a second line holds the extracted file's own, so replacing just the
// executable shows. A Mac keeps the one line keelbox 0.6.0 reads.
func (v *VMs) limaStamp() string { return v.limactl() + ".sha256" }

func (v *VMs) imagePath() string {
	return filepath.Join(v.Cache, filepath.Base(v.Pins.UbuntuImageURL(v.Arch))+"-"+v.Pins.UbuntuImage.Version)
}

// Missing says what Create would download, such as "Lima 2.3.1".
func (v *VMs) Missing() []string {
	var out []string
	if !v.limaCurrent() {
		out = append(out, "Lima "+v.Pins.Lima.Version)
	}
	if _, err := os.Stat(v.imagePath()); err != nil {
		out = append(out, "Ubuntu "+v.Pins.UbuntuImage.Ubuntu)
	}
	return out
}

func (v *VMs) limaCurrent() bool {
	release := v.installedLima()
	return release != "" && release == v.Pins.Lima.SHA256[v.platform()]
}

// installedLima returns the archive checksum of an intact installation.
func (v *VMs) installedLima() string {
	if fi, err := os.Lstat(v.limactl()); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	if _, err := exec.LookPath(v.limactl()); err != nil {
		return ""
	}
	stamp, err := os.ReadFile(v.limaStamp())
	if err != nil {
		return ""
	}
	release, installed, ok := strings.Cut(strings.TrimSpace(string(stamp)), "\n")
	if len(release) != sha256.Size*2 {
		return ""
	}
	if !ok && v.OS == "darwin" {
		return release
	}
	if got, err := fileSum(v.limactl()); err != nil || got != installed {
		return ""
	}
	return release
}

// ensureLima fetches limactl unless the pinned one is there. The path stays
// the same across versions, because a login item names it.
func (v *VMs) ensureLima(ctx context.Context) error {
	return v.fetchLima(ctx, v.limaCurrent)
}

// UpgradeLima fetches the pinned Lima if it can. Without a network, or while
// another keelbox fetches it, the one that is here will do.
func (v *VMs) UpgradeLima(ctx context.Context) {
	if v.limaCurrent() {
		return
	}
	lock, err := v.lockLima(0)
	if err != nil {
		return
	}
	defer lock.Unlock()
	if !v.limaCurrent() {
		_ = v.installLima(ctx)
	}
}

func (v *VMs) lockLima(wait time.Duration) (*runlock.Lock, error) {
	if err := os.MkdirAll(v.Dir, 0o700); err != nil {
		return nil, err
	}
	// Keep the lock file even after the last VM goes. A waiter can
	// already have it open when a new command opens it by name.
	return runlock.Own(filepath.Join(v.Dir, "lima.lock"), wait)
}

// Lock only for a download. Another command may have installed Lima by
// the time we get the lock. After ENOEXEC no stamp suffices (ready is nil).
func (v *VMs) fetchLima(ctx context.Context, ready func() bool) error {
	if ready != nil && ready() {
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		lock, err := v.lockLima(time.Second)
		if errors.Is(err, runlock.ErrBusy) {
			if v.Progress != nil {
				v.Progress("another keelbox to install Lima", 0, 0)
			}
			continue
		}
		if err != nil {
			return err
		}
		defer lock.Unlock()
		break
	}
	if ready != nil && ready() {
		return nil
	}
	return v.installLima(ctx)
}

// installLima needs the lock.
func (v *VMs) installLima(ctx context.Context) error {
	release := v.Pins.Lima.SHA256[v.platform()]
	if release == "" {
		return fmt.Errorf("no Lima pin for %s. Use Apple silicon or native amd64 or arm64 Linux", v.platform())
	}
	tgz := filepath.Join(v.Cache, filepath.Base(v.Pins.LimaURL(v.platform())))
	if err := v.download(ctx, "Lima "+v.Pins.Lima.Version, v.Pins.LimaURL(v.platform()), release, tgz); err != nil {
		return err
	}
	defer os.Remove(tgz)
	digest := sha256.New()
	if err := extract(tgz, "bin/limactl", v.limactl(), digest); err != nil {
		return fmt.Errorf("unpack Lima: %w", err)
	}
	stamp := release + "\n"
	if v.OS == "linux" {
		stamp += fmt.Sprintf("%x\n", digest.Sum(nil))
	}
	return durable.WriteFile(v.limaStamp(), []byte(stamp), 0o600)
}

// anyLima makes sure there is a limactl to run. An older one will do to
// look at a VM or stop it, so that needs no network.
func (v *VMs) anyLima(ctx context.Context) error {
	return v.fetchLima(ctx, func() bool { return v.installedLima() != "" })
}

// ensureImage returns the Ubuntu image's path, fetched if it is not there.
func (v *VMs) ensureImage(ctx context.Context) (string, error) {
	path := v.imagePath()
	i := v.Pins.UbuntuImage
	if err := v.download(ctx, "Ubuntu "+i.Ubuntu, v.Pins.UbuntuImageURL(v.Arch), i.SHA256[v.Arch], path); err != nil {
		return "", err
	}
	return path, v.dropImages(path)
}

// dropImages removes the images in the cache other than keep.
func (v *VMs) dropImages(keep string) error {
	images, err := filepath.Glob(filepath.Join(v.Cache, "ubuntu-*-cloudimg-"+v.Arch+".img-*"))
	for _, path := range images {
		if path != keep {
			err = errors.Join(err, os.Remove(path))
		}
	}
	return err
}

// extract writes one executable out of a release's tarball.
func extract(tgz, name, dest string, digest io.Writer) error {
	f, err := os.Open(tgz)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if strings.TrimPrefix(h.Name, "./") == name && h.Typeflag == tar.TypeReg {
			return durable.Write(dest, 0o700, func(out *os.File) error {
				_, err := io.Copy(io.MultiWriter(out, digest), tr) //nolint:gosec // G110: the tarball matched its pinned checksum
				return err
			})
		}
	}
}

// ErrDownloading means another command is fetching the same file.
var ErrDownloading = errors.New("another keelbox is downloading")

// stall is how long a download may go without a byte.
const stall = time.Minute

// download makes dest hold what url serves, once its SHA-256 is sum. A
// download that was cut off goes on from where it stopped.
func (v *VMs) download(ctx context.Context, what, url, sum, dest string) error {
	if got, err := fileSum(dest); err == nil && got == sum {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	part := dest + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("%w %s", ErrDownloading, what)
		}
		return err
	}
	if err := v.fetch(ctx, what, url, f); err != nil {
		return fmt.Errorf("download %s from %s: %w. Run the same command again to carry on from there", what, url, err)
	}
	got, err := fileSum(part)
	if err != nil {
		return err
	}
	if got != sum {
		_ = os.Remove(part)
		return fmt.Errorf("%s from %s has SHA-256 %s, and keelbox expects %s; nothing was installed. Run the same command again, and report it if it repeats", what, url, got, sum)
	}
	return durable.Rename(part, dest)
}

func (v *VMs) fetch(ctx context.Context, what, url string, f *os.File) error {
	have, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(stall, func() { cancel(fmt.Errorf("nothing arrived for %s", stall)) })
	defer idle.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := v.HTTP.Do(req)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return fmt.Errorf("%w. %s", err, provider.DownloadHint)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusProxyAuthRequired, http.StatusForbidden:
		return fmt.Errorf("HTTP %s. %s", resp.Status, provider.DownloadHint)
	case http.StatusPartialContent:
	case http.StatusRequestedRangeNotSatisfiable:
		return nil // all of it is here already; the checksum decides
	case http.StatusOK:
		have = 0
		if err := f.Truncate(0); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
	default:
		return fmt.Errorf("HTTP %s", resp.Status)
	}
	total := have + resp.ContentLength
	buf := make([]byte, 256<<10)
	for {
		n, err := resp.Body.Read(buf)
		idle.Reset(stall)
		if _, werr := f.Write(buf[:n]); werr != nil {
			return werr
		}
		have += int64(n)
		if v.Progress != nil {
			v.Progress(what, have, total)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return cmp.Or(context.Cause(ctx), err)
		}
	}
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
