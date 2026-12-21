package modules

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/system"
	"github.com/keelbox/keelbox/internal/watch"
)

// Claude Code Remote Control (docs/adr/0023-remote-control.md): with
// sessions.remote_control.enabled, `claude remote-control` runs in server
// mode as a user service for the agent, so the Claude app and
// claude.ai/code start and steer sessions on the box. Claude Code makes
// outbound HTTPS requests only; nothing listens on the box.
//
// keelbox never signs in. Until the user's own sign-in (keelbox login) makes
// `claude auth status` succeed, the unit's ExecCondition skips it: it is
// inactive, not failed, and doctor says it waits for the sign-in.

// RemoteControlUnit is the agent's user service.
const RemoteControlUnit = watch.RemoteControlUnit

// RemoteControlCommand is the server's command line, run from the directory.
func RemoteControlCommand(spawn, box string) string {
	return "claude remote-control --spawn " + spawn + " --remote-control-session-name-prefix " + box
}

func remoteControlUnit(home, dir, spawn, box string) string {
	return fmt.Sprintf(`# Managed by keelbox (sessions.remote_control). Claude Code Remote Control
# in server mode: open claude.ai/code or the Claude app (Code) to start or
# steer sessions on this box. Sessions are named %[3]s-<words>.
[Unit]
Description=Claude Code Remote Control (keelbox)
Documentation=https://code.claude.com/docs/en/remote-control
Wants=network-online.target
After=network-online.target
# A server that keeps failing (no Remote Control on the account, the first
# run's questions unanswered) stops after six tries an hour; the keelbox
# watchdog tries again after 15 minutes, a few times a day, and keelbox
# login or keelbox apply starts it again.
StartLimitIntervalSec=1h
StartLimitBurst=6

[Service]
Type=exec
WorkingDirectory=%[1]s/%[2]s
Environment=PATH=%[1]s/.local/share/mise/shims:%[1]s/.local/bin:/usr/local/bin:/usr/bin:/bin
# Skipped, not failed, until you sign in with keelbox login. Only the exit
# code is used.
ExecCondition=/bin/sh -c 'exec claude auth status >/dev/null 2>&1'
ExecStart=/bin/sh -c 'exec %[4]s'
# Without a terminal the server redraws its status line every second:
# hundreds of thousands of journal lines a day. Its output goes nowhere;
# errors still reach the journal.
StandardOutput=null
StandardError=journal
# Server mode exits after about ten minutes without network, with an exit
# code not yet known: restart on any exit, backing off from 30 s to 10 min.
Restart=always
RestartSec=30
RestartSteps=5
RestartMaxDelaySec=10min
# A stop is Ctrl+C to the server, which leaves its sessions to come back
# when it starts again; the keelbox watchdog starts it when it stays down.
KillSignal=SIGINT

[Install]
WantedBy=default.target
`, home, dir, box, RemoteControlCommand(spawn, box))
}

// claudeSignedIn reports whether the agent's Claude Code is signed in, from
// the exit code of the vendor's own status command only.
func claudeSignedIn(ctx context.Context, e *engine.Env) bool {
	return system.Succeeds(ctx, e.X, system.As(e.Cfg.Users.Agent.Name, e.AgentTool("claude"), "auth", "status"))
}

// RemoteControlState is the unit as systemd reports it.
type RemoteControlState struct {
	Active, Sub, Result string
	Restarts            string
}

func remoteControlState(ctx context.Context, e *engine.Env) RemoteControlState {
	out, _ := system.Output(ctx, e.X, userctl(e.Cfg.Users.Agent.Name, "show", "-p", "ActiveState,SubState,Result,NRestarts", RemoteControlUnit))
	kv := engine.ParseEnvFile(out)
	return RemoteControlState{Active: kv["ActiveState"], Sub: kv["SubState"], Result: kv["Result"], Restarts: kv["NRestarts"]}
}

func remoteControlSteps(e *engine.Env) []engine.Step {
	u := e.AgentUser()
	c := e.Cfg
	dir, spawn := c.RemoteControlDir(), c.RemoteControlSpawn()
	unitPath := u.Home + "/.config/systemd/user/" + RemoteControlUnit
	link := u.Home + "/.config/systemd/user/default.target.wants/" + RemoteControlUnit
	return []engine.Step{
		engine.DirStep("claude-remote-control-dir", u.Home+"/"+dir, 0, u.Name, ""),
		engine.FileStep("claude-remote-control-unit", engine.File{
			Path: unitPath, Content: []byte(remoteControlUnit(u.Home, dir, spawn, c.Box)), Mode: 0o644, Owner: u.Name,
			OnChange: func(ctx context.Context, e *engine.Env) error {
				return restartUserUnit(ctx, e, u, RemoteControlUnit, true)
			},
		}),
		{
			Name: "claude-remote-control-service",
			Soft: true,
			User: u.Name,
			Check: func(ctx context.Context, e *engine.Env) (engine.Status, error) {
				if st, err := e.FS(u.Name).Stat(link); err != nil || !st.Exists {
					return engine.Pending("enable %s for %s", RemoteControlUnit, u.Name), err
				}
				if claudeSignedIn(ctx, e) && !system.Succeeds(ctx, e.X, userctl(u.Name, "is-active", "--quiet", RemoteControlUnit)) {
					return engine.Pending("start %s (Claude Code is signed in)", RemoteControlUnit), nil
				}
				return engine.Converged(), nil
			},
			Apply: func(ctx context.Context, e *engine.Env) error {
				if err := startUserManager(ctx, e, u); err != nil {
					return err
				}
				signedIn := claudeSignedIn(ctx, e)
				cmds := []system.Cmd{userctl(u.Name, "daemon-reload"), userctl(u.Name, "enable", RemoteControlUnit)}
				if signedIn {
					cmds = append(cmds, userctl(u.Name, "reset-failed", RemoteControlUnit), userctl(u.Name, "restart", RemoteControlUnit))
				}
				for _, cmd := range cmds {
					if _, err := e.X.Run(ctx, cmd); err != nil {
						return err
					}
				}
				if signedIn && !remoteControlComesUp(ctx, e) {
					// Its first run asks the user two questions on a
					// terminal; until they answer, it cannot run. That is
					// the user's step, not a failure of the box.
					return engine.Defer("Claude Code Remote Control needs your answers on a terminal once (enable Remote Control, trust ~/%s): keelbox login %s claude-code", c.RemoteControlDir(), c.Box)
				}
				return nil
			},
		},
	}
}

// rcSettle is how long apply gives the restarted server to run. rcSteady is
// how long it must then stay running, without a restart, to count as up: a
// server whose first-run questions are unanswered starts, exits within a
// second or two and is started again by systemd, so one "running" reading
// proves nothing.
var rcSettle, rcSteady, rcPoll = 10 * time.Second, 6 * time.Second, time.Second

// remoteControlComesUp waits briefly for the service to run, and then for
// it to stay running: still up after rcSteady, with no restart in between.
func remoteControlComesUp(ctx context.Context, e *engine.Env) bool {
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	running := func(st RemoteControlState) bool { return st.Active == "active" && st.Sub == "running" }
	deadline := time.Now().Add(rcSettle)
	for {
		if st := remoteControlState(ctx, e); running(st) {
			if !wait(rcSteady) {
				return false
			}
			again := remoteControlState(ctx, e)
			return running(again) && again.Restarts == st.Restarts
		}
		if time.Now().After(deadline) || !wait(rcPoll) {
			return false
		}
	}
}

// verifyRemoteControl says plainly whether Remote Control runs, and when it
// cannot, what the user has to do.
func verifyRemoteControl(ctx context.Context, e *engine.Env) engine.Finding {
	dir := "~/" + e.Cfg.RemoteControlDir()
	if !claudeSignedIn(ctx, e) {
		return warn("agents", "claude-remote-control", "waiting for your Claude Code sign-in: it cannot start until you run keelbox login (keelbox never signs in for you)")
	}
	st := remoteControlState(ctx, e)
	if st.Active == "active" && st.Sub == "running" {
		return ok("agents", "claude-remote-control", "running in "+dir+" ("+e.Cfg.RemoteControlSpawn()+"); open claude.ai/code or the Claude app, Code")
	}
	detail := strings.TrimSpace(fmt.Sprintf("%s/%s, result %s, %s restarts", st.Active, st.Sub, st.Result, st.Restarts))
	// Usually the first run's questions, unanswered or answered no: the
	// user's choice about an optional feature, so a warning that needs
	// them, not a failure of the box.
	return warn("agents", "claude-remote-control", "needs you: signed in but not running ("+detail+"). Answer Claude Code's two first-run questions: keelbox login "+e.Cfg.Box+
		" claude-code. Logs, as "+e.Cfg.Users.Agent.Name+": journalctl --user -u "+RemoteControlUnit)
}

// rcReposPy lists, one per line, the git repositories under the Remote
// Control directory (argv[1], from the agent's home) that supply something a
// session there would run or connect without asking, and that Claude Code
// has not been told to trust: neither the repository's folder nor its root
// (for a worktree, the main checkout's) has
// projects[<path>].hasTrustDialogAccepted true in the agent's ~/.claude.json,
// under the path as written or with links resolved
// (docs/adr/0103-repositories-under-remote-control.md). What counts, in the
// repository's folder or a folder up to two levels inside it, since a
// session can start in any of them: a .mcp.json, a skill in
// .claude/skills, or a .claude/settings.json or settings.local.json with
// hooks, an env block or a command Claude Code runs from a project file. A
// settings file that is not a JSON object counts too, as do one behind a
// link and one over 1 MiB, which it does not read. It reads no other key of
// ~/.claude.json.
//
// Everything it reads is the agent's, so it opens only regular files,
// without waiting on a FIFO or connecting to a socket, each up to a size limit, and an entry it
// cannot make sense of never stops the rest. A file or folder the agent
// cannot read is one Claude Code, running as the agent, cannot read either,
// so it counts for nothing, and a folder is a repository only when the
// agent can see its .git. It looks three levels down for repositories,
// skips hidden folders, node_modules and links, and does not look for
// repositories inside one; when the directory is itself a repository
// (spawn: worktree) it reports nothing. After 50,000 folders (argv[2], for
// tests) it stops and prints "+"; the timeout bounds the rest. A name with characters outside a
// plain set prints as "?", so nothing the agent names reaches the user's
// terminal as control codes. It exits 2 when ~/.claude.json
// cannot be read or parsed.
const rcReposPy = `import errno,json,os,re,stat,sys
sys.excepthook=lambda *a: os._exit(2)
class Big(Exception): pass
class Odd(Exception): pass
def read(f,n):
    try: fd=os.open(f,os.O_RDONLY|os.O_NONBLOCK|os.O_NOFOLLOW|os.O_NOCTTY)
    except (FileNotFoundError,NotADirectoryError,PermissionError): return None
    except OSError as x:
        if x.errno==errno.ENXIO: raise Odd()
        raise
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode): raise Odd()
        b=os.read(fd,n+1)
    finally: os.close(fd)
    if len(b)>n: raise Big()
    return b
h=os.path.expanduser("~")
base=os.path.join(h,sys.argv[1])
os.path.isdir(base) or sys.exit(0)
os.path.lexists(os.path.join(base,".git")) and sys.exit(0)
b=read(os.path.join(h,".claude.json"),16<<20)
p={} if b is None else json.loads(b).get("projects",{})
isinstance(p,dict) or sys.exit(2)
sys.excepthook=sys.__excepthook__
seen=0; lim=int(sys.argv[2]) if len(sys.argv)>2 else 50000
def count():
    global seen
    seen+=1
    if seen>lim: raise OverflowError
def trusted(d):
    return any(isinstance(p.get(k),dict) and p[k].get("hasTrustDialogAccepted") is True for k in (d,os.path.realpath(d)))
def root(d):
    g=os.path.join(d,".git")
    try: m=os.lstat(g).st_mode
    except OSError: return None
    if stat.S_ISDIR(m): return d
    try: t=read(g,4096) or b""
    except Exception: t=b""
    t=t.decode("utf-8","replace").strip()
    t=os.path.normpath(os.path.join(d,t[7:].strip())) if t.startswith("gitdir:") else ""
    if "/.git/worktrees/" in t and os.path.isfile(os.path.join(t,"commondir")): return t.split("/.git/worktrees/")[0]
    return d
runs={"hooks","env","apiKeyHelper","awsAuthRefresh","awsCredentialExport","gcpAuthRefresh","otelHeadersHelper","statusLine","fileSuggestion"}
def here(d):
    if os.path.lexists(os.path.join(d,".mcp.json")): return True
    k=os.path.join(d,".claude","skills")
    try: ks=os.listdir(k)[:200]
    except OSError: ks=[]
    if any(os.path.lexists(os.path.join(k,x,"SKILL.md")) for x in ks): return True
    for s in ("settings.json","settings.local.json"):
        try: v=read(os.path.join(d,".claude",s),1<<20)
        except Odd: continue
        except Exception: return True
        if v is None: continue
        try: v=json.loads(v)
        except Exception: return True
        if not isinstance(v,dict) or any(v.get(k) for k in runs): return True
    return False
def plain(c,x):
    return not (x.startswith(".") or x=="node_modules" or os.path.islink(c)) and os.path.isdir(c)
def supplies(r):
    todo=[(r,0)]
    while todo:
        d,n=todo.pop()
        if here(d): return True
        if n>=2: continue
        try: names=os.listdir(d)
        except OSError: continue
        for x in names:
            c=os.path.join(d,x)
            if plain(c,x):
                count()
                todo.append((c,n+1))
    return False
out=[]; todo=[(base,0)]; cut=False
try:
    while todo:
        d,n=todo.pop()
        try: names=os.listdir(d)
        except OSError: continue
        for x in names:
            c=os.path.join(d,x)
            try:
                if not plain(c,x): continue
                count()
                r=root(c)
                if r is None:
                    n<2 and todo.append((c,n+1))
                elif not (trusted(c) or trusted(r)) and supplies(c):
                    out.append(os.path.relpath(c,h))
            except OverflowError: raise
            except Exception: continue
except OverflowError: cut=True
for r in sorted("~/"+r if re.fullmatch(r"[A-Za-z0-9._@+/-]{1,200}",r) else "?" for r in out):
    print(r)
cut and print("+")
`

// rcRepoRe is a line rcReposPy prints: a path in the agent's home.
var rcRepoRe = regexp.MustCompile(`^~/[A-Za-z0-9._@+/-]{1,200}$`)

// rcReposTimeout bounds the check: what it reads is the agent's, and a
// doctor run must not wait on it.
const rcReposTimeout = 20 * time.Second

// verifyRemoteControlRepos warns about repositories under the Remote Control
// directory whose hooks and MCP servers a Remote Control session would run
// without asking, because Claude Code has not been told to trust them. A
// check that cannot run, or stops early with nothing to report, says so as
// an ok finding: this is advice, not a state of the box.
func verifyRemoteControlRepos(ctx context.Context, e *engine.Env) []engine.Finding {
	cmd := system.As(e.Cfg.Users.Agent.Name, "/usr/bin/python3", "-I", "-c", rcReposPy, e.Cfg.RemoteControlDir())
	cmd.Timeout = rcReposTimeout
	dir := "~/" + e.Cfg.RemoteControlDir()
	out, err := system.Output(ctx, e.X, cmd)
	if err != nil {
		why := "the check did not finish within 20 seconds or could not start"
		var ee *system.ExitError
		if errors.As(err, &ee) && ee.Result.ExitCode == 2 {
			why = "~/.claude.json could not be read"
		}
		return []engine.Finding{ok("agents", "remote-control-trust", "not checked: "+why+". Repositories in "+dir+" that Claude Code has not been told to trust may go unnamed")}
	}
	var named []string
	unprintable, cut := 0, false
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		switch {
		case l == "":
		case l == "+":
			cut = true
		case rcRepoRe.MatchString(l):
			named = append(named, l)
		default:
			unprintable++
		}
	}
	total := len(named) + unprintable
	if total == 0 {
		if cut {
			return []engine.Finding{ok("agents", "remote-control-trust", "no untrusted repositories in the first 50,000 folders of "+dir+"; doctor did not look further")}
		}
		return nil
	}
	example := dir + "/<repository>"
	if len(named) > 0 {
		example = named[0]
	}
	shown := named
	if len(shown) > 5 {
		shown = shown[:5]
	}
	unnamed := func(n int) string {
		if n == 1 {
			return "one with a name doctor does not print"
		}
		return fmt.Sprintf("%d with names doctor does not print", n)
	}
	list := strings.Join(shown, ", ")
	switch rest := total - len(shown); {
	case rest == 0:
	case list == "":
		list = unnamed(rest)
	case len(named) <= 5:
		list += ", and " + unnamed(rest)
	default:
		list += fmt.Sprintf(", and %d more", rest)
	}
	if cut {
		list += " (doctor looked at the first 50,000 folders only)"
	}
	trust := "trust it"
	lead := "Claude Code has not been told to trust this repository in " + dir + ": " + list + ". A Remote Control session in it would use its hooks, env block and helper commands, and its skills' hooks and pre-approved tools, and connect its .mcp.json servers, without asking. Read its"
	if total > 1 {
		lead = "Claude Code has not been told to trust these repositories in " + dir + ": " + list + ". A Remote Control session in one would use its hooks, env block and helper commands, and its skills' hooks and pre-approved tools, and connect its .mcp.json servers, without asking. Read each one's"
		trust = "trust each one"
	}
	return []engine.Finding{warn("agents", "remote-control-trust", fmt.Sprintf(
		"%s .claude/ folders and .mcp.json files, subfolders included, then %s once: keelbox ssh %s, then cd %s && claude, and answer yes",
		lead, trust, e.Cfg.Box, example))}
}

// RemoteControlSummary is a one-line state for keelbox status.
func RemoteControlSummary(ctx context.Context, e *engine.Env) string {
	if !claudeSignedIn(ctx, e) {
		return "waiting for Claude Code sign-in (keelbox login)"
	}
	if st := remoteControlState(ctx, e); st.Active == "active" && st.Sub == "running" {
		return "running in ~/" + e.Cfg.RemoteControlDir()
	}
	return "not running (keelbox doctor)"
}
