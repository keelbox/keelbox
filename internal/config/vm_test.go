package config

import (
	"strings"
	"testing"
)

const vmConfig = "version: 1\nbox: devbox\ntarget:\n  provider: vm\nusers:\n  admin:\n    ssh_authorized_keys: [\"ssh-ed25519 AAAA one\"]\n"

func TestVMDefaults(t *testing.T) {
	c, err := Parse([]byte(vmConfig), "devbox.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if want := (VM{CPUs: 2, MemoryGiB: 4, DiskGiB: 64, Autostart: "off"}); c.Target.VM != want {
		t.Errorf("target.vm: %+v, want %+v", c.Target.VM, want)
	}
	// Written into the config itself, so that the box, whose copy names no
	// VM, keeps the host's private address too.
	if c.Host.Firewall.PublicSSH != PublicSSHLAN {
		t.Errorf("public_ssh: %q", c.Host.Firewall.PublicSSH)
	}
}

func TestVMValidation(t *testing.T) {
	for _, tt := range []struct{ name, extra, want string }{
		{"cpus", "  vm: {cpus: 1}\n", "target.vm.cpus: 1 is too small for a box; use 2 or more"},
		{"negative", "  vm: {cpus: -4}\n", "target.vm.cpus"},
		{"memory", "  vm: {memory_gib: 2}\n", "target.vm.memory_gib"},
		{"disk", "  vm: {disk_gib: 10}\n", "target.vm.disk_gib"},
		{"autostart", "  vm: {autostart: always}\n", "target.vm.autostart"},
		{"host", "  ssh: {host: 127.0.0.1}\n", "target.ssh.host: remove it"},
		{"port", "  ssh: {port: 48200}\n", "target.ssh.port: remove it"},
		{"host key", "  ssh: {host_key: \"SHA256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\"}\n", "target.ssh.host_key: remove it"},
		{"unknown key", "  vm: {gpus: 1}\n", "gpus"},
		{"auto", "host:\n  firewall: {public_ssh: auto}\n", "set public_ssh: lan"},
		{"closed", "host:\n  firewall: {public_ssh: closed}\n", "set public_ssh: lan"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(strings.Replace(vmConfig, "users:\n", tt.extra+"users:\n", 1)), "devbox.yaml")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want %q", err, tt.want)
			}
		})
	}
	if _, err := Parse([]byte(strings.Replace(vmConfig, "users:\n", "host:\n  firewall: {public_ssh: open}\nusers:\n", 1)), "devbox.yaml"); err != nil {
		t.Errorf("open: %v", err)
	}
}
