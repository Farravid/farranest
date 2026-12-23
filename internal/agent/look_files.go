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
	"strings"
	"syscall"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/containers"
	"github.com/farravid/farranest/internal/redact"
)

// appFiles is what may be read of one app: the compose and .env files it was
// created from, and the configuration files inside what it mounts.
type appFiles struct {
	compose []string
	mounts  []string
	skipped []string
	network []string // mount points a read could hang on
}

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
	// Folders with the machine's own keys and sockets.
	privateDirs = []string{"/proc", "/sys", "/dev", "/run", "/var/run", "/boot", "/root/.ssh", "/etc/ssh", "/etc/ssl", "/etc/shadow", "/etc/gshadow", "/etc/farranest"}
)

func under(p, dir string) bool {
	return p == dir || dir == "/" || strings.HasPrefix(p, dir+"/")
}

func (a *Agent) appFiles(ctx context.Context, q agentproto.LookFilesArgs) (*appFiles, error) {
	app := &appFiles{network: a.look.networkMounts()}
	compose, mounts := q.Compose, q.Mounts
	if a.Docker != nil {
		var err error
		if compose, mounts, err = containers.Declared(ctx, a.Docker.Client, q.Container); err != nil {
			return nil, err
		}
	} else {
		// The hub's word is no declaration: only what the owner opened to it.
		if len(a.Cfg.Compose.Roots) == 0 {
			return nil, errors.New("this agent cannot tell what files the app declares: it needs docker.endpoint, or the app's folder in compose.roots, in agent.yml")
		}
		roots := &Compose{Roots: a.Cfg.Compose.Roots}
		inRoots := func(p string) bool {
			if !filepath.IsAbs(p) || filepath.Clean(p) != p || app.onNetwork(p) {
				return false
			}
			real, err := filepath.EvalSymlinks(p)
			if err != nil {
				return false
			}
			_, _, ok := roots.rootOf(real)
			return ok
		}
		keep := func(in []string) (out []string) {
			for _, p := range in {
				if inRoots(p) {
					out = append(out, p)
				} else {
					app.skip(p, "outside compose.roots, or missing")
				}
			}
			return
		}
		compose, mounts = keep(compose), keep(mounts)
	}
	for _, p := range compose {
		if app.onNetwork(p) {
			app.skip(p, "on a network mount")
		} else if !slices.Contains(app.compose, p) {
			app.compose = append(app.compose, p)
		}
	}
	for _, m := range mounts {
		real, why := app.mount(m, a.Cfg.StateDir)
		if why != "" {
			app.skip(m, why)
		} else if !slices.Contains(app.mounts, real) {
			app.mounts = append(app.mounts, real)
		}
	}
	return app, nil
}

func (f *appFiles) skip(p, why string) {
	if len(f.skipped) < 100 {
		f.skipped = append(f.skipped, p+": "+why)
	}
}

func (f *appFiles) onNetwork(p string) bool {
	return slices.ContainsFunc(f.network, func(m string) bool { return under(p, m) })
}

// mount returns the real path of something the app mounts, or why it is left out.
func (f *appFiles) mount(p, stateDir string) (real, why string) {
	if f.onNetwork(p) {
		return "", "on a network mount"
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", "cannot be opened"
	}
	if f.onNetwork(real) {
		return "", "on a network mount"
	}
	home := filepath.Dir(real) == "/home"
	if strings.Count(real, "/") < 2 || home || slices.Contains(broadDirs, real) {
		return "", "too broad: it is not only this app's"
	}
	for _, d := range append([]string{stateDir}, privateDirs...) {
		if d != "" && (under(real, d) || under(d, real)) {
			return "", "holds the machine's own keys or sockets"
		}
	}
	return real, ""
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
	for _, p := range f.compose {
		st, err := os.Stat(p)
		if err != nil {
			if filepath.Base(p) != ".env" { // optional: added by guess
				f.skip(p, "cannot be opened")
			}
			continue
		}
		add(p, composeKind(p), st)
	}
	for _, m := range f.mounts {
		st, err := os.Lstat(m)
		if err != nil {
			f.skip(m, "cannot be opened")
			continue
		}
		if !st.IsDir() {
			if configFile(m, st) == nil {
				add(m, configKind(m), st)
			}
			continue
		}
		n := 0
		filepath.WalkDir(m, func(p string, d fs.DirEntry, err error) error {
			if n++; n > maxAppEntries || len(out.Files) >= maxAppFiles || ctx.Err() != nil {
				out.Truncated = true
				return fs.SkipAll
			}
			if err != nil {
				return nil
			}
			if d.IsDir() {
				rel, _ := filepath.Rel(m, p)
				if p != m && (skipDirs[d.Name()] || f.onNetwork(p) || strings.Count(rel, "/") >= maxAppDepth-1) {
					return fs.SkipDir
				}
				return nil
			}
			if !configExt.MatchString(d.Name()) || !d.Type().IsRegular() {
				return nil
			}
			if st, err := d.Info(); err == nil && configFile(p, st) == nil {
				add(p, configKind(p), st)
			}
			return nil
		})
	}
	out.Skipped = append([]string{}, f.skipped...)
	return out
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
	none := agentproto.LookFile{}
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return none, fmt.Errorf("invalid path: %q", p)
	}
	if slices.Contains(f.compose, p) {
		// Docker says the app was made from this very path, so a link in it is
		// the owner's. What it leads to must still look like a compose file.
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			return none, fmt.Errorf("%s cannot be opened", p)
		}
		if f.onNetwork(real) || !composeExt.MatchString(filepath.Base(real)) {
			return none, fmt.Errorf("%s is not a compose file or a .env", p)
		}
		return readMasked(filepath.Dir(real), filepath.Base(real), p, composeKind(real))
	}
	for _, m := range f.mounts {
		if !under(p, m) {
			continue
		}
		rel, err := filepath.Rel(m, p)
		if err != nil || f.onNetwork(p) || strings.Count(rel, "/") >= maxAppDepth {
			break
		}
		dir := filepath.Dir(rel)
		if slices.ContainsFunc(strings.Split(dir, "/"), func(s string) bool { return skipDirs[s] }) {
			break
		}
		if rel == "." { // the mount is the file
			return readMasked(filepath.Dir(m), filepath.Base(m), p, configKind(p))
		}
		return readMasked(m, rel, p, configKind(p))
	}
	return none, fmt.Errorf("%s is not among the files this app declares", p)
}

// readMasked opens dir/rel. The app's containers can write in there and swap a
// file for a link at any moment: os.Root never leaves dir, and what was opened
// must be the file at that very path.
func readMasked(dir, rel, name, kind string) (agentproto.LookFile, error) {
	none := agentproto.LookFile{}
	fail := fmt.Errorf("%s cannot be opened", name)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return none, fail
	}
	defer root.Close()
	h, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0) // a FIFO must not hang it
	if err != nil {
		return none, fail
	}
	defer h.Close()
	st, err := h.Stat()
	if err != nil || !openedAt(h, filepath.Join(dir, rel)) {
		return none, fmt.Errorf("%s is a link, or was moved while it was being read", name)
	}
	if kind == "compose" || kind == "unit" {
		if !st.Mode().IsRegular() || st.Size() > agentproto.MaxLookFile {
			return none, fmt.Errorf("%s is not a regular file, or is too large", name)
		}
	} else if err := configFile(filepath.Join(filepath.Dir(name), filepath.Base(rel)), st); err != nil {
		return none, err
	}
	b, err := io.ReadAll(io.LimitReader(h, agentproto.MaxLookFile))
	if err != nil {
		return none, fail
	}
	out := agentproto.LookFile{Path: name, Kind: kind, Bytes: st.Size(), Modified: st.ModTime().UnixMilli()}
	text := strings.ToValidUTF8(string(b), "�")
	switch kind {
	case "env":
		out.Content = redact.Env(text)
	case "unit":
		out.Content = redact.Unit(text)
	default:
		out.Content = redact.Config(text)
	}
	return out, nil
}
