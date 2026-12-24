package vm

import (
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// guestGateway is the address Lima's user-mode network gives the Mac's end
// of every connection forwarded into the guest.
const guestGateway = "192.168.5.2"

// Guest is what the VM needs to know of its box.
type Guest struct {
	Admin string   // the admin account's name
	Keys  []string // public keys that may log in as it
	Size  Size
}

type obj = map[string]any

// template is the Lima config of a box's VM: Lima's plain mode, with
// nothing of the Mac shared with the guest and one forward, from a loopback
// port of the Mac to the guest's sshd.
func (v *VMs) template(r *Record, g Guest) ([]byte, error) {
	return yaml.Marshal(obj{
		"minimumLimaVersion": "2.3.0",
		"vmType":             "vz",
		"arch":               "aarch64",
		"plain":              true,
		"images":             []obj{{"location": v.seed(r), "arch": "aarch64", "digest": "sha256:" + v.Pins.UbuntuImage.SHA256[arch]}},
		"cpus":               g.Size.CPUs,
		"memory":             gib(g.Size.MemoryGiB),
		"disk":               gib(g.Size.DiskGiB),
		"user":               obj{"name": g.Admin, "uid": 1000, "home": "/home/" + g.Admin, "comment": "keelbox admin", "shell": "/bin/bash"},
		"ssh":                obj{"localPort": r.Port, "loadDotSSHPubKeys": false, "forwardAgent": false},
		"networkOpts":        obj{"hostLoopback": false},
		"propagateProxyEnv":  false,
		"upgradePackages":    false,
		"containerd":         obj{"system": false, "user": false},
		"mounts":             []obj{},
		"audio":              obj{"device": "none"},
		"video":              obj{"display": "none"},
		"param":              r.params(),
		"provision": []obj{
			{"mode": "boot", "script": fill(bootScript, g)},
			{"mode": "system", "script": fill(systemScript, g)},
		},
	})
}

func gib(n int) string { return fmt.Sprintf("%dGiB", n) }

func fill(script string, g Guest) string {
	return strings.NewReplacer("@ADMIN@", g.Admin, "@GATEWAY@", guestGateway, "@MARK@", consoleMark,
		"@KEYS@", strings.Join(g.Keys, "\n")).Replace(script)
}

// bootScript runs at every start, before cloud-init makes accounts and
// before sshd starts.
const bootScript = `#!/bin/sh
set -eu
# Ubuntu has groups with names an admin may want, such as admin itself, and
# useradd makes no user of such a name unless told to use the group.
if ! id @ADMIN@ >/dev/null 2>&1 && getent group @ADMIN@ >/dev/null; then
  useradd -m -g @ADMIN@ -u 1000 -s /bin/bash @ADMIN@
fi
# Lima leaves the connection it starts the VM over open and unused, which
# would read as somebody being logged in and hold back planned restarts.
cat > /etc/ssh/sshd_config.d/50-keelbox-vm.conf <<'END'
# Managed by keelbox: closes the idle connection Lima leaves at a start.
Match User @ADMIN@ Address @GATEWAY@
  UnusedConnectionTimeout 5m
END
`

// systemScript runs at every start, too. The first time it lets the admin's
// keys in, in the block that apply keeps from then on, so a key taken off
// the config does not come back. Each time it writes the guest's SSH host
// keys to its console, which Lima keeps in a file on the Mac: keelbox pins
// them from there, so no key is taken from the connection it vouches for.
const systemScript = `#!/bin/sh
set -eu
# Only the admin touches files in the admin's home.
runuser -u @ADMIN@ -- /bin/sh -eu <<'ADMIN_KEYS'
umask 077
keys="$HOME/.ssh/authorized_keys"
install -d -m 700 "$HOME/.ssh"
if ! grep -qF '# >>> keelbox keys >>>' "$keys"; then
  cat >> "$keys" <<'KEYS'
# >>> keelbox keys >>>
@KEYS@
# <<< keelbox keys <<<
KEYS
fi
ADMIN_KEYS
for k in /etc/ssh/ssh_host_*_key.pub; do
  echo "@MARK@ $PARAM_keelbox $PARAM_box $PARAM_id $(cut -d' ' -f1,2 "$k")" > /dev/hvc0
done
`
