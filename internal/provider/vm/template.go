package vm

import (
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The VZ network and the private IPv4 network we give passt each
// present incoming SSH connections from their own gateway.
const (
	vzGateway    = "192.168.5.2"
	linuxGateway = "192.168.105.2"
)

func machine(arch string) string {
	if arch == "amd64" {
		return "x86_64"
	}
	return "aarch64"
}

// Guest is what the VM needs to know of its box.
type Guest struct {
	Admin string   // the admin account's name
	Keys  []string // public keys that may log in as it
	Size  Size
}

type obj = map[string]any

// template is the Lima config of a box's VM: Lima's plain mode, with
// nothing of the host shared with the guest and one forward, from a loopback
// port of the host to the guest's sshd.
func (v *VMs) template(r *Record, g Guest) ([]byte, error) {
	arch := machine(v.Arch)
	gateway := vzGateway
	doc := obj{
		"minimumLimaVersion": "2.3.0",
		"vmType":             "vz",
		"arch":               arch,
		"plain":              true,
		"images":             []obj{{"location": v.seed(r), "arch": arch, "digest": "sha256:" + v.Pins.UbuntuImage.SHA256[v.Arch]}},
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
	}
	if v.OS == "linux" {
		gateway = linuxGateway
		doc["vmType"] = "qemu"
		doc["vmOpts"] = obj{"qemu": obj{"cpuType": obj{arch: "host"}}}
		// QEMU rejects networkOpts.hostLoopback. The launcher replaces
		// its default user network with passt and no gateway mapping.
		delete(doc, "networkOpts")
		doc["hostResolver"] = obj{"enabled": false}
	}
	doc["provision"] = []obj{
		{"mode": "boot", "script": fill(bootScript, g, gateway)},
		{"mode": "system", "script": fill(systemScript, g, gateway)},
	}
	return yaml.Marshal(doc)
}

func gib(n int) string { return fmt.Sprintf("%dGiB", n) }

func fill(script string, g Guest, gateway string) string {
	return strings.NewReplacer("@ADMIN@", g.Admin, "@GATEWAY@", gateway, "@MARK@", consoleMark,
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
// keys to its console, which Lima keeps in a file on the host: keelbox pins
// them from there, so no key is taken from the connection it vouches for.
const systemScript = `#!/bin/sh
set -eu
# Tie the guest watch to this Lima instance on each boot.
printf '%s\n' "$PARAM_id" > /run/keelbox-vm
if [ ! -e /etc/keelbox/admin.account ] && [ ! -e /etc/keelbox/keelbox.yaml ]; then
  install -d -m 755 /etc/keelbox
  (umask 077; printf '%s\n' '# Managed by keelbox. Bootstrap admin.' '@ADMIN@' > /etc/keelbox/admin.account)
fi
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
