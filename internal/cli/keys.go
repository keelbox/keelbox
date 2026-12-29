package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/keelbox/keelbox/internal/config"
	"github.com/keelbox/keelbox/internal/modules"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/prompt"
	"github.com/keelbox/keelbox/internal/provider"
)

// Only validated public data goes to the staged binary. In particular
// the path of a .pub file is meaningful only on this computer.
type keyRequest struct {
	Box, Add, Remove, Mine      string
	AgentOnly, ExplicitIdentity bool
	localSession                bool // set on the box for a local SSH, tmux or screen session
}

type keyResult struct {
	Keys        []keyRow
	Managed     keysOnBox
	Changed     bool
	Removed     string
	Notes       []string
	AgentErrors []string
	recovered   bool // this computer added other keys to its config
}

type keyRow struct {
	User        string `json:"user"`
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Comment     string `json:"comment"`
	Managed     bool   `json:"managed"`
	Mine        bool   `json:"this_computer"`
	File        string `json:"file"`
	Missing     bool   `json:"missing,omitempty"`
	Unchecked   bool   `json:"unchecked,omitempty"`
	Removed     bool   `json:"removed,omitempty"`
}

func keyInfo(line string) keyRow {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return keyRow{}
	}
	k := provider.HostKey{Type: fields[0], Blob: fields[1]}
	return keyRow{Type: plain.Line(k.Type), Fingerprint: k.Fingerprint(), Comment: plain.Line(strings.Join(fields[2:], " "))}
}

func (r keyRow) short() string {
	return r.Fingerprint[:min(len(r.Fingerprint), len("SHA256:")+12)]
}

var errPrivateKey = errors.New("that is a private key. Keep it on its computer. Get the public line there with keelbox keys --mine")
var errPublicKey = errors.New("give one OpenSSH public key line or a .pub file. Get the line with keelbox keys --mine")

func privateKey(s string) bool {
	return strings.Contains(s, "PRIVATE KEY") || strings.Contains(s, "PuTTY-User-Key-File-")
}

const maxKey = 16 << 10

func publicLine(arg string) (string, error) {
	line := arg
	if privateKey(line) {
		return "", errPrivateKey
	}
	if !config.PublicKey(strings.TrimSpace(arg)) {
		f, err := os.Open(config.ExpandHome(arg))
		if err != nil {
			return "", errPublicKey
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, maxKey+1))
		if err != nil {
			return "", errPublicKey
		}
		line = string(b)
		if privateKey(line) {
			return "", errPrivateKey
		}
		if !strings.HasSuffix(arg, ".pub") {
			return "", errPublicKey
		}
	}
	return checkPublicLine(line)
}

// checkPublicLine never interprets a peer's input as a file name.
func checkPublicLine(line string) (string, error) {
	if privateKey(line) || len(line) > maxKey {
		return "", errPublicKey
	}
	line = strings.TrimSpace(line)
	if !config.PublicKey(line) || !plain.Safe(line) {
		return "", errPublicKey
	}
	// The config checks the key type. Ask OpenSSH to check the encoded
	// data too, without ever printing its diagnostics or reading a secret.
	check := exec.Command("ssh-keygen", "-l", "-f", "-")
	check.Stdin = strings.NewReader(line + "\n")
	if check.Run() != nil {
		return "", errPublicKey
	}
	return line, nil
}

func keyArgs(o *options, pos []string) ([]string, error) {
	usage := errors.New("use keys [box], keys add [box] KEY|FILE.pub or keys remove [box] FINGERPRINT|COMMENT. See keelbox help keys")
	if len(pos) > 0 && (pos[0] == "add" || pos[0] == "remove") {
		if len(pos) < 2 || len(pos) > 3 || o.json || o.mine {
			return nil, usage
		}
		o.sub, o.keyArg = pos[0], pos[len(pos)-1]
		pos = pos[1 : len(pos)-1]
		if o.keyArg == "" {
			return nil, usage
		}
		if o.sub == "add" {
			line, err := publicLine(o.keyArg)
			if err != nil {
				return nil, err
			}
			o.keyArg = line
		} else if !plain.Safe(o.keyArg) {
			return nil, usage
		}
	}
	if len(pos) > 1 || o.agentOnly && o.sub != "add" || o.mine && o.json {
		return nil, usage
	}
	return pos, nil
}

func myKey(identity string) string {
	if k, err := findKey(identity); err == nil && k != nil && config.PublicKey(k.public) && plain.Safe(k.public) {
		return k.public
	}
	return ""
}

func printMine(identity string, out, stderr io.Writer) int {
	line := myKey(identity)
	if line == "" {
		failf(stderr, "no public SSH key found. Create a pair on this computer with ssh-keygen -t ed25519")
		return 1
	}
	fmt.Fprintln(out, line)
	return 0
}

func (q keyRequest) retry(ref string) string {
	switch {
	case q.Add != "":
		cmd := "keelbox keys add " + ref + " " + shellWords([]string{q.Add})
		if q.AgentOnly {
			cmd += " --agent-only"
		}
		return cmd
	case q.Remove != "":
		return "keelbox keys remove " + ref + " " + shellWords([]string{q.Remove})
	}
	return "keelbox keys " + ref
}

// Once writes begin, even a failed add can have granted access.
func (q keyRequest) addWarning(ref string) string {
	if q.Add == "" {
		return ""
	}
	account := "the admin account with sudo"
	if q.AgentOnly {
		account = "the agent account"
	}
	return fmt.Sprintf("\nThis key may already open %s. To revoke it, run keelbox keys remove %s %s", account, ref, keyInfo(q.Add).Fingerprint)
}

func cmdKeys(ctx context.Context, cfg *config.Config, o options, p *prompt.Prompter, out, stderr io.Writer) int {
	if o.mine {
		return printMine(cfg.Target.SSH.IdentityFile, out, stderr)
	}
	ref := boxRef(cfg, o.configFile)
	identity := cfg.Target.SSH.IdentityFile
	q := keyRequest{Box: cfg.Box, AgentOnly: o.agentOnly, Mine: keyInfo(myKey(identity)).Fingerprint, ExplicitIdentity: identity != ""}
	switch o.sub {
	case "add":
		q.Add = o.keyArg
		access := "the agent's work and admin access with sudo"
		if q.AgentOnly {
			admin, err := cfg.Users.Admin.AllKeys()
			if err != nil {
				failf(stderr, "%v. Check the public key files and repeat %s", err, q.retry(ref))
				return 1
			}
			if hasSSHKey(admin, q.Add) {
				failf(stderr, "this config already gives that key admin access. On a different computer run keelbox keys --mine")
				return 1
			}
			access = "the agent's work only, with the agent's current permissions"
			if cfg.AgentSudo() {
				access += " (including sudo)"
			}
		}
		fmt.Fprintf(out, "%s\nAdding this key to %s gives %s.\n", keyLabel(q.Add), q.Box, access)
		if !o.yes {
			if !p.Interactive() {
				again := q.retry(ref)
				failf(stderr, "adding a key needs confirmation. %s", orOwner("Run "+again+" --yes", again))
				return 2
			}
			yes, err := p.Confirm("Add this key?", false)
			if err != nil {
				fail(stderr, err)
				return 1
			}
			if !yes {
				fmt.Fprintln(out, nothingChanged)
				return exitDeclined
			}
		}
	case "remove":
		q.Remove = o.keyArg
	}
	r, code := applyKeyRequest(ctx, cfg, o, q, p, out, stderr, nil)
	if code != 0 {
		return code
	}
	if o.sub == "" {
		if o.json {
			_ = json.NewEncoder(out).Encode(r.Keys)
			return 0
		}
		for _, k := range r.Keys {
			source := ""
			if !k.Managed {
				source = "  (not put there by keelbox)"
			}
			if k.Missing {
				source += "  (missing from the managed block)"
			}
			if k.Unchecked {
				source += "  (file not checked)"
			}
			if strings.HasSuffix(k.File, "/authorized_keys2") {
				source += "  (authorized_keys2)"
			}
			if k.Removed {
				source += "  (marked for removal)"
			}
			if k.Mine {
				source += "  (this computer)"
			}
			fmt.Fprintf(out, "%-12s %s %s%s  %s\n", k.User, k.Type, k.short(), source, k.Comment)
		}
		return 0
	}
	switch {
	case r.Removed != "":
		fmt.Fprintf(out, "Removed %s from %s.\n", keyLabel(r.Removed), q.Box)
	case !r.Changed:
		fmt.Fprintf(out, "Key already present on %s.\n", q.Box)
	default:
		fmt.Fprintf(out, "Added %s to %s.\n", keyLabel(q.Add), q.Box)
	}
	return 0
}

// applyKeyRequest is shared by keys and an approved invitation.
func applyKeyRequest(ctx context.Context, cfg *config.Config, o options, q keyRequest, p *prompt.Prompter, out, stderr io.Writer, beforeSend func()) (keyResult, int) {
	var r keyResult
	ref := boxRef(cfg, o.configFile)
	// An invitation gives its own warning for all outstanding requests.
	var warning string
	if beforeSend == nil {
		beforeSend = func() {}
		warning = q.addWarning(ref)
	}
	// Keep prompts and host key notices out of the JSON.
	sh, err := boxShell(ctx, cfg, o, cfg.Users.Admin.Name, stderr, stderr)
	if err != nil {
		fail(stderr, err)
		return r, 1
	}
	data, _ := json.Marshal(q)
	var result bytes.Buffer
	if sh.ssh != nil {
		sh.ssh.Stdout = &result
		if err := sh.ssh.RunKeys(ctx, string(data), beforeSend); err != nil {
			failure := sshFailure(ctx, err, cfg, sh.ssh, o, "keys")
			// Only the command after upload returns ssh's exit error.
			var ee *exec.ExitError
			if q.Add != "" && errors.As(err, &ee) && (ee.ExitCode() == 255 || ee.ExitCode() < 0) {
				failure = fmt.Errorf("%w%s", failure, warning)
			}
			return r, exitCode(failure, stderr)
		}
	} else if os.Geteuid() == 0 {
		beforeSend()
		if code := keysHereAsRoot(ctx, string(data), &result, stderr); code != 0 {
			return r, code
		}
	} else {
		self, err := os.Executable()
		if err != nil {
			failf(stderr, "%v. Try again with %s", err, q.retry(ref))
			return r, 1
		}
		args := []string{"--preserve-env=SSH_CONNECTION,TMUX,STY", "env", envChild + "=1", self, "__keys", string(data)}
		if !p.Interactive() {
			args = append([]string{"-n"}, args...)
		}
		beforeSend()
		if code := sudoRun(ctx, args, &result, stderr); code != 0 {
			if code == 1 && !p.Interactive() && sudoNeedsPassword() {
				failf(stderr, "sudo asks for a password. In a terminal run %s", q.retry(ref))
			}
			return r, code
		}
	}
	if json.Unmarshal(result.Bytes(), &r) != nil {
		failf(stderr, "could not read the reply from %s. Check with keelbox keys %s%s", cfg.Box, ref, warning)
		return r, 1
	}
	for _, note := range r.Notes {
		notef(stderr, "%s", note)
	}
	if q.Add == "" && q.Remove == "" {
		return r, 0
	}
	if len(r.Managed.Admin) == 0 || q.Remove != "" && r.Removed == "" || q.Add != "" && (!hasSSHKey(r.Managed.Agent, q.Add) || !q.AgentOnly && !hasSSHKey(r.Managed.Admin, q.Add)) {
		failf(stderr, "could not confirm the key change. Check with keelbox keys %s%s", ref, warning)
		return r, 1
	}
	for _, problem := range r.AgentErrors {
		failf(stderr, "admin revocation finished, agent revocation incomplete. %s", problem)
	}
	if real, _ := filepath.EvalSymlinks(o.configFile); real != modules.ConfigPath {
		extra, err := editKeyConfig(o.configFile, q, r)
		if err != nil {
			failf(stderr, "confirmed the key record on %s, but could not update %s (%v). Edit it by hand.\n%s%s", cfg.Box, displayPath(o.configFile), err, keyEditAdvice(cfg, r), warning)
			return r, 1
		}
		r.recovered = len(extra) > 0
		for _, k := range extra {
			if _, err := fmt.Fprintf(out, "Copied %s key %s from the box to this computer's config. To revoke it, run keelbox keys remove %s %s\n",
				k.account, keyLabel(k.key), ref, keyInfo(k.key).Fingerprint); err != nil {
				failf(stderr, "could not show the other keys added to this config. Check with keelbox keys %s", ref)
				return r, 1
			}
		}
	}
	if len(r.AgentErrors) > 0 {
		return r, 1
	}
	return r, 0
}
