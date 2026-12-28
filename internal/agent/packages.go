package agent

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// Packages reads the state of the system packages (apt): what an upgrade
// would install now (simulated with apt-get -s, which changes nothing and
// needs no root), whether the running kernel is the newest installed, and
// what apt installed lately (history.log).
type Packages struct {
	// Exec runs apt-get with these fixed arguments and returns its stdout.
	Exec func(ctx context.Context, args ...string) ([]byte, error)
	Root string // "" in production; tests put the files under it
	Now  func() time.Time

	mu    sync.Mutex
	last  *agentproto.PackagesReport
	ver   int
	hash  [32]byte
	stamp string // mtimes that, when they change, call for a new reading
	read  time.Time
}

const (
	// PackagesCheck is how often the agent looks whether apt changed
	// anything; PackagesEvery is how often it reads anyway (new lists).
	PackagesCheck = 5 * time.Minute
	PackagesEvery = time.Hour
	aptKeep       = 180 * 24 * time.Hour
	aptMaxPkgs    = 300
)

// NewPackages returns nil where there is no apt (not Linux, or not Debian).
func NewPackages() *Packages {
	if runtime.GOOS != "linux" {
		return nil
	}
	if _, err := os.Stat("/usr/bin/apt-get"); err != nil {
		return nil
	}
	return &Packages{Exec: runAptGet, Now: time.Now}
}

func runAptGet(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/apt-get", args...)
	// apt-get asks dpkg for the architectures: it needs a PATH.
	cmd.Env = []string{"LANG=C", "LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	return cmd.Output()
}

// Run reads now, then whenever apt changed something and at least hourly.
func (p *Packages) Run(ctx context.Context) {
	for {
		s := p.changeStamp()
		p.mu.Lock()
		due := p.read.IsZero() || s != p.stamp || p.Now().Sub(p.read) >= PackagesEvery
		p.mu.Unlock()
		if due {
			r := p.Collect(ctx)
			p.mu.Lock()
			p.stamp, p.read = s, p.Now()
			p.mu.Unlock()
			p.publish(r)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(PackagesCheck):
		}
	}
}

func (p *Packages) changeStamp() string {
	var b strings.Builder
	for _, f := range []string{"/var/lib/dpkg/status", "/var/log/apt/history.log", "/var/lib/apt/periodic/update-success-stamp", "/run/reboot-required"} {
		if st, err := os.Stat(filepath.Join(p.Root, f)); err == nil {
			fmt.Fprintf(&b, "%d;", st.ModTime().UnixNano())
		} else {
			b.WriteString("-;")
		}
	}
	fmt.Fprintf(&b, "%d", p.listsAt())
	return b.String()
}

func (p *Packages) publish(r agentproto.PackagesReport) {
	c := r
	c.At = 0
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last != nil && h == p.hash {
		return
	}
	p.last, p.hash = &r, h
	p.ver++
}

// Latest is the last report and a version that changes with its content.
func (p *Packages) Latest() (*agentproto.PackagesReport, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last, p.ver
}

// Collect reads everything once.
func (p *Packages) Collect(ctx context.Context) agentproto.PackagesReport {
	now := p.Now()
	r := agentproto.PackagesReport{At: now.UnixMilli(), Manager: "apt", Pending: []agentproto.PendingPkg{}, History: []agentproto.AptRun{}}
	if ms := p.listsAt(); ms > 0 {
		r.ListsAt = ms
	}
	out, err := p.Exec(ctx, "-s", "-o", "Debug::NoLocking=1", "dist-upgrade")
	r.Pending = parseAptSimulate(out)
	if err != nil {
		msg := err.Error()
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		r.Errors = append(r.Errors, "apt-get -s: "+clip(msg, 300))
	}
	r.Kernel.Running = p.runningKernel()
	r.Kernel.Newest = p.newestKernel(r.Kernel.Running)
	if r.Kernel.Running != "" && r.Kernel.Newest != "" && compareVersions(r.Kernel.Newest, r.Kernel.Running) > 0 {
		r.RebootRequired = true
	}
	if _, err := os.Stat(filepath.Join(p.Root, "/run/reboot-required")); err == nil {
		r.RebootRequired = true
	}
	if b, err := os.ReadFile(filepath.Join(p.Root, "/run/reboot-required.pkgs")); err == nil {
		seen := map[string]bool{}
		for _, l := range strings.Fields(string(b)) {
			if !seen[l] {
				seen[l] = true
				r.RebootPkgs = append(r.RebootPkgs, l)
			}
		}
	}
	r.History = p.history(now.Add(-aptKeep))
	return r
}

// listsAt: when the package lists were last refreshed. apt doesn't rewrite
// a list that didn't change, so the periodic stamp counts too.
func (p *Packages) listsAt() int64 {
	var newest time.Time
	files, _ := filepath.Glob(filepath.Join(p.Root, "/var/lib/apt/lists/*Release"))
	files = append(files, filepath.Join(p.Root, "/var/lib/apt/periodic/update-success-stamp"))
	for _, f := range files {
		if st, err := os.Stat(f); err == nil && st.ModTime().After(newest) {
			newest = st.ModTime()
		}
	}
	if newest.IsZero() {
		return 0
	}
	return newest.UnixMilli()
}

// «Inst name [old] (new Origin, Other-Origin [arch]) []»; no [old] when the
// package would be newly installed.
var aptInst = regexp.MustCompile(`^Inst (\S+) (?:\[([^\]]*)\] )?\((\S+) (.*?)(?: \[[^\]]*\])?\)`)

func parseAptSimulate(out []byte) []agentproto.PendingPkg {
	pkgs := []agentproto.PendingPkg{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		m := aptInst.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		origin := m[4]
		pkgs = append(pkgs, agentproto.PendingPkg{Name: m[1], From: m[2], To: m[3], Origin: origin,
			Security: strings.Contains(origin, "-security") || strings.Contains(origin, "Debian-Security")})
	}
	return pkgs
}

func (p *Packages) runningKernel() string {
	b, err := os.ReadFile(filepath.Join(p.Root, "/proc/sys/kernel/osrelease"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// kernelVersion is what comes before a kernel's flavour (rpi-2712, cloud-amd64,
// pve): the upstream version and, after the first dash, its build number.
var kernelVersion = regexp.MustCompile(`^[^-]*(-\d+\b)?-?`)

// newestKernel: the highest version in /boot/vmlinuz-*, or /lib/modules, of
// the running kernel's flavour. Another flavour installed beside it is for
// other hardware and is not an update of this one.
func (p *Packages) newestKernel(running string) string {
	var vs []string
	files, _ := filepath.Glob(filepath.Join(p.Root, "/boot/vmlinuz-*"))
	for _, f := range files {
		vs = append(vs, strings.TrimPrefix(filepath.Base(f), "vmlinuz-"))
	}
	if len(vs) == 0 {
		ds, _ := os.ReadDir(filepath.Join(p.Root, "/lib/modules"))
		for _, d := range ds {
			if d.IsDir() {
				vs = append(vs, d.Name())
			}
		}
	}
	flavour := kernelVersion.ReplaceAllString(running, "")
	newest := ""
	for _, v := range vs {
		if running != "" && kernelVersion.ReplaceAllString(v, "") != flavour {
			continue
		}
		if newest == "" || compareVersions(v, newest) > 0 {
			newest = v
		}
	}
	return newest
}

var versionChunk = regexp.MustCompile(`\d+|[^\d]+`)

// compareVersions compares numbers as numbers and the rest as text:
// 6.12.118+deb13-amd64 > 6.12.115+deb13.1-amd64, 7.0.14-29-pve > 6.17.13-21-pve.
func compareVersions(a, b string) int {
	x, y := versionChunk.FindAllString(a, -1), versionChunk.FindAllString(b, -1)
	for i := 0; i < len(x) && i < len(y); i++ {
		nx, ex := strconv.ParseUint(x[i], 10, 64)
		ny, ey := strconv.ParseUint(y[i], 10, 64)
		switch {
		case ex == nil && ey == nil:
			if nx != ny {
				if nx < ny {
					return -1
				}
				return 1
			}
		case x[i] != y[i]:
			return strings.Compare(x[i], y[i])
		}
	}
	return len(x) - len(y)
}

// history reads /var/log/apt/history.log and its rotated copies.
func (p *Packages) history(from time.Time) []agentproto.AptRun {
	files, _ := filepath.Glob(filepath.Join(p.Root, "/var/log/apt/history.log*"))
	var runs []agentproto.AptRun
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		var rd io.Reader = fh
		if strings.HasSuffix(f, ".gz") {
			gz, err := gzip.NewReader(fh)
			if err != nil {
				fh.Close()
				continue
			}
			rd = gz
		}
		runs = append(runs, parseAptHistory(rd, time.Local)...)
		fh.Close()
	}
	out := []agentproto.AptRun{}
	for _, r := range runs {
		if r.Start >= from.UnixMilli() {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Start < out[b].Start })
	return out
}

// «name:arch (v1, v2)», «name (v1, automatic)».
var aptHistPkg = regexp.MustCompile(`([^\s,(][^\s(]*) \(([^)]*)\)`)

func parseAptHistory(r io.Reader, loc *time.Location) []agentproto.AptRun {
	var out []agentproto.AptRun
	var cur *agentproto.AptRun
	add := func(s string) {
		if len(cur.Packages) < aptMaxPkgs {
			cur.Packages = append(cur.Packages, s)
		}
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ": ")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if k == "Start-Date" {
			if cur != nil {
				out = append(out, *cur)
			}
			cur = &agentproto.AptRun{Packages: []string{}}
			if t, err := time.ParseInLocation("2006-01-02 15:04:05", strings.Join(strings.Fields(v), " "), loc); err == nil {
				cur.Start = t.UnixMilli()
			}
			continue
		}
		if cur == nil {
			continue
		}
		switch k {
		case "End-Date":
			if t, err := time.ParseInLocation("2006-01-02 15:04:05", strings.Join(strings.Fields(v), " "), loc); err == nil {
				cur.End = t.UnixMilli()
			}
		case "Commandline":
			cur.Command = clip(v, 300)
		case "Requested-By":
			cur.RequestedBy = clip(v, 100)
		case "Error":
			cur.Error = clip(v, 300)
		case "Upgrade", "Install", "Reinstall", "Downgrade", "Remove", "Purge":
			for _, m := range aptHistPkg.FindAllStringSubmatch(v, -1) {
				name, _, _ := strings.Cut(m[1], ":")
				vers := strings.Split(m[2], ", ")
				switch k {
				case "Upgrade", "Downgrade":
					cur.Upgraded++
					if len(vers) >= 2 {
						add(name + " " + vers[0] + " → " + vers[1])
					} else {
						add(name + " " + vers[0])
					}
				case "Install", "Reinstall":
					cur.Installed++
					add(name + " " + vers[0])
				default:
					cur.Removed++
					add(name + " " + vers[0] + " → —")
				}
			}
		}
	}
	if cur != nil {
		out = append(out, *cur)
	}
	return out
}
