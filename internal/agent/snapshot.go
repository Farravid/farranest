package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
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
// compose.roots, and their named volumes, copied as root (AppData) while
// those containers are stopped, so a database is copied at rest. A container
// others use as their network (gluetun) is left running: stopping it cuts
// every container that uses its network, in or out of the copy. Media mounted from elsewhere is left out.
// Each copy lives in StateDir/copias/<id> (spanish:ok, existing name) until the hub forgets it (the
// update was judged good, or the copy was put back) or keepCopies passes.

const snapshotTimeout = 2 * time.Hour

// stoppedExt: the file that lists what a copy stopped, while it is stopped.
const stoppedExt = ".stopped"

// stopSeconds: what docker gives each container to stop; a database flushes
// and closes cleanly well within it.
const stopSeconds = "120"

var startRetry = 10 * time.Second

var (
	errSnapshotOff = errors.New("this machine does not let Farranest copy the apps' data: tasks.enabled is needed in agent.yml (install.sh --tasks)")
	volumeData     = regexp.MustCompile(`^/var/lib/docker/volumes/[A-Za-z0-9][A-Za-z0-9_.-]*/_data$`)
)

type snapManifest struct {
	Project string   `json:"project"`
	Paths   []string `json:"paths"`
	Bytes   int64    `json:"bytes"`
	// Parents: the real folder that held each path when it was copied. Absent
	// in copies made by an older agent.
	Parents []string `json:"parents,omitempty"`
	// Mounts: the mount point each path was under then. Absent as well.
	Mounts []string `json:"mounts,omitempty"`
}

type mount struct {
	Type, Source, Destination string
	RW                        bool
}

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
	paths, left := c.dataPaths(cs)
	if len(paths) == 0 {
		return agentproto.ComposeSnapshot{LeftOut: left}, nil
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
	if err := c.root(ctx, a.ID, "check", paths); err != nil {
		c.forgetSnapshot(context.WithoutCancel(ctx), a.ID)
		return none, err
	}
	up := liveIDs(cs, "")
	stopped := filepath.Join(dir, a.ID+stoppedExt)
	b, _ := json.Marshal(up)
	if err := os.WriteFile(stopped, b, 0o600); err != nil {
		c.forgetSnapshot(context.WithoutCancel(ctx), a.ID)
		return none, err
	}
	err = c.stop(ctx, up)
	if err == nil {
		err = c.root(ctx, a.ID, "copy", paths)
	}
	if err == nil {
		var out []byte
		if out, err = os.ReadFile(filepath.Join(dir, a.ID+".out")); err == nil {
			err = json.Unmarshal(out, &man)
		}
		if err == nil {
			err = c.saveManifest(a.ID, man)
		}
	}
	// Whatever happened, what was running runs again, even if the hub went away.
	switch serr := c.start(context.WithoutCancel(ctx), up); {
	case serr != nil && err != nil:
		err = fmt.Errorf("%w; and they did not start again: %w", err, serr)
	case serr != nil:
		err = fmt.Errorf("the copy was made, but they did not start again: %w", serr)
	}
	os.Remove(stopped)
	if err != nil {
		c.forgetSnapshot(context.WithoutCancel(ctx), a.ID)
		return none, err
	}
	return agentproto.ComposeSnapshot{Paths: paths, Bytes: total, LeftOut: left, Dir: filepath.Join(dir, a.ID)}, nil
}

// stoppedRetry is how long StartStopped waits for a Docker that does not answer.
var stoppedRetry = 30 * time.Second

// StartStopped starts what a copy had stopped when a previous agent died in the
// middle of it (docker does not: they were stopped on purpose), and drops that
// copy. After a power cut Docker may take minutes: until it answers, what to
// start stays written down.
func (c *Compose) StartStopped(ctx context.Context, log *slog.Logger) {
	for !c.startStopped(ctx, log) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(stoppedRetry):
		}
	}
}

// startStopped: false when Docker does not answer yet.
func (c *Compose) startStopped(ctx context.Context, log *slog.Logger) bool {
	c.snapMu.Lock()
	defer c.snapMu.Unlock()
	files, _ := filepath.Glob(filepath.Join(c.snapDir(), "*"+stoppedExt))
	for _, f := range files {
		var ids []string
		b, err := os.ReadFile(f)
		if err == nil {
			err = json.Unmarshal(b, &ids)
		}
		if err == nil {
			for try := 0; try < 6; try++ {
				if err = c.start(ctx, ids); err == nil || ctx.Err() != nil {
					break
				}
				if out, perr := c.Run(ctx, c.Docker, "ps", "-q"); perr != nil {
					log.Warn("Docker does not answer yet; the containers a backup cut short left stopped start when it does", "err", perr, "out", tail(out, 300))
					return false
				}
			}
			if ctx.Err() != nil {
				return false // the next start of the agent tries again
			}
		}
		id := strings.TrimSuffix(filepath.Base(f), stoppedExt)
		if err != nil {
			log.Error("a backup cut short left containers stopped and they did not start again", "copy", id, "err", err)
		} else {
			log.Info("started the containers a backup cut short had left stopped", "copy", id)
		}
		os.Remove(f)
		if c.Root != nil && composeID.MatchString(id) {
			if err := c.forgetSnapshot(ctx, id); err != nil {
				log.Warn("the unfinished copy was not deleted", "copy", id, "err", err)
			}
		}
	}
	return true
}

func (c *Compose) saveManifest(id string, m snapManifest) error {
	b, _ := json.Marshal(m)
	return os.WriteFile(filepath.Join(c.snapDir(), id+".json"), b, 0o600)
}

// restoreArgs gives each path between the real folder that must hold it and the
// mount point it must be under ("": not known). A copy of an older agent doesn't
// say which folder it was: it has to be inside a root now. No container can
// replace the one that holds a volume.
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
		under := ""
		if len(m.Mounts) == len(m.Paths) {
			under = m.Mounts[i]
		}
		args = append(args, parent, p, under)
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
	if err := c.root(ctx, a.ID, "restore", args); err != nil {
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
// the named volumes of cs, without folders already inside another one. left:
// the other mounts they can write to, never nil.
func (c *Compose) dataPaths(cs []projContainer) (paths, left []string) {
	var all []string
	left = []string{}
	for _, x := range cs {
		for _, m := range x.Mounts {
			src := filepath.Clean(m.Source)
			switch {
			case m.Type == "volume" && volumeData.MatchString(src) || m.Type == "bind" && c.insideRoot(src):
				all = append(all, src)
			case !m.RW || m.Type == "tmpfs":
			case m.Source == "": // a volume of a driver that keeps it elsewhere
				left = append(left, m.Destination)
			case !isDevice(src):
				left = append(left, src)
			}
		}
	}
	slices.Sort(left)
	left = slices.Compact(left)
	slices.Sort(all)
	all = slices.Compact(all)
	for _, p := range all {
		if !slices.ContainsFunc(paths, func(q string) bool { return strings.HasPrefix(p, q+"/") }) {
			paths = append(paths, p)
		}
	}
	return paths, left
}

// isDevice: a socket, a pipe or a device, which hold no data.
func isDevice(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && !st.Mode().IsRegular()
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

// root runs AppData as root with the copy's folder and args.
func (c *Compose) root(ctx context.Context, id, kind string, args []string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dir := c.snapDir()
	errFile := filepath.Join(dir, id+".err")
	argv := append([]string{self, "app-data", kind, filepath.Join(dir, id)}, args...)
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
