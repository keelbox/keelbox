package vm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// StopLogin runs in the user service's ExecStop. The config or the SSH
// network may already be gone. Use the virtual power button and wait for
// Ubuntu before systemd terminates the remaining processes in the unit.
func (v *VMs) StopLogin(ctx context.Context, box, instance string) error {
	r, err := v.Load(box)
	if err != nil || r == nil || r.Instance() != instance {
		return err
	}
	// ExecStop also runs if start found a VM already running outside
	// the service. Leave that VM alone.
	dir := v.instanceDir(r)
	ours, err := inLoginService(dir)
	if err != nil || !ours {
		return err
	}
	if _, err := v.owned(ctx, r); err != nil {
		return err
	}
	if !r.Stopping {
		if err := powerButton(ctx, filepath.Join(dir, "qmp.sock")); err != nil {
			return err
		}
	}
	return v.WaitOff(ctx, r)
}

func inLoginService(dir string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, "qemu.pid"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid < 1 {
		return false, errors.New("invalid QEMU process ID")
	}
	group, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return false, err
	}
	other, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return bytes.Equal(group, other), err
}

// powerButton speaks QMP to the socket of the checked instance. Unlike
// limactl stop, this does not kill QEMU after three minutes.
func powerButton(ctx context.Context, socket string) error {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	dec := json.NewDecoder(conn)
	var greeting struct{ QMP json.RawMessage }
	if err := dec.Decode(&greeting); err != nil {
		return err
	}
	if greeting.QMP == nil {
		return errors.New("expected a QMP greeting")
	}
	for _, command := range []string{"qmp_capabilities", "system_powerdown"} {
		if err := json.NewEncoder(conn).Encode(map[string]string{"execute": command}); err != nil {
			return err
		}
		for {
			var reply map[string]json.RawMessage
			if err := dec.Decode(&reply); err != nil {
				return err
			}
			if reply["event"] != nil {
				continue
			}
			if reply["return"] == nil {
				return fmt.Errorf("QEMU refused %s: %s", command, reply["error"])
			}
			break
		}
	}
	return nil
}
