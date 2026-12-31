package system

import (
	"context"
	"strings"
	"testing"
)

// After a boot, before the first SSH connection, socket activation has not
// started ssh.service and /run/sshd does not exist: sshd -T refuses to run.
// The check reads the config in a mount namespace of its own instead.
func TestSSHDConfigWithoutRunSSHD(t *testing.T) {
	x := NewFake()
	x.On("sshd -T", Result{ExitCode: 255, Stderr: "Missing privilege separation directory: /run/sshd\n"})
	x.OK("unshare --mount --propagation private -- /bin/sh -c", "permitrootlogin no\n")
	out, err := SSHDConfig(context.Background(), x, "-C", "user=agent")
	if err != nil || out != "permitrootlogin no" {
		t.Fatalf("got %q, %v", out, err)
	}
	last := x.Calls[len(x.Calls)-1]
	if got := last.Args[len(last.Args)-3:]; got[0] != "sh" || got[1] != "-C" || got[2] != "user=agent" {
		t.Errorf("args not passed on: %q", last.Args)
	}
	// Any other failure is the config's and stays one.
	x = NewFake()
	x.On("sshd -T", Result{ExitCode: 255, Stderr: "/etc/ssh/sshd_config line 3: Bad configuration option: Nope\n"})
	if _, err := SSHDConfig(context.Background(), x); err == nil || x.Ran("unshare") {
		t.Errorf("err %v, unshare %v", err, x.Ran("unshare"))
	}

	// The fallback fails too: sshd's own reason first, then the fix.
	x = NewFake()
	x.On("sshd -T", Result{ExitCode: 255, Stderr: "Missing privilege separation directory: /run/sshd\n"})
	x.On("unshare", Result{ExitCode: 1, Stderr: "unshare: unshare failed: Operation not permitted\n"})
	_, err = SSHDConfig(context.Background(), x)
	if err == nil || !strings.Contains(err.Error(), "Missing privilege separation directory") || !strings.HasSuffix(err.Error(), "sudo install -d -m 0755 /run/sshd") ||
		!strings.Contains(err.Error(), "(unshare: unshare failed: Operation not permitted)") || strings.Contains(err.Error(), "mount -t tmpfs") {
		t.Errorf("fallback failed: %v", err)
	}
}

func TestSSHSettingsInterruptedInstall(t *testing.T) {
	x := NewFake()
	x.Fail("sshd -T")
	x.AddFile("/usr/sbin/sshd", "", 0755)
	x.OK("dpkg-query", "openssh-server iU\n")
	x.OK("systemctl show", "ActiveState=inactive\n")
	x.OK("ss -Hltnp", "")
	if eff, ports, err := SSHSettings(t.Context(), x, ""); err != nil || eff != "" || len(ports) != 1 || ports[0] != 22 {
		t.Errorf("Review must plan for the first start without suggesting package repair. Got %q, %v, %v.", eff, ports, err)
	}
	x.OK("ss -Hltnp", `LISTEN 0 128 *:22 *:* users:(("sshd",pid=5,fd=3))`)
	if _, _, err := SSHSettings(t.Context(), x, ""); err == nil || strings.Contains(err.Error(), "dpkg --configure") {
		t.Errorf("A live listener with unreadable settings must stop setup. Got %v.", err)
	}
}

func TestSSHSettingsUnpackedWithSocket(t *testing.T) {
	x := NewFake()
	x.AddFile("/usr/sbin/sshd", "", 0755)
	x.On("sshd -T", Result{ExitCode: 1, Stderr: "/etc/ssh/sshd_config: No such file or directory\n"})
	x.OK("systemctl show -p ActiveState ssh.socket", "ActiveState=active\n")
	x.OK("systemctl show -p ActiveState ssh.service", "ActiveState=inactive\n")
	x.OK("dpkg-query", "openssh-server iU \n")
	const stop = "sudo systemctl stop ssh.socket"
	if _, _, err := SSHSettings(t.Context(), x, ""); err == nil || !strings.Contains(err.Error(), stop) || strings.Contains(err.Error(), "sudo sshd -T") {
		t.Fatalf("Missing config after unpack: %v", err)
	}
	if _, _, err := SSHSettings(t.Context(), x, "203.0.113.5 50000 192.0.2.1 22"); err == nil || strings.Contains(err.Error(), stop) {
		t.Errorf("Remote connection: %v", err)
	}
	x.AddFile("/etc/ssh/sshd_config", "Nope yes\n", 0644)
	x.On("sshd -T", Result{ExitCode: 1, Stderr: "/etc/ssh/sshd_config line 1: Bad configuration option: Nope\n"})
	if _, _, err := SSHSettings(t.Context(), x, ""); err == nil || !strings.Contains(err.Error(), "sudo sshd -T") || strings.Contains(err.Error(), stop) {
		t.Errorf("Broken config after unpack: %v", err)
	}
}

func TestSSHSettingsRemovedServer(t *testing.T) {
	const stop = "sudo systemctl stop "
	for _, unit := range []string{"ssh.socket", "ssh.service", "ssh.service ssh.socket"} {
		fix := stop + unit + " at the machine itself"
		for _, connection := range []string{"", "203.0.113.5 50000 192.0.2.1 22"} {
			x := NewFake()
			x.Fail("sshd -T")
			x.OK("systemctl show -p ActiveState", "ActiveState=inactive\n")
			for _, name := range strings.Fields(unit) {
				x.OK("systemctl show -p ActiveState "+name, "ActiveState=active\n")
			}
			_, _, err := SSHSettings(t.Context(), x, connection)
			if err == nil || (connection == "" && !strings.Contains(err.Error(), fix)) || (connection != "" && strings.Contains(err.Error(), stop)) {
				t.Errorf("%s active, connection %q: %v", unit, connection, err)
			} else if connection == "" && (!strings.Contains(err.Error(), "at the machine itself") || !strings.Contains(err.Error(), "ends SSH access until setup finishes")) {
				t.Errorf("Missing warning: %v", err)
			}
			// A server which is there but has a broken config needs another fix.
			x.AddFile("/usr/sbin/sshd", "", 0755)
			if _, _, err := SSHSettings(t.Context(), x, connection); err == nil || !strings.Contains(err.Error(), "sudo sshd -T") || strings.Contains(err.Error(), stop) {
				t.Errorf("Installed server: %v", err)
			}
		}
	}
	// The removed socket unit may no longer answer at all.
	x := NewFake()
	x.Fail("sshd -T")
	x.Fail("systemctl show -p ActiveState ssh.socket")
	x.OK("systemctl show -p ActiveState ssh.service", "ActiveState=active\n")
	if _, _, err := SSHSettings(t.Context(), x, ""); err == nil || !strings.Contains(err.Error(), stop+"ssh.service at the machine itself") {
		t.Errorf("Only ssh.service remains: %v", err)
	}
}
