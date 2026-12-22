package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Copies of an app's data before an update (compose.snapshot): the folders
// the updated service and the services it depends on mount inside
// compose.roots, and their named volumes, copied as root with cp -a while
// those containers are stopped, so a database is copied at rest. A container
// others use as their network (gluetun) is left running: stopping it cuts
// every container that uses its network, in or out of the copy. Media mounted from elsewhere is left out.
// Each copy lives in StateDir/copias/<id> (spanish:ok, existing name) until the hub forgets it (the
// update was judged good, or the copy was put back) or keepCopies passes.

const snapshotTimeout = 2 * time.Hour

// stopSeconds: what docker gives each container to stop; a database flushes
// and closes cleanly well within it.
const stopSeconds = "120"

var startRetry = 10 * time.Second

var (
	errSnapshotOff = errors.New("this machine does not let Farranest copy the apps' data: tasks.enabled is needed in agent.yml (install.sh --tasks)")
	volumeData     = regexp.MustCompile(`^/var/lib/docker/volumes/[A-Za-z0-9][A-Za-z0-9_.-]*/_data$`)
)

// The scripts run as root with the paths as arguments, never inside the text.
// The apps' containers write in the roots, and one still running may swap a
// folder of a path for a link: each script enters the folder that holds the
// path and works from there, so what it checked is what it changes. The copy
// prints the real path of those folders; the restore takes them in pairs
// (folder, path) and touches nothing if one leads elsewhere now.
const (
	copyScript = `set -e
d=$1; shift
mkdir -p "$d"
for s do
  mkdir -p "$d$(dirname -- "$s")"
  cd -P -- "$(dirname -- "$s")"
  pwd -P
  cp -aT -- "./$(basename -- "$s")" "$d$s"
done`
	restoreScript = `set -e
d=$1; shift
enter() {
  cd -P -- "$(dirname -- "$2")"
  [ -z "$1" ] || [ "$(pwd -P)" = "$1" ] || { echo "$2 is not in the folder it was copied from" >&2; exit 1; }
}
check() {
  while [ $# -gt 0 ]; do
    [ -e "$d$2" ] || [ -L "$d$2" ] || { echo "$2 is missing from the copy" >&2; exit 1; }
    enter "$1" "$2"
    shift 2
  done
}
check "$@"
while [ $# -gt 0 ]; do
  enter "$1" "$2"
  b=./$(basename -- "$2")
  rm -rf -- "$b"
  cp -aT -- "$d$2" "$b"
  shift 2
done`
)

type snapManifest struct {
	Project string   `json:"project"`
	Paths   []string `json:"paths"`
	Bytes   int64    `json:"bytes"`
	// Parents: the real folder that held each path when it was copied. Absent
	// in copies made by an older agent.
	Parents []string `json:"parents,omitempty"`
}

type mount struct{ Type, Source string }

type projContainer struct {
	ID, State, Service, Name string
	Deps                     []string // services from depends_on
	Net                      string   // network mode: "container:<id>" for one sharing another's network
	Mounts                   []mount
}

func (c *Compose) snapDir() string { return filepath.Join(c.StateDir, "copias") }

func (c *Compose) snapArgs(a agentproto.ComposeSnapshotArgs) error {
	switch {
	case len(c.Roots) == 0:
		return errComposeOff
	case c.Root == nil:
		return errSnapshotOff
	case !composeID.MatchString(a.ID) || !composeProject.MatchString(a.Project):
		return errors.New("invalid copy or compose project")
	case a.Service != "" && !composeService.MatchString(a.Service):
		return errors.New("invalid compose service")
	}
	return nil
}

// Snapshot copies the project's data under a.ID.
func (c *Compose) Snapshot(ctx context.Context, a agentproto.ComposeSnapshotArgs) (agentproto.ComposeSnapshot, error) {
	var none agentproto.ComposeSnapshot
	if err := c.snapArgs(a); err != nil {
		return none, err
	}
	c.PruneSnapshots(ctx, time.Now())
	c.snapMu.Lock()
	defer c.snapMu.Unlock()
	cs, err := c.projectContainers(ctx, a.Project)
	if err != nil {
		return none, err
	}
	cs = scope(cs, a.Service)
	paths := c.dataPaths(cs)
	if len(paths) == 0 {
		return none, nil
	}
	var total int64
	for _, p := range paths {
		total += pathBytes(p)
	}
	if a.MaxBytes > 0 && total > a.MaxBytes {
		return none, fmt.Errorf("its data takes %s, more than the %s limit for copying it", gib(total), gib(a.MaxBytes))
	}
	dir := c.snapDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return none, err
	}
	if free, err := c.Free(dir); err == nil && free < total+total/10+5<<30 {
		return none, fmt.Errorf("not enough room to copy %s (%s free)", gib(total), gib(free))
	}
	man := snapManifest{Project: a.Project, Paths: paths, Bytes: total}
	if err := c.saveManifest(a.ID, man); err != nil {
		return none, err
	}
	up := liveIDs(cs, "")
	err = c.stop(ctx, up)
	if err == nil {
		err = c.root(ctx, a.ID, "copy", copyScript, paths)
	}
	if err == nil {
		out, _ := os.ReadFile(filepath.Join(dir, a.ID+".out"))
		// Another count is a folder with a line break in its name: the
		// restore then checks it as a copy of an older agent.
		if ps := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); len(ps) == len(paths) && ps[0] != "" {
			man.Parents = ps
			err = c.saveManifest(a.ID, man)
		}
	}
	// Whatever happened, what was running runs again, even if the hub went away.
	if serr := c.start(context.WithoutCancel(ctx), up); err == nil && serr != nil {
		err = fmt.Errorf("the copy was made, but they did not start again: %w", serr)
	}
	if err != nil {
		c.forgetSnapshot(context.WithoutCancel(ctx), a.ID)
		return none, err
	}
	return agentproto.ComposeSnapshot{Paths: paths, Bytes: total}, nil
}

func (c *Compose) saveManifest(id string, m snapManifest) error {
	b, _ := json.Marshal(m)
	return os.WriteFile(filepath.Join(c.snapDir(), id+".json"), b, 0o600)
}

// restoreArgs pairs each path with the real folder that must hold it. A copy
// of an older agent doesn't say which one it was: the folder has to be inside
// a root now. No container can replace the one that holds a volume.
func (c *Compose) restoreArgs(m snapManifest) ([]string, error) {
	var args []string
	for i, p := range m.Paths {
		parent := ""
		switch {
		case len(m.Parents) == len(m.Paths):
			parent = m.Parents[i]
		case !volumeData.MatchString(p):
			real, err := filepath.EvalSymlinks(filepath.Dir(p))
			if err != nil {
				return nil, err
			}
			if _, _, ok := c.rootOf(real); !ok {
				return nil, fmt.Errorf("%s is outside compose.roots", p)
			}
			parent = real
		}
		args = append(args, parent, p)
	}
	return args, nil
}

// RestoreSnapshot stops what Snapshot stopped, puts the copy back over its
// folders and starts every one that was running except a.Service's, which
// the hub brings up at the old version. A restore that fails leaves the
// project stopped for a person: half-restored data is not started.
func (c *Compose) RestoreSnapshot(ctx context.Context, a agentproto.ComposeSnapshotArgs) error {
	if err := c.snapArgs(a); err != nil {
		return err
	}
	// Half a restore is worse than none: it goes on if the hub goes away.
	ctx = context.WithoutCancel(ctx)
	c.snapMu.Lock()
	defer c.snapMu.Unlock()
	b, err := os.ReadFile(filepath.Join(c.snapDir(), a.ID+".json"))
	if err != nil {
		return fmt.Errorf("copy %s is not on the machine", a.ID)
	}
	var man snapManifest
	if json.Unmarshal(b, &man) != nil || man.Project != a.Project || len(man.Paths) == 0 {
		return fmt.Errorf("copy %s is not from %s", a.ID, a.Project)
	}
	args, err := c.restoreArgs(man)
	if err != nil {
		return err
	}
	cs, err := c.projectContainers(ctx, a.Project)
	if err != nil {
		return err
	}
	cs = scope(cs, a.Service)
	if err := c.stop(ctx, liveIDs(cs, "")); err != nil {
		return err
	}
	if err := c.root(ctx, a.ID, "restore", restoreScript, args); err != nil {
		return err
	}
	return c.start(ctx, liveIDs(cs, a.Service))
}

// ForgetSnapshot drops a copy.
func (c *Compose) ForgetSnapshot(ctx context.Context, id string) error {
	if c.Root == nil {
		return errSnapshotOff
	}
	if !composeID.MatchString(id) {
		return fmt.Errorf("invalid id: %q", id)
	}
	c.snapMu.Lock()
	defer c.snapMu.Unlock()
	return c.forgetSnapshot(ctx, id)
}

func (c *Compose) forgetSnapshot(ctx context.Context, id string) error {
	dir := c.snapDir()
	if _, err := os.Lstat(filepath.Join(dir, id)); err == nil {
		// Root's files (a database's, owned by its user): root removes them.
		ok, err := c.Root(ctx, resticRun{Kind: "copy-delete", Argv: []string{"/usr/bin/rm", "-rf", "--one-file-system", "--", filepath.Join(dir, id)},
			Timeout: 30 * time.Minute, Out: filepath.Join(dir, id+".out"), Err: filepath.Join(dir, id+".err")})
		if err != nil || !ok {
			return fmt.Errorf("could not delete copy %s: %v", id, err)
		}
	}
	for _, ext := range []string{".json", ".out", ".err"} {
		os.Remove(filepath.Join(dir, id+ext))
	}
	return nil
}

// PruneSnapshots drops copies older than keepCopies the hub never forgot.
func (c *Compose) PruneSnapshots(ctx context.Context, now time.Time) {
	if c.Root == nil {
		return
	}
	ents, _ := os.ReadDir(c.snapDir())
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !composeID.MatchString(id) {
			continue
		}
		if st, err := e.Info(); err == nil && now.Sub(st.ModTime()) > keepCopies {
			c.snapMu.Lock()
			c.forgetSnapshot(ctx, id)
			c.snapMu.Unlock()
		}
	}
}

func (c *Compose) projectContainers(ctx context.Context, project string) ([]projContainer, error) {
	out, err := c.Run(ctx, c.Docker, "ps", "-a", "--no-trunc", "--filter", "label=com.docker.compose.project="+project,
		"--format", `{{.ID}} {{.State}} {{.Label "com.docker.compose.service"}} {{.Names}} {{.Label "com.docker.compose.depends_on"}}`)
	if err != nil {
		return nil, fmt.Errorf("docker ps: %w: %s", err, tail(out, 500))
	}
	var cs []projContainer
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(l)
		if len(f) < 4 {
			continue
		}
		x := projContainer{ID: f[0], State: f[1], Service: f[2], Name: f[3]}
		if len(f) > 4 {
			for _, d := range strings.Split(f[4], ",") { // service:condition:restart
				x.Deps = append(x.Deps, strings.SplitN(d, ":", 2)[0])
			}
		}
		cs = append(cs, x)
	}
	if len(cs) == 0 {
		return nil, nil
	}
	args := []string{"inspect", "--format", "{{.Id}} {{.HostConfig.NetworkMode}} {{json .Mounts}}"}
	for _, x := range cs {
		args = append(args, x.ID)
	}
	out, err = c.Run(ctx, c.Docker, args...)
	if err != nil {
		return nil, fmt.Errorf("docker inspect: %w: %s", err, tail(out, 500))
	}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.SplitN(l, " ", 3)
		if len(f) != 3 {
			continue
		}
		for i := range cs {
			if cs[i].ID == f[0] {
				cs[i].Net = f[1]
				json.Unmarshal([]byte(f[2]), &cs[i].Mounts)
			}
		}
	}
	return cs, nil
}

// netOf: the container in cs whose network x shares.
func netOf(cs []projContainer, x projContainer) (projContainer, bool) {
	ref, ok := strings.CutPrefix(x.Net, "container:")
	if !ok || ref == "" {
		return projContainer{}, false
	}
	for _, p := range cs {
		if strings.HasPrefix(p.ID, ref) || p.Name == ref {
			return p, true
		}
	}
	return projContainer{}, false
}

// scope: the containers a copy for service stops, in the order they start:
// the service and, through depends_on, what it needs, but no container
// another one uses as its network unless it is the service itself, which
// then takes along those that use its network. Without a service, the whole
// project. Network providers come first: a container that shares another's
// network does not start while that one is stopped.
func scope(cs []projContainer, service string) []projContainer {
	provider := func(x projContainer) bool {
		return slices.ContainsFunc(cs, func(y projContainer) bool { p, ok := netOf(cs, y); return ok && p.ID == x.ID })
	}
	in := map[string]bool{}
	if service == "" {
		for _, x := range cs {
			in[x.ID] = true
		}
	} else {
		want, seen := []string{service}, map[string]bool{}
		for len(want) > 0 {
			s := want[0]
			want = want[1:]
			if seen[s] {
				continue
			}
			seen[s] = true
			for _, x := range cs {
				if x.Service == s && (s == service || !provider(x)) {
					in[x.ID] = true
					want = append(want, x.Deps...)
				}
			}
		}
		for _, x := range cs {
			if p, ok := netOf(cs, x); ok && in[p.ID] {
				in[x.ID] = true
			}
		}
	}
	var first, rest []projContainer
	for _, x := range cs {
		switch {
		case !in[x.ID]:
		case provider(x):
			first = append(first, x)
		default:
			rest = append(rest, x)
		}
	}
	return append(first, rest...)
}

// dataPaths: the bind mounts inside compose.roots (not a root itself) and
// the named volumes of cs, without folders already inside another one.
func (c *Compose) dataPaths(cs []projContainer) []string {
	var all []string
	for _, x := range cs {
		for _, m := range x.Mounts {
			src := filepath.Clean(m.Source)
			if m.Type == "volume" && volumeData.MatchString(src) || m.Type == "bind" && c.insideRoot(src) {
				all = append(all, src)
			}
		}
	}
	slices.Sort(all)
	all = slices.Compact(all)
	var paths []string
	for _, p := range all {
		if !slices.ContainsFunc(paths, func(q string) bool { return strings.HasPrefix(p, q+"/") }) {
			paths = append(paths, p)
		}
	}
	return paths
}

func (c *Compose) insideRoot(p string) bool {
	if !cleanAbs(p) {
		return false
	}
	for _, r := range c.Roots {
		if strings.HasPrefix(p, filepath.Clean(r)+"/") {
			return true
		}
	}
	return false
}

// liveIDs: the containers running (or restarting) in cs, but those of skip.
func liveIDs(cs []projContainer, skip string) []string {
	var ids []string
	for _, x := range cs {
		if (x.State == "running" || x.State == "restarting") && (skip == "" || x.Service != skip) {
			ids = append(ids, x.ID)
		}
	}
	return ids
}

func (c *Compose) stop(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if out, err := c.Run(ctx, c.Docker, append([]string{"stop", "-t", stopSeconds}, ids...)...); err != nil {
		return fmt.Errorf("docker stop: %w: %s", err, tail(out, 500))
	}
	return nil
}

// start starts ids in order; docker start goes on past one that fails, so a
// second try catches one that came up too early for something it needs.
func (c *Compose) start(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	out, err := c.Run(ctx, c.Docker, append([]string{"start"}, ids...)...)
	if err != nil {
		time.Sleep(startRetry)
		out, err = c.Run(ctx, c.Docker, append([]string{"start"}, ids...)...)
	}
	if err != nil {
		return fmt.Errorf("docker start: %w: %s", err, tail(out, 1500))
	}
	return nil
}

// root runs script as root with the copy's folder and args as arguments.
func (c *Compose) root(ctx context.Context, id, kind, script string, args []string) error {
	dir := c.snapDir()
	errFile := filepath.Join(dir, id+".err")
	argv := append([]string{"/bin/sh", "-c", script, "farranest-" + kind, filepath.Join(dir, id)}, args...)
	ok, err := c.Root(ctx, resticRun{Kind: kind, Argv: argv, Timeout: snapshotTimeout, Out: filepath.Join(dir, id+".out"), Err: errFile})
	if err != nil {
		return err
	}
	if !ok {
		b, _ := os.ReadFile(errFile)
		return fmt.Errorf("%s failed: %s", kind, tail(b, 1500))
	}
	return nil
}

func pathBytes(p string) int64 {
	var n int64
	filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}

func gib(b int64) string {
	if b < 1<<30 {
		return fmt.Sprintf("%d MB", b>>20)
	}
	return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
}
