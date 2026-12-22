package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// AppData is what root runs for the copies of the apps' data:
//
//	copy <copy's folder> <path>...
//	restore <copy's folder> <real parent> <path> [<real parent> <path>]...
//
// The apps' containers write in those folders, and one still running may swap
// any file or folder for a link at any moment, so cp won't do: it goes back to
// each file by its path. Here every folder is held open and its entries are
// reached from it, never through a link: what is read or written is always
// inside the folder that was checked. copy prints the real folder that held
// each path; restore checks them all before it changes anything.
func AppData(args []string, stdout io.Writer) error {
	if len(args) < 3 {
		return errors.New("usage: farranest-agent app-data copy|restore FOLDER PATHS")
	}
	cmd, dir, args := args[0], args[1], args[2:]
	switch {
	case cmd == "copy":
		return copyAppData(dir, args, stdout)
	case cmd == "restore" && len(args)%2 == 0:
		return restoreAppData(dir, args)
	}
	return errors.New("usage: farranest-agent app-data copy|restore FOLDER PATHS")
}

func copyAppData(dir string, paths []string, stdout io.Writer) error {
	var parents []string
	for _, p := range paths {
		if err := os.MkdirAll(dir+filepath.Dir(p), 0o700); err != nil {
			return err
		}
		m := move{base: filepath.Base(p)}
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
			return fmt.Errorf("%s: %w", p, err)
		}
		parents = append(parents, parent)
	}
	return json.NewEncoder(stdout).Encode(parents)
}

func restoreAppData(dir string, args []string) error {
	var moves []*move
	defer func() {
		for _, m := range moves {
			m.close()
		}
	}()
	for ; len(args) > 0; args = args[2:] {
		parent, p := args[0], args[1]
		if _, err := os.Lstat(dir + p); err != nil {
			return fmt.Errorf("%s is missing from the copy", p)
		}
		m := &move{base: filepath.Base(p)}
		moves = append(moves, m)
		if err := m.open(dir+filepath.Dir(p), filepath.Dir(p)); err != nil {
			return err
		}
		if parent == "" {
			continue
		}
		if now, err := fdPath(m.to); err != nil {
			return err
		} else if now != parent {
			return fmt.Errorf("%s is not in the folder it was copied from", p)
		}
	}
	for _, m := range moves {
		root, err := os.OpenRoot(procFD(m.to))
		if err != nil {
			return err
		}
		err = root.RemoveAll(m.base)
		root.Close()
		if err != nil {
			return err
		}
		if err := m.copy(); err != nil {
			return err
		}
	}
	return nil
}

// move copies the entry base of one folder to another that doesn't have it,
// like cp -a: owners, modes, ACLs and other extended attributes, times, holes
// and names that are the same file.
type move struct {
	base     string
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
	return m.entry(m.from, m.to, m.base)
}

// appDataStep is called before each entry is copied, with its path, and once
// its folder exists, with a slash at the end. Tests attack from it.
var appDataStep = func(string) {}

// entry copies the entry of from that p ends in to the same name in to.
func (m *move) entry(from, to *os.File, p string) error {
	name := path.Base(p)
	appDataStep(p)
	in, err := openAt(from, name, unix.O_PATH, 0)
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
	out, err := openAt(to, name, unix.O_PATH, 0)
	if err != nil {
		return err
	}
	defer out.Close()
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
	if err := unix.Mkdirat(int(to.Fd()), path.Base(p), 0o700); err != nil {
		return failed("mkdir", p, err)
	}
	appDataStep(p + "/")
	out, err := openAt(to, path.Base(p), unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer out.Close()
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

func regular(in *os.File, st *unix.Stat_t, to *os.File, p string) error {
	src, err := os.Open(procFD(in))
	if err != nil {
		return failed("open", p, err)
	}
	defer src.Close()
	// O_EXCL: whatever was put there meanwhile, a link included, is an error.
	out, err := openAt(to, path.Base(p), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o600)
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
	for _, n := range parts[:len(parts)-1] {
		next, err := openAt(at, n, unix.O_PATH|unix.O_DIRECTORY, 0)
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

// openAt opens an entry of dir and never follows a link.
func openAt(dir *os.File, name string, flags int, mode uint32) (*os.File, error) {
	for {
		fd, err := unix.Openat(int(dir.Fd()), name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, failed("open", name, err)
		}
		return os.NewFile(uintptr(fd), name), nil
	}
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
