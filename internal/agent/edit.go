package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/containers"
	"github.com/farravid/farranest/internal/maskedit"
	"github.com/farravid/farranest/internal/redact"
)

// Changing an app's compose, .env or configuration file. The hub names a
// container and a file of it: which files those are, the agent finds out by
// itself, asking Docker. It works on the redacted text (internal/maskedit),
// writes the whole file at once with a copy kept before, and lets through
// without a person only what freeKey lists.

var (
	errEditOff = errors.New("edit_off: this machine does not allow changing its apps' files (allow.edit in agent.yml, with their folders in compose.roots)")
	errEdited  = errors.New("the file has changed since it was read: read it again")
	errPerson  = errors.New("needs_person: this change has to be approved by a person")
)

// keepEdits is how long a change can be undone.
const keepEdits = 30 * 24 * time.Hour

func (a *Agent) editFor(ctx context.Context, name string, data json.RawMessage) (any, error) {
	if !a.Cfg.CanEdit() {
		return nil, errEditOff
	}
	a.editMu.Lock()
	defer a.editMu.Unlock()
	if name == "edit.up" || name == "edit.restore" {
		var q agentproto.EditIDArgs
		if json.Unmarshal(data, &q) != nil || !composeID.MatchString(q.ID) {
			return nil, errors.New("invalid arguments")
		}
		if name == "edit.up" {
			return struct{}{}, a.editUp(ctx, q.ID)
		}
		return a.editRestore(q.ID)
	}
	var q agentproto.EditArgs
	if json.Unmarshal(data, &q) != nil || !containerRef.MatchString(q.Container) {
		return nil, errors.New("invalid arguments")
	}
	if name == "edit.preview" {
		w, err := a.workOut(ctx, q)
		if err != nil {
			return nil, err
		}
		return w.preview, nil
	}
	return a.editApply(ctx, q)
}

// stack is the compose project a container was created from.
type stack struct {
	Project string   `json:"project"`
	Dir     string   `json:"dir"`
	Files   []string `json:"files"`
	Envs    []string `json:"envs"` // --env-file; the .env of Dir is read without saying so
	Service string   `json:"service"`
	// With are the services that use its network, which end when it is
	// created again.
	With []string `json:"with"`
}

func (s *stack) args(files []string, more ...string) []string {
	out := []string{"compose", "-p", s.Project, "--project-directory", s.Dir}
	for _, e := range s.Envs {
		out = append(out, "--env-file", e)
	}
	for _, f := range files {
		out = append(out, "-f", f)
	}
	return append(out, more...)
}

// work is a change worked out on the file as it is now.
type work struct {
	preview agentproto.EditPreview
	real    string
	edit    maskedit.Edit
	stack   *stack // nil: the container is not from a compose project
	model   any    // the project once changed; nil if it could not be told
}

func (a *Agent) workOut(ctx context.Context, q agentproto.EditArgs) (*work, error) {
	if len(q.Old)+len(q.New) > agentproto.MaxLookFile {
		return nil, errors.New("the change is too large")
	}
	out, _, err := a.docker(ctx, nil, "container", "inspect", q.Container)
	if err != nil {
		return nil, fmt.Errorf("docker does not know the container %s, or the agent may not use Docker", q.Container)
	}
	decl, err := containers.ParseApp(out)
	if err != nil {
		return nil, err
	}
	app := a.declaredFiles(decl.Dir, decl.Compose, decl.Mounts, nil)
	real, kind, err := app.find(q.Path)
	if err != nil {
		return nil, err
	}
	// Through a mount, or a link, a compose file is still one.
	for _, x := range app.compose {
		if x.why == "" && x.real == real {
			kind = composeKind(real)
		}
	}
	if _, rel, ok := a.Compose.rootOf(real); !ok || rel == "." {
		return nil, fmt.Errorf("%s is outside compose.roots: the owner of the machine did not open it to changes", q.Path)
	}
	raw, st, err := readConf(real, q.Path, kind)
	if err != nil {
		return nil, err
	}
	w := &work{real: real}
	w.preview = agentproto.EditPreview{Path: q.Path, Kind: kind, Version: fileVersion(st), Keys: []string{}, Why: []string{}, Diff: []agentproto.DiffLine{}}
	if q.Version != "" && q.Version != w.preview.Version {
		return nil, errEdited
	}
	if w.edit, err = maskedit.Apply(kind, real, string(raw), q.Old, q.New); err != nil {
		return nil, err
	}
	if len(w.edit.Raw) > agentproto.MaxLookFile {
		return nil, errors.New("the file would be too large")
	}
	if err := writable(real); err != nil {
		return nil, err
	}
	w.preview.Diff = maskedit.Diff(w.edit.Before, w.edit.After)
	why := func(s string) { w.preview.Why = append(w.preview.Why, s) }
	w.stack, err = a.stackOf(decl, app)
	if kind == "config" {
		// Only the app knows what its settings do.
		why("Farranest does not know what the settings of this app's own files do")
		if err != nil {
			w.stack = nil
		}
		if w.stack != nil {
			w.preview.Service = w.stack.Service
			a.sharers(ctx, w.stack)
		}
		return w, nil
	}
	if err != nil {
		return nil, err
	}
	w.preview.Service = w.stack.Service
	if kind == "env" {
		why("a new variable can reach any setting of the app")
		a.sharers(ctx, w.stack)
		return w, nil
	}
	return w, a.compare(ctx, w, decl, string(raw), why)
}

// stackOf takes from the container's labels, which its image can set too,
// only what is inside compose.roots.
func (a *Agent) stackOf(d *containers.App, app *appFiles) (*stack, error) {
	const label = "com.docker.compose."
	s := &stack{Project: d.Labels[label+"project"], Service: d.Labels[label+"service"], With: []string{}}
	if !composeProject.MatchString(s.Project) || !composeService.MatchString(s.Service) {
		return nil, errors.New("this container does not come from docker compose: its compose file can't be applied")
	}
	var err error
	if s.Dir, err = a.Compose.resolve(d.Dir, true); err != nil {
		return nil, err
	}
	envs := d.Labels[label+"project.environment_file"]
	for _, x := range app.compose {
		if x.why != "" {
			return nil, fmt.Errorf("%s: %s", x.name, x.why)
		}
		if _, _, ok := a.Compose.rootOf(x.real); !ok {
			return nil, fmt.Errorf("%s is outside compose.roots", x.name)
		}
		if composeKind(x.real) == "compose" {
			s.Files = append(s.Files, x.real)
		} else if strings.Contains(envs, x.name) && !slices.Contains(s.Envs, x.real) {
			s.Envs = append(s.Envs, x.real)
		}
	}
	if len(s.Files) == 0 {
		return nil, errors.New("the compose files of this app are not known")
	}
	return s, nil
}

// compare has Docker Compose read the project as it is and as it would be, so
// that an anchor, an extends or another file hide nothing.
func (a *Agent) compare(ctx context.Context, w *work, d *containers.App, raw string, why func(string)) error {
	svc := w.stack.Service
	files := slices.Clone(w.stack.Files)
	i := slices.Index(files, w.real)
	if i < 0 {
		return fmt.Errorf("%s is not one of the compose files of this app", w.preview.Path)
	}
	files[i] = "-"
	after, err := a.model(ctx, w.stack, files, w.edit.Raw)
	if err != nil {
		return fmt.Errorf("docker compose does not accept the change: %w", err)
	}
	w.model = after
	keys := map[string]bool{}
	free := true
	look := func(b, a any, ignoreX bool) {
		changed(b, a, nil, func(p []string) {
			if ignoreX && strings.HasPrefix(p[0], "x-") {
				return
			}
			keys[strings.Join(p, ".")] = true
			free = free && freeKey(p, svc)
		})
	}
	before, err := a.model(ctx, w.stack, w.stack.Files, "")
	if err != nil {
		why("docker compose can't read the file as it is now, so what changes can't be told")
	} else {
		look(before, after, true)
		// A pending change of a person would go in with this one.
		hash, _, err := a.docker(ctx, nil, w.stack.args(w.stack.Files, "config", "--hash", svc)...)
		if f := strings.Fields(string(hash)); err != nil || len(f) != 2 || f[1] != d.Labels["com.docker.compose.config-hash"] {
			why("the app is not running with these files as they are now: bringing it up applies whatever else changed in them")
		}
		id, _, err := a.docker(ctx, nil, "image", "inspect", "--format", "{{.Id}}", d.Image)
		if err != nil || strings.TrimPrefix(strings.TrimSpace(string(id)), "sha256:") != strings.TrimPrefix(d.ImageID, "sha256:") {
			why("the machine has another image under the same tag: bringing the app up also updates it")
		}
	}
	// What Compose leaves out, such as a service of a profile that is off.
	b, berr := maskedit.YAML(raw)
	c, _ := maskedit.YAML(w.edit.Raw)
	if berr == nil {
		if len(b) != 1 || len(c) != 1 {
			free = false
		} else {
			look(b[0], c[0], true)
		}
	}
	services, _ := child(after, "services").(map[string]any)
	if services[svc] == nil {
		why("docker compose does not show this service: it may be in a profile that is off")
	}
	if w.stack.With = sharing(after, svc); len(w.stack.With) > 0 {
		why("other services use its network and will be created again with it: " + strings.Join(w.stack.With, ", "))
	}
	for k := range keys {
		w.preview.Keys = append(w.preview.Keys, k)
	}
	slices.Sort(w.preview.Keys)
	if len(keys) == 0 {
		why("no setting that Farranest recognises changes")
	} else if !free {
		why("it changes more than limits, restarts and health check times")
	}
	w.preview.Free = len(w.preview.Why) == 0
	return nil
}

// sharing are the services that use the network of another.
func sharing(model any, svc string) []string {
	out := []string{}
	services, _ := child(model, "services").(map[string]any)
	for name, s := range services {
		if m, _ := child(s, "network_mode").(string); m == "service:"+svc && composeService.MatchString(name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func (a *Agent) sharers(ctx context.Context, s *stack) {
	if m, err := a.model(ctx, s, s.Files, ""); err == nil {
		s.With = sharing(m, s.Service)
	}
}

func (a *Agent) model(ctx context.Context, s *stack, files []string, stdin string) (any, error) {
	out, msg, err := a.docker(ctx, []byte(stdin), s.args(files, "config", "--format", "json")...)
	if err != nil {
		return nil, errors.New(a.clean(s, stdin, msg))
	}
	var v any
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errors.New("docker compose does not describe the project (it needs version 2)")
	}
	return v, nil
}

// clean takes what is hidden in the project's files out of what docker says.
func (a *Agent) clean(s *stack, more string, msg []byte) string {
	text := string(msg)
	hide := maskedit.Hidden("compose", more)
	for _, f := range append(slices.Clone(s.Files), append(s.Envs, filepath.Join(s.Dir, ".env"))...) {
		if b, _, err := readConf(f, f, composeKind(f)); err == nil {
			hide = append(hide, maskedit.Hidden(composeKind(f), string(b))...)
		}
	}
	// The longest first: one can be part of another.
	slices.SortFunc(hide, func(a, b string) int { return len(b) - len(a) })
	for _, h := range hide {
		if len(h) >= 4 {
			text = strings.ReplaceAll(text, h, redact.Masked)
		}
	}
	return tail([]byte(redact.Text(text)), 1000)
}

func child(v any, k string) any {
	m, _ := v.(map[string]any)
	return m[k]
}

// changed calls fn with the path of each value that is not the same. A list
// counts whole.
func changed(a, b any, at []string, fn func([]string)) {
	if reflect.DeepEqual(a, b) {
		return
	}
	x, ok1 := a.(map[string]any)
	y, ok2 := b.(map[string]any)
	// A whole block that comes or goes is told by its settings.
	if !ok1 && !ok2 || a != nil && !ok1 || b != nil && !ok2 || len(x)+len(y) == 0 {
		if len(at) == 0 {
			at = []string{"?"}
		}
		fn(at)
		return
	}
	for _, k := range slices.Collect(maps.Keys(both(x, y))) {
		v, had := x[k]
		w, has := y[k]
		at := append(slices.Clone(at), k)
		if v == nil && w == nil && had != has { // «key:» with nothing
			fn(at)
		} else {
			changed(v, w, at, fn)
		}
	}
}

func both(x, y map[string]any) map[string]any {
	out := maps.Clone(y)
	if out == nil {
		out = map[string]any{}
	}
	maps.Copy(out, x)
	return out
}

// freeKeys are the settings of a service that change without a person: how
// much it may use, whether it starts again by itself and how patiently its
// health is checked. None of them opens, exposes, mounts, runs or loses
// anything. A key that is not here needs a person.
var freeKeys = []string{
	"mem_limit", "mem_reservation", "memswap_limit", "mem_swappiness",
	"cpus", "cpu_shares", "cpu_quota", "cpu_period", "cpu_count", "cpu_percent",
	"pids_limit", "shm_size", "restart", "stop_grace_period",
	"deploy.resources.limits.cpus", "deploy.resources.limits.memory", "deploy.resources.limits.pids",
	"deploy.resources.reservations.cpus", "deploy.resources.reservations.memory",
	"healthcheck.interval", "healthcheck.timeout", "healthcheck.retries", "healthcheck.start_period", "healthcheck.start_interval",
}

func freeKey(p []string, service string) bool {
	return len(p) > 2 && p[0] == "services" && p[1] == service && slices.Contains(freeKeys, strings.Join(p[2:], "."))
}

// edited is what is kept of a change, next to the file as it was ("old") and
// as it was written ("new").
type edited struct {
	Container string `json:"container"`
	Kind      string `json:"kind"`
	Path      string `json:"path"`
	Real      string `json:"real"`
	Stack     *stack `json:"stack"`
}

func (a *Agent) editDir(id string) string { return filepath.Join(a.Cfg.StateDir, "edits", id) }

func (a *Agent) editApply(ctx context.Context, q agentproto.EditArgs) (*agentproto.EditPreview, error) {
	if !composeID.MatchString(q.ID) || q.Version == "" {
		return nil, errors.New("invalid arguments")
	}
	dir := a.editDir(q.ID)
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("there is already a change with id %s", q.ID)
	}
	w, err := a.workOut(ctx, q)
	if err != nil {
		return nil, err
	}
	if !w.preview.Free && !q.Approved {
		return nil, errPerson
	}
	raw, st, err := readConf(w.real, q.Path, w.preview.Kind)
	if err != nil {
		return nil, err
	}
	if fileVersion(st) != q.Version {
		return nil, errEdited
	}
	m := edited{Container: q.Container, Kind: w.preview.Kind, Path: q.Path, Real: w.real, Stack: w.stack}
	if err := keepEdit(dir, m, raw, []byte(w.edit.Raw)); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("the copy of the file could not be kept, so nothing was written: %w", err)
	}
	if err := replaceFile(w.real, q.ID, []byte(w.edit.Raw), q.Version); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	if m.Kind == "config" {
		return &w.preview, nil
	}
	// Now with the real files: an extends or an include may read this one.
	now, err := a.model(ctx, m.Stack, m.Stack.Files, "")
	if err == nil && !q.Approved && !reflect.DeepEqual(now, w.model) {
		err = errors.New("once written, docker compose reads something else than expected")
	}
	if err != nil {
		if _, back := a.editRestore(q.ID); back != nil {
			return nil, fmt.Errorf("%w. The file could not be put back: %v", err, back)
		}
		return nil, fmt.Errorf("%w. The file is as it was", err)
	}
	return &w.preview, nil
}

// keepEdit has everything on disk before the file changes. The manifest goes
// last: without it, nothing was written.
func keepEdit(dir string, m edited, old, new []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	man, _ := json.Marshal(m)
	for _, f := range []struct {
		name string
		b    []byte
	}{{"old", old}, {"new", new}, {"manifest.json", man}} {
		h, err := os.OpenFile(filepath.Join(dir, f.name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = h.Write(f.b)
		if err := errors.Join(err, h.Sync(), h.Close()); err != nil {
			return err
		}
	}
	for _, d := range []string{dir, filepath.Dir(dir)} {
		h, err := os.Open(d)
		if err != nil {
			return err
		}
		if err := errors.Join(h.Sync(), h.Close()); err != nil {
			return err
		}
	}
	return nil
}

// loadEdit gives a change and the file as it is now, which must be one of the
// two that Farranest knows.
func (a *Agent) loadEdit(id string) (m edited, old, cur []byte, version string, err error) {
	dir := a.editDir(id)
	man, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil || json.Unmarshal(man, &m) != nil {
		return m, nil, nil, "", fmt.Errorf("%s %s", agentproto.NoEdit, id)
	}
	old, err = os.ReadFile(filepath.Join(dir, "old"))
	if err != nil {
		return m, nil, nil, "", err
	}
	written, err := os.ReadFile(filepath.Join(dir, "new"))
	if err != nil {
		return m, nil, nil, "", err
	}
	if _, _, ok := a.Compose.rootOf(m.Real); !ok {
		return m, nil, nil, "", fmt.Errorf("%s is outside compose.roots", m.Path)
	}
	cur, st, err := readConf(m.Real, m.Real, m.Kind)
	if err != nil {
		return m, nil, nil, "", err
	}
	if !bytes.Equal(cur, old) && !bytes.Equal(cur, written) {
		return m, nil, nil, "", fmt.Errorf("%s has changed since Farranest wrote it: left alone", m.Path)
	}
	return m, old, cur, fileVersion(st), nil
}

// editRestore puts the file back. A change cut short left either file whole,
// never a piece: it works the same.
func (a *Agent) editRestore(id string) (agentproto.EditRestored, error) {
	m, old, cur, version, err := a.loadEdit(id)
	if err != nil {
		return agentproto.EditRestored{}, err
	}
	if bytes.Equal(cur, old) {
		dropTemp(m.Real, id)
		return agentproto.EditRestored{}, nil
	}
	return agentproto.EditRestored{Changed: true}, replaceFile(m.Real, id, old, version)
}

// editUp has the app take its files as they are now. Nothing is pulled: a
// change of a limit must not update the app.
func (a *Agent) editUp(ctx context.Context, id string) error {
	m, _, _, _, err := a.loadEdit(id)
	if err != nil {
		return err
	}
	args := []string{"restart", m.Container}
	if s := m.Stack; s != nil {
		args = []string{"restart"}
		if m.Kind != "config" {
			args = []string{"up", "-d", "--no-deps", "--no-build", "--pull", "never"}
		}
		args = s.args(s.Files, slices.Concat(args, []string{s.Service}, s.With)...)
	}
	out, msg, err := a.docker(ctx, nil, args...)
	if err == nil {
		return nil
	}
	s := m.Stack
	if s == nil {
		s = &stack{}
	}
	return fmt.Errorf("docker could not bring the app up: %s", a.clean(s, "", append(out, msg...)))
}

func (a *Agent) pruneEdits(now time.Time) {
	a.editMu.Lock()
	defer a.editMu.Unlock()
	ents, _ := os.ReadDir(a.editDir(""))
	for _, e := range ents {
		if st, err := e.Info(); err == nil && composeID.MatchString(e.Name()) && now.Sub(st.ModTime()) > keepEdits {
			os.RemoveAll(a.editDir(e.Name()))
		}
	}
}

// docker runs the docker CLI; tests replace Agent.runDocker.
func (a *Agent) docker(ctx context.Context, stdin []byte, args ...string) (out, msg []byte, err error) {
	if a.runDocker != nil {
		return a.runDocker(ctx, stdin, args...)
	}
	cmd := exec.CommandContext(ctx, a.Cfg.Compose.Docker, args...)
	cmd.Stdin = bytes.NewReader(stdin)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	return o.Bytes(), e.Bytes(), err
}
