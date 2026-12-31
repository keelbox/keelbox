package engine

import (
	"errors"
	"path"
	"strings"

	"github.com/keelbox/keelbox/internal/system"
)

// ProxyHint describes downloads on the box, including the first GitHub probe.
const ProxyHint = "A company proxy may block downloads. The apply service needs direct access or a transparent proxy. It does not inherit your shell's https_proxy."

// sourceUnreachable distinguishes network failures from a bad package,
// a missing release, a checksum mismatch or a busy package manager.
func sourceUnreachable(err error) bool {
	var exit *system.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	switch path.Base(exit.Cmd.Name) {
	case "curl":
		switch exit.Result.ExitCode {
		case 5, 6, 7, 28, 35, 56, 60, 97:
			return true
		}
	case "apt-get", "git", "mise":
	default:
		return false
	}
	return connectionProblem(exit.Result)
}

func connectionProblem(r system.Result) bool {
	msg := strings.ToLower(r.Stderr + "\n" + r.Stdout)
	for _, reason := range []string{
		"could not resolve", "temporary failure resolving", "dns error",
		"could not connect", "failed to connect", "unable to connect",
		"connection refused", "connection timed out", "network is unreachable",
		"proxy authentication", "error: 407", "certificate verification failed", "tls handshake",
	} {
		if strings.Contains(msg, reason) {
			return true
		}
	}
	return false
}

func sourceFix(box string) string {
	return ProxyHint + " Allow the box to reach the source, then run keelbox apply " + box
}
