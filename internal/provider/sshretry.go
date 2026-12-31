package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// WithSSHRetry remembers which SSH ports have answered during this command.
// A different login on the same port counts towards the same UFW limit.
func WithSSHRetry(ctx context.Context, quiet time.Duration, notices io.Writer) context.Context {
	return context.WithValue(ctx, retryKey{}, &sshRetry{quiet: quiet, notices: notices, stop: ctx.Done()})
}

// WithoutSSHRetry leaves retries to a caller with its own reconnect loop.
func WithoutSSHRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, retryKey{}, (*sshRetry)(nil))
}

type retryKey struct{}
type sshRetry struct {
	quiet   time.Duration
	notices io.Writer
	stop    <-chan struct{} // Ctrl-C even during cloud cleanup with WithoutCancel
	seen    sync.Map        // Addr -> true
}

// Connected records a successful probe, even before the first login.
func (s *SSH) Connected(ctx context.Context) {
	if r, _ := ctx.Value(retryKey{}).(*sshRetry); r != nil {
		r.seen.Store(Addr{s.Host, firstPort(s.Port)}, true)
	}
}

// ErrSSHRefused is a refusal reported by the local SSH client before login.
var ErrSSHRefused = errors.New("connection refused")

// sshCommand is system.ParsedCommand for output keelbox reads, or
// exec.CommandContext for output the caller sees in their own locale.
type sshCommand func(ctx context.Context, name string, args ...string) *exec.Cmd

// Only ssh's own connect error can justify another try. A remote command
// can print the same line on stderr and exit 255, so keep the client's
// diagnostics separate with -E. Terminal streams go straight to ssh.
func (s *SSH) runSSH(ctx context.Context, command sshCommand, args []string, stdin *os.File, stdout, stderr io.Writer) error {
	run := func(args []string) error {
		cmd := command(ctx, "ssh", args...)
		if stdin != nil {
			cmd.Stdin = stdin
		}
		cmd.Stdout, cmd.Stderr = stdout, stderr
		if s.Shielded {
			cmd.SysProcAttr = ownGroup()
		}
		return cmd.Run()
	}
	r, _ := ctx.Value(retryKey{}).(*sshRetry)
	if r == nil {
		return run(args)
	}
	a := Addr{s.Host, firstPort(s.Port)}
	for attempt := 0; ; attempt++ {
		log, err := os.CreateTemp("", "keelbox-ssh-*.log")
		if err != nil {
			return run(args) // No way to distinguish a refusal. Run once.
		}
		log.Close()
		err = run(append([]string{"-E", log.Name()}, args...))
		b, readErr := os.ReadFile(log.Name())
		_ = os.Remove(log.Name())
		ee, exited := errors.AsType[*exec.ExitError](err)
		if err == nil || exited && ee.ExitCode() > 0 && ee.ExitCode() < 255 {
			s.Connected(ctx)
		}
		prefix := fmt.Sprintf("ssh: connect to host %s port %d: ", a.Host, a.Port)
		if !exited || ee.ExitCode() != 255 || readErr != nil || !strings.EqualFold(strings.TrimSpace(string(b)), prefix+ErrSSHRefused.Error()) {
			if len(b) > 0 && stderr != nil {
				_, _ = stderr.Write(b)
			}
			return err
		}
		// Further probes of a port still refusing us get no second wait.
		if _, seen := r.seen.LoadAndDelete(a); !seen || attempt > 0 || ctx.Err() != nil {
			if stdin != nil {
				_, _ = stderr.Write(b)
			}
			return fmt.Errorf("%w: %s%w", err, prefix, ErrSSHRefused)
		}
		fmt.Fprintf(r.notices, "keelbox: %s refused a new SSH connection. It may limit connections. Waiting %s before trying once more.\n", a.Host, r.quiet)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.stop:
			return context.Canceled
		case <-time.After(r.quiet):
		}
	}
}
