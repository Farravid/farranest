package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/hostscan"
	"github.com/farravid/farranest/internal/redact"
)

// lookSystem is what tests replace to read a machine that is not this one.
type lookSystem struct {
	fstab  string // default /etc/fstab
	statfs func(path string, st *unix.Statfs_t) error
	wait   time.Duration // for a filesystem to answer; default 2 s
	bus    unitBus
	dirs   []string // of unit files; default unitDirs
	budget int      // files counted by usage; default maxUsageFiles
	stat   func(path string) (os.FileInfo, error)
	asked  map[string]*statfsCall // by mount, while they run
}

type statfsCall struct {
	done  chan struct{}
	since time.Time
	st    unix.Statfs_t
	err   error
}

// --- processes ---

const (
	topProcesses = 25
	clockTicks   = 100 // USER_HZ: the same in every Linux architecture Go runs on
)

type lookStat struct {
	pid     int
	name    string
	state   string
	ticks   uint64
	started uint64 // ticks since boot
	rss     uint64
}

func readStat(root string, pid int) (lookStat, bool) {
	b, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return lookStat{}, false
	}
	s := string(b)
	// The name may hold spaces and parentheses: it ends at the last one.
	i, j := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if i < 0 || j < i {
		return lookStat{}, false
	}
	f := strings.Fields(s[j+1:])
	if len(f) < 22 {
		return lookStat{}, false
	}
	n := func(k int) uint64 { v, _ := strconv.ParseUint(f[k], 10, 63); return v }
	return lookStat{pid: pid, name: s[i+1 : j], state: f[0], ticks: n(11) + n(12), started: n(19), rss: n(21) * uint64(os.Getpagesize())}, true
}

func pids(root string) []int {
	ents, _ := os.ReadDir(root)
	var out []int
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func (l *Look) processes(ctx context.Context) (*agentproto.LookProcesses, error) {
	root := l.proc()
	first := map[int]lookStat{}
	for _, p := range pids(root) {
		if s, ok := readStat(root, p); ok {
			first[p] = s
		}
	}
	t0 := time.Now()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Second):
	}
	secs := time.Since(t0).Seconds()
	boot, mem := bootTime(root), memTotal(root)
	type row struct {
		lookStat
		cpu float64
	}
	var all []row
	for _, p := range pids(root) {
		s, ok := readStat(root, p)
		if !ok {
			continue
		}
		r := row{lookStat: s}
		if f, ok := first[p]; ok && f.started == s.started && s.ticks >= f.ticks {
			r.cpu = float64(int(float64(s.ticks-f.ticks)/clockTicks/secs*1000)) / 10
		}
		all = append(all, r)
	}
	out := &agentproto.LookProcesses{Total: len(all), Cores: runtime.NumCPU(), MemBytes: mem, ByCPU: []agentproto.LookProcess{}, ByMemory: []agentproto.LookProcess{}, Blocked: []agentproto.LookProcess{}}
	full := map[int]agentproto.LookProcess{}
	slow := 0
	describe := func(r row) agentproto.LookProcess {
		if p, ok := full[r.pid]; ok {
			return p
		}
		p := agentproto.LookProcess{PID: r.pid, Name: r.name, State: r.state, CPUPct: r.cpu, MemBytes: r.rss}
		if boot > 0 {
			p.Started = boot*1000 + int64(r.started)*1000/clockTicks
		}
		dir := filepath.Join(root, strconv.Itoa(r.pid))
		if st, err := os.Stat(dir); err == nil {
			p.User = userName(st.Sys().(*syscall.Stat_t).Uid)
		}
		cg, _ := os.ReadFile(filepath.Join(dir, "cgroup"))
		p.Container, p.Unit = ownerOf(string(cg))
		full[r.pid] = p
		// The command line of a process stuck on a mount can block too, and
		// there can be hundreds: after two, the rest go without.
		if slow == 2 {
			return p
		}
		var err error
		p.Command, err = bounded(ctx, &l.gate, "cmdline:"+strconv.Itoa(r.pid), 1, l.answerIn(), func(context.Context) (string, error) {
			b, err := os.ReadFile(filepath.Join(dir, "cmdline"))
			return commandLine(b), err
		})
		if errors.Is(err, errLookSlow) {
			slow++
		}
		full[r.pid] = p
		return p
	}
	top := func(less func(a, b row) bool, keep func(row) bool) []agentproto.LookProcess {
		sort.SliceStable(all, func(i, j int) bool { return less(all[i], all[j]) })
		list := []agentproto.LookProcess{}
		for _, r := range all {
			if len(list) == topProcesses || ctx.Err() != nil {
				break
			}
			if keep(r) {
				list = append(list, describe(r))
			}
		}
		return list
	}
	// First: with a dead mount it is what tells most, and the rest can be late.
	out.Blocked = top(func(a, b row) bool { return a.pid < b.pid }, func(r row) bool { return r.state == "D" })
	out.ByCPU = top(func(a, b row) bool { return a.cpu > b.cpu }, func(r row) bool { return r.cpu > 0 })
	out.ByMemory = top(func(a, b row) bool { return a.rss > b.rss }, func(r row) bool { return r.rss > 0 })
	return out, nil
}

func commandLine(b []byte) string {
	if len(b) > 64<<10 {
		b = b[:64<<10]
	}
	s := strings.TrimRight(string(b), "\x00")
	if s == "" {
		return ""
	}
	cmd := redact.Command(strings.Split(s, "\x00"))
	if len(cmd) > 1000 {
		cmd = strings.ToValidUTF8(cmd[:1000], "") + "…"
	}
	return cmd
}

func userName(uid uint32) string {
	id := strconv.FormatUint(uint64(uid), 10)
	if u, err := user.LookupId(id); err == nil {
		return u.Username
	}
	return id
}

func bootTime(root string) int64 {
	b, _ := os.ReadFile(filepath.Join(root, "stat"))
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n
		}
	}
	return 0
}

func memTotal(root string) uint64 {
	b, _ := os.ReadFile(filepath.Join(root, "meminfo"))
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			n, _ := strconv.ParseUint(strings.TrimSpace(strings.TrimSuffix(v, "kB")), 10, 64)
			return n << 10
		}
	}
	return 0
}

// --- disk ---

type mountRow struct {
	mount, device, fstype string
	dev, root             string // the filesystem, and the folder of it that is mounted
	readOnly              bool
}

// networkFS wait for a server: any call on one may never return.
func networkFS(t string) bool {
	switch t {
	case "nfs", "nfs4", "cifs", "smb3", "smbfs", "9p", "virtiofs", "ceph", "glusterfs", "afs", "davfs", "ncpfs", "ocfs2", "lustre", "beegfs":
		return true
	}
	// FUSE is a program answering: rclone, sshfs, mergerfs. fuseblk is a disk (NTFS).
	return t == "fuse" || strings.HasPrefix(t, "fuse.")
}

// pseudoFS hold no files anyone fills.
var pseudoFS = map[string]bool{"proc": true, "sysfs": true, "cgroup": true, "cgroup2": true, "devpts": true, "devtmpfs": true, "mqueue": true, "hugetlbfs": true,
	"debugfs": true, "tracefs": true, "securityfs": true, "pstore": true, "bpf": true, "configfs": true, "fusectl": true, "fuse.lxcfs": true, "binfmt_misc": true,
	"efivarfs": true, "nsfs": true, "ramfs": true, "rpc_pipefs": true, "nfsd": true, "selinuxfs": true, "squashfs": true, "fuse.gvfsd-fuse": true, "fuse.portal": true}

func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

// mountTable reads the machine's mounts, not the agent's: its unit hides some
// from it. The last mount on a path is the one seen there.
func (l *Look) mountTable() ([]mountRow, error) {
	rows, err := l.mountsOf("1")
	if err != nil {
		return l.mountsOf("self")
	}
	return rows, nil
}

func (l *Look) mountsOf(pid string) ([]mountRow, error) {
	b, err := os.ReadFile(filepath.Join(l.proc(), pid, "mountinfo"))
	if err != nil {
		return nil, err
	}
	at := map[string]int{}
	var out []mountRow
	for _, line := range strings.Split(string(b), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		lf, rf := strings.Fields(left), strings.Fields(right)
		if !ok || len(lf) < 6 || len(rf) < 2 {
			continue
		}
		m := mountRow{mount: unescapeMount(lf[4]), device: redact.Text(unescapeMount(rf[1])), fstype: rf[0], dev: lf[2], root: unescapeMount(lf[3]),
			readOnly: slices.Contains(strings.Split(lf[5], ","), "ro") || len(rf) > 2 && slices.Contains(strings.Split(rf[2], ","), "ro")}
		if i, ok := at[m.mount]; ok {
			out[i] = m
			continue
		}
		at[m.mount] = len(out)
		out = append(out, m)
	}
	return out, nil
}

// rowOf returns the mount that holds path.
func rowOf(rows []mountRow, path string) (on mountRow) {
	for _, m := range rows {
		if under(path, m.mount) && len(m.mount) >= len(on.mount) {
			on = m
		}
	}
	return
}

// place is where path really is: two tables that agree on it show the same folder.
func place(rows []mountRow, path string) string {
	m := rowOf(rows, path)
	rel, _ := filepath.Rel(m.mount, path)
	return m.dev + ":" + filepath.Join(m.root, rel)
}

// networkMounts are the paths where a read may never return. An automount
// counts: touching it mounts what is behind.
func (l *Look) networkMounts() []string {
	rows, _ := l.mountTable()
	var out []string
	for _, m := range rows {
		if networkFS(m.fstype) || m.fstype == "autofs" {
			out = append(out, m.mount)
		}
	}
	return out
}

func (l *Look) answerIn() time.Duration {
	if l.sys.wait > 0 {
		return l.sys.wait
	}
	return 2 * time.Second
}

func (l *Look) disk(ctx context.Context) (*agentproto.LookDisk, error) {
	rows, err := l.mountTable()
	if err != nil {
		return nil, err
	}
	mounted, seen := map[string]bool{}, map[string]bool{}
	var list []agentproto.LookFilesystem
	truncated := false
	add := func(x agentproto.LookFilesystem) {
		if len(list) == maxLookTotal {
			truncated = true
			return
		}
		list = append(list, x)
	}
	for _, m := range rows {
		mounted[m.mount] = true
		if pseudoFS[m.fstype] || m.fstype == "overlay" && m.mount != "/" || strings.HasPrefix(m.mount, "/run/credentials/") || strings.HasPrefix(m.mount, "/var/lib/docker/") {
			continue
		}
		// The same disk mounted again elsewhere (a bind mount) has the same figures.
		if key := m.device + "|" + m.fstype; strings.HasPrefix(m.device, "/") {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		add(agentproto.LookFilesystem{Mount: m.mount, Device: m.device, Type: m.fstype, State: "ok", ReadOnly: m.readOnly, Network: networkFS(m.fstype)})
	}
	done := make(chan struct{}, len(list))
	slots := make(chan struct{}, 32)
	for i := range list {
		go func(x *agentproto.LookFilesystem) {
			slots <- struct{}{}
			defer func() { <-slots; done <- struct{}{} }()
			l.measure(ctx, x)
		}(&list[i])
	}
	for range list {
		<-done // measure always returns: each has its own deadline
	}
	for _, m := range l.fstab() {
		if !mounted[m.mount] {
			add(agentproto.LookFilesystem{Mount: m.mount, Device: m.device, Type: m.fstype, State: "unmounted", Network: networkFS(m.fstype), Error: "it is in /etc/fstab but not mounted"})
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Mount < list[j].Mount })
	return &agentproto.LookDisk{Filesystems: append([]agentproto.LookFilesystem{}, list...), Truncated: truncated}, nil
}

func (l *Look) measure(ctx context.Context, x *agentproto.LookFilesystem) {
	if x.Type == "autofs" {
		x.State = "idle"
		return
	}
	statfs := l.sys.statfs
	if statfs == nil {
		statfs = func(p string, st *unix.Statfs_t) error {
			// Through process 1: the agent's own unit covers /home and others.
			if unix.Statfs(filepath.Join("/proc/1/root", p), st) == nil {
				return nil
			}
			return unix.Statfs(p, st)
		}
	}
	call := l.ask(x.Mount, statfs)
	select {
	case <-call.done:
	default:
		select {
		case <-call.done:
		case <-time.After(l.answerIn() - time.Since(call.since)):
			x.State, x.Error = "timeout", "it does not answer"
			return
		case <-ctx.Done():
			x.State, x.Error = "timeout", "it did not answer before the time ran out"
			return
		}
	}
	if call.err != nil {
		x.State, x.Error = "error", call.err.Error()
		return
	}
	st := call.st
	bs := uint64(st.Frsize)
	if bs == 0 {
		bs = uint64(st.Bsize)
	}
	x.TotalBytes, x.FreeBytes, x.UsedBytes = st.Blocks*bs, st.Bavail*bs, (st.Blocks-st.Bfree)*bs
	if st.Files > 0 && st.Files >= st.Ffree {
		x.Inodes, x.InodesUsed = st.Files, st.Files-st.Ffree
	}
}

// ask starts a statfs, or joins the one that already runs on that mount: a dead
// one never ends, and must not take one more goroutine each time.
func (l *Look) ask(mount string, statfs func(string, *unix.Statfs_t) error) *statfsCall {
	l.gate.mu.Lock()
	defer l.gate.mu.Unlock()
	if c := l.sys.asked[mount]; c != nil {
		return c
	}
	if l.sys.asked == nil {
		l.sys.asked = map[string]*statfsCall{}
	}
	c := &statfsCall{done: make(chan struct{}), since: time.Now()}
	l.sys.asked[mount] = c
	go func() {
		c.err = statfs(mount, &c.st)
		l.gate.mu.Lock()
		delete(l.sys.asked, mount)
		l.gate.mu.Unlock()
		close(c.done)
	}()
	return c
}

// fstab lists what should be mounted at boot.
func (l *Look) fstab() []mountRow {
	p := l.sys.fstab
	if p == "" {
		p = "/etc/fstab"
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var out []mountRow
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || strings.HasPrefix(f[0], "#") || !strings.HasPrefix(f[1], "/") || f[2] == "swap" || slices.Contains(strings.Split(f[3], ","), "noauto") {
			continue
		}
		m := unescapeMount(f[1])
		if len(m) > 1 {
			m = strings.TrimRight(m, "/")
		}
		out = append(out, mountRow{mount: m, device: redact.Text(unescapeMount(f[0])), fstype: f[2]})
	}
	return out
}

// --- what takes the space ---

const (
	maxUsageFiles = 400_000
	usageTime     = 18 * time.Second
	usageDepth    = 3
	topSizes      = 40
	minDeleted    = 10 << 20
)

func (l *Look) usage(ctx context.Context, path string) (*agentproto.LookUsage, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
		return nil, fmt.Errorf("invalid path: %q", path)
	}
	rows, err := l.mountTable()
	if err != nil {
		return nil, err
	}
	nested, on := map[string]bool{}, rowOf(rows, path)
	for _, m := range rows {
		nested[m.mount] = true
	}
	if on.fstype == "autofs" || networkFS(on.fstype) {
		return nil, fmt.Errorf("%s is on a network mount: its files are not counted from here", path)
	}
	if pseudoFS[on.fstype] {
		return nil, fmt.Errorf("%s holds no files on a disk", path)
	}
	root, hidden, err := l.machineRoot(rows, path, nested)
	if err != nil {
		return nil, err
	}
	// From the top, so that no link leads to a mount not looked at.
	p := "/"
	for part := range strings.SplitSeq(path, "/") {
		p = filepath.Join(p, part)
		h, err := openReal(root, p)
		if err != nil {
			return nil, fmt.Errorf("%s cannot be opened", path)
		}
		st, err := h.Stat()
		h.Close()
		switch {
		case err != nil:
			return nil, fmt.Errorf("%s cannot be opened", path)
		case st.Mode()&fs.ModeSymlink != 0:
			return nil, fmt.Errorf("%s is a link: ask for the folder it leads to", p)
		case !st.IsDir():
			return nil, fmt.Errorf("%s is not a folder", p)
		}
	}
	// Idle priority for disk and processor. Both belong to the thread, which
	// is never unlocked and so ends with this goroutine.
	runtime.LockOSThread()
	unix.Syscall(unix.SYS_IOPRIO_SET, 1, 0, 3<<13)
	unix.Setpriority(unix.PRIO_PROCESS, 0, 19)

	out := &agentproto.LookUsage{Path: path, Mount: on.mount}
	budget := l.sys.budget
	if budget == 0 {
		budget = maxUsageFiles
	}
	sizes := map[string]uint64{}
	var files []agentproto.LookSize
	type inode struct{ dev, ino uint64 }
	linked := map[inode]bool{}
	count := func(p string, st fs.FileInfo) uint64 {
		s := st.Sys().(*syscall.Stat_t)
		if s.Nlink > 1 && !st.IsDir() {
			k := inode{uint64(s.Dev), s.Ino}
			if linked[k] {
				return 0
			}
			linked[k] = true
		}
		n := uint64(s.Blocks) * 512
		out.Bytes += n
		// To each folder above it, down to usageDepth levels.
		rel, _ := filepath.Rel(path, p)
		dir, parts := path, strings.Split(rel, "/")
		if !st.IsDir() {
			parts = parts[:len(parts)-1]
		}
		for i, part := range parts {
			if i == usageDepth || part == "." {
				break
			}
			dir = filepath.Join(dir, part)
			sizes[dir] += n
		}
		return n
	}
	deadline := time.Now().Add(usageTime)
	seen := 0
	// Breadth first: when it is cut, every folder has had its share.
	queue := []string{path}
	for len(queue) > 0 && !out.Truncated {
		dir := queue[0]
		queue = queue[1:]
		err := eachEntry(root, dir, func(e fs.DirEntry) bool {
			if seen++; seen > budget || seen%256 == 0 && (time.Now().After(deadline) || ctx.Err() != nil) {
				out.Truncated = true
				return false
			}
			p := filepath.Join(dir, e.Name())
			if nested[p] { // before lstat, which would wait on a dead mount
				return true
			}
			st, err := e.Info()
			if err != nil {
				return true
			}
			n := count(p, st)
			if e.IsDir() {
				queue = append(queue, p)
			} else if n >= 1<<20 {
				if files = append(files, agentproto.LookSize{Path: p, Bytes: n}); len(files) > 4*topSizes {
					files = biggest(files)
				}
			}
			return true
		})
		if err != nil {
			out.Unread++
		}
	}
	out.Files = biggest(files)
	folders := make([]agentproto.LookSize, 0, len(sizes))
	for p, n := range sizes {
		folders = append(folders, agentproto.LookSize{Path: p, Bytes: n})
	}
	out.Folders = biggest(folders)
	fsys := agentproto.LookFilesystem{Mount: on.mount, Type: on.fstype}
	l.measure(ctx, &fsys)
	out.UsedBytes = fsys.UsedBytes
	var notes []string
	if len(hidden) > 0 {
		notes = append(notes, "The agent's systemd unit hides these from it, so they are not counted: "+strings.Join(hidden, ", "))
	}
	var stuck bool
	if out.Deleted, stuck = l.deleted(ctx, rows); stuck {
		notes = append(notes, "Some deleted files still open could not be measured: they are on a mount that does not answer")
	}
	out.Note = strings.Join(notes, ". ")
	return out, nil
}

// machineRoot says where to walk the machine's files from. The agent's own unit
// closes /home and /root to it and gives it another /tmp, so it goes through
// process 1, which sees them all. When it cannot, it refuses what is hidden
// instead of measuring what the unit put there, and tells what else is.
func (l *Look) machineRoot(rows []mountRow, path string, nested map[string]bool) (root string, hidden []string, err error) {
	root = filepath.Join(l.proc(), "1", "root")
	if st, err := os.Stat(root); err == nil && st.IsDir() {
		return root, nil, nil
	}
	own, err := l.mountsOf("self")
	if err != nil {
		return "/", nil, nil
	}
	if place(own, path) != place(rows, path) {
		return "", nil, fmt.Errorf("the agent's systemd unit hides %s from it, and it cannot go through process 1: it needs CAP_SYS_PTRACE and CAP_DAC_READ_SEARCH, as in the unit Farranest installs", path)
	}
	for _, m := range own {
		if !nested[m.mount] && under(m.mount, path) && place(own, m.mount) != place(rows, m.mount) {
			nested[m.mount] = true
			hidden = append(hidden, m.mount)
		}
	}
	sort.Strings(hidden)
	return "/", hidden[:min(len(hidden), 20)], nil
}

func biggest(in []agentproto.LookSize) []agentproto.LookSize {
	sort.Slice(in, func(i, j int) bool {
		if in[i].Bytes != in[j].Bytes {
			return in[i].Bytes > in[j].Bytes
		}
		return in[i].Path < in[j].Path
	})
	return append([]agentproto.LookSize{}, in[:min(len(in), topSizes)]...)
}

// deleted finds the large files a process keeps open after they were deleted.
// stuck: some could not be measured, because they are on a dead mount.
func (l *Look) deleted(ctx context.Context, rows []mountRow) (out []agentproto.LookDeleted, stuck bool) {
	stat := l.sys.stat
	if stat == nil {
		stat = os.Stat
	}
	slow := 0
	root := l.proc()
	var network []string
	for _, m := range rows {
		if networkFS(m.fstype) || m.fstype == "autofs" {
			network = append(network, m.mount)
		}
	}
	type inode struct{ dev, ino uint64 }
	seen := map[inode]bool{}
	for _, pid := range pids(root) {
		if ctx.Err() != nil || slow == 2 {
			break
		}
		dir := filepath.Join(root, strconv.Itoa(pid))
		fds, err := os.ReadDir(filepath.Join(dir, "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link := filepath.Join(dir, "fd", fd.Name())
			p, err := os.Readlink(link)
			p, gone := strings.CutSuffix(p, " (deleted)")
			if err != nil || !gone || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "/memfd:") || strings.HasPrefix(p, "/dev/") ||
				slices.ContainsFunc(network, func(m string) bool { return under(p, m) }) {
				continue
			}
			// A container can have a dead mount that the machine does not.
			st, err := bounded(ctx, &l.gate, "deleted:"+strconv.Itoa(pid), 1, l.answerIn(), func(context.Context) (os.FileInfo, error) { return stat(link) })
			if errors.Is(err, errLookSlow) || errors.Is(err, errLookBusy) {
				stuck = true
				if errors.Is(err, errLookSlow) {
					slow++
				}
				break // the rest of this process, most likely, too
			}
			if err != nil {
				continue
			}
			s := st.Sys().(*syscall.Stat_t)
			k := inode{uint64(s.Dev), s.Ino}
			if n := uint64(s.Blocks) * 512; n >= minDeleted && !seen[k] {
				seen[k] = true
				comm, _ := os.ReadFile(filepath.Join(dir, "comm"))
				cg, _ := os.ReadFile(filepath.Join(dir, "cgroup"))
				c, _ := ownerOf(string(cg))
				out = append(out, agentproto.LookDeleted{Path: p, Bytes: n, PID: pid, Process: strings.TrimSpace(string(comm)), Container: c})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	return append([]agentproto.LookDeleted{}, out[:min(len(out), topSizes)]...), stuck
}

// --- ports ---

func (l *Look) ports(ctx context.Context) (*agentproto.LookPorts, error) {
	root := l.proc()
	socks := map[string]hostscan.Port{}
	opened := false
	for _, name := range []string{"tcp", "tcp6", "udp", "udp6"} {
		f, err := os.Open(filepath.Join(root, "net", name))
		if err != nil {
			continue
		}
		opened = true
		parse := hostscan.ParseProcNetTCP
		if strings.HasPrefix(name, "udp") {
			parse = hostscan.ParseProcNetUDP
		}
		for ino, p := range parse(bufio.NewScanner(f), strings.HasSuffix(name, "6")) {
			socks[ino] = p
		}
		f.Close()
	}
	if !opened {
		return nil, errors.New("cannot read this machine's sockets")
	}
	rows, taken := map[agentproto.LookPort]bool{}, map[string]bool{}
	for _, pid := range pids(root) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		dir := filepath.Join(root, strconv.Itoa(pid))
		fds, err := os.ReadDir(filepath.Join(dir, "fd"))
		if err != nil {
			continue
		}
		var row *agentproto.LookPort
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
			ino, ok := strings.CutPrefix(link, "socket:[")
			if err != nil || !ok {
				continue
			}
			ino = strings.TrimSuffix(ino, "]")
			p, ok := socks[ino]
			// A socket passed to the children (nginx, systemd's) is told once.
			if !ok || taken[ino] {
				continue
			}
			taken[ino] = true
			if row == nil {
				comm, _ := os.ReadFile(filepath.Join(dir, "comm"))
				cg, _ := os.ReadFile(filepath.Join(dir, "cgroup"))
				row = &agentproto.LookPort{PID: pid, Process: strings.TrimSpace(string(comm))}
				row.Container, row.Unit = ownerOf(string(cg))
			}
			r := *row
			r.Proto, r.Address, r.Port = p.Proto, p.Address, p.Port
			rows[r] = true
		}
	}
	for ino, p := range socks { // the kernel's (NFS, WireGuard), or not ours to see
		if !taken[ino] {
			rows[agentproto.LookPort{Proto: p.Proto, Address: p.Address, Port: p.Port}] = true
		}
	}
	out := &agentproto.LookPorts{Ports: make([]agentproto.LookPort, 0, len(rows))}
	for r := range rows {
		out.Ports = append(out.Ports, r)
	}
	sort.Slice(out.Ports, func(i, j int) bool {
		a, b := out.Ports[i], out.Ports[j]
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		if a.Proto != b.Proto {
			return a.Proto < b.Proto
		}
		if a.Address != b.Address {
			return a.Address < b.Address
		}
		return a.PID < b.PID
	})
	out.Truncated = len(out.Ports) > maxLookTotal
	out.Ports = out.Ports[:min(len(out.Ports), maxLookTotal)]
	return out, nil
}
