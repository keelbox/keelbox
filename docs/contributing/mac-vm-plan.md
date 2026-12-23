# Create an Ubuntu box on an Apple silicon Mac

**Implementation plan for `feat/mac-vm`.** The VM provider is proposed.
Today an owner can create an Ubuntu VM by hand and
[set it up over SSH](../guides/adopting-a-box.md).

Start on an Apple silicon MacBook Pro. Prove the connection survives a full
apply and a cold VM start before building the wizard. Then implement the
provider and run the acceptance checks on that Mac. Repeat the unattended
boot check on a Mac mini when available.

## What the owner should be able to do

Choose **An Ubuntu VM on this Mac** in `keelbox up`, review the resources it
will use, then follow the usual account and sign-in steps. Close Terminal,
return to the same project, or join the guest's tmux session from a phone
over Tailscale. Projects live on the VM disk. Clone them inside the guest.
The Mac must stay awake for work to continue.

This example shows the proposed commands and config on a Mac with enough
spare memory and disk space.

```sh
keelbox up devbox --provider vm
keelbox attach devbox
keelbox stop devbox
keelbox start devbox
keelbox status devbox
```

```yaml
target:
  provider: vm
  vm:
    cpus: 4
    memory_gib: 8
    disk_gib: 64
    autostart: "off"
```

Keep `local` for running directly on Ubuntu. Start with an Ubuntu 24.04 LTS
arm64 guest. Leave Linux and Intel Mac hosts for follow-ups. Windows needs
its own client build and tests of VM creation, SSH and host access.
A second computer can reach the guest over SSH with its own key and the
guest's tailnet address. Only the Mac that owns the VM manages its power
and disk.

## 1. Prove the route on a disposable VM

Read [AGENTS.md](../../AGENTS.md), [adding a provider](add-a-provider.md)
and the [security model](../security-model.md). Check the Mac and build
both binaries from the same checkout. Run from the repository root with
mise and the Xcode command line tools available.

```sh
sw_vers
uname -m
sysctl -n kern.hv_support
limactl --version
mise install
mkdir -p dist/mac-vm
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 mise exec -- go build -trimpath -o dist/mac-vm/keelbox ./cmd/keelbox
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 mise exec -- go build -trimpath -o dist/mac-vm/keelbox-linux-arm64 ./cmd/keelbox
file dist/mac-vm/keelbox dist/mac-vm/keelbox-linux-arm64
dist/mac-vm/keelbox version
```

Expect `arm64`, hardware virtualisation available (`1`), a Mach-O client
and an ELF guest binary. Run `dist/mac-vm/keelbox` so
[`binaryFor`](../../internal/provider/ssh.go) finds the Linux sibling.
`make build` currently links `dist/keelbox` to a Linux binary.

Try [Lima](https://lima-vm.io/docs/installation/) 2.3 or later with
[VZ](https://lima-vm.io/docs/config/vmtype/vz/). If missing, show
`brew install lima` and the exact command to retry. Leave installation to
the owner. Check the installed version supports every required setting.

Use a fresh private directory for `LIMA_HOME`, a temporary `HOME` for the
keelbox client, test SSH keys and a unique `kb-*` name. Keep paths short enough
for Unix sockets. Check the resolved paths before creating anything.
Never apply locally on the Mac, reuse personal VMs or credentials, change
global Lima defaults or sweep by prefix. Clean up only this run's resources.

Start with this **partial** Lima template. Supply a verified Ubuntu arm64
cloud image and digest, explicit sizes and the account chosen below.

```yaml
vmType: vz
plain: true
networkOpts:
  hostLoopback: false
ssh:
  loadDotSSHPubKeys: false
  forwardAgent: false
propagateProxyEnv: false
```

Inspect the effective configuration before starting. [Plain mode](https://lima-vm.io/docs/config/plain/)
still allows static forwards, provisioning and a base user. Exclude extra
forwards, devices, mounts, host file copies and inherited overrides. Check
the [template defaults](https://github.com/lima-vm/lima/blob/v2.3.1/templates/default.yaml)
again on restart. Forward only guest SSH to the Mac, on `127.0.0.1`.

Use the existing SSH provider first. With the temporary home in effect,
generate a scratch config from the repository root.

```sh
dist/mac-vm/keelbox init "$HOME/kb-proof.yaml" --box kb-proof --provider ssh
```

Set [`target.ssh.host`](../reference/config.md#target) to `127.0.0.1` and
`target.ssh.port` to Lima's forwarded port. Use test paths for
`identity_file`, `known_hosts` and both accounts' public keys. Authorise
the test public key for the guest admin at creation. Check that SSH uses
the intended route and keys even with the Mac's own SSH config. Start
with `agents: []` and disable `runtime.gh`, `access.tailscale.enabled`
and `previews.enabled` together.

1. **How is the guest identified before upload?** Prefer a guest-generated
   public host key obtained through a trusted VM channel independent of SSH.
   Alternatively prove single-use injection and rotation per
   [ADR 0007](../adr/0007-host-key-pinning.md), including Lima's next boot.
   [Lima records the first key it sees](https://lima-vm.io/docs/usage/ssh/).
   Reading that file or running `limactl shell` over the same connection
   gives no independent verification. If automatic verification fails,
   require a separately checked fingerprint per
   [ADR 0099](../adr/0099-host-keys-vouched-for.md). Refuse an unverified
   unattended connection. Never suppress host-key checks.
2. **Can Lima still start the box after apply?** Try setting Lima's guest
   user to the configured admin with a normal Linux home. Audit the keys
   and sudo grants [cloud-init creates](https://github.com/lima-vm/lima/blob/v2.3.1/pkg/cidata/cidata.TEMPLATE.d/user-data)
   on every boot. Account for Lima's own login key, who holds it and how
   it is removed. Keep the agent separate. Verify that
   [default account locking](../../internal/modules/clouduser.go) stays on,
   no extra privileged account survives and a fresh admin login works.
3. **Where does SSH arrive?** Read the current endpoint from structured
   Lima output. Record what Ubuntu sees for both ends of the connection.
   Test guest reboot and complete Lima stop/start, then repeat with
   Tailscale and [SSH closure](../adr/0021-close-public-ssh.md). A Mac
   loopback forward can arrive on a guest network interface. Prove Lima's
   startup checks and the owner's recovery route still work after closure.
   Keep the tailnet proof intact. Never silently set `public_ssh: open`.

Once the guest is verified, run `plan`, apply twice and run `doctor`
against the scratch YAML. Expect the second apply to change nothing.
Repeat after stopping and starting the VM, updating the forwarded port
if it changed. If any check fails, fix the problem or compare another VM
backend before committing to Lima. Record the chosen route, alternatives
and observed limits in a new ADR with the implementation.

## 2. Implement in small, testable changes

### VM lifecycle

- Put `limactl` calls behind a small runner in `internal/provider/vm`.
  Use argument lists, bounded waits, cancellation and structured output.
  Keep the Go dependency set unchanged. Model create, inspect, start,
  graceful stop and delete separately from the cloud billing, firewall and
  snapshot operations in [cloud.go](../../internal/cli/cloud.go).
- Use a private Lima home under keelbox's control. Prove a persistent
  ownership marker on the instance containing `keelbox=true`, box name and
  a random instance ID. Match it against a durable private record on the
  Mac. Recheck before every mutation. Refuse missing or conflicting
  markers, replaced instances, symlinks and name collisions. A name or
  registry entry alone never authorises deletion.
- Under the box lock, save creation intent before invoking Lima. Reconcile
  interrupted creation against the actual instance and ID. Resume the same
  disk after a failed boot or apply. An unexpected missing disk requires
  investigation. Never silently replace it. Keep secrets out of progress
  records, output, arguments, environment and logs. Use file paths for secrets.

### Setup and everyday use

- Add strict `target.vm` validation, starter rendering and example config
  in [internal/config](../../internal/config/). Offer the choice only on
  supported Macs. Check the OS, architecture, virtualisation, Lima version,
  CPU, memory and free disk before creation. Start sizing from 2 vCPU and
  4 GiB for lighter use. Leave resources for macOS. Show disk growth,
  download, host changes and sleep implications before confirmation.
  Expose the same choices without a terminal. Reject unsupported hosts
  before saving an answer and discard stale VM choices on those hosts.
- Wire flags, help, completion, draft answers and resume through
  [up.go](../../internal/cli/up.go), `updraft.go`, `state.go` and
  [uprun.go](../../internal/cli/uprun.go). Handle `vm` explicitly, including
  the early return for a ready box. Prevent fall-through to local sudo
  or impact checks.
  Preserve [exit codes and resumability](../adr/0025-keelbox-up.md).
  Missing answers exit 2 before changes. A required human step exits 3.
- Reuse `applyBox`, `bootstrapApply` where needed, `runSSH` and `ShipConfig`.
  Only the guest receives a local target. Resolve the Mac's current
  `127.0.0.1:PORT` separately from guest and tailnet port 22. Check
  [reach.go](../../internal/cli/reach.go) and `internal/config/reach.go`,
  which can inherit the forwarded port. Bind pins to the verified instance
  across port changes. Test two boxes swapping ports and a wrong key.
- Share endpoint resolution across `runProvider`, `boxShell`, `ssh --`,
  `status --all`, `ssh-config`, reboot and destroy checks. Keep `ls` offline.
  Refresh SSH aliases when endpoints change. A second device uses an SSH
  target, never the Mac's loopback address or local ownership record.
  Keep vendor login on the user's terminal.

### Power, deletion and unattended use

| Operation | Expected behaviour |
|---|---|
| `up` / `create` | `up` resumes setup or starts a stopped managed VM. Explicit `create` refuses an existing instance. |
| `plan`, `status`, `doctor`, `attach` | Do not boot a stopped VM. Report its state and give `keelbox start devbox` for this example. |
| `stop` / `start` | Idempotent. Warn before interrupting work. Keep the disk, verify the endpoint and keys on return. |
| `reboot` | Restart Ubuntu only. Wait for verified access. |
| `resize` | Confirm downtime. Change CPU and memory while stopped, update the YAML after success and verify on next boot. Preserve prior power state. Refuse disk shrink. Offer growth only after testing the guest filesystem. |
| `park` / `resume` | Keep cloud semantics. Point VM owners to `stop` / `start`. |
| `forget` | Explain how to recover management first. Leave the VM and its disk alone. |
| `destroy` | Preserve [work checks](../adr/0064-work-on-the-box.md), typed confirmation, sign-out and revocation guidance. `--yes` alone never discards unchecked work, including on a stopped VM. Unregister managed autostart, delete only the verified instance and remove its pins after confirming deletion. |

Make [autostart](https://lima-vm.io/docs/usage/autostart/) opt-in with
`off`, `login` and `boot`. Boot installs a system LaunchDaemon and needs the owner's
approval. Check its user, Lima home and executable, manual stop behaviour
and removal. Explain [FileVault unlock](https://support.apple.com/en-gb/guide/deployment/dep82064ec40/web)
and sleep. Leave Mac power settings, Remote Login and FileVault unchanged.

## 3. Acceptance checks

Add fake-runner and wizard tests runnable on Linux. Cover unsupported hosts,
invalid sizes, malformed output, stale drafts, no to review, interrupted
setup, timeouts, concurrent runs, ownership mismatch, pin mismatch, failure
partway through deletion and retry. Check existing providers still work.

Add an opt-in `make e2e-mac-vm` using both builds above. The current
[e2e build helper](../../test/e2e/e2e_test.go) builds a Linux client.
Keep real VM creation out of `make check`. Test with disposable keys and
`--agents none --gh=false --tailscale=false --skip-sign-in` first.

- [ ] Create, apply twice, doctor, status, SSH as both users, attach,
      detach, reattach. A project file survives guest reboot and cold
      stop/start. A second VM and unrelated Lima instance remain untouched.
- [ ] Verify no host home, agent socket, host Docker socket or forwarded
      guest dev server. Test rootless Docker and the agent's limits.
      Confirm a temporary listener on Mac loopback works from the Mac and
      fails from the guest via the [Lima gateway](https://lima-vm.io/docs/config/network/user/).
      Document that outbound access including LAN addresses can remain.
- [ ] Interrupt after creation and during apply. Resume with `up`. Check
      a changed port, refused key, stopped status, resize, dirty project,
      declined destroy and eventual cleanup of owned resources only.
- [ ] With the owner, test normal Claude Code and Codex sign-in, Tailscale,
      a second device, previews, sleep/wake and recovery after SSH closure.
      Never capture the login session. Test host restart only with owner
      agreement. Record which boot and FileVault cases remain untested.

Run [the repository checks](testing.md), including `make check` before
each commit and `make test-install`. For Docker, sshd, tmux environment or
agent network changes add sim and `test/e2e/features_test.go` coverage and
run the Linux LXD suite. Update help, references, guides, security model,
primer and scope with each behaviour change. Replace this plan with the
lasting contributor instructions and ADR before merge. Report versions,
tests, outstanding limits and cleanup without personal paths or transcripts.
