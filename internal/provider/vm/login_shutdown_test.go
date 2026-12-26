package vm

import (
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"
)

func TestPowerButton(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		reply string
		ok    bool
	}{
		{`{"return":{}}`, true},
		{`{"error":{"desc":"refused"}}`, false},
	} {
		ln, err := net.Listen("unix", "qmp.sock")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- answerPowerButton(ln, tc.reply) }()
		err = powerButton(t.Context(), "qmp.sock")
		_ = ln.Close()
		if serverErr := <-done; serverErr != nil {
			t.Fatal(serverErr)
		}
		if (err == nil) != tc.ok {
			t.Errorf("reply %s: %v", tc.reply, err)
		}
	}
}

func answerPowerButton(ln net.Listener, reply string) error {
	c, err := ln.Accept()
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(c, `{"QMP":{}}`); err != nil {
		return err
	}
	dec := json.NewDecoder(c)
	for _, want := range []string{"qmp_capabilities", "system_powerdown"} {
		var cmd struct{ Execute string }
		if err := dec.Decode(&cmd); err != nil {
			return err
		}
		if cmd.Execute != want {
			return fmt.Errorf("got %q, want %q", cmd.Execute, want)
		}
		if want == "qmp_capabilities" {
			if _, err := fmt.Fprintln(c, `{"return":{}}`); err != nil {
				return err
			}
		}
	}
	_, err = fmt.Fprintln(c, `{"event":"POWERDOWN"}`, reply)
	return err
}
