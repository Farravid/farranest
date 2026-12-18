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
	"strings"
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

// Where restores go: always a new folder here, never over the originals.
const RestoreDir = "/var/lib/farranest/restores"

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
var ErrResticOff = errors.New("esta máquina no deja a Farranest leer sus copias: hace falta tasks.enabled en agent.yml (install.sh --tasks)")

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
			return errors.New("repositorio con «..»")
		}
	case cleanAbs(r.URL):
	default:
		return fmt.Errorf("repositorio no admitido: %q (rclone:remoto:ruta, sftp:usuario@máquina:/ruta o una ruta absoluta)", r.URL)
	}
	if !cleanAbs(r.PasswordFile) {
		return fmt.Errorf("el fichero de la contraseña tiene que ser una ruta absoluta: %q", r.PasswordFile)
	}
	for _, o := range r.Options {
		if resticConnOpt.MatchString(o) {
			continue
		}
		if m := resticSSHOpt.FindStringSubmatch(o); m != nil && cleanAbs(m[1]) && cleanAbs(m[2]) {
			continue
		}
		return fmt.Errorf("opción de restic no admitida: %q (rclone.connections=1..8, o sftp.command=ssh -i CLAVE -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=FICHERO -o StrictHostKeyChecking=yes usuario@máquina -s sftp)", o)
	}
	if r.Lock != "" && (!cleanAbs(r.Lock) || !strings.HasPrefix(r.Lock, "/run/lock/")) {
		return fmt.Errorf("el cerrojo tiene que estar en /run/lock: %q", r.Lock)
	}
	return nil
}

func validSnapshot(id string) error {
	if !resticSnapshot.MatchString(id) {
		return fmt.Errorf("instantánea no válida: %q (hexadecimal de 8 a 64)", id)
	}
	return nil
}

func (rs *Restic) ready(r agentproto.ResticRepo) error {
	if rs == nil || rs.Run == nil {
		return errors.New("las copias de restic solo se leen en Linux")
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
		Env: []string{"RESTIC_REPOSITORY=" + repo.URL, "RESTIC_PASSWORD_FILE=" + repo.PasswordFile, "HOME=/root",
			// Proton keeps drafts of cut uploads; without this, rclone fails on them.
			"RCLONE_PROTONDRIVE_REPLACE_EXISTING_DRAFT=true"}}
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
		return out, false, fmt.Errorf("restic falló: %s", lastLines(string(e)+string(out), 8))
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
		return nil, fmt.Errorf("salida de restic snapshots: %w", err)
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
		return agentproto.ResticRepoStats{}, fmt.Errorf("salida de restic stats: %w", err)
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
		return nil, fmt.Errorf("ruta no válida: %q", dir)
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
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return res, err
		}
		// A check that finds problems is an answer, not a failure of the command.
		res.Output = err.Error()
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
		return res, errors.New("di qué restaurar (include): restaurar una instantánea entera desde Farranest no está permitido")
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
			return agentproto.ResticRestore{}, fmt.Errorf("ruta no válida: %q", p)
		}
		args = append(args, "--include", p)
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
	return res, nil
}

// Do runs one restic.* command by name (the agent's Handle and the CLI).
func (rs *Restic) Do(ctx context.Context, name string, a agentproto.ResticArgs) (any, error) {
	if rs == nil {
		return nil, errors.New("las copias de restic solo se leen en Linux")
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
	}
	return nil, fmt.Errorf("orden de restic desconocida: %s", name)
}

// unitArgv is the command line of the unit: flock around restic when the
// repository has a lock.
func unitArgv(r resticRun) []string {
	if len(r.Argv) > 0 {
		return r.Argv
	}
	argv := append([]string{resticBin}, r.Args...)
	if r.Lock != "" {
		argv = append([]string{"/usr/bin/flock", "-w", "900", r.Lock}, argv...)
	}
	return argv
}
