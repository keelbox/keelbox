# Without the wizard: flags, CI, config by hand

```sh
keelbox up acme --provider ssh --host 203.0.113.10 --ssh-user root --host-key SHA256:... \
  --outbound internet-only --setup basics --git-name "Ada Lovelace" --git-email ada@example.com --yes
```

For a new box without a terminal, pass `--outbound internet-only` to limit direct connections to private networks, including Tailscale peers. Pass `--outbound open` to allow local connections. On resume, omit the flag or repeat the saved mode.

`--setup basics` installs your agents and tmux with two accounts, SSH keys, a firewall, updates and the hourly check. You run `keelbox reboot acme` for updates that need a restart. Without `--setup`, scripts get Everything. Both accept `--tailscale=false`.

Also supply `--provider`, the box name and `--yes`. Some providers need more flags.

- `--host` and `--host-key` with `--provider ssh` (`--host-key` only for a server keelbox has not connected to; the error lists its fingerprints to compare with the provider's console);
- `--token-file` with `hetzner`, unless a token is stored or `HCLOUD_TOKEN` is set;
- `--location` with `digitalocean`, and with `aws` or `gcp` when their CLI has no default;
- A separate [account choice](machine-in-use.md#existing-accounts) in the config for each existing login. Neither `--yes` nor `--adopt` accepts one.
- `--lan-ports` or `--adopt` with `ssh` or `local`, when the firewall would block a listening service or the first apply would cut off or replace something.

Without `--git-name` and `--git-email`, `git commit` on the box fails. On a private address, SSH defaults to `lan`. Your UFW rules still apply. See the [command reference](../reference/cli.md#up).

## Exit codes

| Code | When |
|---|---|
| 2 | An answer is missing. Nothing has changed; the message ends with an example command. |
| 3 | A step only you can do. The message names the command that continues. |

Exit 3 comes when the server refuses your SSH key or its sudo asks for a password, when the cloud's CLI is missing or signed out, when the cloud-config is printed for you to create the server, or when only the sign-ins are left (add `--skip-sign-in` to finish without them). See [all exit codes](../reference/cli.md#exit-codes).

OpenCode has no sign-in check, so scripts continue. To connect a provider, run `keelbox login acme opencode` in a terminal.

## A command per cloud

| Cloud | Command | The job needs |
|---|---|---|
| Hetzner | `keelbox up acme --provider hetzner --token-file /run/secrets/hetzner --outbound internet-only --yes` | the API token in a mode 600 file |
| AWS | `keelbox up acme --provider aws --location eu-central-1 --outbound internet-only --yes` | the AWS CLI and its credentials |
| DigitalOcean | `keelbox up acme --provider digitalocean --location fra1 --outbound internet-only --yes` | doctl, with its token in `DIGITALOCEAN_ACCESS_TOKEN` |
| Google Cloud | `keelbox up acme --provider gcp --gcp-project my-project --location europe-west3-a --outbound internet-only --yes` | gcloud, signed in |

Permissions each sign-in needs: [cloud sign-ins and permissions](credentials.md).

## Config by hand

```sh
keelbox init acme.yaml --box acme --provider ssh    # write a commented config
keelbox plan acme.yaml --ssh-user ubuntu            # what apply would change; changes nothing
keelbox apply acme.yaml --ssh-user ubuntu           # first apply, as the account that logs in now
keelbox login acme.yaml                             # the sign-ins, on your terminal
keelbox apply acme.yaml                             # closes SSH from the internet once the tailnet works
```

These are the commands `keelbox up` runs. Each takes a config path or the name of a box in `~/.config/keelbox/boxes/`. Drop `--ssh-user` so the next apply uses the configured admin login. For a cloud provider, `keelbox create acme.yaml` creates the server and applies in place of the first apply. With `provider: local`, `plan` and `apply` run themselves with sudo.

## A Tailscale auth key file

With an auth key in a file, `keelbox apply` joins the box to your tailnet without approval in a browser. Generate the key in the Tailscale admin console, where its tags and expiry are set, and save it to a file only you can read:

```sh
mkdir -p ~/.config/keelbox
(umask 077; cat > ~/.config/keelbox/tailscale.authkey)   # paste the key, Enter, Ctrl-D
```

```yaml
access:
  tailscale:
    auth_key_file: ~/.config/keelbox/tailscale.authkey
```

keelbox refuses a file others can read. The key never appears on a command line, and the copy on the box is deleted after the run.
