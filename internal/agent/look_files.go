package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/containers"
	"github.com/farravid/farranest/internal/maskedit"
	"github.com/farravid/farranest/internal/redact"
)

// appFiles is what may be read of one app: the compose and .env files it was
// created from, and the configuration files inside what it mounts.
type appFiles struct {
	compose []appPath
	mounts  []appPath
	skipped []string
	network []string // mount points a read could hang on
	own     []string // the agent's own folder
}

// appPath is a path the app declares. It is followed once, when the vetoes look
// at it, and what is opened later is real, without following any link: the app
// can write in its folders and swap a file for a link at any moment.
type appPath struct{ name, real, why string } // why it is left out, if it is

const (
	maxAppFiles   = 300
	maxAppEntries = 5000 // looked at in each mount
	maxAppDepth   = 4
)

var (
	configExt  = regexp.MustCompile(`(?i)\.(ya?ml|json|toml|ini|conf|cfg|cnf|properties|xml)$|(^|\.)env(\.[A-Za-z0-9_-]+)?$`)
	composeExt = regexp.MustCompile(`(?i)\.ya?ml$|(^|\.)env(\.[A-Za-z0-9_-]+)?$`)
	envName    = regexp.MustCompile(`(?i)(^|\.)env(\.[A-Za-z0-9_-]+)?$`)
	// A file named after the secret it holds has nothing else to say.
	secretFile = regexp.MustCompile(`(?i)secret|credential|password|passwd|token|private|(^|[._-])keys?([._-]|$)|service-?account|htpasswd|acme`)
	skipDirs   = map[string]bool{".git": true, ".ssh": true, ".gnupg": true, "node_modules": true, "secrets": true, "private": true, "certs": true}
	// Folders where a mount means «the whole machine», not an app's files.
	broadDirs = []string{"/var/lib", "/var/log", "/var/lib/docker", "/var/lib/docker/volumes", "/usr/local", "/etc/systemd", "/etc/systemd/system"}
	// Where Docker and Podman keep, for each container, all its environment.
	stores         = []string{"/var/lib/docker", "/var/lib/containers/storage"}
	containerStore = regexp.MustCompile(`/(overlay-)?containers/[0-9a-f]{64}(/|$)`)
	// Folders with the machine's own keys and sockets.
	privateDirs = []string{"/proc", "/sys", "/dev", "/run", "/var/run", "/boot", "/root/.ssh", "/etc/ssh", "/etc/ssl", "/etc/shadow", "/etc/gshadow", "/etc/farranest"}
)

func under(p, dir string) bool {
	return p == dir || dir == "/" || strings.HasPrefix(p, dir+"/")
}

func (a *Agent) appFiles(ctx context.Context, q agentproto.LookFilesArgs) (*appFiles, error) {
	if a.Docker != nil {
		d, err := containers.Declared(ctx, a.Docker.Client, q.Container)
		if err != nil {
			return nil, err
		}
		return a.declaredFiles(d.Dir, d.Compose, d.Mounts, nil), nil
	}
	// The hub's word is no declaration: only what the owner opened to it.
	if len(a.Cfg.Compose.Roots) == 0 {
		return nil, errors.New("this agent cannot tell what files the app declares: it needs docker.endpoint, or the app's folder in compose.roots, in agent.yml")
	}
	return a.declaredFiles("", q.Compose, q.Mounts, &Compose{Roots: a.Cfg.Compose.Roots}), nil
}

// declaredFiles follows and vetoes what a container declares. With roots,
// nothing outside them counts.
func (a *Agent) declaredFiles(dir string, compose, mounts []string, roots *Compose) *appFiles {
	app := &appFiles{network: a.look.networkMounts()}
	if d := a.Cfg.StateDir; d != "" {
		app.own = append(app.own, filepath.Clean(d))
		if real, err := filepath.EvalSymlinks(d); err == nil {
			app.own = append(app.own, real)
		}
	}
	resolve := func(p string) appPath {
		x := appPath{name: p}
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			x.why = "not a valid path"
			return x
		}
		if app.onNetwork(p) {
			x.why = onNetwork
			return x
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			if x.why = a.look.closed(p); x.why == "" {
				x.why = missing
			}
			return x
		}
		if roots != nil {
			if _, _, ok := roots.rootOf(real); !ok {
				x.why = "outside compose.roots"
				return x
			}
		}
		x.real = real
		return x
	}
	for _, m := range mounts {
		x := resolve(m)
		if x.why == "" {
			x.why = app.vetoMount(x.real)
		}
		app.mounts = append(app.mounts, x)
	}
	for _, p := range compose {
		x := resolve(p)
		if x.why == "" {
			x.why = app.vetoCompose(x, dir)
		}
		if x.why == missing && filepath.Base(p) == ".env" { // optional: added by guess
			continue
		}
		app.compose = append(app.compose, x)
	}
	for _, x := range append(slices.Clone(app.compose), app.mounts...) {
		if x.why != "" {
			app.skip(x.name, x.why)
		}
	}
	return app
}

const (
	missing   = "cannot be opened"
	onNetwork = "on a network mount"
)

func (f *appFiles) skip(p, why string) {
	if s := p + ": " + why; len(f.skipped) < 100 && !slices.Contains(f.skipped, s) {
		f.skipped = append(f.skipped, s)
	}
}

func (f *appFiles) onNetwork(p string) bool {
	return slices.ContainsFunc(f.network, func(m string) bool { return under(p, m) })
}

// closed says that the machine has p and the agent's own systemd unit hides it.
func (l *Look) closed(p string) string {
	if _, err := os.Lstat(filepath.Join(l.proc(), "1", "root", p)); err != nil {
		return ""
	}
	setting := "ProtectHome=yes"
	if under(p, "/tmp") || under(p, "/var/tmp") {
		setting = "PrivateTmp=yes"
	}
	return "the agent's systemd unit closes that folder to it (" + setting + "): move the app elsewhere, or change that setting in a drop-in of farranest-agent.service (ProtectHome=read-only is enough to read)"
}

// veto says why nothing at real is read, whoever declares it.
func (f *appFiles) veto(real string) string {
	if why := f.vetoMachine(real); why != "" {
		return why
	}
	for part := range strings.SplitSeq(real, "/") {
		if skipDirs[part] {
			return "it is inside " + part
		}
	}
	return ""
}

// vetoMachine: what belongs to the machine and not to any app.
func (f *appFiles) vetoMachine(real string) string {
	if f.onNetwork(real) {
		return onNetwork
	}
	for _, d := range slices.Concat(f.own, privateDirs) {
		if under(real, d) {
			return "it is among the machine's own keys or sockets"
		}
	}
	const config = "it is where Docker keeps the whole configuration of the containers"
	for _, s := range stores {
		if under(real, s) {
			if parts := strings.Split(strings.TrimPrefix(real, s), "/"); len(parts) < 4 || parts[1] != "volumes" {
				return config
			}
		}
	}
	// The same with another data-root.
	if b := filepath.Base(real); containerStore.MatchString(real) || b == "config.v2.json" || b == "hostconfig.json" {
		return config
	}
	return ""
}

func (f *appFiles) vetoMount(real string) string {
	if strings.Count(real, "/") < 2 || filepath.Dir(real) == "/home" || slices.Contains(broadDirs, real) {
		return "too broad: it is not only this app's"
	}
	for _, d := range slices.Concat(f.own, privateDirs) {
		if under(d, real) {
			return "it holds the machine's own keys or sockets"
		}
	}
	return f.veto(real)
}

// vetoCompose: the paths come from the container's labels, which its image can
// set too, and an app that mounts its own project can swap a file in it for a
// link. So a link is followed only inside the project's folder.
func (f *appFiles) vetoCompose(x appPath, dir string) string {
	if !filepath.IsAbs(dir) || !under(x.name, filepath.Clean(dir)) || filepath.Clean(dir) == "/" {
		dir = filepath.Dir(x.name)
	}
	if project, err := filepath.EvalSymlinks(dir); err != nil || !under(x.real, project) {
		return "it is a link that leaves the app's folder"
	}
	for _, m := range f.mounts {
		if m.real != "" && under(x.name, m.name) && !under(x.real, m.real) {
			return "it is a link that leaves the app's folder"
		}
	}
	if !composeExt.MatchString(filepath.Base(x.real)) {
		return "it is not a compose file or a .env"
	}
	return f.veto(x.real)
}

func (f *appFiles) list(ctx context.Context) agentproto.LookFiles {
	out := agentproto.LookFiles{Files: []agentproto.LookFile{}}
	seen := map[string]bool{}
	add := func(p, kind string, st fs.FileInfo) {
		if !seen[p] {
			seen[p] = true
			out.Files = append(out.Files, agentproto.LookFile{Path: p, Kind: kind, Bytes: st.Size(), Modified: st.ModTime().UnixMilli()})
		}
	}
	for _, x := range f.compose {
		if x.why != "" {
			continue
		}
		if st, err := os.Lstat(x.real); err != nil || !st.Mode().IsRegular() {
			f.skip(x.name, missing)
		} else {
			add(x.name, composeKind(x.real), st)
		}
	}
	for _, m := range f.mounts {
		if m.why != "" {
			continue
		}
		st, err := os.Lstat(m.real)
		if err != nil {
			f.skip(m.name, missing)
			continue
		}
		if !st.IsDir() {
			if configFile(m.real, st) == nil {
				add(m.real, configKind(m.real), st)
			}
			continue
		}
		// Breadth first: when it is cut, every folder has had its share.
		n, queue := 0, []string{m.real}
		for len(queue) > 0 {
			dir := queue[0]
			queue = queue[1:]
			eachEntry("/", dir, func(e fs.DirEntry) bool {
				if n++; n > maxAppEntries || len(out.Files) >= maxAppFiles || ctx.Err() != nil {
					out.Truncated, queue = true, nil
					return false
				}
				p := filepath.Join(dir, e.Name())
				if !e.IsDir() && !(e.Type().IsRegular() && configExt.MatchString(e.Name())) || f.veto(p) != "" {
					return true
				}
				if !e.IsDir() {
					if st, err := e.Info(); err == nil && configFile(p, st) == nil {
						add(p, configKind(p), st)
					}
				} else if rel, _ := filepath.Rel(m.real, p); strings.Count(rel, "/") < maxAppDepth-1 {
					queue = append(queue, p)
				}
				return true
			})
		}
	}
	sort.SliceStable(out.Files, func(i, j int) bool { return out.Files[i].Path < out.Files[j].Path })
	out.Skipped = append([]string{}, f.skipped...)
	return out
}

// eachEntry gives the entries of root/dir without holding them all in memory: a
// folder can have millions. It follows no link inside root.
func eachEntry(root, dir string, fn func(fs.DirEntry) bool) error {
	h, err := openReal(root, dir)
	if err != nil {
		return err
	}
	defer h.Close()
	if st, err := h.Stat(); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	f, err := reopen(h)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		ents, err := f.ReadDir(1024)
		for _, e := range ents {
			if !fn(e) {
				return nil
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func composeKind(p string) string {
	if envName.MatchString(filepath.Base(p)) {
		return "env"
	}
	return "compose"
}

func configKind(p string) string {
	if envName.MatchString(filepath.Base(p)) {
		return "env"
	}
	return "config"
}

func configFile(p string, st fs.FileInfo) error {
	name := filepath.Base(p)
	switch {
	case !st.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", p)
	case !configExt.MatchString(name):
		return fmt.Errorf("%s is not a configuration file", p)
	case secretFile.MatchString(name):
		return fmt.Errorf("%s is named after a secret: it is not read", p)
	case st.Size() > agentproto.MaxLookFile:
		return fmt.Errorf("%s is too large", p)
	}
	return nil
}

// read gives one of the app's files with its secrets hidden.
func (f *appFiles) read(p string) (agentproto.LookFile, error) {
	real, kind, err := f.find(p)
	if err != nil {
		return agentproto.LookFile{}, err
	}
	return readMasked(real, p, kind)
}

// find gives the real path of one of the app's files, and what it is.
func (f *appFiles) find(p string) (real, kind string, err error) {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return "", "", fmt.Errorf("invalid path: %q", p)
	}
	refused := func(why string) error { return fmt.Errorf("%s is not read: %s", p, why) }
	for _, x := range f.compose {
		switch {
		case x.name != p:
		case x.why != "":
			return "", "", refused(x.why)
		default:
			return x.real, composeKind(x.real), nil
		}
	}
	err = fmt.Errorf("%s is not among the files this app declares", p)
	for _, m := range f.mounts {
		if m.why != "" {
			if under(p, m.name) || m.real != "" && under(p, m.real) {
				err = refused(m.why)
			}
			continue
		}
		if !under(p, m.real) {
			continue
		}
		if why := f.veto(p); why != "" {
			return "", "", refused(why)
		}
		if rel, _ := filepath.Rel(m.real, p); strings.Count(rel, "/") >= maxAppDepth {
			err = refused("it is too deep inside what the app mounts")
			continue
		}
		return p, configKind(p), nil
	}
	return "", "", err
}

// readMasked reads the file at real, which must have no link in its path.
func readMasked(real, name, kind string) (agentproto.LookFile, error) {
	b, st, err := readConf(real, name, kind)
	if err != nil {
		return agentproto.LookFile{}, err
	}
	out := agentproto.LookFile{Path: name, Kind: kind, Bytes: st.Size(), Modified: st.ModTime().UnixMilli(), Version: fileVersion(st)}
	text := strings.ToValidUTF8(string(b), "�")
	if kind == "unit" {
		out.Content = redact.Unit(text)
	} else {
		out.Content = maskedit.Mask(kind, text)
	}
	return out, nil
}

func readConf(real, name, kind string) ([]byte, fs.FileInfo, error) {
	h, err := openReal("/", real)
	if err != nil {
		return nil, nil, fmt.Errorf("%s cannot be opened, or there is a link in its path", name)
	}
	defer h.Close()
	// Looked at before opening it to read: that alone does something to a FIFO
	// or a device.
	st, err := h.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("%s cannot be opened", name)
	}
	if kind == "compose" || kind == "unit" {
		if !st.Mode().IsRegular() || st.Size() > agentproto.MaxLookFile {
			return nil, nil, fmt.Errorf("%s is not a regular file, or is too large", name)
		}
	} else if err := configFile(filepath.Join(filepath.Dir(name), filepath.Base(real)), st); err != nil {
		return nil, nil, err
	}
	f, err := reopen(h)
	if err != nil {
		return nil, nil, fmt.Errorf("%s cannot be opened", name)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, agentproto.MaxLookFile))
	if err != nil {
		return nil, nil, fmt.Errorf("%s cannot be read", name)
	}
	return b, st, nil
}
