package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Restic answers the restic.* commands: it reads a restic repository as root,
// the way the backup scripts do (HOME=/root: their rclone.conf, ssh keys and
// cache), through a one-off systemd unit with fixed arguments. The agent
// itself never runs restic: it can't see /root (ProtectHome) and rclone
// rewrites rclone.conf when it refreshes a token.
type Restic struct {
	Cfg *Config
	// Dir holds each run's output until it is read (the agent's state dir).
	Dir string
	// Run starts the unit and waits for it (nil off Linux).
	Run ResticRunner
	// initMu: two inits of one path at once would both find it free.
	initMu sync.Mutex
}

// resticRun is one restic invocation as a one-off root unit.
type resticRun struct {
	Args []string // after the binary
	// Argv, when set, is the whole command instead of restic (Kind names it).
	Argv    []string
	Kind    string
	Env     []string
	Lock    string // flock this file around restic ("" = none)
	Timeout time.Duration
	Out     string // stdout file
	Err     string // stderr file
}

// ResticRunner runs r to completion; ok is restic's exit status 0.
type ResticRunner func(ctx context.Context, r resticRun) (ok bool, err error)

// unitError is a one-off unit that ended badly. Exit is the exit status of
// its process, -1 if it didn't exit by itself.
type unitError struct {
	Err  error
	Exit int
}

func (e *unitError) Error() string { return e.Err.Error() }
func (e *unitError) Unwrap() error { return e.Err }

// Where restores go: always a new folder here, never over the originals.
var RestoreDir = "/var/restores" // tests point it elsewhere

const resticBin = "/usr/bin/restic"

var (
	resticRclone   = regexp.MustCompile(`^rclone:[A-Za-z0-9_-]+:[A-Za-z0-9_./-]+$`)
	resticSFTP     = regexp.MustCompile(`^sftp:[A-Za-z0-9_.-]+@[A-Za-z0-9_.-]+:/[A-Za-z0-9_./-]*$`)
	resticSnapshot = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
	resticConnOpt  = regexp.MustCompile(`^rclone\.connections=[1-8]$`)
	// The only sftp.command allowed is the one the mini PC's backup uses: ssh
	// with its own key and known_hosts, strict, to one host. Any other form
	// would let the hub run a program of its choice as root.
	resticSSHOpt = regexp.MustCompile(`^sftp\.command=ssh -i (/[A-Za-z0-9_./-]+) -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=(/[A-Za-z0-9_./-]+) -o StrictHostKeyChecking=yes [A-Za-z0-9_.-]+@[A-Za-z0-9_.-]+ -s sftp$`)
)

// ErrResticOff: restic runs as root, so it needs what tasks.enabled grants.
var ErrResticOff = errors.New("this machine does not let Farranest read its backups: tasks.enabled is needed in agent.yml (install.sh --tasks)")

// NewRestic returns nil off Linux.
func NewRestic(cfg *Config, stateDir string) *Restic {
	r := &Restic{Cfg: cfg, Dir: filepath.Join(stateDir, "restic")}
	if !resticPlatform(r) {
		return nil
	}
	return r
}

func cleanAbs(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && !strings.Contains(p, "..")
}

// ValidateRepo checks how a repository is opened before anything runs.
func ValidateRepo(r agentproto.ResticRepo) error {
	switch {
	case resticRclone.MatchString(r.URL), resticSFTP.MatchString(r.URL):
		if strings.Contains(r.URL, "..") {
			return errors.New("repository with '..'")
		}
	case cleanAbs(r.URL):
	default:
		return fmt.Errorf("unsupported repository: %q (rclone:remote:path, sftp:user@host:/path or an absolute path)", r.URL)
	}
	if !cleanAbs(r.PasswordFile) {
		return fmt.Errorf("the password file must be an absolute path: %q", r.PasswordFile)
	}
	for _, o := range r.Options {
		if resticConnOpt.MatchString(o) {
			continue
		}
		if m := resticSSHOpt.FindStringSubmatch(o); m != nil && cleanAbs(m[1]) && cleanAbs(m[2]) {
			continue
		}
		return fmt.Errorf("unsupported restic option: %q (rclone.connections=1..8, or sftp.command=ssh -i KEY -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=FILE -o StrictHostKeyChecking=yes user@host -s sftp)", o)
	}
	if r.Lock != "" && (!cleanAbs(r.Lock) || !strings.HasPrefix(r.Lock, "/run/lock/")) {
		return fmt.Errorf("the lock must be in /run/lock: %q", r.Lock)
	}
	return nil
}

func validSnapshot(id string) error {
	if !resticSnapshot.MatchString(id) {
		return fmt.Errorf("invalid snapshot: %q (8 to 64 hex digits)", id)
	}
	return nil
}

func (rs *Restic) ready(r agentproto.ResticRepo) error {
	if rs == nil || rs.Run == nil {
		return errors.New("restic backups can only be read on Linux")
	}
	if !rs.Cfg.Tasks.Enabled {
		return ErrResticOff
	}
	return ValidateRepo(r)
}

// run executes restic with args and returns its stdout. A failure carries
// the last lines restic printed (untrusted).
func (rs *Restic) run(ctx context.Context, repo agentproto.ResticRepo, timeout time.Duration, args ...string) ([]byte, bool, error) {
	if err := os.MkdirAll(rs.Dir, 0o700); err != nil {
		return nil, false, err
	}
	id := fmt.Sprintf("%d", time.Now().UnixNano())
	r := resticRun{Lock: repo.Lock, Timeout: timeout,
		Out: filepath.Join(rs.Dir, id+".out"), Err: filepath.Join(rs.Dir, id+".err"),
		Env: []string{"RESTIC_REPOSITORY=" + repo.URL, "RESTIC_PASSWORD_FILE=" + repo.PasswordFile, "HOME=/root"}}
	for _, o := range repo.Options {
		r.Args = append(r.Args, "-o", o)
	}
	r.Args = append(r.Args, args...)
	defer os.Remove(r.Out)
	defer os.Remove(r.Err)
	ok, err := rs.Run(ctx, r)
	if err != nil {
		return nil, false, err
	}
	out, _ := os.ReadFile(r.Out)
	if !ok {
		e, _ := os.ReadFile(r.Err)
		return out, false, fmt.Errorf("restic failed: %s", lastLines(string(e)+string(out), 8))
	}
	return out, true, nil
}

func lastLines(s string, n int) string {
	ls := strings.Split(strings.TrimSpace(s), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	out := strings.Join(ls, "\n")
	if len(out) > 2000 {
		out = out[len(out)-2000:]
	}
	return out
}

// --- snapshots ---

type resticSnapJSON struct {
	ID       string    `json:"id"`
	ShortID  string    `json:"short_id"`
	Time     time.Time `json:"time"`
	Hostname string    `json:"hostname"`
	Tags     []string  `json:"tags"`
	Paths    []string  `json:"paths"`
	Summary  *struct {
		BackupStart         time.Time `json:"backup_start"`
		BackupEnd           time.Time `json:"backup_end"`
		FilesNew            int64     `json:"files_new"`
		FilesChanged        int64     `json:"files_changed"`
		TotalFilesProcessed int64     `json:"total_files_processed"`
		TotalBytesProcessed int64     `json:"total_bytes_processed"`
		DataAdded           int64     `json:"data_added"`
		DataAddedPacked     int64     `json:"data_added_packed"`
	} `json:"summary"`
}

func parseSnapshots(b []byte) ([]agentproto.ResticSnapshot, error) {
	var in []resticSnapJSON
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, fmt.Errorf("restic snapshots output: %w", err)
	}
	out := make([]agentproto.ResticSnapshot, 0, len(in))
	for _, s := range in {
		x := agentproto.ResticSnapshot{ID: s.ID, ShortID: s.ShortID, Time: s.Time.UnixMilli(), Hostname: s.Hostname, Tags: s.Tags, Paths: s.Paths}
		if x.Paths == nil {
			x.Paths = []string{}
		}
		if m := s.Summary; m != nil {
			x.Summary = &agentproto.ResticSummary{FilesNew: m.FilesNew, FilesChanged: m.FilesChanged, TotalFiles: m.TotalFilesProcessed,
				TotalBytes: m.TotalBytesProcessed, DataAdded: m.DataAdded, DataAddedPacked: m.DataAddedPacked}
			if !m.BackupStart.IsZero() && m.BackupEnd.After(m.BackupStart) {
				x.Summary.DurationMs = m.BackupEnd.Sub(m.BackupStart).Milliseconds()
			}
		}
		out = append(out, x)
	}
	return out, nil
}

func (rs *Restic) Snapshots(ctx context.Context, a agentproto.ResticArgs) ([]agentproto.ResticSnapshot, error) {
	if err := rs.ready(a.Repo); err != nil {
		return nil, err
	}
	out, _, err := rs.run(ctx, a.Repo, 15*time.Minute, "snapshots", "--json", "--no-lock")
	if err != nil {
		return nil, err
	}
	return parseSnapshots(out)
}

// --- stats ---

func parseStats(b []byte) (agentproto.ResticRepoStats, error) {
	var s struct {
		TotalSize             int64   `json:"total_size"`
		TotalUncompressedSize int64   `json:"total_uncompressed_size"`
		CompressionRatio      float64 `json:"compression_ratio"`
		SnapshotsCount        int     `json:"snapshots_count"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return agentproto.ResticRepoStats{}, fmt.Errorf("restic stats output: %w", err)
	}
	return agentproto.ResticRepoStats{TotalSize: s.TotalSize, TotalUncompressedSize: s.TotalUncompressedSize, CompressionRatio: s.CompressionRatio, Snapshots: s.SnapshotsCount}, nil
}

func (rs *Restic) Stats(ctx context.Context, a agentproto.ResticArgs) (agentproto.ResticRepoStats, error) {
	if err := rs.ready(a.Repo); err != nil {
		return agentproto.ResticRepoStats{}, err
	}
	out, _, err := rs.run(ctx, a.Repo, 15*time.Minute, "stats", "--mode", "raw-data", "--json", "--no-lock")
	if err != nil {
		return agentproto.ResticRepoStats{}, err
	}
	return parseStats(out)
}

// --- ls ---

const lsMax = 2000

// parseLs keeps the direct children of dir from restic ls --json lines.
func parseLs(b []byte, dir string) ([]agentproto.ResticNode, error) {
	out := []agentproto.ResticNode{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var n struct {
			Name, Type, Path string
			Size             int64
			Mtime            time.Time
		}
		var raw map[string]json.RawMessage
		if json.Unmarshal(sc.Bytes(), &raw) != nil {
			continue
		}
		json.Unmarshal(sc.Bytes(), &n)
		var st string
		json.Unmarshal(raw["struct_type"], &st)
		if st != "node" || path.Dir(n.Path) != dir || n.Path == dir {
			continue
		}
		out = append(out, agentproto.ResticNode{Name: n.Name, Type: n.Type, Path: n.Path, Size: n.Size, Mtime: n.Mtime.UnixMilli()})
		if len(out) == lsMax {
			break
		}
	}
	return out, sc.Err()
}

func (rs *Restic) Ls(ctx context.Context, a agentproto.ResticArgs) ([]agentproto.ResticNode, error) {
	if err := rs.ready(a.Repo); err != nil {
		return nil, err
	}
	if err := validSnapshot(a.Snapshot); err != nil {
		return nil, err
	}
	dir := a.Path
	if dir == "" {
		dir = "/"
	}
	if !cleanAbs(dir) {
		return nil, fmt.Errorf("invalid path: %q", dir)
	}
	out, _, err := rs.run(ctx, a.Repo, 10*time.Minute, "ls", "--json", "--no-lock", a.Snapshot, dir)
	if err != nil {
		return nil, err
	}
	return parseLs(out, dir)
}

// --- check («Doctor») ---

func (rs *Restic) Check(ctx context.Context, a agentproto.ResticArgs) (agentproto.ResticCheck, error) {
	var res agentproto.ResticCheck
	if err := rs.ready(a.Repo); err != nil {
		return res, err
	}
	if a.Unlock {
		// Only stale locks (no --remove-all): a lock of a running backup stays.
		if _, _, err := rs.run(ctx, a.Repo, 15*time.Minute, "unlock"); err != nil {
			return res, err
		}
		res.Unlocked = true
	}
	out, ok, err := rs.run(ctx, a.Repo, 2*time.Hour, "check")
	res.OK, res.Output = ok, lastLines(string(out), 20)
	// A check that finds problems is an answer, not a failure of the command:
	// restic says it with 1. Anything else means it could not look.
	var ue *unitError
	switch {
	case errors.As(err, &ue) && ue.Exit == 1:
		res.Output = err.Error()
	case errors.As(err, &ue) && ue.Exit == exitLockBusy:
		return res, errors.New("another job kept the repository's lock for 15 minutes, so it was not checked")
	case err != nil:
		return res, err
	}
	return res, nil
}

// --- restore ---

func (rs *Restic) Restore(ctx context.Context, a agentproto.ResticArgs) (agentproto.ResticRestore, error) {
	var res agentproto.ResticRestore
	if err := rs.ready(a.Repo); err != nil {
		return res, err
	}
	if err := validSnapshot(a.Snapshot); err != nil {
		return res, err
	}
	if len(a.Include) == 0 {
		return res, errors.New("say what to restore (include): restoring a whole snapshot from Farranest is not allowed")
	}
	args := []string{"restore", "--no-lock", a.Snapshot}
	short := a.Snapshot
	if len(short) > 8 {
		short = short[:8]
	}
	res.Target = filepath.Join(RestoreDir, time.Now().Format("20060102-150405")+"-"+short)
	args = append(args, "--target", res.Target)
	for _, p := range a.Include {
		if !cleanAbs(p) {
			return agentproto.ResticRestore{}, fmt.Errorf("invalid path: %q", p)
		}
		args = append(args, "--include", literalPattern.Replace(p))
	}
	if _, _, err := rs.run(ctx, a.Repo, 6*time.Hour, args...); err != nil {
		return res, err
	}
	filepath.WalkDir(res.Target, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				res.Files++
				res.Bytes += i.Size()
			}
		}
		return nil
	})
	// restic ends well when a pattern matches nothing.
	for _, p := range a.Include {
		if _, err := os.Lstat(filepath.Join(res.Target, p)); errors.Is(err, fs.ErrNotExist) {
			return agentproto.ResticRestore{}, fmt.Errorf("restic restored nothing for %s: it is not in that snapshot", p)
		}
	}
	return res, nil
}

// --include takes a pattern, and a file's name may have its signs.
var literalPattern = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// --- init ---

// Exit statuses of restic since 0.17. Before it, every failure is 1.
const (
	exitNoRepo   = 10
	exitWrongKey = 12
)

// exitLockBusy is what flock answers when another job kept the lock: restic
// itself never exits with it, and 1 means what a check found.
const exitLockBusy = 75

// exitNoExec is systemd's status for a program it could not run (EXIT_EXEC).
const exitNoExec = 203

var resticVersion = regexp.MustCompile(`^restic (\d+)\.(\d+)`)

// canInit says whether this restic is 0.17 or newer. An older one gives the
// same exit status for a missing repository and for a network error, and its
// init writes over a repository that lost its config file.
func canInit(version string) error {
	m := resticVersion.FindStringSubmatch(version)
	if m == nil {
		return fmt.Errorf("restic did not say its version: %q", lastLines(version, 1))
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major == 0 && minor < 17 {
		return fmt.Errorf("%s is restic %s.%s, too old to create a repository safely: 0.17 or newer is needed there, because older versions do not tell a missing repository from a network error. One in /usr/local/bin is not used", resticBin, m[1], m[2])
	}
	return nil
}

// Init creates the repository only when restic says there is none. That
// answer alone is not enough with rclone before 1.68, which reports any
// failure to read the config as "not found": restic's own init then lists the
// keys and stops if there are any or if the list fails.
func (rs *Restic) Init(ctx context.Context, a agentproto.ResticArgs) (agentproto.ResticInit, error) {
	var res agentproto.ResticInit
	if err := rs.ready(a.Repo); err != nil {
		return res, err
	}
	rs.initMu.Lock()
	defer rs.initMu.Unlock()
	// Without the lock: a running backup holds it for hours, and the version
	// doesn't open the repository.
	unlocked := a.Repo
	unlocked.Lock = ""
	var ue *unitError
	v, _, err := rs.run(ctx, unlocked, time.Minute, "version")
	if errors.As(err, &ue) && ue.Exit == exitNoExec {
		return res, fmt.Errorf("%s is missing or cannot be run: install restic 0.17 or newer there. One in /usr/local/bin is not used", resticBin)
	}
	if err != nil {
		return res, err
	}
	if err := canInit(string(v)); err != nil {
		return res, err
	}
	probe := func() error {
		_, _, err := rs.run(ctx, a.Repo, 5*time.Minute, "cat", "config", "--no-lock")
		return err
	}
	err = probe()
	switch {
	case err == nil:
		res.State = agentproto.ResticExists
		return res, nil
	case !errors.As(err, &ue):
		return res, err
	case ue.Exit == exitWrongKey:
		res.State = agentproto.ResticWrongKey
		return res, nil
	case ue.Exit != exitNoRepo:
		return res, fmt.Errorf("nothing was created, because it is not certain that there is no repository there: %w", err)
	}
	if _, _, err := rs.run(ctx, a.Repo, 10*time.Minute, "init"); err != nil {
		if strings.Contains(err.Error(), "already contains keys") {
			return res, fmt.Errorf("nothing was changed: %s has the keys of a restic repository, but its config could not be read. If there are files in its snapshots or data folders, it holds backups: do not delete it, and try adding it as an existing repository. If both have no files, an earlier creation was cut short: delete that folder and create the repository again: %w", a.Repo.URL, err)
		}
		return res, err
	}
	if err := probe(); err != nil {
		res.State, res.Detail = agentproto.ResticUnopened, err.Error()
		return res, nil
	}
	res.State = agentproto.ResticCreated
	return res, nil
}

// Do runs one restic.* command by name (the agent's Handle and the CLI).
func (rs *Restic) Do(ctx context.Context, name string, a agentproto.ResticArgs) (any, error) {
	if rs == nil {
		return nil, errors.New("restic backups can only be read on Linux")
	}
	switch name {
	case "restic.snapshots":
		return rs.Snapshots(ctx, a)
	case "restic.stats":
		return rs.Stats(ctx, a)
	case "restic.ls":
		return rs.Ls(ctx, a)
	case "restic.check":
		return rs.Check(ctx, a)
	case "restic.restore":
		return rs.Restore(ctx, a)
	case "restic.init":
		return rs.Init(ctx, a)
	}
	return nil, fmt.Errorf("unknown restic command: %s", name)
}

// unitArgv is the command line of the unit: flock around restic when the
// repository has a lock. systemd replaces ${NAME} in it, and a path may have
// one: $$ is a plain $.
func unitArgv(r resticRun) []string {
	argv := slices.Clone(r.Argv)
	if len(argv) == 0 {
		argv = append([]string{resticBin}, r.Args...)
		if r.Lock != "" {
			argv = append([]string{"/usr/bin/flock", "-w", "900", "-E", strconv.Itoa(exitLockBusy), r.Lock}, argv...)
		}
	}
	for i := range argv {
		argv[i] = strings.ReplaceAll(argv[i], "$", "$$")
	}
	return argv
}

func firstArg(a []string) string {
	for _, s := range a {
		if !strings.HasPrefix(s, "-") && !strings.Contains(s, "=") {
			return s
		}
	}
	return ""
}
