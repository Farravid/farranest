package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/upd"
)

// Compose is what the hub may do with compose files on this machine to
// update third-party apps: read and write files inside compose.roots (the old
// contents are kept until the hub forgets them) and run docker compose
// pull/up for one service, and copy an app's data before an update
// (snapshot.go: docker stop/start of the project's containers and cp as
// root). Nothing outside the roots, no other docker command.
type Compose struct {
	Roots    []string
	StateDir string
	Docker   string
	// Run executes a program and returns its combined output (tests replace it).
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Root runs the copies of the apps' data as root (nil: no copies, off
	// Linux or without tasks.enabled). Free is the free space of a folder.
	Root ResticRunner
	Free func(path string) (int64, error)

	mu     sync.Mutex
	snapMu sync.Mutex
}

var (
	errComposeOff  = errors.New("this machine does not allow changing composes (compose.roots is empty in agent.yml)")
	composeID      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	composeProject = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,99}$`)
	composeService = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
	// composeName: the only files the hub may read or write. The roots hold
	// every app's data too (keys, databases), and the agent can read them all.
	composeName = regexp.MustCompile(`^(docker-)?compose[^/]*\.ya?ml$|^\.env|\.env$`)
)

const maxComposeFile = 256 << 10

func NewCompose(cfg *Config) *Compose {
	c := &Compose{Roots: cfg.Compose.Roots, StateDir: cfg.StateDir, Docker: cfg.Compose.Docker, Run: runProgram, Free: freeBytes}
	if cfg.Tasks.Enabled {
		c.Root = rootRunner()
	}
	return c
}

func runProgram(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.Bytes(), err
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// resolve returns the real path of p when p (after following symlinks) is
// inside one of the roots. dir: p must be a folder, else a regular file.
func (c *Compose) resolve(p string, dir bool) (string, error) {
	if len(c.Roots) == 0 {
		return "", errComposeOff
	}
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return "", fmt.Errorf("invalid path: %q", p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	inside := false
	for _, r := range c.Roots {
		rr, err := filepath.EvalSymlinks(r)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(rr, real); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && (rel != "." || dir) {
			inside = true
			break
		}
	}
	if !inside {
		return "", fmt.Errorf("%s is outside compose.roots", p)
	}
	st, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if dir != st.IsDir() || !dir && !st.Mode().IsRegular() {
		return "", func() error {
			if dir {
				return fmt.Errorf("%s is not a directory", p)
			}
			return fmt.Errorf("%s is not a regular file", p)
		}()
	}
	if !dir && !composeName.MatchString(filepath.Base(real)) {
		return "", fmt.Errorf("%s is not a compose file or a .env", p)
	}
	if !dir && st.Size() > maxComposeFile {
		return "", fmt.Errorf("%s is too large", p)
	}
	return real, nil
}

func (c *Compose) Read(p string) (agentproto.ComposeFile, error) {
	real, err := c.resolve(p, false)
	if err != nil {
		return agentproto.ComposeFile{}, err
	}
	b, err := readLimited(real)
	if err != nil {
		return agentproto.ComposeFile{}, err
	}
	return agentproto.ComposeFile{Path: p, Content: b, SHA: sum(b)}, nil
}

func readLimited(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxComposeFile+1))
}

// composeWrite is writeInPlace; tests replace it to make a write fail.
var composeWrite = writeInPlace

// writeInPlace keeps the file's owner, mode and ACLs: only its bytes change.
func writeInPlace(p string, b []byte) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

type savedFile struct {
	Path   string `json:"path"` // as the hub named it
	Real   string `json:"real"`
	Before string `json:"before"` // sha256 of the saved content
}

func (c *Compose) saveDir(id string) (string, error) {
	if !composeID.MatchString(id) {
		return "", fmt.Errorf("invalid id: %q", id)
	}
	return filepath.Join(c.StateDir, "compose", id), nil
}

// Write writes the files only if every one still has the sha it was read
// with, after saving the old contents under id.
func (c *Compose) Write(args agentproto.ComposeWriteArgs) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	dir, err := c.saveDir(args.ID)
	if err != nil {
		return nil, err
	}
	if len(args.Files) == 0 {
		return nil, errors.New("there are no files to write")
	}
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("a saved copy with id %s already exists", args.ID)
	}
	type todo struct {
		real string
		old  []byte
		new  []byte
	}
	var list []todo
	var saved []savedFile
	after := map[string]string{}
	for _, f := range args.Files {
		real, err := c.resolve(f.Path, false)
		if err != nil {
			return nil, err
		}
		old, err := readLimited(real)
		if err != nil {
			return nil, err
		}
		if sum(old) != f.SHA {
			return nil, fmt.Errorf("%s has changed since Farranest read it", f.Path)
		}
		if len(f.Content) > maxComposeFile {
			return nil, fmt.Errorf("the new %s is too large", f.Path)
		}
		list = append(list, todo{real, old, f.Content})
		saved = append(saved, savedFile{Path: f.Path, Real: real, Before: f.SHA})
		after[f.Path] = sum(f.Content)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	for i, t := range list {
		// The new content too: Restore needs it to recognise a write cut short.
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), t.old, 0o600); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)+".new"), t.new, 0o600); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
	}
	man, _ := json.Marshal(saved)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), man, 0o600); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	for i, t := range list {
		if err := put(dir, i, t.real, t.new, false); err != nil {
			undone := true
			for j, u := range list[:i+1] {
				undone = put(dir, j, u.real, u.old, true) == nil && undone
			}
			if !undone {
				// The saved copy is the only one left: it stays for Restore.
				return nil, fmt.Errorf("could not write %s, nor put the files back as they were: their old contents are kept under id %s: %w", saved[i].Path, args.ID, err)
			}
			os.RemoveAll(dir)
			return nil, fmt.Errorf("could not write %s (left as it was): %w", saved[i].Path, err)
		}
	}
	return after, nil
}

// put writes b over real with a mark in dir while the write is under way:
// writeInPlace truncates and then writes, and Restore accepts a file cut
// short only when the mark says Farranest was writing it, not when a person
// deleted its last lines.
// undo: putting back old contents, which must happen even without a mark
// (at worst, a later cut-short file is refused instead of restored).
func put(dir string, i int, real string, b []byte, undo bool) error {
	mark := filepath.Join(dir, strconv.Itoa(i)+".writing")
	if err := os.WriteFile(mark, nil, 0o600); err != nil && !undo {
		return err
	}
	if err := composeWrite(real, b); err != nil {
		return err
	}
	os.Remove(mark) // a mark left behind only lets Restore put back a prefix of what Farranest wrote
	return nil
}

// Restore puts back the contents saved under id. A file that is no longer
// what Farranest wrote (someone edited it) is not touched and makes it fail.
func (c *Compose) Restore(args agentproto.ComposeRestoreArgs) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	dir, err := c.saveDir(args.ID)
	if err != nil {
		return err
	}
	man, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return fmt.Errorf("there is no saved copy with id %s", args.ID)
	}
	var saved []savedFile
	if err := json.Unmarshal(man, &saved); err != nil {
		return err
	}
	var olds [][]byte
	for i, s := range saved {
		old, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(i)))
		if err != nil {
			return err
		}
		cur, err := readLimited(s.Real)
		if err != nil {
			return err
		}
		written, _ := os.ReadFile(filepath.Join(dir, strconv.Itoa(i)+".new")) // absent in copies made before it was saved
		_, merr := os.Stat(filepath.Join(dir, strconv.Itoa(i)+".writing"))
		if h := sum(cur); h != args.After[s.Path] && h != s.Before && !(merr == nil && cutShort(cur, written, old)) {
			return fmt.Errorf("%s has changed since Farranest wrote it: left alone", s.Path)
		}
		olds = append(olds, old)
	}
	for i, s := range saved {
		if err := put(dir, i, s.Real, olds[i], true); err != nil {
			return fmt.Errorf("could not restore %s: %w", s.Path, err)
		}
	}
	return nil
}

// cutShort says whether cur is the start of what Farranest was writing (the new
// content, or the old one while restoring) when the agent stopped halfway
// (Restore asks it only while the write's mark is there):
// writeInPlace keeps the file's owner and ACLs, so it truncates and then
// writes, and a kill in between leaves a prefix that no sha matches.
func cutShort(cur []byte, writing ...[]byte) bool {
	for _, w := range writing {
		if len(cur) < len(w) && bytes.HasPrefix(w, cur) {
			return true
		}
	}
	return false
}

// keepCopies: copies the hub never forgot (it died mid-update, or the revert
// failed) are dropped after this long. An update forgets its copy within
// minutes; a later revert is a new update with its own copy.
const keepCopies = 7 * 24 * time.Hour

// Prune drops saved copies older than keepCopies.
func (c *Compose) Prune(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	base := filepath.Join(c.StateDir, "compose")
	ents, _ := os.ReadDir(base)
	for _, e := range ents {
		if !e.IsDir() || !composeID.MatchString(e.Name()) {
			continue
		}
		if st, err := e.Info(); err == nil && now.Sub(st.ModTime()) > keepCopies {
			os.RemoveAll(filepath.Join(base, e.Name()))
		}
	}
}

func (c *Compose) Forget(id string) error {
	dir, err := c.saveDir(id)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// Up runs docker compose pull and up -d --no-deps for one service, after
// retagging the previous image when a revert asks for it.
func (c *Compose) Up(ctx context.Context, args agentproto.ComposeUpArgs) (string, error) {
	if !composeProject.MatchString(args.Project) || !composeService.MatchString(args.Service) {
		return "", errors.New("invalid compose project or service")
	}
	wd, err := c.resolve(args.WorkingDir, true)
	if err != nil {
		return "", err
	}
	base := []string{"compose", "-p", args.Project, "--project-directory", wd}
	if len(args.Files) == 0 {
		return "", errors.New("the compose files are missing")
	}
	for _, f := range args.Files {
		real, err := c.resolve(f, false)
		if err != nil {
			return "", err
		}
		base = append(base, "-f", real)
	}
	var out bytes.Buffer
	run := func(args ...string) error {
		b, err := c.Run(ctx, c.Docker, args...)
		out.Write(b)
		if err != nil {
			return fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, tail(b, 1500))
		}
		return nil
	}
	if r := args.Retag; r != nil {
		from, err1 := upd.ParseImageRef(r.From)
		to, err2 := upd.ParseImageRef(r.To)
		if err1 != nil || err2 != nil || from.Digest == "" || to.Tag == "" || to.Digest != "" || from.Name() != to.Name() {
			return "", errors.New("invalid retag: a tag can only be moved to a digest of the same image")
		}
		if err := run("image", "tag", r.From, r.To); err != nil {
			return tail(out.Bytes(), 4000), err
		}
	} else if err := run(append(base, "pull", "--quiet", args.Service)...); err != nil {
		return tail(out.Bytes(), 4000), err
	}
	err = run(append(base, "up", "-d", "--no-deps", args.Service)...)
	return tail(out.Bytes(), 4000), err
}

func tail(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return strings.TrimSpace(string(b))
}
