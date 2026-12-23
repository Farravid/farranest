package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// AppData is what root runs for the copies of the apps' data:
//
//	check <copy's folder> <path>...
//	copy <copy's folder> <path>...
//	restore <copy's folder> [<real parent> <path> <mount point>]...
//
// The apps' containers write in those folders, and one still running may swap
// any file or folder for a link at any moment, so cp won't do: it goes back to
// each file by its path. Here every folder is held open and its entries are
// reached from it, never through a link: what is read or written is always
// inside the folder that was checked. check says whether the paths can be
// copied and put back, before their containers are stopped. copy prints, for each
// path, the real folder that held it and the mount point it was under (whereWas);
// restore checks them all before it changes anything.
func AppData(args []string, stdout io.Writer) error {
	if len(args) < 3 {
		return errors.New("usage: farranest-agent app-data check|copy|restore FOLDER PATHS")
	}
	cmd, dir, args := args[0], args[1], args[2:]
	switch {
	case cmd == "check":
		_, err := checkPaths(args)
		return err
	case cmd == "copy":
		return copyAppData(dir, args, stdout)
	case cmd == "restore" && len(args)%3 == 0:
		return restoreAppData(dir, args)
	}
	return errors.New("usage: farranest-agent app-data check|copy|restore FOLDER PATHS")
}

// checkPaths refuses the paths whose copy would not hold their data, or could
// not be put back. It returns the mount point each one is under.
func checkPaths(paths []string) ([]string, error) {
	wake(paths)
	mounts, disks, err := mountPoints()
	if err != nil {
		return nil, err
	}
	var under []string
	for _, p := range paths {
		st, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(p)
			if err != nil {
				target, _ = os.Readlink(p)
			}
			return nil, fmt.Errorf("%s is a link to %s: the copy would hold the link, not the data. Use %s in the compose file instead, inside compose.roots: outside, its data is not copied", p, target, target)
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(p))
		if err != nil {
			return nil, err
		}
		real := filepath.Join(parent, filepath.Base(p))
		if err := mountProblem(real, st.IsDir(), mounts); err != nil {
			return nil, err
		}
		if err := readOnly(real); err != nil {
			return nil, err
		}
		under = append(under, mountOf(real, disks))
	}
	return under, nil
}

// mountProblem: a mount point can be emptied and filled again, but not
// removed, so what is mounted at real has to be a folder with nothing else
// mounted inside.
func mountProblem(real string, folder bool, mounts []string) error {
	for _, at := range mounts {
		if at == real && !folder {
			return fmt.Errorf("%s is a mount point and not a folder: a copy can't be put back there", real)
		}
		if strings.HasPrefix(at, real+"/") {
			return fmt.Errorf("%s is mounted inside %s: a copy can't be put back over it", at, real)
		}
	}
	if volumeData.MatchString(real) && slices.Contains(mounts, real) {
		return fmt.Errorf("%s is a volume Docker mounts from elsewhere: it is empty while its app is stopped, so it can't be copied or put back", real)
	}
	return nil
}

// mountOf is the mount point real is under, itself included.
func mountOf(real string, mounts []string) string {
	under := "/"
	for _, at := range mounts {
		if (at == real || strings.HasPrefix(real, at+"/")) && len(at) > len(under) {
			under = at
		}
	}
	return under
}

// readOnly refuses what holds a folder whose entries not even root can delete:
// one of a read-only btrfs subvolume, which is not a mount point, or an
// immutable one. Emptying it would stop halfway.
func readOnly(real string) error {
	return filepath.WalkDir(real, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if err := unix.Access(p, unix.W_OK); err == unix.EROFS || err == unix.EPERM {
			return fmt.Errorf("%s is read-only: a copy can't be put back over it", p)
		}
		return nil
	})
}

var mountEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

// mountPoints are all of them, and the ones that hold something: autofs is
// listed where a disk would go even while the disk is away.
func mountPoints() (all, disks []string, err error) {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, nil, err
	}
	all, disks = parseMounts(string(b))
	return all, disks, nil
}

func parseMounts(info string) (all, disks []string) {
	for l := range strings.Lines(info) {
		where, what, _ := strings.Cut(l, " - ")
		f := strings.Fields(where)
		if len(f) < 5 {
			continue
		}
		at := mountEscapes.Replace(f[4])
		all = append(all, at)
		if !strings.HasPrefix(what, "autofs ") {
			disks = append(disks, at)
		}
	}
	return all, disks
}

// wake opens the folders, so that an automounted disk that was idle is mounted
// before the mount points are read.
func wake(paths []string) {
	for _, p := range paths {
		if fd, err := unix.Open(p, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0); err == nil {
			unix.Close(fd)
		}
	}
}

// whereWas is where each path of a copy was, in the same order.
type whereWas struct {
	Parents []string `json:"parents"`
	Mounts  []string `json:"mounts"`
}

func copyAppData(dir string, paths []string, stdout io.Writer) error {
	// Again: a container may have changed them since check.
	under, err := checkPaths(paths)
	if err != nil {
		return err
	}
	var parents []string
	for _, p := range paths {
		if err := os.MkdirAll(dir+filepath.Dir(p), 0o700); err != nil {
			return err
		}
		m := move{dir: filepath.Dir(p), base: filepath.Base(p)}
		err := m.open(filepath.Dir(p), dir+filepath.Dir(p))
		var parent string
		if err == nil {
			parent, err = fdPath(m.from)
		}
		if err == nil {
			err = m.copy()
		}
		m.close()
		if err != nil {
			return err
		}
		parents = append(parents, parent)
	}
	// A disk that came or went meanwhile: what was copied may be the empty folder under it.
	if now, err := checkPaths(paths); err != nil {
		return err
	} else if !slices.Equal(now, under) {
		return errors.New("a disk was mounted or unmounted while the data was being copied")
	}
	return json.NewEncoder(stdout).Encode(whereWas{parents, under})
}

func restoreAppData(dir string, args []string) error {
	var moves []*move
	defer func() {
		for _, m := range moves {
			m.close()
		}
	}()
	var paths []string
	for i := 1; i < len(args); i += 3 {
		paths = append(paths, args[i])
	}
	wake(paths)
	mounts, disks, err := mountPoints()
	if err != nil {
		return err
	}
	for ; len(args) > 0; args = args[3:] {
		parent, p, under := args[0], args[1], args[2]
		st, err := os.Lstat(dir + p)
		if err != nil {
			return fmt.Errorf("%s is missing from the copy", p)
		}
		if st.Mode()&os.ModeSymlink != 0 { // made by an older agent
			return fmt.Errorf("the copy of %s only holds a link, not its data", p)
		}
		m := &move{dir: filepath.Dir(p), base: filepath.Base(p)}
		moves = append(moves, m)
		if err := m.open(dir+filepath.Dir(p), filepath.Dir(p)); err != nil {
			return err
		}
		now, err := fdPath(m.to)
		if err != nil {
			return err
		}
		if parent != "" && now != parent {
			return fmt.Errorf("%s is not in the folder it was copied from", p)
		}
		m.real = filepath.Join(now, m.base)
		live, err := os.Lstat(p)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		m.refill = err == nil && live.IsDir() && st.IsDir()
		if err := mountProblem(m.real, m.refill, mounts); err != nil {
			return err
		}
		if m.under = mountOf(m.real, disks); under != "" && m.under != under { // "": made by an older agent
			return fmt.Errorf("%s was on the disk mounted at %s when it was copied, and now it is on the one mounted at %s: nothing was touched", p, under, m.under)
		}
		if under == "" && m.refill {
			if err := m.notOverData(p); err != nil {
				return err
			}
		}
		if err := readOnly(m.real); err != nil {
			return err
		}
		if err := m.rehearse(); err != nil {
			return err
		}
	}
	for _, m := range moves {
		if err := m.restore(); err != nil {
			return err
		}
	}
	return nil
}

// notOverData refuses an empty copy that doesn't say which disk it was on, over
// a folder with data: the disk may have been away when it was made.
func (m *move) notOverData(p string) error {
	var empty [2]bool
	for i, parent := range []*os.File{m.from, m.to} {
		f, err := openAt(parent, m.base, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			return m.full(err)
		}
		_, err = f.Readdirnames(1)
		f.Close()
		if err != nil && err != io.EOF {
			return m.full(failed("read", m.base, err))
		}
		empty[i] = err == io.EOF
	}
	if empty[0] && !empty[1] {
		return fmt.Errorf("the copy of %s is empty and doesn't say which disk it was on, and there is data there now: nothing was touched", p)
	}
	return nil
}

// rehearse makes and removes a folder where the data goes, with the owner and
// the attributes of what was copied: if this filesystem refuses any of it, that
// has to come out before the data is deleted.
func (m *move) rehearse() error {
	const name = ".farranest-restore"
	at, p := m.to, name
	if m.refill {
		live, err := openAt(m.to, m.base, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			return m.full(err)
		}
		defer live.Close()
		at, p = live, m.base+"/"+name
	}
	in, err := openAt(m.from, m.base, unix.O_PATH, 0)
	if err != nil {
		return m.full(err)
	}
	defer in.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(in.Fd()), &st); err != nil {
		return m.full(failed("stat", m.base, err))
	}
	remove := func() error { return unix.Unlinkat(int(at.Fd()), name, unix.AT_REMOVEDIR) }
	remove() // left by one that was cut short
	out, err := m.mkdir(at, p)
	if err == nil {
		err = failed("copy", p, setMeta(in, out, &st))
		out.Close()
	}
	if rerr := remove(); err == nil {
		err = failed("delete", p, rerr)
	}
	return m.full(err)
}

func (m *move) restore() error {
	if m.refill {
		return m.fillAgain()
	}
	root, err := os.OpenRoot(procFD(m.to))
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.RemoveAll(m.base); err != nil {
		return m.full(err)
	}
	return m.copy()
}

// fillAgain empties the folder and fills it from the copy. The folder itself
// stays: it may be a mount point.
func (m *move) fillAgain() error {
	out, err := openAt(m.to, m.base, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return m.full(err)
	}
	defer out.Close()
	var was unix.Stat_t
	if err := unix.Fstat(int(out.Fd()), &was); err != nil {
		return m.full(failed("stat", m.base, err))
	}
	// Closed to the containers until it is whole again.
	if err := unix.Fchown(int(out.Fd()), os.Geteuid(), os.Getegid()); err != nil && keepsOwners(out) {
		return m.full(failed("chown", m.base, err))
	}
	if err := unix.Fchmod(int(out.Fd()), 0o700); err != nil && keepsOwners(out) {
		return m.full(failed("chmod", m.base, err))
	}
	appDataStep(m.base)
	// Something may have been mounted since the first check.
	if err := m.sameMounts(out); err != nil {
		unix.Fchown(int(out.Fd()), int(was.Uid), int(was.Gid))
		unix.Fchmod(int(out.Fd()), was.Mode&0o7777)
		return err
	}
	root, err := os.OpenRoot(procFD(out))
	if err != nil {
		return err
	}
	defer root.Close()
	names, err := out.Readdirnames(-1)
	if err != nil {
		return m.full(failed("read", m.base, err))
	}
	for _, n := range names {
		if err := root.RemoveAll(n); err != nil {
			return m.full(failed("delete", m.base+"/"+n, errors.Unwrap(err)))
		}
	}
	in, err := openAt(m.from, m.base, unix.O_PATH, 0)
	if err != nil {
		return m.full(err)
	}
	defer in.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(in.Fd()), &st); err != nil {
		return m.full(failed("stat", m.base, err))
	}
	appDataStep(m.base + "/")
	m.first = map[inode]string{}
	if err := m.fill(in, &st, out, m.base); err != nil {
		return m.full(err)
	}
	if !openedAt(out, m.real) {
		return fmt.Errorf("%s was moved while its data was being put back", m.real)
	}
	return nil
}

// sameMounts: out is still the folder that was checked, with nothing mounted
// over it, inside it or taken from under it since.
func (m *move) sameMounts(out *os.File) error {
	real, err := fdPath(out)
	if err != nil {
		return err
	}
	mounts, disks, err := mountPoints()
	if err != nil {
		return err
	}
	if err := mountProblem(real, true, mounts); err != nil {
		return err
	}
	if real != m.real {
		return fmt.Errorf("%s was moved while its data was being put back", m.real)
	}
	if mountOf(real, disks) != m.under {
		return fmt.Errorf("a disk was mounted or unmounted at %s while its data was being put back", real)
	}
	return nil
}

// move copies the entry base of one folder to another that doesn't have it,
// like cp -a: owners, modes, ACLs and other extended attributes, times, holes
// and names that are the same file.
type move struct {
	dir      string // the live folder, for the errors
	base     string
	real     string // restore: dir/base without links
	under    string // restore: the mount point real is under
	refill   bool   // restore: a folder over a folder
	from, to *os.File
	first    map[inode]string // where each file with several names was copied first, from to
}

type inode struct{ dev, ino uint64 }

func (m *move) open(from, to string) (err error) {
	if m.from, err = openFolder(from); err != nil {
		return err
	}
	m.to, err = openFolder(to)
	return err
}

func (m *move) close() {
	m.from.Close()
	m.to.Close()
}

func (m *move) copy() error {
	m.first = map[inode]string{}
	return m.full(m.entry(m.from, m.to, m.base))
}

// full gives the errors, which say the path from dir, the whole one.
func (m *move) full(err error) error {
	if pe, ok := err.(*os.PathError); ok {
		pe.Path = filepath.Join(m.dir, pe.Path)
	}
	return err
}

// appDataStep is called before each entry is copied, with its path, and once
// its folder or its FIFO exists, with a slash at the end; and before a folder is
// emptied. Tests attack from it.
var appDataStep = func(string) {}

// entry copies the entry of from that p ends in to the same name in to.
func (m *move) entry(from, to *os.File, p string) error {
	name := path.Base(p)
	appDataStep(p)
	in, err := openAt(from, p, unix.O_PATH, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(in.Fd()), &st); err != nil {
		return failed("stat", p, err)
	}
	kind := st.Mode & unix.S_IFMT
	if kind != unix.S_IFDIR && st.Nlink > 1 {
		id := inode{uint64(st.Dev), st.Ino}
		if first, ok := m.first[id]; ok {
			return m.link(first, to, p)
		}
		m.first[id] = p
	}
	switch kind {
	case unix.S_IFDIR:
		return m.folder(in, &st, to, p)
	case unix.S_IFREG:
		return regular(in, &st, to, p)
	case unix.S_IFLNK:
		return failed("copy", p, symlink(in, &st, to, name))
	}
	// A FIFO, a socket or a device.
	if err := unix.Mknodat(int(to.Fd()), name, kind|0o600, int(st.Rdev)); err != nil {
		return failed("copy", p, err)
	}
	appDataStep(p + "/")
	out, err := openAt(to, p, unix.O_PATH, 0)
	if err != nil {
		return err
	}
	defer out.Close()
	if err := justMade(out, kind); err != nil {
		return failed("copy", p, err)
	}
	return failed("copy", p, setMeta(in, out, &st))
}

func symlink(in *os.File, st *unix.Stat_t, to *os.File, name string) error {
	target, err := readLink(in)
	if err == nil {
		err = unix.Symlinkat(target, int(to.Fd()), name)
	}
	if err == nil {
		err = unix.Fchownat(int(to.Fd()), name, int(st.Uid), int(st.Gid), unix.AT_SYMLINK_NOFOLLOW)
	}
	if err == nil {
		err = unix.UtimesNanoAt(int(to.Fd()), name, []unix.Timespec{st.Atim, st.Mtim}, unix.AT_SYMLINK_NOFOLLOW)
	}
	return err
}

func (m *move) folder(in *os.File, st *unix.Stat_t, to *os.File, p string) error {
	out, err := m.mkdir(to, p)
	if err != nil {
		return err
	}
	defer out.Close()
	return m.fill(in, st, out, p)
}

func (m *move) mkdir(to *os.File, p string) (*os.File, error) {
	if err := unix.Mkdirat(int(to.Fd()), path.Base(p), 0o700); err != nil {
		return nil, failed("mkdir", p, err)
	}
	appDataStep(p + "/")
	out, err := openAt(to, p, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	if err := justMade(out, unix.S_IFDIR); err != nil {
		out.Close()
		return nil, failed("mkdir", p, err)
	}
	return out, nil
}

// fill copies what the folder in has to out, which is empty.
func (m *move) fill(in *os.File, st *unix.Stat_t, out *os.File, p string) error {
	src, err := os.Open(procFD(in))
	if err != nil {
		return failed("open", p, err)
	}
	defer src.Close()
	names, err := src.Readdirnames(-1)
	if err != nil {
		return failed("read", p, err)
	}
	for _, n := range names {
		if err := m.entry(src, out, p+"/"+n); err != nil {
			return err
		}
	}
	return failed("copy", p, setMeta(src, out, st))
}

var errNotOurs = errors.New("something else was put in its place")

// noOwners are the filesystems that may show another owner than whoever creates
// a file, and refuse to change its mode.
var noOwners = []uint32{unix.MSDOS_SUPER_MAGIC, unix.EXFAT_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC, unix.NFS_SUPER_MAGIC, unix.FUSE_SUPER_MAGIC}

// justMade: f, opened by its name, is what root has just created there. A
// container may have swapped it for a folder of its own, where it could go on
// writing, or for a name of another file, whose owner root would change. It
// leaves it closed to the others: the mode it was created with does not count
// where the folder gives its own ACL to what is made in it.
func justMade(f *os.File, kind uint32) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != kind || int(st.Uid) != os.Geteuid() && keepsOwners(f) {
		return errNotOurs
	}
	if err := unix.Chmod(procFD(f), 0o700); err != nil && keepsOwners(f) {
		return err
	}
	// Looked at once closed, so no one adds anything afterwards.
	if kind == unix.S_IFDIR {
		if _, err := f.Readdirnames(1); err == nil {
			return errNotOurs
		} else if err != io.EOF {
			return err
		}
	} else if st.Nlink != 1 {
		return errNotOurs
	}
	return nil
}

func keepsOwners(f *os.File) bool {
	var fs unix.Statfs_t
	return unix.Fstatfs(int(f.Fd()), &fs) != nil || !slices.Contains(noOwners, uint32(fs.Type))
}

func regular(in *os.File, st *unix.Stat_t, to *os.File, p string) error {
	src, err := os.Open(procFD(in))
	if err != nil {
		return failed("open", p, err)
	}
	defer src.Close()
	// O_EXCL: whatever was put there meanwhile, a link included, is an error.
	out, err := openAt(to, p, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	if err = copyBytes(src, out); err == nil {
		err = setMeta(src, out, st)
	}
	if err == nil {
		err = out.Close()
	}
	return failed("copy", p, err)
}

// link gives p the file already copied to first.
func (m *move) link(first string, to *os.File, p string) error {
	parts := strings.Split(first, "/")
	at := m.to
	for i := range parts[:len(parts)-1] {
		next, err := openAt(at, strings.Join(parts[:i+1], "/"), unix.O_PATH|unix.O_DIRECTORY, 0)
		if err != nil {
			return err
		}
		defer next.Close()
		at = next
	}
	return failed("link", p, unix.Linkat(int(at.Fd()), parts[len(parts)-1], int(to.Fd()), path.Base(p), 0))
}

// copyBytes leaves the holes of a sparse file as holes: a database may reserve
// far more than it uses.
func copyBytes(in, out *os.File) error {
	for off := int64(0); ; {
		data, err := in.Seek(off, unix.SEEK_DATA)
		if errors.Is(err, unix.ENXIO) {
			break // no more data
		}
		if err != nil {
			return err
		}
		if off, err = in.Seek(data, unix.SEEK_HOLE); err != nil {
			return err
		}
		if _, err = in.Seek(data, io.SeekStart); err != nil {
			return err
		}
		if _, err = out.Seek(data, io.SeekStart); err != nil {
			return err
		}
		if _, err = io.CopyN(out, in, off-data); err == io.EOF {
			break // cut short meanwhile
		} else if err != nil {
			return err
		}
	}
	st, err := in.Stat()
	if err != nil {
		return err
	}
	return out.Truncate(st.Size())
}

// setMeta: the owner first, because changing it drops the capabilities and
// the setuid bit. By /proc/self/fd, which also takes what is only open as a
// path (a FIFO must not be opened).
func setMeta(in, out *os.File, st *unix.Stat_t) error {
	if err := unix.Chown(procFD(out), int(st.Uid), int(st.Gid)); err != nil {
		return err
	}
	if err := copyAttrs(in, out); err != nil {
		return err
	}
	if err := unix.Chmod(procFD(out), st.Mode&0o7777); err != nil {
		return err
	}
	return unix.UtimesNanoAt(unix.AT_FDCWD, procFD(out), []unix.Timespec{st.Atim, st.Mtim}, 0)
}

const aclAttr = "system.posix_acl_"

// copyAttrs copies the extended attributes. As with cp -a, only an ACL that
// can't be kept is an error: it says who may read the file.
func copyAttrs(in, out *os.File) error {
	want, err := attrs(in)
	if err != nil {
		return err
	}
	have, err := attrs(out)
	if err != nil {
		return err
	}
	for n := range have {
		// Inherited from the folder it was created in.
		if _, ok := want[n]; !ok && strings.HasPrefix(n, aclAttr) {
			if err := unix.Removexattr(procFD(out), n); err != nil {
				return err
			}
		}
	}
	for n, v := range want {
		if err := unix.Setxattr(procFD(out), n, v, 0); err != nil && strings.HasPrefix(n, aclAttr) {
			return err
		}
	}
	return nil
}

func attrs(f *os.File) (map[string][]byte, error) {
	fd := procFD(f)
	list, err := attrBytes(func(b []byte) (int, error) { return unix.Listxattr(fd, b) })
	if errors.Is(err, unix.ENOTSUP) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for n := range strings.SplitSeq(strings.TrimSuffix(string(list), "\x00"), "\x00") {
		if n == "" {
			continue
		}
		v, err := attrBytes(func(b []byte) (int, error) { return unix.Getxattr(fd, n, b) })
		if err == nil {
			out[n] = v
		} else if strings.HasPrefix(n, aclAttr) && !errors.Is(err, unix.ENODATA) {
			return nil, err
		}
	}
	return out, nil
}

func attrBytes(get func([]byte) (int, error)) ([]byte, error) {
	b := make([]byte, 64<<10) // the kernel's limit for a list and for a value
	n, err := get(b)
	if err != nil {
		return nil, err
	}
	return b[:n:n], nil
}

// openFolder follows the links of p: whoever asks checks where it led.
func openFolder(p string) (*os.File, error) {
	return os.OpenFile(p, unix.O_PATH|unix.O_DIRECTORY, 0)
}

// openAt opens the entry of dir that p ends in and never follows a link.
func openAt(dir *os.File, p string, flags int, mode uint32) (*os.File, error) {
	for {
		fd, err := unix.Openat(int(dir.Fd()), path.Base(p), flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, failed("open", p, err)
		}
		return os.NewFile(uintptr(fd), p), nil
	}
}

// openReal opens root/p with O_PATH, which reads nothing and so neither waits
// nor wakes a device. No link is followed after root: with one anywhere in p
// it fails, or gives the link itself when it is the last part.
func openReal(root, p string) (*os.File, error) {
	h, err := openFolder(root)
	for part := range strings.SplitSeq(strings.Trim(p, "/"), "/") {
		if err != nil || part == "" {
			break
		}
		next, e := openAt(h, part, unix.O_PATH, 0)
		h.Close()
		h, err = next, e
	}
	return h, err
}

// reopen opens to read what openReal found. h must stay open meanwhile.
func reopen(h *os.File) (*os.File, error) {
	return os.OpenFile(procFD(h), os.O_RDONLY|unix.O_NONBLOCK, 0)
}

func failed(op, p string, err error) error {
	if err == nil {
		return nil
	}
	return &os.PathError{Op: op, Path: p, Err: err}
}

func procFD(f *os.File) string { return fmt.Sprintf("/proc/self/fd/%d", f.Fd()) }

// fdPath is where an open file is now, without links.
func fdPath(f *os.File) (string, error) { return os.Readlink(procFD(f)) }

func readLink(f *os.File) (string, error) {
	b := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(int(f.Fd()), "", b)
	if err != nil {
		return "", err
	}
	return string(b[:n]), nil
}

// openedAt says whether f, once open, is the file at real and not one some
// link in the path led to.
func openedAt(f *os.File, real string) bool {
	p, err := fdPath(f)
	return err == nil && p == real
}
