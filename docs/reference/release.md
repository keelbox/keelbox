# Releases and the release manifest

```sh
keelbox version
```

```text
keelbox v0.1.0 6ba3787cc462 2026-11-21 (release 2026.11.4, go1.27.3, linux/amd64)
```

The keelbox binary `v0.1.0` installs the tools tested together in release manifest `2026.11.4`.

## The stable channel

`https://get.keelbox.dev/stable.json` is the channel index. It names the current stable version, the release host that serves it, and the checksums of every published release:

```json
{
  "channel": "stable",
  "version": "v0.1.0",
  "releases": "https://github.com/keelbox/releases/releases/download",
  "binaries": {
    "linux-amd64": {
      "url": "https://github.com/keelbox/releases/releases/download/v0.1.0/keelbox-linux-amd64",
      "sha256": "..."
    }
  },
  "checksums": {
    "v0.1.0/linux-amd64": "..."
  }
}
```

`checksums` keeps every release, so an older keelbox can still check its own box binary against the index.

`security`, when present, lists security problems and the release that fixes each:

```json
"security": [
  {"since": "v0.1.0", "fixed": "v0.1.1", "summary": "One line on the problem.", "url": "https://keelbox.dev/security/..."}
]
```

`since` is the first release affected; without it, every release before `fixed` is. keelbox shows a notice only when its versions are releases, its summary is one printable line of at most 200 characters, and its URL is on `https://keelbox.dev/` or `https://github.com/keelbox/`.

`releases` must name one of two release hosts; clients refuse any other:

- `https://github.com/keelbox/releases/releases/download`
- `https://github.com/keelbox/keelbox/releases/download`

Each release at `<releases>/<version>/` has:

| Asset | Content |
|---|---|
| `keelbox-{linux,darwin}-{amd64,arm64}` | Static binaries, no archive. |
| `keelbox-*.spdx.json` | An SPDX SBOM per binary. |
| `install.sh` | The installer, the same file get.keelbox.dev serves. |
| `SHA256SUMS` | Checksums of every binary, SBOM and `install.sh`. |
| `SHA256SUMS.sig` | A raw Ed25519 signature by the keelbox release key over the line `keelbox-release <version>` followed by `SHA256SUMS`, so one release's file cannot pass as another's. |
| `SHA256SUMS.sshsig` | The same key's signature in `ssh-keygen -Y` form, namespace `keelbox-release`, for machines whose openssl lacks Ed25519. |
| `SHA256SUMS.sigstore.json` | A keyless cosign bundle for `SHA256SUMS`, signed by the GitHub Actions identity `https://github.com/keelbox/keelbox/.github/workflows/release.yml@refs/heads/main`. Optional for clients. |
| `stable.json` | The channel index for this release. |

Both keelbox and `install.sh` accept any built-in release key.

Stable is the only channel. A box never reads it: keelbox on a box changes only at an apply or `keelbox rollback`. keelbox on your computer reads it at `self-update`, `update`, when it downloads a box binary, and for the [update check](../guides/upgrades.md#the-update-check).

## Installing and updating keelbox

```sh
curl -fsSL https://get.keelbox.dev -o install.sh && less install.sh && sh install.sh
curl -fsSL https://get.keelbox.dev | sh                      # latest stable, to ~/.local/bin
curl -fsSL https://get.keelbox.dev | sudo sh -s -- --version vX.Y.Z --prefix /usr/local
curl -fsSL https://get.keelbox.dev | sh -s -- up             # on the machine to set up
```

See [install keelbox](../guides/installing.md) for the files the POSIX installer writes and how to remove them.

### What the installer verifies

The installer puts nothing in place unless these pass:

| Check | How |
|---|---|
| The release host | The channel index must name one of keelbox's two release hosts. Downloads come from that host only. |
| The release key signature | `SHA256SUMS` must be signed by a release key the installer carries. It checks `SHA256SUMS.sig` with OpenSSL 3, or `SHA256SUMS.sshsig` with `ssh-keygen` from OpenSSH 8.1 or later. With neither tool it stops and names what to install. |
| The checksums | The binary's SHA-256 must match `SHA256SUMS`, and `SHA256SUMS` must agree with the index's checksum for that version and platform. |
| HTTPS | An HTTPS download may redirect only to HTTPS, with curl or wget. |

With `cosign` installed, the installer also verifies the Sigstore bundle against the signer identity above and stops on a mismatch. A `cosign` that does not run gets a warning.

### What the installer does

1. Reads `stable.json` for the version and release host.
2. Unless that version is already installed, downloads `SHA256SUMS`, its signature and this platform's binary, and runs the checks above. Under Rosetta it takes the native arm64 binary.
3. Installs the binary, without sudo.
4. Writes shell completion for bash, zsh and fish where they are installed.
5. Prints the line that puts the install directory on `PATH` when it is not there, and on a terminal offers to add it to the login shell's file.
6. Where Claude Code or Codex is set up, asks whether to add keelbox's skill for them. Without a terminal, or with `--no-modify-path`, it prints `keelbox agent-skill install` instead.
7. Without `up`, prints what to delete to remove keelbox. With `up`, runs `keelbox up` with the arguments after it, reading from the terminal even when the script came through a pipe.

| Option or variable | Effect |
|---|---|
| `--version vX.Y.Z` | Install that release. |
| `--prefix DIR` | The binary in `DIR/bin`, completion under `DIR/share`. |
| `--dir DIR` | The binary in `DIR`. Not with `--prefix`. |
| `--no-modify-path` | Print the `PATH` line; never offer to add it. |
| `up [flags]` | Run `keelbox up` once installed. |
| `KEELBOX_VERSION`, `KEELBOX_INSTALL_DIR` | Defaults for `--version` and `--dir`. |
| `KEELBOX_INDEX_URL` | Another HTTPS channel index, for a mirror. The release host it names must still be one of keelbox's. The binaries have no mirror option. |
| `--test` | For keelbox's own development only. Only with it are `KEELBOX_RELEASE_URL`, `KEELBOX_TEST_RELEASE_KEYS` and a plain HTTP index honoured, with a warning; without it, setting them stops the install. |

### Verifying a download by hand

Release candidate (OpenSSH 8.1+). Start in an empty directory. Use `arm64` for Apple silicon VMs, `amd64` for x86-64 boxes.

```sh
(
  set -e
  v=$(keelbox version | awk '$1 == "keelbox" {print $2; exit}')
  arch=arm64
  file=keelbox-linux-$arch
  b=https://github.com/keelbox/keelbox/releases/download/$v
  for asset in SHA256SUMS SHA256SUMS.sshsig "$file"; do
    curl --proto '=https' -fsSLO "$b/$asset"
  done
  printf '%s\n' 'keelbox-release namespaces="keelbox-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINz4QTjDO5ApRe46EVbxBWTVZkz6mtN5YYHYCgxv6E8Y' > allowed_signers
  { printf 'keelbox-release %s\n' "$v"; cat SHA256SUMS; } > signed
  ssh-keygen -Y verify -n keelbox-release -I keelbox-release -f allowed_signers -s SHA256SUMS.sshsig < signed
  grep "  ${file}$" SHA256SUMS | shasum -a 256 -c -
)
```

After a good signature and `OK`, put the binary beside `keelbox`. Candidates appear only on [keelbox/keelbox](https://github.com/keelbox/keelbox/releases).

Stable Linux amd64 with OpenSSL 3. Save [the key](../../internal/release/keys/keelbox-release-1.pem) as `keelbox-release.pem`.

```sh
v=vX.Y.Z; b=https://github.com/keelbox/releases/releases/download/$v
curl -fsSLO $b/SHA256SUMS -O $b/SHA256SUMS.sig -O $b/keelbox-linux-amd64
{ printf 'keelbox-release %s\n' "$v"; cat SHA256SUMS; } > signed
openssl pkeyutl -verify -pubin -inkey keelbox-release.pem -rawin -in signed -sigfile SHA256SUMS.sig
sha256sum --check --ignore-missing SHA256SUMS
```

For stable also compare with `checksums` in `https://get.keelbox.dev/stable.json`.

### keelbox self-update

`keelbox self-update` replaces the running binary with the version `stable.json` names. The download passes the same checks as the box binary below, and the new binary must run `version` before it is renamed into place. Self-update does not check the cosign bundle.

It refuses an older version without `--allow-downgrade`, since older releases carry valid signatures too.

## The binary uploaded to the box

For every target except `local`, keelbox uploads the first matching Linux binary in this order.

1. `--binary PATH` where supported.
2. Itself, when built for Linux and the box's CPU.
3. `keelbox-linux-<arch>` beside itself, from the same clean commit for the target CPU. A release skips other builds with a note. Development builds take any file.
4. The cache, `<user cache dir>/keelbox/X.Y.Z/keelbox-linux-<arch>`.
5. A download of this version from an allowed release host, then cached.

A download is accepted only if `SHA256SUMS` carries a release key signature and the binary matches both `SHA256SUMS` and the index's `checksums`. The user cache directory is `~/Library/Caches` on macOS, and `$XDG_CACHE_HOME` or `~/.cache` on Linux.

[Fetch and check](#verifying-a-download-by-hand) candidates manually.

A development build (`version` shows a git description or `dev`) never downloads. Run `make build` and put `dist/keelbox-linux-<arch>` beside `keelbox`. The box runs the keelbox version that applied it, so `apply` uses the manifest `plan` showed.

## Release manifest

[`internal/manifest/stable.yaml`](../../internal/manifest/stable.yaml), built into the binary, holds every tool version, checksum and key fingerprint keelbox installs from.

| Key | Pinning | What apply does |
|---|---|---|
| `release` | | Recorded in the logbook at every apply, and compared by the downgrade guard. |
| `os.ubuntu`, `os.arch` | | The supported platforms: Ubuntu 24.04 and 26.04, amd64 and arm64. apply refuses any other. |
| `docker.series`, `docker.gpg_fingerprint` | series | Apt pins Docker Engine and CLI to the series. Both get the same version. The sole primary key must match. |
| `tailscale.gpg_fingerprint`, `github_cli.gpg_fingerprint`, `github_cli.previous_gpg_fingerprint` | key | Tailscale requires its sole primary. [GitHub CLI](https://github.com/cli/cli/blob/trunk/docs/install_linux.md) requires its current primary and allows only the listed previous one alongside it. |
| `mise.version`, `mise.sha256` | exact | Installs that mise, checked against the SHA-256 for the box's architecture. |
| `antigravity.version`, `antigravity.sha512`, `opencode.version`, `opencode.sha256` | first install | Checks the Linux archives. |
| `node`, `pnpm` | exact | Installed through mise for the agent. |
| `caddy.version`, `caddy.sha512` | exact | Installs that Caddy for previews from the release tarball, checked against the SHA-512. |
| `restic.version`, `restic.sha256` | exact | Installs that restic for backups, checked against the SHA-256. |
| `tmux.resurrect`, `tmux.continuum` | exact | Only Resurrect is installed. |
| `lima`, `ubuntu_image` | exact | Lima per host platform, Ubuntu per guest CPU. |

Only the [release check](../maintaining.md#release) reads `# pin-waiver:` comments. Each gives the `pin`, current or proposed `version` and `reason`. The `expires` date is inclusive in UTC and at most 30 days ahead. The optional `advisories` list holds the waived IDs or `[node]`.

Apply upgrades or downgrades to each exact pin. Claude Code and Codex use vendor installers. Each CLI [handles updates](../guides/upgrades.md#the-agent-clis).

See [how downloads are checked](../security-model.md#tampered-downloads).

## Updates between applies

unattended-upgrades installs updates from the Tailscale, Docker and GitHub CLI repositories along with Ubuntu's, for each feature that is on. It runs once a day, between 06:00 and 07:00 in the box's timezone, or soon after boot if the box was off then; after `keelbox resume` it can overlap the apply.

- **Docker Engine stays in the manifest's series.** `/etc/apt/preferences.d/keelbox-docker` means apt's upgrades and unattended-upgrades take the newest `5:SERIES.*` and nothing else; apply moves it with the series. containerd, Buildx and Compose take Docker's newest.
- **A Docker update restarts the system daemon**, stopping its containers. Those with a restart policy come back, as after a reboot. Give one a policy with `sudo docker update --restart unless-stopped NAME`. The agent's rootless Docker runs on until it restarts.
- **A Tailscale update restarts tailscaled.** The box leaves the tailnet for seconds and returns with its address and sign-in. A new connection then fails; an open SSH session is expected to wait.

To keep a package where it is, hold it as the admin: `sudo apt-mark hold tailscale`.
