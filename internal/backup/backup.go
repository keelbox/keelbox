// Package backup runs restic against S3-compatible storage
// (docs/adr/0020-backups.md).
//
// restic runs as root, because only root can read the repository password
// and the bucket credentials. It never reads a user's files itself: each
// backup path is archived by tar running as the account that owns it, and
// restic stores that stream (restic backup --stdin-from-command). A restore
// streams the archive back (restic dump) into tar running as the same
// account. So a symlink or a race in an agent's home gets the agent nothing
// it could not already read or write, which is ADR 0015's rule applied to
// backups.
package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/keelbox/keelbox/internal/engine"
	"github.com/keelbox/keelbox/internal/events"
	"github.com/keelbox/keelbox/internal/plain"
	"github.com/keelbox/keelbox/internal/system"
)

// Paths and units on the box.
const (
	// SecretDir holds the installed credentials, root only.
	SecretDir       = "/etc/keelbox/backup" //nolint:gosec // G101: a directory, not a credential
	CredentialsPath = SecretDir + "/s3.credentials"
	PasswordPath    = SecretDir + "/restic.password"
	StateDir        = "/var/lib/keelbox/backup"
	StatusPath      = StateDir + "/status.json"
	CacheDir        = "/var/cache/keelbox/restic"
	RestoreDir      = "/var/lib/keelbox/restore"
	ResticBin       = "/usr/local/bin/restic"
	Unit            = "keelbox-backup.service"
	Timer           = "keelbox-backup.timer"
	// Tag marks every snapshot keelbox makes; PathTag prefixes the source
	// path tag.
	Tag     = "keelbox"
	PathTag = "keelbox-path="
	// RestoreSubdir is where a restore lands in an account's home by
	// default. It is in the default exclusions.
	RestoreSubdir = "keelbox-restore"
)

// Source is one backup path and the account that reads and restores it.
type Source struct {
	Path    string
	Account string // "root", or the home's owner
	Label   string // home-agent, from the path
}

// File is the name of the archive inside the snapshot.
func (s Source) File() string { return "/" + s.Label + ".tar" }

// Label turns a path into a name for its archive.
func Label(p string) string {
	l := strings.ReplaceAll(strings.Trim(p, "/"), "/", "-")
	if l == "" {
		return "root"
	}
	return l
}

// Sources resolves backup.paths (default: the agent's home). A path in the
// admin's or the agent's home is read and restored as that account; any
// other path as root.
func Sources(e *engine.Env) []Source {
	agent, admin := e.AgentUser(), e.AdminUser()
	paths := e.Cfg.Backup.Paths
	if len(paths) == 0 {
		paths = []string{agent.Home}
	}
	var out []Source
	for _, p := range paths {
		out = append(out, Source{Path: p, Account: accountFor(p, agent, admin), Label: Label(p)})
	}
	return out
}

func accountFor(p string, users ...system.User) string {
	for _, u := range users {
		if u.Home != "" && u.Home != "/" && (p == u.Home || strings.HasPrefix(p, u.Home+"/")) {
			return u.Name
		}
	}
	return "root"
}

// Env is restic's environment: every value a path, never a secret. Keys a
// caller's environment could set to override the files are emptied.
func Env(e *engine.Env) []string {
	return []string{
		"RESTIC_REPOSITORY=" + e.Cfg.Backup.Repository,
		"RESTIC_PASSWORD_FILE=" + PasswordPath,
		"AWS_SHARED_CREDENTIALS_FILE=" + CredentialsPath,
		"AWS_PROFILE=default",
		"RESTIC_CACHE_DIR=" + CacheDir,
		"RESTIC_PASSWORD=", "RESTIC_PASSWORD_COMMAND=", "RESTIC_REPOSITORY_FILE=",
		"AWS_ACCESS_KEY_ID=", "AWS_SECRET_ACCESS_KEY=", "AWS_SESSION_TOKEN=",
		"MINIO_ACCESS_KEY=", "MINIO_SECRET_KEY=", "MINIO_ROOT_USER=", "MINIO_ROOT_PASSWORD=",
	}
}

func restic(e *engine.Env, args ...string) system.Cmd {
	c := system.C(ResticBin, args...)
	c.Env = Env(e)
	return c
}

// cleanEnv starts a reader or writer with nothing of restic's environment.
var cleanEnv = []string{"env", "-i", "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "LC_ALL=C.UTF-8", "LANGUAGE="}

// asAccount prefixes a command so it runs as account, or as root.
func asAccount(account string, cmd ...string) []string {
	base := append([]string(nil), cleanEnv...)
	if account != "root" {
		base = append([]string{"/usr/sbin/runuser", "-u", account, "--"}, base...)
	}
	return append(base, cmd...)
}

// Keep a usable archive even on a failed read, but count the warnings.
// GNU tar only reports a filesystem boundary in verbose mode. Discard its
// file listing, keep stderr and suppress ordinary changes on a live home,
// sockets and intentional cache exclusions.
const tarCreate = `cd "$1" || exit 2
shift
tar --create --file=- --one-file-system --ignore-failed-read --exclude-caches \
  --verbose --index-file=/dev/null --quoting-style=c --warning=xdev --warning=failed-read \
  --warning=no-cachedir --warning=no-file-changed --warning=no-file-removed --warning=no-file-shrank --warning=no-file-ignored "$@" .
rc=$?
[ "$rc" -le 1 ] || exit "$rc"`

// ReaderCommand is the command restic runs to read a source.
func ReaderCommand(s Source, exclude []string) []string {
	args := []string{"/bin/sh", "-c", tarCreate, "sh", s.Path}
	for _, x := range exclude {
		args = append(args, "--exclude="+x)
	}
	return asAccount(s.Account, args...)
}

// Status is the last run, kept root-only for doctor and status.
type Status struct {
	LastAttempt time.Time `json:"last_attempt"`
	// LastSuccess is the last run with a complete snapshot of every
	// path, whether or not the retention policy then ran.
	LastSuccess time.Time `json:"last_success,omitempty"`
	// Repository is the repository known to exist, so later runs skip
	// the init attempt.
	Repository string   `json:"repository,omitempty"`
	Error      string   `json:"error,omitempty"`
	Snapshots  []string `json:"snapshots,omitempty"`
	// Skipped counts failed reads and filesystem boundaries. Only the
	// root-only report keeps names. A complete run resets the alert.
	Skipped      int      `json:"skipped,omitempty"`
	Examples     []string `json:"examples,omitempty"`
	Mounts       []string `json:"mounts,omitempty"`
	LastComplete []string `json:"last_complete,omitempty"`
	Alerted      bool     `json:"alerted,omitempty"`
	// LastRetention is the last run whose retention policy (forget and
	// prune) succeeded; RetentionError is why the latest one failed after
	// the snapshots were saved (docs/adr/0108-unreadable-snapshots.md).
	LastRetention  time.Time `json:"last_retention,omitempty"`
	RetentionError string    `json:"retention_error,omitempty"`
}

// ReadStatus reads the status file.
func ReadStatus(e *engine.Env) (Status, bool) {
	data, err := e.X.ReadFile(StatusPath)
	if err != nil || len(data) == 0 {
		return Status{}, false
	}
	var s Status
	return s, json.Unmarshal(data, &s) == nil
}

func writeStatus(e *engine.Env, s Status) error {
	b, _ := json.MarshalIndent(s, "", "  ")
	return e.X.WriteFile(StatusPath, append(b, '\n'), 0o600, "root", "root")
}

// exitCode returns a command's exit code, or -1.
func exitCode(err error) int {
	var ee *system.ExitError
	if errors.As(err, &ee) {
		return ee.Result.ExitCode
	}
	return -1
}

// ensureRepo initialises the repository unless a run has seen it. It tries
// init before probing: on a missing bucket restic's probes retry for about
// 15 minutes, while init creates the bucket. When init fails, restic cat
// config says whether a repository is there after all. init's own message
// for an existing repository differs by backend ("config file already
// exists" on local, sftp and rest; "repository master key and config
// already ..." from repository.Init on S3), so keelbox reads cat config's
// exit code instead.
//
// cat config goes through restic's retry backend, which keeps trying an
// error it does not know to be permanent (a wrong key, a mistyped endpoint,
// a bucket the key cannot create) for 15 minutes. So it runs under
// ProbeTimeout, and when that runs out init's error stands. --no-lock: a
// lock another box holds must not turn the answer into an error.
func ensureRepo(ctx context.Context, e *engine.Env, out io.Writer, known string) error {
	repo := e.Cfg.Backup.Repository
	if known == repo {
		return nil
	}
	_, err := e.X.Run(ctx, restic(e, "init", "--quiet"))
	if err == nil {
		fmt.Fprintf(out, "initialised the restic repository %s\n", repo)
		return nil
	}
	probe := restic(e, "cat", "config", "--no-lock")
	probe.Timeout = ProbeTimeout
	_, cerr := e.X.Run(ctx, probe)
	switch {
	case cerr == nil:
		return nil
	case exitCode(cerr) == 12:
		return wrongPassword(e)
	}
	return fmt.Errorf("open or initialise the repository %s: %w", repo, err)
}

// wrongPassword is restic's exit 12, with the fix.
func wrongPassword(e *engine.Env) error {
	return fmt.Errorf("the repository %s exists, but its password is not the one in backup.password_file; put the repository's password there and run keelbox apply %s", e.Cfg.Backup.Repository, e.Cfg.Box)
}

// ProbeTimeout bounds restic cat config after a failed init.
const ProbeTimeout = 90 * time.Second

// loadErrRe finds a snapshot restic could not load, and why, in one line
// of its error. From restic 0.20 snapshots and forget stop at such a file;
// prune always did.
var loadErrRe = regexp.MustCompile(`failed to load snapshot ([0-9a-f]{8,64}): (.*)`)

// damagedRe matches, at the start of the cause, restic 0.20.0's errors for
// a snapshot file whose contents are wrong: they still do not hash to the
// file's name after a second download (LoadRaw), they fail
// authentication, or they are shorter than any ciphertext. A file that
// could not be fetched (AccessDenied, an archived object, a server error)
// is not damaged: it reads again once that is fixed, so keelbox never
// offers to remove it.
var damagedRe = regexp.MustCompile(`^(LoadRaw\(<snapshot/[0-9a-f]+>\): invalid data returned|ciphertext verification failed|invalid data in snapshot file, too short)`)

// resticLines splits restic's error output into lines, decoding the JSON
// form (snapshots --json), whose message is one string with its newlines
// escaped.
func resticLines(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if i := strings.Index(l, `{"message_type":`); i >= 0 {
			var m struct {
				Message string `json:"message"`
			}
			if json.Unmarshal([]byte(l[i:]), &m) == nil {
				out = append(out, strings.Split(m.Message, "\n")...)
				continue
			}
		}
		out = append(out, l)
	}
	return out
}

// unreadable returns the ID of the snapshot restic stopped at because the
// file is damaged, or "".
func unreadable(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	var ee *system.ExitError
	if errors.As(err, &ee) {
		text = ee.Result.Stderr
	}
	for _, l := range resticLines(text) {
		if m := loadErrRe.FindStringSubmatch(l); m != nil && damagedRe.MatchString(m[2]) {
			return m[1]
		}
	}
	return ""
}

// explain wraps a restic error, and when restic stopped at a damaged
// snapshot file, ends with the command that removes it.
func explain(e *engine.Env, what string, err error) error {
	id := unreadable(err)
	if id == "" {
		return fmt.Errorf("%s: %w", what, err)
	}
	return fmt.Errorf("%s: %w. restic cannot read snapshot %s, so it stops there; remove it: keelbox backup %s --remove-unreadable %s",
		what, err, id, e.Cfg.Box, id)
}

type summary struct {
	MessageType   string  `json:"message_type"`
	SnapshotID    string  `json:"snapshot_id"`
	FilesNew      int     `json:"files_new"`
	DataAdded     int64   `json:"data_added"`
	TotalBytes    int64   `json:"total_bytes_processed"`
	TotalDuration float64 `json:"total_duration"`
}

var snapshotID = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

func parseSummary(out string) (summary, bool) {
	for _, l := range strings.Split(out, "\n") {
		var s summary
		if json.Unmarshal([]byte(l), &s) == nil && s.MessageType == "summary" {
			return s, snapshotID.MatchString(s.SnapshotID)
		}
	}
	return summary{}, false
}

// tarWarnings counts tar's diagnostics, which restic 0.20 forwards as
// "subprocess PROGRAM: tar: ...". GNU tar quotes names on one line. Keep
// a separate sample of mount points so unreadable files cannot crowd them
// out. Never pass an account's text to doctor or an event.
func (st *Status) tarWarnings(source, stderr string) {
	for line := range strings.SplitSeq(stderr, "\n") {
		if strings.HasPrefix(line, "subprocess ") {
			_, line, _ = strings.Cut(line, ": ")
		}
		msg, ok := strings.CutPrefix(line, "tar: ")
		// A directory entry can disappear between listing and opening it.
		// Failure to enter the source directory itself still fails the reader.
		if !ok || strings.HasSuffix(msg, ": file changed as we read it") ||
			strings.HasSuffix(msg, ": File removed before we read it") ||
			strings.HasSuffix(msg, ": No such file or directory") {
			continue
		}
		st.Skipped++
		sample := &st.Examples
		if strings.HasSuffix(msg, ": file is on a different filesystem; not dumped") {
			sample = &st.Mounts
		}
		if len(*sample) < 3 {
			name := []rune(plain.Line(source + " " + msg))
			if len(name) > 200 {
				name = append(name[:199], '…')
			}
			*sample = append(*sample, string(name))
		}
	}
}

func (st Status) printSkipped(out io.Writer, box string) {
	fmt.Fprintf(out, "Partial backup, %d skipped.\n", st.Skipped)
	for _, group := range [][]string{st.Mounts, st.Examples} {
		for _, example := range group {
			fmt.Fprintln(out, "  "+plain.Line(example))
		}
	}
	if len(st.LastComplete) > 0 {
		fmt.Fprint(out, "Last complete backup:")
		for _, id := range st.LastComplete {
			fmt.Fprint(out, " "+short(id))
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintln(out, "Fix read permissions or list unwanted paths in backup.exclude. Setting backup.exclude replaces the defaults.")
	fmt.Fprintln(out, "For a separate file system, include both paths in backup.paths and exclude the mount point from its parent.")
	fmt.Fprintf(out, "Run keelbox apply %s, then keelbox backup %s.\n", box, box)
}

func (st *Status) alert(e *engine.Env) error {
	fields := map[string]string{"fix": "keelbox backup " + e.Cfg.Box}
	if st.Skipped > 0 {
		fields["detail"] = fmt.Sprintf("partial backup, %d skipped", st.Skipped)
		fields["fix"] += " --list"
	}
	_, err := events.Emit(e.X, events.Event{Source: events.SourceBackup, Kind: "backup-failed", Level: events.Warn,
		Box: e.Cfg.Box, Time: st.LastAttempt, Key: "backup", Fields: fields})
	return err
}

// Run backs up every source, then applies the retention policy and prunes.
// Only a complete run may advance LastSuccess and run retention. Failure
// of retention itself does not invalidate the snapshots just saved.
func Run(ctx context.Context, e *engine.Env, out io.Writer) error {
	prev, _ := ReadStatus(e)
	st := Status{LastAttempt: time.Now().UTC(), LastSuccess: prev.LastSuccess, Repository: prev.Repository,
		LastRetention: prev.LastRetention, RetentionError: prev.RetentionError}
	if prev.Repository == e.Cfg.Backup.Repository {
		st.LastComplete = prev.LastComplete
		if prev.Error == "" {
			st.LastComplete = prev.Snapshots
		}
	}
	err := backUp(ctx, e, out, &st)
	if st.Skipped > 0 {
		st.printSkipped(out, e.Cfg.Box)
		err = errors.Join(err, fmt.Errorf("partial backup, %d skipped. See keelbox backup %s --list", st.Skipped, e.Cfg.Box))
	}
	if err != nil {
		st.Error = err.Error()
		st.Alerted = prev.Alerted
		if !st.Alerted {
			if aerr := st.alert(e); aerr != nil {
				err = fmt.Errorf("%w. Could not queue the alert (%v). Retry with keelbox backup %s", err, aerr, e.Cfg.Box)
			} else {
				st.Alerted = true
			}
		}
	} else {
		st.LastSuccess = st.LastAttempt
		st.LastComplete = nil
		if err = retain(ctx, e, out); err != nil {
			st.RetentionError = err.Error()
			err = fmt.Errorf("the snapshots are saved, but %w", err)
		} else {
			st.LastRetention, st.RetentionError = st.LastAttempt, ""
		}
	}
	if werr := writeStatus(e, st); werr != nil {
		err = errors.Join(err, fmt.Errorf("could not save backup status (%v). Check %s and retry with keelbox backup %s", werr, StateDir, e.Cfg.Box))
	}
	return err
}

func backUp(ctx context.Context, e *engine.Env, out io.Writer, st *Status) error {
	if err := ensureRepo(ctx, e, out, st.Repository); err != nil {
		st.Repository = ""
		return err
	}
	st.Repository = e.Cfg.Backup.Repository
	for _, s := range Sources(e) {
		if err := checkSource(e, s); err != nil {
			return err
		}
		// --force: no parent snapshot. A stream from tar is read whole
		// either way, and finding the parent loads every snapshot in the
		// repository, so one restic cannot read would stop the backup.
		args := []string{"backup", "--json", "--force", "--host", e.Cfg.Box, "--tag", Tag, "--tag", PathTag + s.Path,
			"--stdin-filename", strings.TrimPrefix(s.File(), "/"), "--stdin-from-command", "--"}
		args = append(args, ReaderCommand(s, e.Cfg.BackupExclude())...)
		r, err := e.X.Run(ctx, restic(e, args...))
		before := st.Skipped
		st.tarWarnings(s.Path, r.Stderr)
		if err != nil {
			return fmt.Errorf("back up %s: %w. Fix the error and run keelbox backup %s", s.Path, err, e.Cfg.Box)
		}
		sum, ok := parseSummary(r.Stdout)
		if !ok {
			return fmt.Errorf("restic returned no valid snapshot ID for %s. Check keelbox backup %s --list", s.Path, e.Cfg.Box)
		}
		st.Snapshots = append(st.Snapshots, sum.SnapshotID)
		verb := "backed up"
		if before != st.Skipped {
			verb = "partially backed up"
		}
		fmt.Fprintf(out, "%s %s as %s: snapshot %s, %s read, %s new in the repository\n",
			verb, s.Path, s.Account, short(sum.SnapshotID), size(sum.TotalBytes), size(sum.DataAdded))
	}
	return nil
}

// retain applies the retention policy and prunes.
func retain(ctx context.Context, e *engine.Env, out io.Writer) error {
	d, w, m := e.Cfg.KeepPolicy()
	args := []string{"forget", "--quiet", "--host", e.Cfg.Box, "--group-by", "host,tags", "--prune"}
	// A removed path might have a partial snapshot newer than its last
	// complete one. Only prune groups just given a complete replacement.
	for _, s := range Sources(e) {
		args = append(args, "--tag", Tag+","+PathTag+s.Path)
	}
	for _, k := range []struct {
		flag string
		n    int
	}{{"--keep-daily", d}, {"--keep-weekly", w}, {"--keep-monthly", m}} {
		if k.n > 0 {
			args = append(args, k.flag, strconv.Itoa(k.n))
		}
	}
	if _, err := e.X.Run(ctx, restic(e, args...)); err != nil {
		return explain(e, "applying the retention policy failed", err)
	}
	fmt.Fprintf(out, "kept %d daily, %d weekly and %d monthly snapshots per path; pruned the rest\n", d, w, m)
	return nil
}

// checkSource refuses a path that does not exist for its account, and a
// root path another account could redirect.
func checkSource(e *engine.Env, s Source) error {
	st, err := e.FS(s.Account).Stat(s.Path)
	if err != nil {
		return fmt.Errorf("backup path %s (read as %s): %w", s.Path, s.Account, err)
	}
	if !st.Exists || !st.IsDir {
		return fmt.Errorf("backup path %s is not a directory %s can read", s.Path, s.Account)
	}
	return nil
}

// Snapshot is one restic snapshot keelbox made.
type Snapshot struct {
	ID       string    `json:"id"`
	ShortID  string    `json:"short_id"`
	Time     time.Time `json:"time"`
	Hostname string    `json:"hostname"`
	Tags     []string  `json:"tags"`
	Summary  *struct {
		TotalBytes int64 `json:"total_bytes_processed"`
	} `json:"summary"`
}

// Path is the source path recorded in the snapshot's tags.
func (s Snapshot) Path() string {
	for _, t := range s.Tags {
		if strings.HasPrefix(t, PathTag) {
			return strings.TrimPrefix(t, PathTag)
		}
	}
	return ""
}

// Snapshots lists this box's snapshots, oldest first. restic loads every
// snapshot in the repository to filter them, so one it cannot read, of
// any box, fails the list.
func Snapshots(ctx context.Context, e *engine.Env) ([]Snapshot, error) {
	r, err := e.X.Run(ctx, restic(e, "snapshots", "--json", "--host", e.Cfg.Box, "--tag", Tag))
	if err != nil {
		return nil, snapshotsError(e, "list the snapshots", err)
	}
	var ss []Snapshot
	if err := json.Unmarshal([]byte(r.Stdout), &ss); err != nil {
		return nil, fmt.Errorf("read restic snapshots: %w", err)
	}
	sort.Slice(ss, func(i, j int) bool { return ss[i].Time.Before(ss[j].Time) })
	return ss, nil
}

func snapshotsError(e *engine.Env, what string, err error) error {
	if exitCode(err) == 10 {
		return fmt.Errorf("the repository does not exist yet: run keelbox backup %s first", e.Cfg.Box)
	}
	return explain(e, what, err)
}

// snapshotIDs lists the IDs of every snapshot file in the repository
// without reading one.
func snapshotIDs(ctx context.Context, e *engine.Env) ([]string, error) {
	r, err := e.X.Run(ctx, restic(e, "list", "snapshots"))
	if err != nil {
		return nil, snapshotsError(e, "list the snapshot files", err)
	}
	return strings.Fields(r.Stdout), nil
}

// resolve finds the one snapshot ID that starts with want. again is the
// command to run with a longer prefix.
func resolve(e *engine.Env, ids []string, want string, again func(id string) string) (string, error) {
	var match []string
	for _, id := range ids {
		if strings.HasPrefix(id, want) {
			match = append(match, id)
		}
	}
	switch len(match) {
	case 0:
		return "", fmt.Errorf("no snapshot %s in the repository; list this box's: keelbox backup %s --list", want, e.Cfg.Box)
	case 1:
		return match[0], nil
	}
	var longer []string
	for _, id := range match {
		longer = append(longer, id[:min(12, len(id))])
	}
	return "", fmt.Errorf("%d snapshots start with %s (%s); name one by 12 or more characters, as in: %s",
		len(match), want, strings.Join(longer, ", "), again(longer[0]))
}

// snapshot loads one snapshot by ID or prefix, reading no other: a named
// restore works while another snapshot is unreadable. It must be this
// box's.
func snapshot(ctx context.Context, e *engine.Env, want string) (Snapshot, error) {
	ids, err := snapshotIDs(ctx, e)
	if err != nil {
		return Snapshot{}, err
	}
	id, err := resolve(e, ids, want, func(id string) string { return "keelbox restore " + id + " " + e.Cfg.Box })
	if err != nil {
		return Snapshot{}, err
	}
	r, err := e.X.Run(ctx, restic(e, "snapshots", "--json", id))
	if err != nil {
		return Snapshot{}, explain(e, "read snapshot "+short(id), err)
	}
	var ss []Snapshot
	if err := json.Unmarshal([]byte(r.Stdout), &ss); err != nil {
		return Snapshot{}, fmt.Errorf("read restic's answer for snapshot %s: %w", short(id), err)
	}
	if len(ss) != 1 {
		return Snapshot{}, fmt.Errorf("restic gave %d snapshots for ID %s, where one was asked for; list this box's: keelbox backup %s --list", len(ss), short(id), e.Cfg.Box)
	}
	s := ss[0]
	if s.Hostname != e.Cfg.Box || !slices.Contains(s.Tags, Tag) {
		return Snapshot{}, fmt.Errorf("snapshot %s is not one keelbox made of %s; list this box's: keelbox backup %s --list", short(id), e.Cfg.Box, e.Cfg.Box)
	}
	if s.Path() == "" {
		return Snapshot{}, fmt.Errorf("snapshot %s has no keelbox path tag; list this box's: keelbox backup %s --list", short(id), e.Cfg.Box)
	}
	return s, nil
}

// RemoveUnreadable deletes a damaged snapshot file, with restic repair
// snapshots --forget. It refuses a snapshot restic reads (the retention
// policy decides how long those stay), and one restic could not fetch for
// another reason, such as access or a server error, which would read again
// once that is fixed. The file may be another box's, where boxes share a
// repository; it is unreadable to all.
func RemoveUnreadable(ctx context.Context, e *engine.Env, want string, out io.Writer) error {
	again := func(id string) string { return "keelbox backup " + e.Cfg.Box + " --remove-unreadable " + id }
	locked := func(what string, err error) error {
		if exitCode(err) == 11 {
			return fmt.Errorf("%s: another restic run holds the repository's lock, such as the scheduled backup; run this again once it ends: %s", what, again(want))
		}
		return nil
	}
	ids, err := snapshotIDs(ctx, e)
	switch {
	case err == nil:
	case exitCode(err) == 11:
		return locked("list the snapshot files", err)
	case exitCode(err) == 12:
		return wrongPassword(e)
	case !errors.As(err, new(*system.ExitError)):
		return err // no repository yet: it says to back up first
	default:
		return fmt.Errorf("%w. Fix what restic reports, then run: %s", err, again(want))
	}
	id, err := resolve(e, ids, want, again)
	if err != nil {
		return err
	}
	r, err := e.X.Run(ctx, restic(e, "snapshots", "--json", id))
	switch got := unreadable(err); {
	case err == nil:
		var ss []Snapshot
		if json.Unmarshal([]byte(r.Stdout), &ss) == nil && len(ss) == 1 {
			return fmt.Errorf("restic reads snapshot %s, so it is left alone: --remove-unreadable removes only a damaged snapshot file, and backup.keep decides how long the others stay. List this box's: keelbox backup %s --list", short(id), e.Cfg.Box)
		}
		// restic before 0.20.0 skips a snapshot file it cannot load.
		return fmt.Errorf("restic gave no snapshot %s: restic before 0.20.0 skips a snapshot file it cannot load. Install the release's restic, then run this again: keelbox apply %s, then %s", short(id), e.Cfg.Box, again(short(id)))
	case exitCode(err) == 11:
		return locked("read snapshot "+short(id), err)
	case got == "" || !strings.HasPrefix(id, got):
		return fmt.Errorf("restic could not read snapshot %s, but not because the file is damaged, so it is left alone: %w. Fix what restic reports, such as the bucket key's access, then check: keelbox backup %s --list", short(id), err, e.Cfg.Box)
	}
	r, err = e.X.Run(ctx, restic(e, "repair", "snapshots", "--forget", id))
	if err != nil {
		if lerr := locked("remove snapshot "+short(id), err); lerr != nil {
			return lerr
		}
		return fmt.Errorf("remove damaged snapshot %s: %w. Fix what restic reports, then run: %s", short(id), err, again(short(id)))
	}
	if ids, err = snapshotIDs(ctx, e); err != nil {
		return fmt.Errorf("restic repair snapshots --forget ran for snapshot %s, but listing the snapshot files afterwards failed: %w. Check: keelbox backup %s --list", short(id), err, e.Cfg.Box)
	}
	if slices.Contains(ids, id) {
		return fmt.Errorf("restic repair snapshots --forget left snapshot %s in the repository (it said: %s); restic before 0.20.0 cannot remove it. Install the release's restic, then run this again: keelbox apply %s, then %s",
			short(id), strings.TrimSpace(r.Stdout), e.Cfg.Box, again(short(id)))
	}
	fmt.Fprintf(out, "removed unreadable snapshot %s from the repository\n", short(id))
	return nil
}

// List prints the snapshots.
func List(ctx context.Context, e *engine.Env, out io.Writer) error {
	if st, ok := ReadStatus(e); ok && st.Skipped > 0 && st.Repository == e.Cfg.Backup.Repository {
		st.printSkipped(out, e.Cfg.Box)
	}
	ss, err := Snapshots(ctx, e)
	if err != nil {
		return err
	}
	if len(ss) == 0 {
		fmt.Fprintf(out, "No snapshots yet. Run keelbox backup %s\n", e.Cfg.Box)
		return nil
	}
	fmt.Fprintf(out, "%-10s %-20s %-10s %s\n", "SNAPSHOT", "TIME (UTC)", "SIZE", "PATH")
	for _, s := range ss {
		sz := "-"
		if s.Summary != nil {
			sz = size(s.Summary.TotalBytes)
		}
		fmt.Fprintf(out, "%-10s %-20s %-10s %s\n", short(s.ID), s.Time.UTC().Format("2006-01-02 15:04:05"), sz, s.Path())
	}
	return nil
}

// RestoreOptions choose what to restore and where.
type RestoreOptions struct {
	Snapshot  string // an ID or prefix, "latest", or "" for the latest of each path
	Target    string // a directory to restore into; "" for the default
	Overwrite bool   // restore over the original path
}

// Restore extracts snapshots as the accounts that own their paths. By
// default each lands in a new directory: <home>/keelbox-restore/<snapshot>
// for a path in a home, /var/lib/keelbox/restore/<snapshot> otherwise.
// Overwrite restores over the original path, replacing files the snapshot
// has and keeping files it does not.
func Restore(ctx context.Context, e *engine.Env, o RestoreOptions, out io.Writer) error {
	if o.Overwrite && o.Target != "" {
		return errors.New("--overwrite restores over the original path; leave out --target")
	}
	if o.Target != "" && (!path.IsAbs(o.Target) || path.Clean(o.Target) != o.Target) {
		return fmt.Errorf("--target %s: give a clean absolute path", o.Target)
	}
	var chosen []Snapshot
	if o.Snapshot == "" || o.Snapshot == "latest" {
		ss, err := Snapshots(ctx, e)
		if err != nil {
			return err
		}
		if chosen, err = latest(e, ss); err != nil {
			return err
		}
	} else {
		s, err := snapshot(ctx, e, o.Snapshot)
		if err != nil {
			return err
		}
		chosen = []Snapshot{s}
	}
	agent, admin := e.AgentUser(), e.AdminUser()
	for _, s := range chosen {
		src := Source{Path: s.Path(), Account: accountFor(s.Path(), agent, admin), Label: Label(s.Path())}
		target := o.Target
		switch {
		case o.Overwrite:
			target = src.Path
		case target != "" && len(chosen) > 1:
			target = path.Join(target, src.Label)
		case target == "" && src.Account == "root":
			target = path.Join(RestoreDir, short(s.ID))
		case target == "":
			home := agent.Home
			if src.Account == admin.Name {
				home = admin.Home
			}
			target = path.Join(home, RestoreSubdir, short(s.ID))
		}
		if err := prepareTarget(ctx, e, src.Account, target, o.Overwrite); err != nil {
			return err
		}
		if err := extract(ctx, e, s, src, target); err != nil {
			return err
		}
		verb := "into"
		if o.Overwrite {
			verb = "over"
		}
		fmt.Fprintf(out, "restored %s from snapshot %s (%s) %s %s, as %s\n",
			src.Path, short(s.ID), s.Time.UTC().Format("2006-01-02 15:04 MST"), verb, target, src.Account)
	}
	return nil
}

// latest picks the latest snapshot of each configured path.
func latest(e *engine.Env, ss []Snapshot) ([]Snapshot, error) {
	if len(ss) == 0 {
		return nil, fmt.Errorf("no snapshots yet: run keelbox backup %s first", e.Cfg.Box)
	}
	last := map[string]Snapshot{}
	for _, s := range ss {
		if s.Path() != "" {
			last[s.Path()] = s // ss is oldest first
		}
	}
	var out []Snapshot
	for _, src := range Sources(e) {
		if s, ok := last[src.Path]; ok {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no snapshot of the configured backup paths; name one from keelbox backup %s --list", e.Cfg.Box)
	}
	return out, nil
}

// prepareTarget makes the target directory as account. Without overwrite it
// must be new or empty, so a restore never mixes with what is there.
func prepareTarget(ctx context.Context, e *engine.Env, account, target string, overwrite bool) error {
	fs := e.FS(account)
	st, err := fs.Stat(target)
	if err != nil {
		return fmt.Errorf("restore target %s (as %s): %w", target, account, err)
	}
	if st.Exists && !st.IsDir {
		return fmt.Errorf("restore target %s exists and is not a directory", target)
	}
	if st.Exists && !overwrite {
		c := system.C("find", target, "-mindepth", "1", "-maxdepth", "1", "-print", "-quit")
		if account != "root" {
			c.User = account
		}
		first, err := system.Output(ctx, e.X, c)
		if err != nil {
			return fmt.Errorf("restore target %s (as %s): %w", target, account, err)
		}
		if first != "" {
			return fmt.Errorf("restore target %s is not empty; pick a new directory, or pass --overwrite to restore over the original path", target)
		}
	}
	if !st.Exists {
		if err := fs.MkdirAll(target, 0o700, account, account); err != nil {
			return fmt.Errorf("create restore target %s as %s: %w", target, account, err)
		}
	}
	return nil
}

// restoreScript streams the archive from restic into the writer command.
const restoreScript = `set -euo pipefail
snap=$1 file=$2
shift 2
` + ResticBin + ` dump --quiet -- "$snap" "$file" | "$@"`

func extract(ctx context.Context, e *engine.Env, s Snapshot, src Source, target string) error {
	args := []string{"-c", restoreScript, "bash", s.ID, src.File()}
	args = append(args, asAccount(src.Account, "tar", "--extract", "--file=-", "--directory="+target)...)
	c := system.C("/bin/bash", args...)
	c.Env = Env(e)
	if _, err := e.X.Run(ctx, c); err != nil {
		return fmt.Errorf("restore %s into %s: %w", src.Path, target, err)
	}
	return nil
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func size(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
