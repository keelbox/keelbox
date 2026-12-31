# Commands and flags

```sh
keelbox help
keelbox COMMAND --help
```

Each command's help appears first. Examples use `acme`.

<!-- keelbox help: begin -->
```text
keelbox: sets up Ubuntu machines for AI coding agents.

Usage: keelbox COMMAND [box] [flags]

Set up:
  up [box]                  set up a box step by step; run it again to continue
  ls                        list your boxes and how far each is set up (also: boxes)
  agent-skill install|remove
      teach Claude Code and Codex on this computer to use keelbox
  init [path]               write a commented config to edit by hand
  create [box]              create the box's cloud server or its VM on this computer, then apply
  resize [box]              change the size of the box's cloud server or VM
  pool [GIB|off|idle BOX [MINUTES]|awake BOX]
      show local VMs or set their shared memory budget
  start [box]               start the box's VM on this computer
  stop [box]                shut the box's VM on this computer down; its disk is kept
  park [box]                stop paying for the server while the box is not needed; the disk is kept
  resume [box]              bring a parked box back on a new server, from its snapshot
  destroy [box]             delete the cloud server or the VM keelbox created, with its disk
  uninstall <box>           remove keelbox from a machine you keep
  forget <box>              stop managing a box from here; the machine is not touched

Use:
  attach [box]              open the agent's tmux session
  ssh [box] [-- command]    open a shell on the box as the agent, or run one command
  keys [box]                list, add or remove SSH keys on a box
  invite [BOX...]           give another computer access to your boxes
  join [CODE]               add boxes with a code from keelbox invite
  export BOX [FILE]         write a box file for another computer
  import FILE               add a box from another computer
  ssh-config                let ssh, scp and editors reach each box as BOX.keelbox
  sessions [box]            list the agent's tmux sessions
  bring BOX [DIR]           copy a project and uncommitted work to a new directory on the box
  settings [box]            bring Claude Code and Codex settings to the box
  skills [box]              copy skills from this computer to the agent on the box
  login [box] [sign-in]     sign in to Tailscale, the agent CLIs and GitHub
  expose <port>             on the box: publish a dev server on the tailnet
  report <title>            on the box: save a keelbox problem as a draft for the owner
  install <package>...      on the box: get Ubuntu packages installed, without sudo

Maintain:
  network [box]             show or change which networks the box can reach
  plan [box]                show what apply would change; changes nothing
  apply [box]               converge the box to its config; repeat any time
  doctor [box]              check the box works; exit 1 on any failure
  status [box]              short summary of the box
  reports [box]             read the keelbox reports the agent saved, and send one yourself
  requests [box]            list the packages the agent asked for that wait for you
  approve [box] [id]        let a package request of the agent's be installed
  deny [box] <id>           turn down a package request of the agent's
  notify test [box]         send a test message on each notification channel
  update [box]              update keelbox on this computer, then the box, in one command
  add [box] [what]          add an agent CLI or a tool to a box that is set up
  rollback [box]            re-apply with the keelbox the box ran before
  reboot [box]              restart the box now and wait until it is back
  backup [box]              back up the box now with restic
  restore [snapshot] [box]  restore a snapshot into a new directory

This computer:
  forget-token [box]        remove the Hetzner token from the credential store
  completion <shell>        print shell completion for bash, zsh or fish
  self-update               update keelbox to the current stable release
  version                   print versions (also: -v, --version)

[box] is a box name from ~/.config/keelbox/boxes/ or a config file path. Left out:
/etc/keelbox/keelbox.yaml on a box, else ./keelbox.yaml, else the only box in
~/.config/keelbox/boxes/; with several, keelbox asks which. Flags go after the command.

Exit codes: 0 done; 1 failed; 2 usage, config, or an answer missing without a terminal, with nothing
changed; 3 a step only you can do; 4 an apply carries on on the box; 130 Ctrl-C. ssh BOX -- CMD
exits with the command's code, or 255 when ssh did not log in.

keelbox COMMAND --help shows a command's flags and examples.
Docs: https://keelbox.dev/docs
```
<!-- keelbox help: end -->

Unsupported flags get a suggestion and exit 2. All commands accept `--yes` and `--verbose`.

## Conventions

- When asked `Which box?`, press Enter for the last used or first created. Without a terminal, keelbox lists the choices and exits 2.
- Quote config paths with spaces, as in `keelbox start 'my box.yaml'`.
- Config errors list each problem and key path (exit 2).
- The agent may run `expose`, `install`, `network`, `report`, `status`, `version`, `init` and `completion`. Others name the required account.

The [config](config.md#target) sets where commands run.

| `target.provider` | Where the command runs |
|---|---|
| `local` | Here, with `sudo` when needed. |
| `ssh` | On `target.ssh.host` with `sudo -n`. `keys` and `bring` upload only the binary. |
| `vm` | In Ubuntu over SSH. Only [the host](../guides/mac-vm.md) manages the VM. |
| `hetzner` | Find the server by box name through the Hetzner API, then use SSH. |
| `aws`, `digitalocean`, `gcp` | Check sign-in and find the server with the AWS CLI, doctl or gcloud, then use SSH. |

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success. `plan` exits 0 with or without changes. |
| 1 | Command failed or confirmation declined. |
| 2 | Usage error, invalid config or missing answer. Nothing changed. |
| 3 | `up` stops at a step only you can do and prints how to continue. On the box, `install` awaits `keelbox approve`. |
| 4 | Apply continues on the box. `apply`, `up`, `create`, `resize`, `resume` or interactive `status` prints how to follow it again. |
| 44 | Another `bring` is running. Retry later. |
| 130 | Ctrl-C. At a question nothing has changed. During `apply` or `up` the current step finishes first. |

Remote commands pass through the box's exit code. SSH failures exit 1. `attach` and `ssh` map 255 to 1. `ssh BOX -- CMD` preserves 255 and also returns it on login failure.

Scripts and CI: [without the wizard](../guides/automation.md#exit-codes).

## Commands

### up

<!-- keelbox up --help: begin -->
```text
keelbox up [box]: set up a box step by step; run it again to continue.
Asks where the box runs, sets it up, offers each vendor's sign-in on your terminal
and prints how to reach it. Answers are kept until the box's config is written, so
a check that fails asks nothing twice. Without a terminal, a new box needs --provider,
--outbound and --yes. For a first SSH connection, pass --host-key. For commits, pass
--git-name and --git-email.
Local setup installs a missing OpenSSH Server with keys only. An existing
server keeps its login settings until an admin applies over SSH.

Examples:
  keelbox up         ask, then set it up; on this machine, asks for sudo
  keelbox up devbox  continue devbox where it stopped
  keelbox up nas --provider ssh --host 192.168.1.20 --ssh-user ubuntu --host-key SHA256:... --outbound internet-only --yes

Flags:
  --provider WHERE          ssh (an existing server), local (this machine), vm (an Ubuntu VM on this
                            computer), hetzner, aws, digitalocean or gcp (a new server) or
                            cloud-init (one you create from the printed cloud-config)
  --name NAME               the box name (or give it as the argument)
  --yes                     Confirm the plan. Choose outbound access and approve existing accounts
                            separately.
  --host ADDRESS            ssh, cloud-init: the server's address; without --provider, ssh
  --ssh-user NAME           ssh: the account your key logs in as now (default root)
  --host-key FPR            ssh: the server's SHA256 host key fingerprint, pinned at first
                            connection
  --no-host-key             cloud-init: leave the single-use host key out of the cloud-config
  --size TYPE               hetzner: the server type; aws: the Lightsail bundle; digitalocean: the
                            Droplet size (default: the cheapest with 2 vCPU and 4 GB); gcp: the
                            machine type (default e2-medium)
  --location NAME           hetzner: the location (default fsn1); aws: the region (default: the AWS
                            CLI's own); digitalocean: the region; gcp: the zone (default: gcloud's
                            own)
  --profile NAME            aws: the AWS CLI profile whose sign-in keelbox uses (default: the CLI's
                            own default)
  --doctl-context NAME      digitalocean: the doctl context whose sign-in keelbox uses (default:
                            doctl's current one)
  --gcp-project ID          gcp: the Google Cloud project the server is created in (default:
                            gcloud's own)
  --token-file PATH         hetzner: a mode 600 file with the API token, written to the config
                            instead of storing the token
  --hcloud-context NAME     hetzner: read the API token from this context of the hcloud CLI each
                            time; keelbox keeps no copy
  --cpus N                  vm: its CPUs (default half the host's, 2 to 4)
  --memory GB               vm: its memory (default a quarter of the host's, 4 to 8)
  --disk GB                 vm: the most its disk grows to (default 64)
  --autostart WHEN          vm: off (default) or login (macOS login or Linux systemd user manager
                            startup)
  --ssh-key PATH            your SSH key (default ~/.ssh/id_ed25519, id_ecdsa or id_rsa)
  --setup MODE              Choose everything (default) or basics. Both include accounts, SSH keys,
                            firewall, updates, agents, tmux and the hourly check. Choose Tailscale
                            separately.
  --agents LIST             comma-separated names (claude-code, codex, antigravity, opencode) or
                            none. Default: claude-code,codex
  --agent-permissions MODE  what the agent may change: auto (default; it installs Ubuntu packages
                            with keelbox install), manual (it asks first) or full (sudo)
  --auto-reboot WHEN        Choose nightly (01:00 to 06:00 on the box once idle), weekly (Sunday
                            night) or never (run keelbox reboot). Everything defaults to nightly and
                            basics to never.
  --remote-control          run Claude Code Remote Control for the Claude app
  --gh=false                leave out the GitHub CLI and its sign-in
  --git-name NAME           the name on the agent's git commits; with --git-email (asked on a
                            terminal, offering this computer's)
  --git-email ADDRESS       the email on the agent's git commits
  --tailscale=false         skip Tailscale (a VM is then reachable only from its host)
  --public-ssh MODE         Choose auto, lan (the default on a LAN), open or closed. Existing UFW
                            restrictions still apply.
  --outbound MODE           Choose internet-only or open for a new box. To change it later, use
                            keelbox network.
  --lan-ports LIST          ssh, local: services found listening to keep open to the LAN: all, none,
                            or known services and ports such as unifi,8081
  --limits PCT              ssh, local: cap the agent's CPU and memory at PCT, such as 75%, or none
                            (default 75% where other services run)
  --skip-sign-in            finish without the sign-ins; keelbox login BOX does them later
  --adopt                   ssh, local: accept * changes and allow changes to local grants,
                            excluding account reuse
  --verbose                 print every step and every command run on the box, instead of the
                            progress view
```
<!-- keelbox up --help: end -->

See [your first box](../getting-started.md).

- Include custom ports in `--host example.org:2222`. At SSH or local Review, type `plan` to see every step.
- Answers stay in `~/.config/keelbox/up-draft.json` until `up` writes `~/.config/keelbox/boxes/<box>.yaml`.
- `keelbox up acme` resumes setup or repeats the closing screen.
- **Just the basics** (`--setup basics`) leaves swap alone and omits developer tools, session recovery, automatic restarts, Remote Control, previews, the primer and reports. Tailscale stays separate. You can still set `--auto-reboot`. Backups and notifications need configuration with either choice.
- **The internet only** comes first. `up` saves the choice in `host.firewall.outbound`. Omit `--outbound` on resume or repeat the same value. Change it with `keelbox network acme --open` or `keelbox network acme --internet-only`.
- Setup flags leave an existing config alone. Use `keelbox resize acme` for size, `keelbox start acme` after editing `target.vm.autostart`, and `keelbox apply acme` for changes on the box.
- Before creation, `--provider` switches clouds and keeps other answers. On Hetzner change `--location` and `--size` too. A price change requires confirmation or `--yes`. If creation is refused, `up` offers alternatives or prints commands without a terminal. Other failures may leave a server, so these flags then do nothing.
- Concurrent `up` or `create` commands on one box stop with instructions to retry.
- For Hetzner, `up` uploads your SSH public key to the project as `keelbox-<this computer's hostname>`, or reuses a project key with the same fingerprint.
- Under `sudo keelbox up`, the config goes to the home of the user who ran sudo.

Without a terminal, missing answers stop setup before changes with exit 2. Include the box name.

| `--provider` | Also needed without a terminal |
|---|---|
| `ssh` | `--host`, and `--host-key` unless keelbox has connected to the server before. |
| `ssh`, `local` | Supply `--lan-ports` for affected services. [Review existing accounts](../guides/machine-in-use.md#existing-accounts) separately. |
| `local` | sudo that asks for no password, or `up` run with `sudo`. `--ssh-key` when `~/.ssh/authorized_keys` has no key. |
| all but `local` | `--ssh-key` when `~/.ssh` has no `id_ed25519`, `id_ecdsa` or `id_rsa`. |
| `hetzner` | A token: `--token-file`, `--hcloud-context`, `HCLOUD_TOKEN` or one in the credential store. |
| `aws` | `--location` when the AWS CLI has no region set. |
| `digitalocean` | `--location`. |
| `gcp` | `--location` when gcloud has no zone set, and `--gcp-project` when it has no project. |
| `cloud-init` | Nothing more. It prints the cloud-config and exits 3; `keelbox up acme --host ADDRESS` continues. |

`up` exits 3 where the next step is yours: a key the server does not take, the cloud-config, a cloud CLI to install or sign in to, a sudo password over SSH, and the sign-ins. `--skip-sign-in` finishes without the sign-ins. More in [without the wizard](../guides/automation.md).

### agent-skill

<!-- keelbox agent-skill --help: begin -->
```text
keelbox agent-skill install|remove: teach Claude Code and Codex on this computer to use keelbox.
Puts keelbox's skill in ~/.claude/skills/keelbox and ~/.codex/skills/keelbox, for the CLIs
set up here. Rules in ~/.claude/settings.json and ~/.codex/rules/keelbox.rules ask
before commands such as apply, invite and join. They refuse approve and deny.

Examples:
  keelbox agent-skill install
  keelbox agent-skill remove
```
<!-- keelbox agent-skill --help: end -->

### init

<!-- keelbox init --help: begin -->
```text
keelbox init [path]: write a commented config to edit by hand.

Examples:
  keelbox init  a config for this machine
  keelbox init acme.yaml --box acme --provider ssh

Flags:
  --box NAME       the box name
  --provider NAME  the target block to write: local (default), ssh, hetzner, aws, digitalocean, gcp
                   or vm
  --force          overwrite an existing file
```
<!-- keelbox init --help: end -->

The default path is `keelbox.yaml`. What to do with the file: [config by hand](../guides/automation.md#config-by-hand).

### ls

<!-- keelbox ls --help: begin -->
```text
keelbox ls: list your boxes and how far each is set up (also: boxes).

Examples:
  keelbox ls

Flags:
  --json  the rows as JSON, for scripts and agents
```
<!-- keelbox ls --help: end -->

`ls` checks each VM's Lima process files locally. If it cannot tell, it checks the host's SSH port. It shows the last known tailnet address, public address or `this computer`.

| Status | Means | Command |
|---|---|---|
| `ready` | Set up. | |
| `ready, sign in to …` | Set up. JSON keeps `ready, sign-ins left`. Run `doctor` or `login` with the registered config to refresh sign-ins. Remote Control stays listed until it runs without restarting. | `keelbox login acme` |
| `not created` | A cloud box whose server `up` has not created. | `keelbox up acme` |
| `waiting for the server` | A cloud-config was printed; you create the server. | `keelbox up acme` |
| `not applied` | Configured, or the server exists; the first apply has not run. | `keelbox up acme` |
| `stopped part-way` | The first apply started and did not finish. | `keelbox up acme` |
| `needs sign-in` | Applied; the sign-ins are left. | `keelbox up acme` |
| `signed in, apply pending` | Signed in; the closing apply is left. | `keelbox up acme` |
| `parked since <date>` | No server; its disk is a snapshot. | `keelbox resume acme` |
| `VM stopped` | The VM is off and its disk is present. | `keelbox start acme` |
| `unreachable` | The VM's disk is missing. | Restore it at the path shown. |
| `server destroyed <date>`, `VM destroyed <date>` | `keelbox destroy` deleted it. | `keelbox up acme` or `keelbox forget acme` |
| `config error` | The config does not load. | `keelbox plan acme` |

`Which box?`, `keelbox status` and `keelbox status --all` use the same words, but call a destroyed VM `server destroyed` too.

### plan

<!-- keelbox plan --help: begin -->
```text
keelbox plan [box]: show what apply would change; changes nothing.
The summary counts unchanged steps. Use --verbose to see them all.
--impact lists, for a machine already in use, what the owner may care about: services
cut off from the network, software replaced, restarts, accounts, and what is kept,
with the config that keeps each. The first apply stops for the items marked *.

Examples:
  keelbox plan acme
  keelbox plan acme --impact  on a machine already in use

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
  --verbose        print every step and every command run on the box, instead of the progress view
  --impact         what apply would change that the machine's owner may care about
  --json           print all steps as JSON, or the impact report with --impact
```
<!-- keelbox plan --help: end -->

The totals appear above and below the steps. `+` marks changes. Failed checks (exit 1) show a cross or `!`. `--verbose` shows unchanged steps with a tick or `=`.

`plan --json` without `--impact` previously printed text. It now returns JSON with `box`, `release` and all `steps`, including `ok` and any `error`.

For a first apply as `ubuntu`, run `keelbox plan acme --ssh-user ubuntu`.

`--impact` reads firewall rules without outside probes. `--impact --json` returns `impact`, `box`, `release`, `first_apply`, `machine`, `items`, `keep`, `steps`, `errors` and `adopted`. See [a machine already in use](../guides/machine-in-use.md).

### apply

<!-- keelbox apply --help: begin -->
```text
keelbox apply [box]: converge the box to its config; repeat any time.
On a terminal, one line per module with the current step and elapsed time. Over
SSH the apply runs on the box and finishes if this window closes; Ctrl-C asks
whether to leave it running or stop it after the current step.
If the configured login works but SSH refuses the admin key, apply warns
and defers any pending hardening. Check the key, set target.ssh.user to the admin
and run keelbox apply BOX again. An explicit --ssh-user requires handover.

Examples:
  keelbox apply acme
  keelbox apply acme --ssh-user root  first apply on a new machine
  keelbox apply --local               on the box itself (runs with sudo)

Flags:
  --local            run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME    connect as NAME instead of target.ssh.user
  --binary PATH      keelbox binary to upload (releases try this executable, a matching build of
                     keelbox-linux-<arch> beside it, the cache, then a verified download)
  --verbose          print every step and every command run on the box, instead of the progress view
  --adopt            accept * changes and allow changes to local grants, excluding account reuse
  --accept-impact    accept only changes marked * by plan --impact, as in the up review
  --allow-downgrade  move the box to an older release
  --remove-keys      take off SSH keys this config no longer lists
```
<!-- keelbox apply --help: end -->

Apply checks each step and rechecks changes. A failed step normally stops apply. An agent CLI installation failure lets it continue but gives exit 1. The [logbook](box-files.md#logbook) records each run.

A failed systemd reload or, outside `full`, privileged agent access stops apply. SSH overrides and persistent limit mismatches warn. Recording box size counts as no change.

- After applying as another account, keelbox applies again as the admin. A refused admin key after using the configured login gives a warning. With an explicit `--ssh-user` it fails. The second run locks [the image's default account](../guides/adopting-a-box.md#the-images-default-account) unless `target.ssh.user` still names it or locking is off.
- In an LXC container without nesting, or without `/dev/net/tun` while Tailscale is on, apply stops before any change, exit 1, and prints the commands for the container's host: [an LXC container](../guides/troubleshooting.md#an-lxc-container).
- An apply on a box never set up stops before any change, exit 1, when [it cannot reach github.com](../guides/troubleshooting.md#the-box-cannot-reach-github).
- Apply stops before taking off an SSH key, exit 1, unless given `--remove-keys`: [keys](../guides/troubleshooting.md#apply-would-take-ssh-keys-off).
- An existing account marked `!` needs separate approval or a new name (exit 2). Apply stops for `*` changes on first setup and for marked SSH changes on later runs (exit 1). See [a machine already in use](../guides/machine-in-use.md).
- A box last applied with a newer release is refused without `--allow-downgrade`: [updates](../guides/upgrades.md).
- Only `apply` installs `/usr/local/bin/keelbox` on the box, keeping the binary it replaces for `rollback`.
- Over SSH the apply runs on the box as `keelbox-apply-<id>.service`. keelbox retries a lost connection for 3 minutes, then exits 4.
- The next `apply`, `up` or `status` reports once how a run this computer left ended. `apply` then exits with that result and applies nothing: [closing your laptop during setup](../guides/troubleshooting.md#closing-your-laptop-during-setup).
- One apply runs on a box at a time. Over SSH a second one follows the first.
- Ctrl-C lets the current step finish, records the run as `interrupted` and exits 130. Over SSH it asks first, with leaving the apply running preselected: exit 4.
- Without a terminal, with `TERM=dumb` or with `--verbose`, each step is a line: `ok`, `change`, `defer`, `FAILED` or `skip`.

### doctor

<!-- keelbox doctor --help: begin -->
```text
keelbox doctor [box]: check the box works; exit 1 on any failure.

Examples:
  keelbox doctor acme

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
  --verbose        show full check details and commands run on the box
```
<!-- keelbox doctor --help: end -->

Failures and their commands appear again at the end. Use `--verbose` for the full network and disk checks.

Drift usually warns. In `manual` and `auto`, system Docker socket access, privileged groups held by the account or its processes, listed grants or inconclusive sudo answers give `FAIL`. `agent-sudo` warns if it cannot check processes or if every sudo doctor checked refuses the agent but one reports a diagnostic. Only scheduled doctor records results and sends notifications. [Reading doctor](../guides/troubleshooting.md#reading-doctor).

Doctor checks live CPU, memory and swap limits. It warns if a later drop-in overrides a limit, a resize is pending or a fixed ceiling reaches the box's RAM. An unexplained mismatch or missing memory controller fails the check.

### status

<!-- keelbox status --help: begin -->
```text
keelbox status [box]: short summary of the box.
With --all, one line per box in the registry, read from each box's status snapshot over ssh.

Examples:
  keelbox status acme
  keelbox status --all  every box; exit 1 unless all are reached and healthy

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
  --all            every box in the registry, read at once
  --json           the box's status snapshot, read now, as JSON; with --all, the rows
```
<!-- keelbox status --help: end -->

`status` exits 0 once it reaches the box. On a terminal it first follows an apply still running there. The agent sees live memory use and the ceiling without sudo.

The box's logbook gives the installed version and the release from the last complete or partial apply. If the scheduled report predates the last apply, run `keelbox doctor acme` for current results.

Live status lists up to 20 [agent processes](box-files.md#live-agent-processes) in text and JSON.

`--all` reads the [status snapshot](box-files.md#the-status-snapshot) each box writes every two minutes, over ssh as the admin, with a 12-second limit per box.

| `REACH` | Means |
|---|---|
| `ok` | Reached, and the snapshot is under 10 minutes old. |
| `stale (HH:MM)` | Over 10 minutes old. Allow two minutes after boot for a fresh snapshot. |
| `unreachable` | ssh did not reach the box. The reason is under the table. |
| `parked`, `server destroyed`, `VM stopped` | As in [ls](#ls). All allow exit 0. A stopped VM has `"reach":"stopped"` in JSON. |
| `no status` | The box gave no snapshot. The reason is under the table. |

`--all` exits 0 when no box is stale, unreachable or without status, and no box's last scheduled doctor found a failure. `--all --json` prints an array of `{box, reach, error, parked, destroyed, status}`.

### create

<!-- keelbox create --help: begin -->
```text
keelbox create [box]: create the box's cloud server or its VM on this computer, then apply.

Examples:
  keelbox create acme

Flags:
  --binary PATH  keelbox binary to upload (releases try this executable, a matching build of
                 keelbox-linux-<arch> beside it, the cache, then a verified download)
  --verbose      print every step and every command run on the box, instead of the progress view
  --adopt        replace conflicting software on the box
```
<!-- keelbox create --help: end -->

`create` refuses an existing server name, a changed target or a concurrent `keelbox up` on this box. A server left after a failed apply still costs money. Run `keelbox apply acme` or `keelbox destroy acme`. See [the four clouds](clouds.md).

### resize

<!-- keelbox resize --help: begin -->
```text
keelbox resize [box]: change the size of the box's cloud server or VM.
Lists the sizes the server can change to, with estimated prices where the cloud gives them,
and asks. The box restarts, so running sessions stop; everything on its disk stays, then
keelbox applies as usual and rewrites the size in the box's config. On AWS (Lightsail) a
box can only grow: the instance is replaced by a larger one and cannot shrink again.
On this computer, a running VM restarts and a stopped VM stays off. Its disk can only grow.
Use --cpus, --memory or --disk for a VM. Resize updates the config without running apply.

Examples:
  keelbox resize acme                           list the sizes with prices, then ask
  keelbox resize acme --size cpx32 --yes        without a terminal
  keelbox resize devbox --memory 12 --disk 100  a VM on this computer

Flags:
  --size SIZE    the size to change to, as the cloud names it: the server type, bundle, Droplet size
                 or machine type
  --cpus N       a VM's CPUs
  --memory GB    a VM's memory
  --disk GB      the most a VM's disk grows to
  --yes          restart the box without asking
  --binary PATH  keelbox binary to upload (releases try this executable, a matching build of
                 keelbox-linux-<arch> beside it, the cache, then a verified download)
  --verbose      print every step and every command run on the box, instead of the progress view
```
<!-- keelbox resize --help: end -->

- For cloud servers, an unlisted `--size` prints the list and exits 2.
- Without a terminal, cloud resize needs `--size` and `--yes` or exits 2. A VM needs `--yes` only to restart.
- keelbox updates the config in place, keeping comments, or prints the lines to set.
- On AWS the box needs `/etc/cloud/cloud.cfg.d/99-keelbox.cfg`. Without it resize stops before any change, exit 1; `keelbox apply acme` puts it there.
- On AWS, if both the new plan and the old one fail, the box is left parked: `keelbox resume acme`.

What each cloud does, costs and takes: [resize](../guides/resize-park-resume.md#resize).

### pool

<!-- keelbox pool --help: begin -->
```text
keelbox pool [GIB|off|idle BOX [MINUTES]|awake BOX]: show local VMs or set their shared memory
budget.
A budget enables wake on attach. Running VMs, pending starts and login VMs count.
Idle shutdown is separate and off by default. It ends running processes and keeps the disk.
Set 2 to 1440 minutes on a running VM. Even a short SSH login resets the interval.
pool off disables the budget and wake on attach. Idle settings stay in force.

Examples:
  keelbox pool
  keelbox pool 8               allow 8 GiB in total
  keelbox pool idle devbox 30  shut down after 30 idle minutes
  keelbox pool idle devbox     show the last idle check
  keelbox pool awake devbox    disable idle shutdown
```
<!-- keelbox pool --help: end -->

[Budget and idle checks](../guides/mac-vm.md#share-memory-across-boxes)

### start

<!-- keelbox start --help: begin -->
```text
keelbox start [box]: start the box's VM on this computer.
Also puts target.vm.autostart in force. The tmux sessions saved at the stop come back.

Examples:
  keelbox start devbox
```
<!-- keelbox start --help: end -->

### stop

<!-- keelbox stop --help: begin -->
```text
keelbox stop [box]: shut the box's VM on this computer down; its disk is kept.

Examples:
  keelbox stop devbox  asks first

Flags:
  --yes  stop it without asking
```
<!-- keelbox stop --help: end -->

- Boot with `start`, `up` or, with a budget, `attach`.
- `start` and `stop` exit 1 for a VM on another computer and 2 for other providers.

### park

<!-- keelbox park --help: begin -->
```text
keelbox park [box]: stop paying for the server while the box is not needed; the disk is kept.
Shuts the box down, saves its disk as a snapshot and, only once the cloud reports the
snapshot complete, deletes the server. Snapshot storage stays billed; the public
address is given up. keelbox resume brings the box back, with its files and sign-ins
as they were. Before it asks, park estimates what the server costs and what the snapshot
will, where the cloud gives prices, and says how long parking and resuming typically take.

Examples:
  keelbox park acme  estimates what it saves and costs, says how long it takes, then asks

Flags:
  --yes      park without asking
  --verbose  print a line for every step, as in a log, instead of the list of steps
```
<!-- keelbox park --help: end -->

- Without a terminal and without `--yes`, park exits 2.
- On Google Cloud a VM with a second disk is refused, exit 1: only the boot disk is saved.
- On AWS the box needs the cloud-init file named under [resize](#resize), or park exits 1.
- On a parked box, park says so and exits 0.
- If deleting the server fails, the server is off beside a complete snapshot: `keelbox park acme` finishes, `keelbox resume acme` starts it.
- On AWS, a park or resize that stops waiting leaves the unfinished snapshot, billed once complete, and prints the command that deletes it. Until it is complete, both exit 1, `nothing changed`.

What stays billed and who can read the snapshot: [park](../guides/resize-park-resume.md#park).

### resume

<!-- keelbox resume --help: begin -->
```text
keelbox resume [box]: bring a parked box back on a new server, from its snapshot.
Creates the server again from the parked snapshot, with the same SSH host keys and a
new public address, applies as usual, and deletes the snapshot once that apply passed.

Examples:
  keelbox resume acme

Flags:
  --binary PATH  keelbox binary to upload (releases try this executable, a matching build of
                 keelbox-linux-<arch> beside it, the cache, then a verified download)
  --verbose      print every step and every command run on the box, instead of the progress view
```
<!-- keelbox resume --help: end -->

- On a box that is not parked, resume exits 0, after starting a server that is off.
- The size comes from the config. If it cannot be ordered, or is too small for the snapshot, resume creates nothing and names sizes that fit.
- The box's known host keys are pinned under the new address. A computer that never connected asks about the fingerprint, or needs `target.ssh.host_key`.
- A failed resume keeps the snapshot; run it again to carry on.

The new address and the tailnet: [resume](../guides/resize-park-resume.md#resume).

### destroy

<!-- keelbox destroy --help: begin -->
```text
keelbox destroy [box]: delete the cloud server or the VM keelbox created, with its disk.
Checks the agent's projects, including hidden entries, loose files, ignored paths
and stashes. Git uses local refs. Check other files, volumes and databases yourself.
Detected work or an incomplete check prompts for confirmation (default No).
Without a terminal either stops deletion, even with --yes.
On a parked box it deletes the snapshot, which holds everything that was on the box.

Examples:
  keelbox destroy acme  checks the projects, then asks for the box name

Flags:
  --yes           skip typing the box name, keep the work check
  --discard-work  skip the check and delete the box with whatever work is only on it
```
<!-- keelbox destroy --help: end -->

- destroy checks the VM's marks or the server's labels. It removes any firewall and address it created.
- Declining or mistyping the name exits 1 without deleting anything.
- The config stays. `keelbox up acme` creates a new VM or server.
- A box with both a server and a parked snapshot loses both.
- On AWS, while a snapshot of the box is still being made, destroy changes nothing, exit 1.
- On provider `ssh` or `local` it changes nothing and names `keelbox forget`.

[Work check and access to revoke](../guides/removing-a-box.md).

### uninstall

<!-- keelbox uninstall --help: begin -->
```text
keelbox uninstall <box>: remove keelbox from a machine you keep.
Shows the changes and asks first. This works on SSH and local boxes.
Keep a second sudo login open. Removing the agent or its home always
requires typing the account name on a terminal.

Examples:
  keelbox uninstall nas --dry-run  list what would change

Flags:
  --dry-run        show the plan only
  --yes            skip the first question
  --remove-agent   end the agent's sessions and delete its account, keeping its home
  --remove-home    also delete the account's home and everything in it
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
```
<!-- keelbox uninstall --help: end -->

It exits 1 while units, hooks or the binary remain. See [Remove a box](../guides/removing-a-box.md) for what stays and how to resume.

### forget

<!-- keelbox forget --help: begin -->
```text
keelbox forget <box>: stop managing a box from here; the machine is not touched.
Removes the box's config from ~/.config/keelbox/boxes/ with its pinned host keys.
A cloud server is not deleted, and forget removes what keelbox destroy needs to
find it, so destroy comes before forget where the server is to go. forget says so,
and its question keeps the box unless you choose otherwise.

Examples:
  keelbox forget nas  asks first

Flags:
  --yes  forget without asking
```
<!-- keelbox forget --help: end -->

Declining prints `Nothing changed.` (exit 1). Non-interactive forget needs `--yes` (exit 2). VMs and billed snapshots stay. What stays on the machine: [remove a box](../guides/removing-a-box.md).

### notify

<!-- keelbox notify --help: begin -->
```text
keelbox notify test [box]: send a test message on each notification channel.
Runs on the box as root, through the same senders the box uses, with the secret files
the config names. Exit 1 if any channel fails.

Examples:
  keelbox notify test acme
  keelbox notify test acme --channel phone  one channel

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
  --channel NAME   only the channel called NAME
```
<!-- keelbox notify --help: end -->

The test ignores `notify.mute`, channel levels and quiet hours. It reads configured secrets even before apply. No channels gives exit 1. An unknown `--channel` gives exit 2. Errors name HTTP or network problems without revealing URLs, headers or tokens. See [notifications](../guides/notifications.md).

### update

<!-- keelbox update --help: begin -->
```text
keelbox update [box]: update keelbox on this computer, then the box, in one command.
Installs the current keelbox release here, as self-update does, then applies
it to the box, as apply does: the box gets that keelbox and what it brings.
With the current release already here, it applies it.

Examples:
  keelbox update acme

Flags:
  --local            run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME    connect as NAME instead of target.ssh.user
  --binary PATH      keelbox binary to upload (releases try this executable, a matching build of
                     keelbox-linux-<arch> beside it, the cache, then a verified download)
  --verbose          print every step and every command run on the box, instead of the progress view
  --adopt            accept * changes and allow changes to local grants, excluding account reuse
  --allow-downgrade  move this computer and the box to an older release
  --remove-keys      take off SSH keys this config no longer lists
```
<!-- keelbox update --help: end -->

The new keelbox runs the apply. update stops before touching the box if it cannot read the release or replace the binary, or a package manager installed the binary.

### add

<!-- keelbox add --help: begin -->
```text
keelbox add [box] [what]: add an agent CLI or a tool to a box that is set up.
Sets it in the box's config, applies the config, and runs the sign-in it needs.
With nothing named, lists what the box has and what can be added.
Adds: claude-code, codex, antigravity, opencode, gh, docker, node.

Examples:
  keelbox add acme              what acme has, and what can be added
  keelbox add acme codex        install Codex, then sign in
  keelbox add acme codex --api  sign in with an OpenAI API key

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
  --verbose        print every step and every command run on the box, instead of the progress view
  --api            with claude-code or codex: sign in for API billing once it is installed
```
<!-- keelbox add --help: end -->

| Name | Also typed as | In the config | Sign-in after |
|---|---|---|---|
| `claude-code` | `claude` | in `agents` | `claude-code` |
| `codex` | | in `agents` | `codex` |
| `antigravity` | `agy` | in `agents` | `antigravity` |
| `opencode` | | in `agents` | `opencode` |
| `gh` | `github` | `runtime.gh: true` | `gh` |
| `docker` | | `runtime.docker: true` | none |
| `node` | | `runtime.node: true` | none |

If editing would lose comments, add prints the required change. Without a terminal it prints the sign-in command. Installed tools stay on the box.

### rollback

<!-- keelbox rollback --help: begin -->
```text
keelbox rollback [box]: re-apply with the keelbox the box ran before.

Examples:
  keelbox rollback acme

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
  --verbose        print every step and every command run on the box, instead of the progress view
  --remove-keys    use the older config's SSH keys as they are
```
<!-- keelbox rollback --help: end -->

It applies the last applied config with the previous binary, `/var/lib/keelbox/keelbox.previous`. The binaries swap, so a second rollback returns to the newer release. The [apply progress view](#apply) ends with the restored version and [what stays in place](../guides/upgrades.md#rollback).

### reboot

<!-- keelbox reboot --help: begin -->
```text
keelbox reboot [box]: restart the box now and wait until it is back.
Saves the agent's tmux sessions and reboots the box. Programs in the sessions stop.

Examples:
  keelbox reboot acme  asks first

Flags:
  --yes            reboot without asking
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
```
<!-- keelbox reboot --help: end -->

[When the box reboots itself](../guides/upgrades.md#reboots).

### login

<!-- keelbox login --help: begin -->
```text
keelbox login [box] [sign-in]: sign in to Tailscale, the agent CLIs and GitHub.
Each sign-in is the vendor's own flow on your terminal; keelbox never sees the credentials.
Sign in now or skip. Where the CLI reports status, you can check again. Ctrl-C stops.
Sign-ins: tailscale, claude-code, codex, antigravity, opencode, gh.
OpenCode offers its provider picker each time. Check connections on the box with opencode auth list.
Claude Code and Codex can also sign in for API billing, with no plan.

Examples:
  keelbox login acme
  keelbox login acme codex        only Codex
  keelbox login acme codex --api  Codex with an OpenAI API key

Flags:
  --force  sign in again, even where already signed in
  --api    with claude-code or codex: sign in for API billing (an Anthropic Console account, an
           OpenAI API key)
```
<!-- keelbox login --help: end -->

| Sign-in | Also typed as | Account | Runs |
|---|---|---|---|
| `tailscale` | | admin | `sudo tailscale up --hostname=<tailnet name>` |
| `claude-code` | `claude` | agent | `claude auth login`; with `--api`, `claude auth login --console` |
| `codex` | | agent | `codex login --device-auth`; with `--api`, `codex login --with-api-key` |
| `antigravity` | `agy` | agent | `agy login --no-browser` |
| `opencode` | | agent | `opencode auth login` |
| `gh` | `github` | agent | `GH_PROMPT_DISABLED=1 gh auth login --hostname github.com --git-protocol https --web --clipboard=false`, then `gh auth setup-git`. |

- `tailscale` is offered with Tailscale on and no `access.tailscale.auth_key_file`; `gh` with `runtime.gh` on. Naming a sign-in runs it without the question.
- `--api` requires `claude-code` or `codex` and repeats login. See [API sign-in](../guides/signing-in.md#with-an-api-key).
- Antigravity checks `agy login --status`. OpenCode uses the login exit code. Without a terminal, `keelbox up` continues past OpenCode and prints how to check connections.
- login needs a terminal (exit 2 without one) and an SSH key under `users.agent`.
- It exits 1 when a sign-in did not finish or could not be checked. One that could not be checked shows as `not checked`, never as signed out.
- With `sessions.remote_control`, login also ends Claude Code's first run once its two questions are answered: [the Claude app](../guides/remote-control.md).

What each vendor's sign-in asks of you: [sign in](../guides/signing-in.md).

### attach

<!-- keelbox attach --help: begin -->
```text
keelbox attach [box]: open the agent's tmux session.

Examples:
  keelbox attach
  keelbox attach acme --session review

Flags:
  --session NAME  the tmux session to open or create (default main)
```
<!-- keelbox attach --help: end -->

attach runs `tmux new-session -A -s NAME` as the agent, creating the session if needed. Names allow 1 to 64 letters, digits, `.`, `_` and `-` (otherwise exit 2). attach reconnects after a drop. Ctrl-C stops it (exit 130). See [sessions](../guides/sessions.md).

### keys

<!-- keelbox keys --help: begin -->
```text
keelbox keys [box]: list, add or remove SSH keys on a box.
Add a public key for the admin (with sudo) and the agent, or just the agent.
Give one quoted public key line or a .pub file. Remove by fingerprint or exact
comment. Both commands update this computer's config without running apply.
They also copy missing keys from the box's record and show how to remove each one.

Examples:
  keelbox keys --mine                           on the new computer
  keelbox keys acme                             see which key opens what
  keelbox keys add acme laptop.pub              work as the agent and administer acme
  keelbox keys add acme spare.pub --agent-only  work as the agent
  keelbox keys remove acme me@laptop            remove one key from both

Flags:
  --mine         print this computer's public key
  --json         list keys as JSON
  --agent-only   add for the agent alone, with its existing permissions
  --yes          add without asking
  --local        run on this machine (with sudo), whatever target.provider says
  --binary PATH  keelbox binary to upload (releases try this executable, a matching build of
                 keelbox-linux-<arch> beside it, the cache, then a verified download)
```
<!-- keelbox keys --help: end -->

`--json` lists full fingerprints, users, files and flags (`managed`, `missing`, `unchecked`, `removed`). See [From a second computer](../guides/sessions.md#from-a-second-computer).

Removal matches the exact key type and encoded data for admin and agent only. With `users.lock_cloud_user: false` or the image account as `target.ssh.user`, the image account may retain the key and passwordless sudo.

### invite

<!-- keelbox invite --help: begin -->
```text
keelbox invite [BOX...]: give another computer access to your boxes.
Run on the first computer. Both computers need the same Tailscale account.
Invite covers all registered boxes unless you name some. Limit 128.
The code works once for 15 minutes. Check the Tailscale device and
compare SSH fingerprints before granting admin and agent access.
Invite checks each export and local config edit before adding the key.
Invite asks before copying extra keys from the box into this computer's
config and sending the file. If you decline, it saves only the joining key,
sends no file for that box and asks again next time. Access remains.
Invite allows five minutes per box and 30 minutes for all grants.

Examples:
  keelbox invite           all boxes
  keelbox invite acme lab  just these two
```
<!-- keelbox invite --help: end -->

[Invitation limits](../security-model.md#invitations-to-another-computer).

### join

<!-- keelbox join --help: begin -->
```text
keelbox join [CODE]: add boxes with a code from keelbox invite.
Run on the new computer. Omit the code to enter it out of shell history.
If no invitation matches, decline any key request on the first computer.
You have 15 minutes to check addresses, host keys, SSH logins and
permissions. Existing registrations stay unchanged. To confirm one,
the computers must share a host key and agree on every shared type.
If the keys differ, check for a different box with the same name.

Examples:
  keelbox join K7Q-2M9  use the code from the first computer

Flags:
  --yes  accept the new boxes and host keys without asking
```
<!-- keelbox join --help: end -->

[From a second computer](../guides/sessions.md#from-a-second-computer).

### export

<!-- keelbox export --help: begin -->
```text
keelbox export BOX [FILE]: write a box file for another computer.
Writes BOX.keelbox or a new file (mode 600 where supported). Use - for stdout.
Finish setup first. Send the file directly. It lists addresses, settings and public keys.
A VM or this machine needs a tailnet address and arrives as provider ssh.

Examples:
  keelbox export acme  write acme.keelbox
```
<!-- keelbox export --help: end -->

### import

<!-- keelbox import --help: begin -->
```text
keelbox import FILE: add a box from another computer.
Check addresses, host and login keys, permissions and firewall rules first.
Refuses an existing box or conflicting host key. Use - for standard input.
Export and import work offline. Review the config, then run keelbox plan BOX.

Examples:
  keelbox import acme.keelbox

Flags:
  --yes  accept the file and host keys without asking
```
<!-- keelbox import --help: end -->

### ssh-config

<!-- keelbox ssh-config --help: begin -->
```text
keelbox ssh-config: let ssh, scp and editors reach each box as BOX.keelbox.
Writes ~/.config/keelbox/ssh_config with the agent account and pinned host keys.
It uses the VM's local port, the tailnet or the last known SSH address.
Commands that move a box write it again.
Shows the Include line. Press Enter to add it at the top of ~/.ssh/config.

Examples:
  keelbox ssh-config
  ssh acme.keelbox  then

Flags:
  --list  print the file, and change nothing in ~/.ssh/config
```
<!-- keelbox ssh-config --help: end -->

A parked box, or a cloud box off the tailnet, gets a comment instead. To stop, delete the `Include` line.

### sessions

<!-- keelbox sessions --help: begin -->
```text
keelbox sessions [box]: list the agent's tmux sessions.

Examples:
  keelbox sessions acme

Flags:
  --json  the sessions as JSON
```
<!-- keelbox sessions --help: end -->

### bring

<!-- keelbox bring --help: begin -->
```text
keelbox bring BOX [DIR]: copy a project and uncommitted work to a new directory on the box.
Run from the repository root or a plain folder on your laptop. Review the copy
before confirming. The destination defaults to ~/projects/NAME and must be new.
The agent can read and send on every file and the full commit history.

Examples:
  keelbox bring acme
  keelbox bring acme ./shop --dry-run --json  list all changes and exclusions
  keelbox bring acme --name trial --branch review

Flags:
  --name NAME     name the new directory on the box
  --branch NAME   name the branch on the box at the current commit
  --include PATH  send the working file at this exact relative path, repeat for more
  --dry-run       review locally without contacting the box
  --yes           copy without asking, required without a terminal
  --json          include all changes, exclusions and sensitive names in JSON
```
<!-- keelbox bring --help: end -->

The [review](../guides/bring-your-project.md) accompanies the prompt on stderr. JSON counts omitted refs and lists `git_excludes` paths.

### settings

<!-- keelbox settings --help: begin -->
```text
keelbox settings [box]: bring Claude Code and Codex settings to the box.
Compare instructions, commands, subagents, preferences, MCP servers and plugins.
Only agents listed in the box config are included.
The comparison checks command names and referenced paths on the box.
Press v to view an item. On a numbered list, type v and its number.
Review flagged files locally and select them individually. Hooks and permission rules stay here.
MCP servers and plugins run programs as the agent. Plugins can bring hooks.

Examples:
  keelbox settings acme
  keelbox settings acme --all --dry-run --json
  keelbox settings acme --only codex:instructions --yes

Flags:
  --all           show both sides and select all available items except flagged files
  --only ID[,ID]  select listed IDs, including any required marketplace
  --dry-run       show the comparison and proposed changes without writing
  --json          print the plan as JSON. Only --yes with a selection makes changes
  --yes           confirm --only or --all, including any plugin commands shown
```
<!-- keelbox settings --help: end -->

[Choosing settings and restoring files](../guides/agents-here.md#your-personal-settings)

### skills

<!-- keelbox skills --help: begin -->
```text
keelbox skills [box]: copy skills from this computer to the agent on the box.
Lists the skills in ~/.claude/skills, ~/.agents/skills and ~/.codex/skills to tick, none ticked,
and copies those chosen to the same folders in the agent's home on the box.
keelbox compares file names, contents and the owner's execute bit.
Links stay here. Files that seem to hold a secret do too, unless you choose them.
A skill that would lack files is copied only after a yes or with --partial.
Check the files yourself. The agent can read them and run a skill's scripts.

Examples:
  keelbox skills acme
  keelbox skills acme --skill review,deploy  without a terminal
  keelbox skills acme --list                 the skills on this computer
  keelbox skills acme --skill deploy --include deploy/config.json
      send a flagged file you have read

Flags:
  --skill NAME[,NAME]  copy these, without asking which
  --list               list the skills on this computer, and copy nothing
  --include NAME/FILE  send this flagged file too, repeat for more
  --partial            copy a skill without the files that stay here
  --overwrite          replace a different skill of the same name on the box, without asking
```
<!-- keelbox skills --help: end -->

A skill folder contains `SKILL.md`. keelbox skips plugin skills and links inside skills. Replacement needs a yes or `--overwrite`. An incomplete skill needs a yes or `--partial`.

### ssh

<!-- keelbox ssh --help: begin -->
```text
keelbox ssh [box] [-- command]: open a shell on the box as the agent, or run one command.
After --, the command runs without a terminal, each argument as one word, and keelbox
exits with its exit code; 255 when ssh did not log in. It asks nothing, so the host key
must be pinned already. Shell syntax goes in one argument: -- sh -c 'cd app && make'.

Examples:
  keelbox ssh acme
  keelbox ssh acme --admin  as the admin, with sudo
  keelbox ssh acme -- git -C projects/app status
      one command

Flags:
  --admin  log in as the admin instead of the agent
```
<!-- keelbox ssh --help: end -->

It uses keelbox's own pinned `known_hosts`. With `--`, a cloud box on the tailnet is reached without asking its cloud.

### expose

<!-- keelbox expose --help: begin -->
```text
keelbox expose <port>: on the box: publish a dev server on the tailnet.
Run by the agent on the box: publishes 127.0.0.1:<port> at an HTTPS URL on the
tailnet only, with the box's Tailscale certificate.

Examples:
  keelbox expose 3000
  keelbox expose 5173 --name web
  keelbox expose --list

Flags:
  --name NAME    the preview's name (default: the port number)
  --list         list previews
  --remove NAME  stop publishing a preview
```
<!-- keelbox expose --help: end -->

- A name has lowercase letters, digits and hyphens, at most 32 characters.
- A new name gets the lowest free port in `previews.ports`. Exposing a name again keeps its HTTPS port and points it at the new local port.
- expose waits up to 30 seconds for the previews service, and up to two minutes for the box's first certificate.
- It refuses when the box is not on a tailnet.

Opening a preview from your devices: [preview a dev server](../guides/previews.md).

### report

<!-- keelbox report --help: begin -->
```text
keelbox report <title>: on the box: save a keelbox problem as a draft for the owner.
Run by the agent on the box, only after the user said yes in the conversation. The draft
stays in the box's inbox; nothing is sent. The owner reads it with keelbox reports.

Examples:
  keelbox report "expose: says nothing listens" --area expose --detail "exact error"
  keelbox report "codex sandbox fails" --area sandbox --detail - < error.txt

Flags:
  --detail TEXT  the exact error and what was run, at most 2000 characters; - reads it from stdin
  --area AREA    the part of keelbox: apply, doctor, status, expose, previews, sandbox, codex,
                 claude-code, antigravity, opencode, remote-control, sessions, tailnet, agents,
                 notifications, backups, docs, security, other (default other)
```
<!-- keelbox report --help: end -->

With `reports.enabled: false` nothing is saved. The box takes at most 5 reports a day and keeps 30. Reading and sending: [reports](../guides/reports.md).

### install

<!-- keelbox install --help: begin -->
```text
keelbox install <package>...: on the box: get Ubuntu packages installed, without sudo.
Run by the agent on the box. It asks root's install service, which checks the request:
package names only, from the apt sources the box already has, nothing on keelbox's
deny-list, nothing removed. With users.agent.permissions: auto the packages are installed
and the result printed (exit 0 when installed). With manual the request is recorded for
the owner's keelbox approve and the command exits 3.

Examples:
  keelbox install libpq-dev --why "psycopg builds against it"
  keelbox install jq sqlite3  several names are one request
  keelbox install --status    what became of the last requests

Flags:
  --why TEXT  what the work needs it for, in a line; the owner sees it as the agent's own words
  --status    list the last requests and what became of each
```
<!-- keelbox install --help: end -->

- A request names at most 20 packages, by name only: no version, architecture, path, URL or option.
- A request that would install or upgrade over 300 packages is refused. The box takes at most 30 requests an hour.
- Exit 1: refused, denied, failed, no answer from the service, or not a box; the reason is printed. Exit 2: no package named, or not run by the agent.
- The command waits up to 90 seconds for the service to take the request and up to 30 minutes for the install. An install under way finishes without it.
- `--status` shows each request as `pending`, `approved`, `installing`, `installed`, `refused`, `failed` or `denied`.
- With `users.agent.permissions: full` it works as with `auto`.

The three levels: [what the agent may change](../guides/work-on-the-box.md#what-the-agent-may-change).

### network

<!-- keelbox network --help: begin -->
```text
keelbox network [box]: show or change which networks the box can reach.
Shows live outbound rules, differences from the config and sampled refusals.
Edits update the config on this computer and the network rules on the box.
On the box the agent reads the last status snapshot.

Examples:
  keelbox network acme
  keelbox network acme --internet-only
  keelbox network acme --allow 192.168.1.5:443 --why "Local git server"
  keelbox network acme --remove 192.168.1.5:443
  keelbox network acme --open

Flags:
  --local                  run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME          connect as NAME instead of target.ssh.user
  --binary PATH            keelbox binary to upload (releases try this executable, a matching build
                           of keelbox-linux-<arch> beside it, the cache, then a verified download)
  --internet-only          refuse private and directly connected destinations except those allowed
  --open                   allow local connections and keep exceptions for later
  --allow ADDRESS[:PORT]   allow an IP or CIDR, optionally on one TCP and UDP port. Write
                           [fd00::5]:443 for IPv6 with a port
  --why TEXT               record why this exception is needed
  --remove ADDRESS[:PORT]  remove the matching exception
  --json                   print the result as JSON
```
<!-- keelbox network --help: end -->

Only `keelbox network acme --open` lifts an [outbound limit](../guides/limit-what-a-box-can-reach.md). Repair and opening save the live exceptions for later. Without a live limit, opening keeps the box's saved exceptions.

### requests

<!-- keelbox requests --help: begin -->
```text
keelbox requests [box]: list the packages the agent asked for that wait for you.
With users.agent.permissions: manual, keelbox install on the box records a request and
installs nothing. This lists what waits: who asked, when, the package names, which passed
keelbox's checks, and the agent's stated reason, which is the agent's own text.

Examples:
  keelbox requests acme
  keelbox requests acme --all  also the requests already decided

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
  --all            also the last requests that were installed, refused, failed or denied
```
<!-- keelbox requests --help: end -->

The box keeps at most 20 requests waiting and the last 50 decided. `keelbox status` shows how many wait; `keelbox ls` shows the count this computer last saw.

### approve

<!-- keelbox approve --help: begin -->
```text
keelbox approve [box] [id]: let a package request of the agent's be installed.
Marks the request approved and starts root's install service on the box, which checks
it again, with the same bounds as any request, and installs it with apt-get. The install
carries on if this window closes. Without an ID it approves the only request waiting.

Examples:
  keelbox approve acme 3f2a9c1e
  keelbox approve acme --all  every request that waits

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
  --all            approve every request that waits
```
<!-- keelbox approve --help: end -->

- A request the box no longer allows is refused at the second check, and approve exits 1 with the reason.
- While an apply runs the service waits: run `keelbox approve acme` again afterwards.
- With several requests waiting and no ID, approve lists them and exits 2.

### deny

<!-- keelbox deny --help: begin -->
```text
keelbox deny [box] <id>: turn down a package request of the agent's.
Nothing is installed; the agent's keelbox install --status says the owner denied it.

Examples:
  keelbox deny acme 3f2a9c1e

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
```
<!-- keelbox deny --help: end -->

A request you approved can still be denied until the install service starts on it.

### reports

<!-- keelbox reports --help: begin -->
```text
keelbox reports [box]: read the keelbox reports the agent saved, and send one yourself.
Reports never leave your box unless you send them. --send shows the exact text with
tokens, addresses and paths redacted, lets you edit it, asks, then opens a prefilled
GitHub issue in your browser for you to submit; security reports go to the private
advisory form. keelbox posts nothing and uses no token.

Examples:
  keelbox reports acme  list the drafts
  keelbox reports acme --show 1
  keelbox reports acme --send 1

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
  --show N         print report N in full, with the box facts keelbox added
  --send N         review, redact and edit report N, then open it as a GitHub issue
  --delete N       delete report N from the box
```
<!-- keelbox reports --help: end -->

`--send` runs on this computer and needs a terminal. It redacts tokens, private keys, email addresses, tailnet names and addresses, public IP addresses, the box name, home paths and project names, and asks whether to keep the project names. The editor is `$VISUAL`, `$EDITOR` or `vi`. Without a browser the link is printed. More in [reports](../guides/reports.md).

### backup

<!-- keelbox backup --help: begin -->
```text
keelbox backup [box]: back up the box now with restic.

Examples:
  keelbox backup acme
  keelbox backup acme --list  list snapshots

Flags:
  --local                 run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME         connect as NAME instead of target.ssh.user
  --binary PATH           keelbox binary to upload (releases try this executable, a matching build
                          of keelbox-linux-<arch> beside it, the cache, then a verified download)
  --list                  list snapshots and show what the latest backup skipped
  --remove-unreadable ID  remove a damaged snapshot file an error named
```
<!-- keelbox backup --help: end -->

Requires [a repository](../guides/backups.md). Scheduled and manual runs exit 1 on skipped reads, filesystem boundaries or missing snapshot IDs. Only complete runs prune.

### restore

<!-- keelbox restore --help: begin -->
```text
keelbox restore [snapshot] [box]: restore a snapshot into a new directory.
The latest snapshot unless one is given; over the original path with --overwrite.

Examples:
  keelbox restore acme  the latest, into a new directory
  keelbox restore 4f3a9c1e acme --overwrite

Flags:
  --local          run on this machine (with sudo), whatever target.provider says
  --ssh-user NAME  connect as NAME instead of target.ssh.user
  --binary PATH    keelbox binary to upload (releases try this executable, a matching build of
                   keelbox-linux-<arch> beside it, the cache, then a verified download)
  --target PATH    a new or empty directory to restore into
  --overwrite      restore over the original path, replacing files the snapshot has
```
<!-- keelbox restore --help: end -->

- The new directory is `<home>/keelbox-restore/<snapshot>` for a path in the agent's or admin's home, else `/var/lib/keelbox/restore/<snapshot>`.
- `snapshot` may be the first 8 or more characters of an ID.
- `--overwrite` keeps files the snapshot does not have. It cannot be combined with `--target`.

### forget-token

<!-- keelbox forget-token --help: begin -->
```text
keelbox forget-token [box]: remove the Hetzner token from the credential store.

Examples:
  keelbox forget-token       the token keelbox up stored
  keelbox forget-token acme  the one acme uses
```
<!-- keelbox forget-token --help: end -->

Without a box it removes the entry named `hetzner`, which `keelbox up` stores. A `token_file` is left alone. The token stays valid until you delete it in the Hetzner Console. Where keelbox looks for a token: [the Hetzner token](../guides/credentials.md#hetzner-an-api-token).

### completion

<!-- keelbox completion --help: begin -->
```text
keelbox completion <shell>: print shell completion for bash, zsh or fish.

Examples:
  keelbox completion zsh > ~/.zfunc/_keelbox  then fpath+=(~/.zfunc) before compinit
  keelbox completion bash > ~/.local/share/bash-completion/completions/keelbox
  keelbox completion fish > ~/.config/fish/completions/keelbox.fish
```
<!-- keelbox completion --help: end -->

It completes commands, flags and box names. The installer and Homebrew set it up for you.

### version

<!-- keelbox version --help: begin -->
```text
keelbox version: print versions (also: -v, --version).

Examples:
  keelbox version
  keelbox -v  the same
```
<!-- keelbox version --help: end -->

```text
keelbox v0.1.0 a305f511743f 2026-11-21 (release 2026.11.4, go1.27.3, linux/amd64)
```

The CLI's version, commit and build date, then the [release manifest](release.md#release-manifest) it carries.

### self-update

<!-- keelbox self-update --help: begin -->
```text
keelbox self-update: update keelbox to the current stable release.

Examples:
  keelbox self-update

Flags:
  --allow-downgrade  install an older keelbox
```
<!-- keelbox self-update --help: end -->

- It ends by listing the boxes this computer has not applied the new release to. `keelbox apply acme` moves a box; `keelbox update acme` does both steps.
- A development build refuses. So does a copy a package manager installed: Homebrew's names `brew upgrade keelbox`, and one in `/usr/bin`, such as an Arch package, names the package manager's update.
- Where the binary's directory is not writable, run it with `sudo`.

What is verified before the binary is replaced: [installing and updating](release.md#installing-and-updating-keelbox).

## Flags

See [up](#up) for setup-only flags.

| Flag | Commands | Effect |
|---|---|---|
| `--local` | all that take a config | Run on this machine, whatever `target.provider` says. |
| `--ssh-user NAME` | `up`, and over SSH `network`, `uninstall`, `plan`, `apply`, `update`, `doctor`, `status`, `rollback`, `reboot`, `backup`, `restore`, `notify`, `add`, `reports`, `requests`, `approve`, `deny` | Connect as `NAME` for setup. Afterwards omit this flag to use `target.ssh.user`. |
| `--binary PATH` | remote commands | Choose the Linux binary to upload. See [how keelbox selects one](release.md#the-binary-uploaded-to-the-box). |
| `--verbose` | `up`, `plan`, `apply`, `update`, `doctor`, `add`, `create`, `resize`, `park`, `resume`, `rollback` | Print each step and command. |
| `--allow-downgrade` | `apply`, `update`, `self-update` | Move the box, or this binary, to an older release. |
| `--remove-keys` | `apply`, `update`, `rollback` | Take off keys the config dropped. |
| `--accept-impact` | `apply` | Accept `*` changes except package removals and changes to local grants. |
| `--adopt` | `apply`, `update`, `up`, `create` | Accept `*` changes. Account reuse needs separate approval. This permits removal of agent `sudo` and `docker` membership and replacement of local rules in keelbox's sudoers files. It also lets keelbox remove `docker.io`, `docker-compose`, `docker-compose-v2`, `podman-docker`, `containerd` and `runc`, which stops their containers. |
| `--impact` | `plan` | What apply would change on a machine in use. |
| `--json` | `plan`, `status`, `ls`, `sessions`, `keys`, `bring`, `network`, `settings` | JSON output. |
| `--mine` | `keys` | Print this computer's public key. |
| `--agent-only` | `keys` | Add only for the agent. |
| `--all` | `status`, `requests`, `approve`, `settings` | `status`: every box. `requests`: also the requests decided. `approve`: every request waiting. `settings`: everything except flagged files. |
| `--yes` | `uninstall`, `up`, `resize`, `stop`, `park`, `destroy`, `forget`, `reboot`, `keys`, `join`, `import`, `bring`, `settings` | On `uninstall`, account deletion still requires a name. On `destroy`, skip typing the name. Detected work or an incomplete check still stops unattended deletion. On `up`, account reuse and network choices still need answers. |
| `--remove-agent` | `uninstall` | Delete the agent account after typing its name. |
| `--remove-home` | `uninstall` | Also delete the agent’s home and projects. |
| `--discard-work` | `destroy` | Skip the check for work that is only on the box. |
| `--size SIZE` | `up`, `resize` | The server's size, as the cloud names it. |
| `--cpus N` | `up`, `resize` | A VM's CPUs. |
| `--memory GB` | `up`, `resize` | A VM's memory. |
| `--disk GB` | `up`, `resize` | The most a VM's disk grows to. |
| `--provider NAME` | `up`, `init` | `up`: where the box runs. `init`: the `target` block to write. |
| `--force` | `init`, `login` | `init`: overwrite the file. `login`: sign in again. |
| `--api` | `login`, `add` | With `claude-code` or `codex`: the sign-in for API billing. |
| `--session NAME` | `attach` | The tmux session. |
| `--admin` | `ssh` | Log in as the admin. |
| `--box NAME` | `init` | The box name to write. |
| `--branch NAME` | `bring` | Name the destination branch. |
| `--include PATH` | `bring`, `skills` | `bring`: send one working file. `skills`: send a flagged file, as `NAME/FILE`. Repeat for more. |
| `--dry-run` | `uninstall`, `bring`, `settings` | `uninstall`: print the plan. `bring`: review locally. Add `--json` for the full lists. `settings`: print the changes without writing. |
| `--name NAME` | `up`, `expose`, `bring` | For `bring`, the new project directory. `up`: the box name. `expose`: the preview's name. |
| `--list` | `ssh-config`, `skills`, `expose`, `backup` | `ssh-config`: print the file. `skills`: list the skills on this computer. `expose`: list previews. `backup`: list snapshots. |
| `--only ID[,ID]` | `settings` | Select these settings and any required marketplace. |
| `--skill NAME[,NAME]` | `skills` | The skills to copy, without asking. |
| `--partial` | `skills` | Omit flagged files. |
| `--remove NAME` | `expose`, `network` | Stop publishing a preview or remove an outbound exception by address and optional port. |
| `--internet-only` | `network` | Limit outbound connections. |
| `--setup MODE` | `up` | Choose `everything` or `basics`. |
| `--outbound MODE` | `up` | Choose `open` or `internet-only`. |
| `--open` | `network` | Allow local connections. |
| `--allow ADDRESS[:PORT]` | `network` | Allow an outbound destination. |
| `--remove-unreadable ID` | `backup` | Remove a damaged snapshot file an error named. |
| `--target PATH` | `restore` | The directory to restore into. |
| `--overwrite` | `skills`, `restore` | `skills`: replace a different skill of the same name. `restore`: restore over the original path. |
| `--channel NAME` | `notify test` | Test one channel. |
| `--detail TEXT` | `report` | The error and what was run, at most 2000 characters. |
| `--area AREA` | `report` | The part of keelbox the report is about. |
| `--show N` | `reports` | Print report `N`. |
| `--send N` | `reports` | Review report `N`, then open it as a GitHub issue. |
| `--delete N` | `reports` | Delete report `N` from the box. |
| `--why TEXT` | `install`, `network` | Give the reason for a package request or an outbound exception. |
| `--status` | `install` | List the last requests. |

## Files on this computer

Under `~/.config/keelbox/`, protect credentials, cloud-config, VM disks and Lima keys. `forget` keeps the run note, local VM, config beside it, lock and login job.

| Path | Contents |
|---|---|
| `boxes/<box>.yaml` | Config from `up`. |
| `vm-memory-gib`, `vm-pool.lock` | VM budget and lock. |
| `vm/<box>.json`, `vm/<box>.yaml` | VM record and forgotten config for `up`. |
| `vm-ports.lock` | SSH port allocation. |
| `vm/lima.lock` | Lima installation lock, kept after `destroy`. |
| `vm/limactl` (Mac), `vm/limactl-linux` (Linux), `vm/lima/` | Lima, `.sha256` stamp, disks and admin SSH private key in `_config/`. |
| `up-draft.json` | Unfinished setup answers. |
| `boxes/<box>.up.json` | Progress, pending sign-ins and answers until creation. |
| `boxes/<box>.cloud-config` | Cloud-config from `up`, deleted after its single-use host key is replaced. |
| `boxes/<box>.run.json` | Apply with no recorded finish. |
| `boxes/<box>.json` | Last working tailnet address. |
| `boxes/<box>.parked.json` | Date, former address and snapshot. Cloud labels take precedence. |
| `uninstalled/<hash>` | A receipt records completed removal for an SSH target until its next successful apply. |
| `boxes/<box>.yaml.uninstalled` | Archived config. The suffix `.uninstalling` marks unfinished local cleanup. |
| `boxes/<box>.destroyed.json` | Deletion date, cleared on recreation. |
| `boxes/<box>.requests.json` | Last known count of pending package requests. |
| `boxes/<box>.applied.json` | Last successful apply version, date, SSH host and port. |
| `last-box` | Last box used. |
| `ssh_config` | Aliases for `~/.ssh/config`. |
| `known_hosts`, `known_hosts.lock` | SSH pins and lock. |
| `credentials/` | Hetzner tokens (mode 600) when neither Keychain nor Secret Service is available. |

The [update check](../guides/upgrades.md#the-update-check) saves `update-check.json` in `~/.cache/keelbox/` (Linux) or `~/Library/Caches/keelbox/` (macOS). keelbox caches Ubuntu there. Login jobs use `~/Library/LaunchAgents/` on macOS and `$XDG_CONFIG_HOME/systemd/user/` (usually `~/.config/systemd/user/`) on Linux. Disabling autostart unlinks the Linux service. Running VMs keep it for shutdown until `destroy`.

## Environment

| Variable | Effect |
|---|---|
| `ACCESSIBLE` | Any value: for screen readers. Nothing is redrawn in place, and questions are plain lines, one at a time. |
| `NO_COLOR` | Any value: no colour. Layout stays. |
| `TERM` | `dumb`: plain text, as when the output is not a terminal. |
| `COLORFGBG` | The terminal's background, light or dark, read before the terminal is asked. |
| `FORCE_HYPERLINK` | `1`: links are OSC 8 hyperlinks. `0`: never. |
| `HCLOUD_TOKEN` | The Hetzner API token, used before `target.hetzner.token_file` and the credential store. |
| `CLAUDECODE`, `KEELBOX_AGENT` | Any value: an agent runs keelbox, so a question without a terminal names the command for you to run, not `--yes`. |
| `KEELBOX_CREDENTIAL_STORE` | `file`: tokens go in `~/.config/keelbox/credentials/`, not the Keychain or Secret Service. |
| `KEELBOX_INDEX_URL` | Another channel index, for a mirror. HTTPS only, and the release host it names must be one of keelbox's. |
| `KEELBOX_NO_UPDATE_CHECK`, `DO_NOT_TRACK`, `CI` | Any value: no [update check](../guides/upgrades.md#the-update-check). |
| `KEELBOX_RELEASE_URL` | While it is set, `self-update` and the download of the box's binary refuse to start. |
| `SUDO_USER` | Under sudo, `~` in key file paths is this user's home, not root's. |
