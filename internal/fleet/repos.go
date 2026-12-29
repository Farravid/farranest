package fleet

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// restic repositories read through the agent of the machine that holds the
// password (the backup-plans design, step 1). Farranest keeps only how to open them;
// what restic says is cached, refreshed once a day outside the backup hours,
// and long operations (check, restore) run in the background.

var (
	repoURL = regexp.MustCompile(`^(rclone:[A-Za-z0-9_-]+:[A-Za-z0-9_./-]+|sftp:[A-Za-z0-9_.-]+@[A-Za-z0-9_.-]+:/[A-Za-z0-9_./-]*|/[A-Za-z0-9_./-]+)$`)
	repoOpt = regexp.MustCompile(`^rclone\.connections=[1-8]$`)
	// The agent's own check, kept identical: the only ssh it runs for sftp is
	// this exact form (the mini PC's backup uses its key and known_hosts).
	repoSSHOpt = regexp.MustCompile(`^sftp\.command=ssh -i (/[A-Za-z0-9_./-]+) -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=(/[A-Za-z0-9_./-]+) -o StrictHostKeyChecking=yes [A-Za-z0-9_.-]+@[A-Za-z0-9_.-]+ -s sftp$`)
	repoSnap   = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
)

const repoStale = 24 * time.Hour

// Repo is a repository as the API shows it.
type Repo struct {
	ID           int64    `json:"id"`
	MachineID    int64    `json:"machineId"`
	MachineName  string   `json:"machineName"`
	Name         string   `json:"name"`
	URL          string   `json:"url"`
	PasswordFile string   `json:"passwordFile"`
	Options      []string `json:"options"`
	Lock         string   `json:"lock,omitempty"`
	// What Farranest last read: nil until the first read.
	Stats      *agentproto.ResticRepoStats `json:"stats"`
	Snapshots  int                         `json:"snapshots"`
	LastSnap   *agentproto.ResticSnapshot  `json:"lastSnapshot"`
	ReadAt     *time.Time                  `json:"readAt"`
	ReadError  string                      `json:"readError,omitempty"`
	Check      *RepoOp                     `json:"check"`
	Restores   []RepoOp                    `json:"restores"`
	Refreshing bool                        `json:"refreshing"`
}

// RepoOp is a long operation on a repository.
type RepoOp struct {
	ID      string                    `json:"id"`
	State   string                    `json:"state"` // running | done | failed
	Started time.Time                 `json:"started"`
	Ended   *time.Time                `json:"ended,omitempty"`
	Error   string                    `json:"error,omitempty"`
	By      string                    `json:"by"`
	Check   *agentproto.ResticCheck   `json:"check,omitempty"`
	Restore *agentproto.ResticRestore `json:"restore,omitempty"`
	Args    *agentproto.ResticArgs    `json:"args,omitempty"` // restore: what was asked
}

// RepoInput creates a repository.
type RepoInput struct {
	MachineID    int64    `json:"machineId"`
	Name         string   `json:"name"`
	URL          string   `json:"url"`
	PasswordFile string   `json:"passwordFile"`
	Options      []string `json:"options"`
	Lock         string   `json:"lock"`
}

type repoBusy struct {
	mu sync.Mutex
	m  map[int64]bool
}

var repoRefreshing = &repoBusy{m: map[int64]bool{}}

func (b *repoBusy) start(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m[id] {
		return false
	}
	b.m[id] = true
	return true
}

func (b *repoBusy) end(id int64) {
	b.mu.Lock()
	delete(b.m, id)
	b.mu.Unlock()
}

func (b *repoBusy) is(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.m[id]
}

func validateRepo(in RepoInput) error {
	bad := func(m string) error { return ErrTaskInvalid{m} }
	switch {
	case strings.TrimSpace(in.Name) == "" || len(in.Name) > 80 || strings.ContainsAny(in.Name, "\r\n"):
		return bad("The name is a single line of up to 80 characters")
	case !repoURL.MatchString(in.URL) || strings.Contains(in.URL, ".."):
		return bad("The URL is rclone:<remote>:<path>, sftp:<user>@<host>:/<path> or an absolute path")
	case !strings.HasPrefix(in.PasswordFile, "/") || strings.Contains(in.PasswordFile, "..") || strings.ContainsAny(in.PasswordFile, " \r\n"):
		return bad("The password is given as the absolute path of the file that holds it on the machine")
	case in.Lock != "" && (!strings.HasPrefix(in.Lock, "/run/lock/") || strings.Contains(in.Lock, "..")):
		return bad("The lock is a file under /run/lock")
	}
	for _, o := range in.Options {
		if !repoOpt.MatchString(o) && (!repoSSHOpt.MatchString(o) || strings.Contains(o, "..")) {
			return bad(fmt.Sprintf("Option not allowed: %s (rclone.connections=1..8, or sftp.command=ssh -i KEY -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=FILE -o StrictHostKeyChecking=yes user@machine -s sftp)", o))
		}
	}
	return nil
}

func (f *Fleet) CreateRepo(ctx context.Context, in RepoInput, actor string) (Repo, error) {
	name, ok := f.approvedMachine(in.MachineID)
	if !ok {
		return Repo{}, sql.ErrNoRows
	}
	if f.measuresOnly(in.MachineID) {
		return Repo{}, ErrTaskInvalid{fmt.Sprintf(windowsNoTasks, name)}
	}
	if in.Options == nil {
		in.Options = []string{}
	}
	if err := validateRepo(in); err != nil {
		return Repo{}, err
	}
	ob, _ := json.Marshal(in.Options)
	res, err := f.DB.ExecContext(ctx, `INSERT INTO backup_repos(machine_id,name,url,password_file,options,lock,created_by,created_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		in.MachineID, in.Name, in.URL, in.PasswordFile, string(ob), in.Lock, actor, f.clock().UnixMilli())
	if err != nil {
		return Repo{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Repo{}, ErrRepoThere{"This repository of that machine is already in Farranest"}
	}
	id, _ := res.LastInsertId()
	f.Audit.Record(ctx, actor, "repo.create", fmt.Sprintf("repo:%d", id), fmt.Sprintf("Added the repository “%s” (%s)", in.Name, in.URL), nil)
	go f.RefreshRepo(context.WithoutCancel(ctx), id)
	return f.Repo(ctx, id)
}

// InitRepoInput creates a repository on its backend and adds it.
type InitRepoInput struct {
	RepoInput
	// Saved: the person confirms the password is kept outside the machine.
	Saved bool `json:"passwordSaved"`
}

// ErrRepoThere: the repository to create or add is already there. It was not
// touched.
type ErrRepoThere struct{ Msg string }

func (e ErrRepoThere) Error() string { return e.Msg }

// InitRepo runs restic init on the machine and adds the repository, only once
// the agent has created it and opened it. The agent refuses to create it over
// another one or when it can't tell.
func (f *Fleet) InitRepo(ctx context.Context, in InitRepoInput, actor string) (Repo, error) {
	if _, ok := f.approvedMachine(in.MachineID); !ok {
		return Repo{}, sql.ErrNoRows
	}
	if err := validateRepo(in.RepoInput); err != nil {
		return Repo{}, err
	}
	if !in.Saved {
		return Repo{}, ErrTaskInvalid{"Confirm that the password is saved outside this machine: without it nobody can recover the backups"}
	}
	if err := f.repoKnown(ctx, in.MachineID, in.URL); err != nil {
		return Repo{}, err
	}
	if name, ok := f.hasFeature(in.MachineID, agentproto.FeatureResticInit); !ok {
		if f.measuresOnly(in.MachineID) {
			return Repo{}, ErrTaskInvalid{fmt.Sprintf(windowsNoTasks, name)}
		}
		return Repo{}, ErrTaskInvalid{fmt.Sprintf("The agent of %s cannot create repositories (it is older, or has not connected since Farranest started): update it with install.sh and try again", name)}
	}
	// Checked here so that a lost connection below always means that the
	// command may have reached the machine.
	if _, err := f.peer(in.MachineID); err != nil {
		return Repo{}, ErrNotConnected
	}
	// A browser that leaves must not stop it halfway or lose the result.
	ctx = context.WithoutCancel(ctx)
	c, cancel := context.WithTimeout(ctx, 25*time.Minute)
	defer cancel()
	var res agentproto.ResticInit
	err := f.callRestic(c, in.MachineID, "restic.init", agentproto.ResticArgs{Repo: agentproto.ResticRepo{
		URL: in.URL, PasswordFile: in.PasswordFile, Options: in.Options, Lock: in.Lock}}, &res)
	audit := func(text string) {
		f.Audit.Record(ctx, actor, "repo.init", fmt.Sprintf("machine:%d", in.MachineID), text, nil)
	}
	var refused *RemoteError
	if errors.As(err, &refused) {
		audit(fmt.Sprintf("Could not create the repository %s", in.URL))
		return Repo{}, err
	}
	if err != nil {
		audit(fmt.Sprintf("Tried to create the repository %s, but the machine did not answer: it may have been created", in.URL))
		return Repo{}, fmt.Errorf("The machine stopped answering while it created %s, so the repository may have been created. When the machine is connected, try adding it as an existing repository", in.URL)
	}
	switch res.State {
	case agentproto.ResticCreated:
	case agentproto.ResticUnopened:
		audit(fmt.Sprintf("Created the repository %s with restic init, but it could not be opened afterwards", in.URL))
		return Repo{}, fmt.Errorf("The repository %s was created, but it could not be opened afterwards. Add it as an existing repository: %s", in.URL, res.Detail)
	case agentproto.ResticExists:
		return Repo{}, ErrRepoThere{fmt.Sprintf("There is already a restic repository in %s and it opens with this password. Nothing was changed: add it as an existing repository", in.URL)}
	case agentproto.ResticWrongKey:
		return Repo{}, ErrRepoThere{fmt.Sprintf("There is already a restic repository in %s, with another password. Nothing was changed", in.URL)}
	default:
		return Repo{}, fmt.Errorf("unknown answer to restic.init: %q", res.State)
	}
	audit(fmt.Sprintf("Created the repository %s with restic init", in.URL))
	r, err := f.CreateRepo(ctx, in.RepoInput, actor)
	if err != nil {
		return Repo{}, fmt.Errorf("The repository %s was created, but Farranest could not add it. Add it as an existing repository: %s", in.URL, err)
	}
	return r, nil
}

// repoKnown refuses to create a repository where Farranest already has one:
// with its disk unmounted, restic finds an empty folder there. An SFTP URL is
// the same place from any machine; a path or an rclone remote is not.
func (f *Fleet) repoKnown(ctx context.Context, machine int64, url string) error {
	rows, err := f.DB.QueryContext(ctx, `SELECT machine_id,name,url FROM backup_repos`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var mid int64
		var name, known string
		if err := rows.Scan(&mid, &name, &known); err != nil {
			return err
		}
		if path.Clean(known) == path.Clean(url) && (mid == machine || strings.HasPrefix(url, "sftp:")) {
			return ErrRepoThere{fmt.Sprintf("%s is already in Farranest, as the repository “%s”. Nothing was created. If it does not open, check that its disk is mounted", url, name)}
		}
	}
	return rows.Err()
}

func (f *Fleet) DeleteRepo(ctx context.Context, id int64, actor string) error {
	r, err := f.Repo(ctx, id)
	if err != nil {
		return err
	}
	var plan string
	if f.DB.QueryRowContext(ctx, `SELECT json_extract(def,'$.title') FROM tasks WHERE json_extract(def,'$.plan.repo')=?1 OR EXISTS(SELECT 1 FROM json_each(def,'$.plan.copyTo') WHERE json_extract(value,'$.repo')=?1) LIMIT 1`, id).Scan(&plan) == nil {
		return ErrTaskInvalid{fmt.Sprintf("The backup “%s” saves to this repository: change or delete it first", plan)}
	}
	f.DB.ExecContext(ctx, `DELETE FROM repo_cache WHERE repo=?`, id)
	f.DB.ExecContext(ctx, `DELETE FROM backup_repos WHERE id=?`, id)
	f.Audit.Record(ctx, actor, "repo.delete", fmt.Sprintf("repo:%d", id), fmt.Sprintf("Removed the repository “%s” from Farranest (the repository itself is untouched)", r.Name), nil)
	f.Hub.Publish("repos", map[string]any{"id": id})
	return nil
}

func (f *Fleet) repoArgs(ctx context.Context, id int64) (int64, agentproto.ResticRepo, error) {
	var mid int64
	var r agentproto.ResticRepo
	var opts string
	err := f.DB.QueryRowContext(ctx, `SELECT machine_id,url,password_file,options,lock FROM backup_repos WHERE id=?`, id).Scan(&mid, &r.URL, &r.PasswordFile, &opts, &r.Lock)
	json.Unmarshal([]byte(opts), &r.Options)
	return mid, r, err
}

func (f *Fleet) cache(ctx context.Context, id int64, what string, v any) {
	b, _ := json.Marshal(v)
	f.DB.ExecContext(ctx, `INSERT INTO repo_cache(repo,what,data,at) VALUES(?,?,?,?) ON CONFLICT(repo,what) DO UPDATE SET data=excluded.data, at=excluded.at`,
		id, what, string(b), f.clock().UnixMilli())
	f.Hub.Publish("repos", map[string]any{"id": id})
}

func (f *Fleet) callRestic(ctx context.Context, machine int64, cmd string, args agentproto.ResticArgs, out any) error {
	p, err := f.peer(machine)
	if err != nil {
		return ErrNotConnected
	}
	raw, err := p.Call(ctx, cmd, args)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// RefreshRepo reads the snapshots and the size of a repository again.
func (f *Fleet) RefreshRepo(ctx context.Context, id int64) error {
	if !repoRefreshing.start(id) {
		return nil
	}
	defer repoRefreshing.end(id)
	f.Hub.Publish("repos", map[string]any{"id": id})
	mid, repo, err := f.repoArgs(ctx, id)
	if err != nil {
		return err
	}
	c, cancel := context.WithTimeout(ctx, 35*time.Minute)
	defer cancel()
	var snaps []agentproto.ResticSnapshot
	if err := f.callRestic(c, mid, "restic.snapshots", agentproto.ResticArgs{Repo: repo}, &snaps); err != nil {
		f.cache(ctx, id, "error", map[string]string{"error": err.Error()})
		return err
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].Time > snaps[j].Time })
	f.cache(ctx, id, "snapshots", snaps)
	var st agentproto.ResticRepoStats
	if err := f.callRestic(c, mid, "restic.stats", agentproto.ResticArgs{Repo: repo}, &st); err != nil {
		f.cache(ctx, id, "error", map[string]string{"error": err.Error()})
		return err
	}
	f.cache(ctx, id, "stats", st)
	f.DB.ExecContext(ctx, `DELETE FROM repo_cache WHERE repo=? AND what='error'`, id)
	return nil
}

// repoLoop refreshes what is a day old, one repository at a time.
func (f *Fleet) repoLoop(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		f.refreshStale(ctx)
	}
}

// refreshStale reads the repositories whose last read is over a day old.
func (f *Fleet) refreshStale(ctx context.Context) {
	rows, err := f.DB.QueryContext(ctx, `SELECT r.id FROM backup_repos r LEFT JOIN repo_cache c ON c.repo=r.id AND c.what='stats' WHERE c.at IS NULL OR c.at<?`,
		f.clock().Add(-repoStale).UnixMilli())
	if err != nil {
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		f.RefreshRepo(ctx, id)
	}
}

// Repos lists the repositories with what Farranest last read of them.
func (f *Fleet) Repos(ctx context.Context) ([]Repo, error) {
	rows, err := f.DB.QueryContext(ctx, `SELECT id FROM backup_repos ORDER BY machine_id, name`)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	out := []Repo{}
	for _, id := range ids {
		if r, err := f.Repo(ctx, id); err == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *Fleet) Repo(ctx context.Context, id int64) (Repo, error) {
	r := Repo{ID: id, Options: []string{}, Restores: []RepoOp{}}
	var opts string
	if err := f.DB.QueryRowContext(ctx, `SELECT machine_id,name,url,password_file,options,lock FROM backup_repos WHERE id=?`, id).
		Scan(&r.MachineID, &r.Name, &r.URL, &r.PasswordFile, &opts, &r.Lock); err != nil {
		return r, err
	}
	json.Unmarshal([]byte(opts), &r.Options)
	if r.Options == nil {
		r.Options = []string{}
	}
	if m, ok := f.Machine(r.MachineID); ok {
		r.MachineName = m.Name
	}
	r.Refreshing = repoRefreshing.is(id)
	rows, err := f.DB.QueryContext(ctx, `SELECT what,data,at FROM repo_cache WHERE repo=?`, id)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var what, data string
		var at int64
		if rows.Scan(&what, &data, &at) != nil {
			continue
		}
		t := time.UnixMilli(at)
		switch {
		case what == "snapshots":
			var s []agentproto.ResticSnapshot
			json.Unmarshal([]byte(data), &s)
			r.Snapshots = len(s)
			if len(s) > 0 {
				r.LastSnap = &s[0]
			}
			r.ReadAt = &t
		case what == "stats":
			var s agentproto.ResticRepoStats
			if json.Unmarshal([]byte(data), &s) == nil {
				r.Stats = &s
			}
		case what == "error":
			var e map[string]string
			json.Unmarshal([]byte(data), &e)
			r.ReadError = e["error"]
		case what == "check":
			var op RepoOp
			if json.Unmarshal([]byte(data), &op) == nil {
				r.Check = &op
			}
		case strings.HasPrefix(what, "restore:"):
			var op RepoOp
			if json.Unmarshal([]byte(data), &op) == nil {
				r.Restores = append(r.Restores, op)
			}
		}
	}
	sort.Slice(r.Restores, func(i, j int) bool { return r.Restores[i].Started.After(r.Restores[j].Started) })
	return r, rows.Err()
}

// RepoSnapshots is the cached list of snapshots, newest first.
func (f *Fleet) RepoSnapshots(ctx context.Context, id int64) ([]agentproto.ResticSnapshot, error) {
	var data string
	err := f.DB.QueryRowContext(ctx, `SELECT data FROM repo_cache WHERE repo=? AND what='snapshots'`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		if _, e := f.Repo(ctx, id); e != nil {
			return nil, e
		}
		return []agentproto.ResticSnapshot{}, nil
	}
	var out []agentproto.ResticSnapshot
	json.Unmarshal([]byte(data), &out)
	if out == nil {
		out = []agentproto.ResticSnapshot{}
	}
	return out, err
}

// RepoFolder is a directory of a snapshot.
type RepoFolder struct {
	Nodes []agentproto.ResticNode `json:"nodes"`
	// Truncated: the list is cut at agentproto.ResticLsMax, so there may be more.
	Truncated bool `json:"truncated,omitempty"`
	Untrusted bool `json:"untrusted"` // the names come from the machine
}

// RepoLs lists a directory of a snapshot (live, not cached).
func (f *Fleet) RepoLs(ctx context.Context, id int64, snap, path string) (RepoFolder, error) {
	out := RepoFolder{Untrusted: true}
	if !repoSnap.MatchString(snap) {
		return out, ErrTaskInvalid{"Invalid snapshot"}
	}
	if path == "" {
		path = "/"
	}
	mid, repo, err := f.repoArgs(ctx, id)
	if err != nil {
		return out, err
	}
	err = f.callRestic(ctx, mid, "restic.ls", agentproto.ResticArgs{Repo: repo, Snapshot: snap, Path: path}, &out.Nodes)
	out.Truncated = len(out.Nodes) >= agentproto.ResticLsMax
	return out, err
}

// StartRepoOp runs check ("Doctor") or a restore in the background and
// returns its id; the result lands in the repository's cache.
func (f *Fleet) StartRepoOp(ctx context.Context, id int64, kind string, args agentproto.ResticArgs, actor string) (RepoOp, error) {
	mid, repo, err := f.repoArgs(ctx, id)
	if err != nil {
		return RepoOp{}, err
	}
	if _, err := f.peer(mid); err != nil {
		return RepoOp{}, ErrNotConnected
	}
	args.Repo = repo
	now := f.clock()
	op := RepoOp{ID: strconv.FormatInt(now.UnixMilli(), 36), State: "running", Started: now, By: actor}
	what := "check"
	cmd, timeout := "restic.check", 2*time.Hour
	if kind == "restore" {
		if !repoSnap.MatchString(args.Snapshot) {
			return RepoOp{}, ErrTaskInvalid{"Invalid snapshot"}
		}
		if len(args.Include) == 0 {
			return RepoOp{}, ErrTaskInvalid{"Say what to restore"}
		}
		for _, p := range args.Include {
			if !strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
				return RepoOp{}, ErrTaskInvalid{fmt.Sprintf("Absolute paths, without \"..\": %s", p)}
			}
		}
		a := args
		a.Repo = agentproto.ResticRepo{}
		op.Args = &a
		what, cmd, timeout = "restore:"+op.ID, "restic.restore", 6*time.Hour
	} else {
		var cur RepoOp
		var data string
		if f.DB.QueryRowContext(ctx, `SELECT data FROM repo_cache WHERE repo=? AND what='check'`, id).Scan(&data) == nil &&
			json.Unmarshal([]byte(data), &cur) == nil && cur.State == "running" {
			return cur, nil
		}
	}
	f.cache(ctx, id, what, op)
	go func(op RepoOp) { // its own copy: the caller gets the starting state
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		var err error
		if kind == "restore" {
			var res agentproto.ResticRestore
			err = f.callRestic(c, mid, cmd, args, &res)
			op.Restore = &res
		} else {
			var res agentproto.ResticCheck
			err = f.callRestic(c, mid, cmd, args, &res)
			op.Check = &res
			if err == nil && !res.OK {
				err = errors.New("restic check found errors")
			}
		}
		end := f.clock()
		op.Ended, op.State = &end, "done"
		if err != nil {
			op.State, op.Error = "failed", err.Error()
		}
		f.cache(context.Background(), id, what, op)
		f.Audit.Record(context.Background(), actor, "repo."+kind, fmt.Sprintf("repo:%d", id), repoOpSummary(kind, repo.URL, op.State), nil)
	}(op)
	return op, nil
}

// failCutRepoOps closes the checks and restores a restart cut short: nobody
// waits for them now, and a check left running blocks the next one.
func (f *Fleet) failCutRepoOps(ctx context.Context) {
	if _, err := f.DB.ExecContext(ctx, `UPDATE repo_cache SET data=json_set(data,'$.state','failed','$.error','Farranest restarted during it','$.ended',?)
		WHERE (what='check' OR what LIKE 'restore:%') AND json_extract(data,'$.state')='running'`, f.clock().Format(time.RFC3339Nano)); err != nil {
		f.Log.Warn("closing the repository operations a restart cut short", "err", err)
	}
}

func (f *Fleet) forgetRepos(ctx context.Context, machine int64) {
	f.DB.ExecContext(ctx, `DELETE FROM repo_cache WHERE repo IN (SELECT id FROM backup_repos WHERE machine_id=?)`, machine)
	f.DB.ExecContext(ctx, `DELETE FROM backup_repos WHERE machine_id=?`, machine)
}

func repoOpSummary(kind, url, state string) string {
	switch {
	case kind == "check" && state == "failed":
		return fmt.Sprintf("Check of repository %s failed", url)
	case kind == "check":
		return fmt.Sprintf("Check of repository %s finished", url)
	case state == "failed":
		return fmt.Sprintf("Restore from repository %s failed", url)
	}
	return fmt.Sprintf("Restore from repository %s finished", url)
}
