package agent

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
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
	errMoved   = errors.New("what this change does is no longer what was approved: something it depends on has changed. Look at it again")
)

// keepEdits is how long a change that has ended can be undone.
const keepEdits = 30 * 24 * time.Hour

const (
	readTime    = 10 * time.Second // for Docker Compose to read a project
	previewTime = 25 * time.Second
	// With a variable about, whoever proposes a change must not learn from the
	// clock what it holds: reading the values is cut at blindTime, and the
	// answer comes at blindAnswer, whatever happened.
	blindTime   = 4 * time.Second
	blindAnswer = 5 * time.Second
)

func (a *Agent) editFor(ctx context.Context, name string, data json.RawMessage) (any, error) {
	if !a.Cfg.CanEdit() {
		return nil, errEditOff
	}
	if name == "edit.preview" {
		// It writes nothing, so it waits for no change and holds none up.
		var q agentproto.EditArgs
		if json.Unmarshal(data, &q) != nil || !containerRef.MatchString(q.Container) {
			return nil, errors.New("invalid arguments")
		}
		q.ID = ""
		ctx, cancel := context.WithTimeout(ctx, previewTime)
		defer cancel()
		w, err := a.workOut(ctx, q)
		if err != nil {
			return nil, err
		}
		return w.preview, nil
	}
	a.editMu.Lock()
	defer a.editMu.Unlock()
	if name == "edit.up" || name == "edit.restore" || name == "edit.end" {
		var q agentproto.EditIDArgs
		if json.Unmarshal(data, &q) != nil || !composeID.MatchString(q.ID) {
			return nil, errors.New("invalid arguments")
		}
		if name == "edit.end" {
			return struct{}{}, a.editEnd(q.ID)
		}
		os.Remove(filepath.Join(a.editDir(q.ID), "ended"))
		if name == "edit.up" {
			return struct{}{}, a.editUp(ctx, q.ID)
		}
		return a.editRestore(q.ID)
	}
	var q agentproto.EditArgs
	if json.Unmarshal(data, &q) != nil || !containerRef.MatchString(q.Container) {
		return nil, errors.New("invalid arguments")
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
	before  any    // the project as it is; nil if it can't be read
	model   any    // the project once changed; nil if it could not be told
	image   string // the one the machine has now under the tag of the app
	next    string // the same of the image it changes to, if it is another
	slow    bool   // the values were not read in time, so model is not told
	// bad is why Docker Compose does not take the change, kept out of the
	// preview: with a variable about, it tells of its value.
	bad     error
	machine machineSize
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
	w := &work{real: real, machine: a.size()}
	if err := a.judge(ctx, w, q, decl, app, raw, st, kind); err != nil {
		return nil, err
	}
	if w.preview.State == "" {
		w.preview.State = a.stateOf(w)
	}
	return w, nil
}

// judge fills in what the change does and whether a person has to see it.
func (a *Agent) judge(ctx context.Context, w *work, q agentproto.EditArgs, decl *containers.App, app *appFiles, raw []byte, st fs.FileInfo, kind string) (err error) {
	real := w.real
	w.preview = agentproto.EditPreview{Path: q.Path, Kind: kind, Version: fileVersion(st), Keys: []string{}, Why: []string{}, Diff: []agentproto.DiffLine{}}
	if q.Version != "" && q.Version != w.preview.Version {
		return errEdited
	}
	if w.edit, err = maskedit.Apply(kind, real, string(raw), q.Old, q.New); err != nil {
		return err
	}
	if len(w.edit.Raw) > agentproto.MaxLookFile {
		return errors.New("the file would be too large")
	}
	if err := writable(real); err != nil {
		return err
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
			if a.sharers(ctx, w.stack); len(w.stack.With) > 0 {
				why("other services use its network and will be restarted with it: " + strings.Join(w.stack.With, ", "))
			}
		}
		return nil
	}
	if err != nil {
		return err
	}
	w.preview.Service = w.stack.Service
	if kind == "env" {
		why("a new variable can reach any setting of the app")
		if w.before = a.sharers(ctx, w.stack); len(w.stack.With) > 0 {
			why("other services use its network and will be created again with it: " + strings.Join(w.stack.With, ", "))
		}
		a.pending(ctx, w, decl, why)
		if m, err := a.literal(ctx, w.stack, w.stack.Files, ""); err == nil {
			w.preview.Keys = settingsWith(m, newNames(w.edit), real, q.Path)
		}
		return nil
	}
	return a.compare(ctx, w, q, decl, app, string(raw), why)
}

// newNames are the variables a change of an .env adds.
func newNames(e maskedit.Edit) []string {
	names := func(text string) (out []string) {
		for l := range strings.SplitSeq(text, "\n") {
			if m := redact.EnvLine.FindStringSubmatch(l); m != nil {
				out = append(out, m[2])
			}
		}
		return out
	}
	had := names(e.Before)
	return slices.DeleteFunc(names(e.After), func(n string) bool { return slices.Contains(had, n) })
}

// settingsWith are the settings of a project, read without its variables, that
// name one of these, and the environments that take the whole file.
func settingsWith(m any, names []string, file ...string) []string {
	keys := map[string]bool{}
	maskedit.Uses(m, func(path []string, name string) {
		if slices.Contains(names, name) {
			keys[setting(path)] = true
		}
	})
	services, _ := child(m, "services").(map[string]any)
	for name, s := range services {
		files, _ := child(s, "env_file").([]any)
		for _, f := range files {
			if p, _ := child(f, "path").(string); len(names) > 0 && slices.Contains(file, p) {
				keys["services."+name+".environment"] = true
			}
		}
	}
	return slices.AppendSeq([]string{}, slices.Values(slices.Sorted(maps.Keys(keys))))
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
	var envs []string
	for p := range strings.SplitSeq(d.Labels[label+"project.environment_file"], ",") {
		if p = strings.TrimSpace(p); p != "" && !filepath.IsAbs(p) {
			p = filepath.Join(d.Dir, p)
		}
		envs = append(envs, filepath.Clean(p))
	}
	for _, x := range app.compose {
		if x.why != "" {
			return nil, fmt.Errorf("%s: %s", x.name, x.why)
		}
		if _, _, ok := a.Compose.rootOf(x.real); !ok {
			return nil, fmt.Errorf("%s is outside compose.roots", x.name)
		}
		if composeKind(x.real) == "compose" {
			s.Files = append(s.Files, x.real)
		} else if slices.Contains(envs, x.name) && !slices.Contains(s.Envs, x.real) {
			s.Envs = append(s.Envs, x.real)
		}
	}
	if len(s.Files) == 0 {
		return nil, errors.New("the compose files of this app are not known")
	}
	return s, nil
}

// compare has Docker Compose read the project as it is and as it would be, so
// that an anchor, an extends or another file hide nothing. All that the preview
// says comes from reading it with its variables as they are written, never
// from what they hold: whoever proposes a change could otherwise ask, one
// change after another, what a hidden value is.
func (a *Agent) compare(ctx context.Context, w *work, q agentproto.EditArgs, d *containers.App, app *appFiles, raw string, why func(string)) error {
	svc := w.stack.Service
	files := slices.Clone(w.stack.Files)
	i := slices.Index(files, w.real)
	if i < 0 {
		return fmt.Errorf("%s is not one of the compose files of this app", w.preview.Path)
	}
	if err := a.checkRefs(app, w.stack.Dir, raw, w.edit.Raw); err != nil {
		return err
	}
	files[i] = "-"
	c, _ := maskedit.YAML(w.edit.Raw)
	b, _ := maskedit.YAML(raw)
	if n := rangedPorts(c); n > maxRanged && n > rangedPorts(b) {
		return fmt.Errorf("the change opens %d ports in ranges, and Farranest opens %d at most", n, maxRanged)
	}
	after, err := a.literal(ctx, w.stack, files, w.edit.Raw)
	if err != nil {
		if variableRef(w.edit.Raw) {
			return errors.New("this file uses a variable in the path of an include or extends, and Farranest does not change it")
		}
		return fmt.Errorf("docker compose does not accept the change: %w", err)
	}
	keys := map[string]bool{}
	free, other, odd, vars := true, "", map[string]bool{}, false
	look := func(b, a any, written bool) {
		changed(b, a, nil, func(p []string) {
			vars = vars || variable(at(a, p))
			if strings.HasPrefix(p[0], "x-") {
				return
			}
			keys[setting(p)] = true
			if p[0] == "services" && len(p) > 1 && p[1] != svc {
				other = p[1]
			}
			if !freeKey(p, svc) {
				free = false
			} else if !written && !variable(at(a, p)) {
				if s := oddValue(p[2:], at(b, p), at(a, p), w.machine); s != "" {
					odd[fmt.Sprintf(s, setting(p))] = true
				}
			}
		})
	}
	before, err := a.literal(ctx, w.stack, w.stack.Files, "")
	if err == nil {
		look(before, after, false)
		w.before, err = a.model(ctx, w.stack, w.stack.Files, "")
	}
	if err != nil {
		w.before = nil
		why("docker compose can't read the file as it is now, so what changes can't be told")
		a.retagged(ctx, w, d, why)
	} else {
		a.pending(ctx, w, d, why)
	}
	// What Compose leaves out, such as a setting that another file overrides.
	if b != nil {
		free = free && len(b) == 1 && len(c) == 1
		for i := range max(len(b), len(c)) {
			var x, y any
			if i < len(b) {
				x = plain(b[i])
			}
			if i < len(c) {
				y = plain(c[i])
			}
			look(x, y, true)
		}
	}
	// A tag such as !reset is not in what is read.
	for _, l := range w.preview.Diff {
		free = free && (l.Op == " " || !strings.Contains(l.Text, "!"))
	}
	// Only the service of this container is brought up and checked.
	if other != "" {
		name := agentproto.KeyText(other)
		return fmt.Errorf("the change also reaches the service %s of the same file, which is not this container's: make it from the container of %s, or on lines that only this one uses", name, name)
	}
	// A limit that is there and one that comes have to fit together.
	for k := range freeKeys {
		vars = vars || variable(at(after, append([]string{"services", svc}, strings.Split(k, ".")...)))
	}
	now := w.before
	if now == nil {
		now = after
	}
	if w.stack.With = sharing(now, svc); len(w.stack.With) > 0 {
		why("other services use its network and will be created again with it: " + strings.Join(w.stack.With, ", "))
	}
	w.preview.Keys = append(w.preview.Keys, slices.Sorted(maps.Keys(keys))...)
	if len(keys) == 0 {
		why("no setting that Farranest recognises changes")
	} else if !free {
		why("it changes more than limits, restarts and health check times")
	}
	if keys["include"] {
		why("an include changes: the variables of what it brings in can hold something else, and any of its settings change with them")
	}
	if vars {
		why("a setting takes its value from a variable, and what it holds is not told here")
	}
	for _, s := range slices.Sorted(maps.Keys(odd)) {
		why(s)
	}
	w.preview.Free = len(w.preview.Why) == 0
	if q.ID != "" && !w.preview.Free && !q.Approved {
		return errPerson
	}
	// Which profiles are on is in a variable too.
	return a.fill(ctx, w, q, d, files, variable(after) || variable(plain(c)) || profiled(after))
}

// fill has Docker Compose read the project as it would be with the values of
// its variables, for what is approved to be what is done. It goes last: all that
// is told of a change has been worked out by then, without them. blind: there
// is a variable somewhere, so not even how long this takes may be seen, unless a
// person has approved it. A free change has none in what it touches.
func (a *Agent) fill(ctx context.Context, w *work, q agentproto.EditArgs, d *containers.App, files []string, blind bool) error {
	read := func(ctx context.Context, n work) *work {
		var err error
		n.model, err = a.model(ctx, n.stack, files, n.edit.Raw)
		if n.slow = ctx.Err() != nil; err != nil {
			n.model, n.bad = nil, fmt.Errorf("docker compose does not accept the change: %w", err)
		}
		if image, _ := at(n.model, []string{"services", n.stack.Service, "image"}).(string); image != d.Image {
			n.next, _ = a.imageID(ctx, image)
		}
		if n.before == nil {
			s := *n.stack
			s.With = sharing(n.model, s.Service)
			n.stack = &s
		}
		n.preview.State = a.stateOf(&n)
		return &n
	}
	unread := func() *work {
		n := *w
		n.slow, n.preview.State = true, ""
		n.preview.State = a.stateOf(&n)
		return &n
	}
	if !blind || w.preview.Free || q.Approved {
		n := read(ctx, *w)
		if q.Approved && q.State != "" && q.State == unread().preview.State {
			n.preview.State = q.State // approved from a preview that had no time to read them
		}
		if *w = *n; !blind {
			return n.bad
		}
		return nil
	}
	answer := time.After(blindAnswer)
	cut, cancel := context.WithTimeout(ctx, blindTime)
	defer cancel()
	n, done := unread(), make(chan *work, 1)
	go func(n work) { done <- read(cut, n) }(*w)
	select {
	case r := <-done:
		if !r.slow {
			n = r
		}
	case <-cut.Done():
	}
	select {
	case <-answer:
	case <-ctx.Done():
	}
	*w = *n
	return nil
}

// profiled: some service is in a profile.
func profiled(model any) bool {
	services, _ := child(model, "services").(map[string]any)
	for _, s := range services {
		if child(s, "profiles") != nil {
			return true
		}
	}
	return false
}

// pending tells what else would go in with a change when the app is brought up.
func (a *Agent) pending(ctx context.Context, w *work, d *containers.App, why func(string)) {
	if w.before != nil && at(w.before, []string{"services", w.stack.Service}) == nil {
		why("docker compose does not show this service: it may be in a profile that is off")
	}
	hash, _, err := a.docker(ctx, nil, w.stack.args(w.stack.Files, "config", "--hash", w.stack.Service)...)
	if f := strings.Fields(string(hash)); err != nil || len(f) != 2 || f[1] != d.Labels["com.docker.compose.config-hash"] {
		why("the app is not running with these files as they are now: bringing it up applies whatever else changed in them")
	}
	a.retagged(ctx, w, d, why)
}

// retagged tells whether the tag of the app points to another image by now.
func (a *Agent) retagged(ctx context.Context, w *work, d *containers.App, why func(string)) {
	var err error
	if w.image, err = a.imageID(ctx, d.Image); err != nil || w.image != strings.TrimPrefix(d.ImageID, "sha256:") {
		why("the machine has another image under the same tag: bringing the app up also updates it")
	}
}

// imageID is the image the machine has under a name, "" if none.
func (a *Agent) imageID(ctx context.Context, name string) (string, error) {
	if name == "" || strings.HasPrefix(name, "-") {
		return "", errors.New("no image")
	}
	id, _, err := a.docker(ctx, nil, "image", "inspect", "--format", "{{.Id}}", name)
	return strings.TrimPrefix(strings.TrimSpace(string(id)), "sha256:"), err
}

// setting is the name of what is under a path. Past the settings of a service
// a name can be anything, a secret too: only those of freeKeys are told.
func setting(p []string) string {
	if len(p) > 3 && (p[0] != "services" || !freeKey(p, p[1])) {
		p = p[:3]
	}
	return strings.Join(p, ".")
}

// variable: there is one somewhere in v.
func variable(v any) bool {
	switch v := v.(type) {
	case string:
		return strings.Contains(v, "$")
	case []any:
		return slices.ContainsFunc(v, variable)
	case map[string]any:
		for k, x := range v {
			if strings.Contains(k, "$") || variable(x) {
				return true
			}
		}
	}
	return false
}

// at is the value under a path of keys, nil if there is none.
func at(v any, path []string) any {
	for _, k := range path {
		v = child(v, k)
	}
	return v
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

func (a *Agent) sharers(ctx context.Context, s *stack) any {
	m, err := a.model(ctx, s, s.Files, "")
	if err == nil {
		s.With = sharing(m, s.Service)
	}
	return m
}

// model is the project as Docker Compose would bring it up.
func (a *Agent) model(ctx context.Context, s *stack, files []string, stdin string) (any, error) {
	return a.config(ctx, s, files, stdin, "config", "--format", "json")
}

// literal is the project as it is written, whatever its variables and its
// profiles. Not all of it can be shown: an «environment: [NAME]» of an included
// file comes with what NAME holds in the .env.
func (a *Agent) literal(ctx context.Context, s *stack, files []string, stdin string) (any, error) {
	return a.config(ctx, s, files, stdin, "--profile", "*", "config", "--no-interpolate", "--format", "json")
}

func (a *Agent) config(ctx context.Context, s *stack, files []string, stdin string, args ...string) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, readTime)
	defer cancel()
	out, msg, err := a.docker(ctx, []byte(stdin), s.args(files, args...)...)
	switch {
	case ctx.Err() != nil:
		return nil, errors.New("docker compose took too long to read it")
	case err != nil:
		return nil, errors.New(where(string(msg), stdin))
	}
	var v any
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errors.New("docker compose does not describe the project (it needs version 2)")
	}
	return v, nil
}

var (
	errLine = regexp.MustCompile(`\bline \d+`)
	errKey  = regexp.MustCompile(`\bservices\.([A-Za-z0-9_-]+)\.([a-z_]+)`)
)

// where says what part of a file Docker Compose complains about, and nothing
// else: its message has pieces of values and of the files it reads.
func where(msg, text string) string {
	masked := maskedit.Mask("compose", text)
	if m := errKey.FindStringSubmatch(msg); m != nil && strings.Contains(masked, m[1]+":") && strings.Contains(masked, m[2]+":") {
		return "look at services." + m[1] + "." + m[2]
	}
	if l := errLine.FindString(msg); l != "" {
		return "look at " + l
	}
	return "it does not say where"
}

// upErrors are the failures of «docker compose up» that a person can do
// something about, in words of Farranest's.
var upErrors = []struct {
	says *regexp.Regexp
	why  string
}{
	{regexp.MustCompile(`(?i)port is already allocated|address already in use`), "a port it publishes is already taken"},
	{regexp.MustCompile(`(?i)no such image|pull access denied|image .*not found|manifest unknown`), "the machine does not have its image, and a change of configuration downloads none"},
	{regexp.MustCompile(`(?i)minimum memory limit`), "Docker does not take a memory limit that low"},
	{regexp.MustCompile(`(?i)memory ?swap|memory reservation|memory limit`), "its memory limits do not fit together"},
	{regexp.MustCompile(`(?i)range of cpus`), "the machine does not have that many CPUs"},
	{regexp.MustCompile(`(?i)executable file not found|exec format error`), "its command is not in the image"},
	{regexp.MustCompile(`(?i)network .*(not found|could not be found|not exist)`), "one of its networks does not exist"},
	{regexp.MustCompile(`(?i)volume .*(not found|could not be found|not exist)`), "one of its volumes does not exist"},
	{regexp.MustCompile(`(?i)container name .* already in use`), "another container has its name"},
	{regexp.MustCompile(`(?i)bind source path does not exist|error mounting|not a directory`), "something it mounts does not exist, or is a folder where a file is expected"},
	{regexp.MustCompile(`(?i)no such device|gathering device information|could not select device`), "one of its devices is not in the machine"},
	{regexp.MustCompile(`(?i)permission denied`), "it lacks permission for something"},
	{regexp.MustCompile(`(?i)cannot connect to the docker daemon|is the docker daemon running`), "Docker does not answer"},
}

func upError(msg string) string {
	for _, e := range upErrors {
		if e.says.MatchString(msg) {
			return e.why
		}
	}
	return "its message may hold secrets, so it is not repeated here; docker compose up on the machine shows it"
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
	if q.State != w.preview.State && (q.Approved || q.State != "") {
		return nil, errMoved
	}
	if w.bad != nil {
		return nil, w.bad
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
	if err == nil && w.model != nil && !reflect.DeepEqual(now, w.model) {
		err = errors.New("once written, docker compose reads something else than expected")
	}
	if err != nil {
		if _, back := a.editRestore(q.ID); back != nil {
			return nil, fmt.Errorf("%s: %w (%v)", agentproto.NotBack, back, err)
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
		// The hub takes it for not written: should the order to write it still
		// arrive, the folder has it refused.
		if _, e := os.Stat(a.editDir(id)); os.IsNotExist(e) {
			if e := os.MkdirAll(a.editDir(id), 0o700); e != nil {
				return agentproto.EditRestored{}, e
			}
		}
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
	return fmt.Errorf("docker could not bring the app up: %s", upError(string(out)+string(msg)))
}

// editEnd: the hub is done with a change, so its copy can go in time.
func (a *Agent) editEnd(id string) error {
	h, err := os.OpenFile(filepath.Join(a.editDir(id), "ended"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrNotExist) {
		return nil // told before, with its time running, or not a change of here
	}
	if err != nil {
		return err
	}
	return h.Close()
}

// pruneEdits never removes the copy of a change that the hub has not ended: it
// may be the only one there is of a file left halfway.
func (a *Agent) pruneEdits(now time.Time) {
	a.editMu.Lock()
	defer a.editMu.Unlock()
	ents, _ := os.ReadDir(a.editDir(""))
	for _, e := range ents {
		dir := a.editDir(e.Name())
		st, err := os.Stat(filepath.Join(dir, "ended"))
		if _, e := os.Stat(filepath.Join(dir, "manifest.json")); err != nil && os.IsNotExist(e) {
			st, err = os.Stat(dir) // nothing was written
		}
		if err == nil && composeID.MatchString(e.Name()) && now.Sub(st.ModTime()) > keepEdits {
			os.RemoveAll(dir)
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
	cmd.Env, cmd.WaitDelay = dockerEnv(os.Environ()), 2*time.Second
	killWhole(cmd)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	return o.Bytes(), e.Bytes(), err
}

// dockerEnv is what the docker CLI needs to find Docker and its own settings.
// Nothing else of the agent's reaches a compose file, and Compose reads no
// remote file, not even one the project had.
func dockerEnv(all []string) []string {
	out := []string{"COMPOSE_EXPERIMENTAL_GIT_REMOTE=false", "COMPOSE_EXPERIMENTAL_OCI_REMOTE=false"}
	for _, v := range all {
		name, _, _ := strings.Cut(v, "=")
		switch name {
		case "PATH", "HOME", "XDG_RUNTIME_DIR", "DOCKER_HOST", "DOCKER_CONFIG", "DOCKER_CONTEXT", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH":
			out = append(out, v)
		}
	}
	return out
}

// stateOf sums up what a person approves: the change, what Docker Compose
// makes of the project with and without it, and the files that says it from.
// It is keyed, since it is made of secrets too.
func (a *Agent) stateOf(w *work) string {
	key := []byte("edit")
	if a.State != nil {
		key = append(key, a.State.Seed...)
	}
	h := hmac.New(sha256.New, key)
	e := json.NewEncoder(h)
	e.Encode([]any{w.preview.Version, w.edit.Raw, w.preview.Keys, w.preview.Why, w.before, w.model, w.image, w.next, w.slow})
	if s := w.stack; s != nil && w.preview.Kind != "config" {
		for _, f := range slices.Concat(s.Files, s.Envs, []string{filepath.Join(s.Dir, ".env")}) {
			b, _, err := readConf(f, f, "compose")
			e.Encode([]any{f, b, err != nil})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
