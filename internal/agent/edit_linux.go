package agent

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// fileVersion changes with any write to a file, or with another in its place.
func fileVersion(st fs.FileInfo) string {
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	h := sha256.Sum256(fmt.Appendf(nil, "%d %d %d %d.%d %d.%d", s.Dev, s.Ino, s.Size, s.Mtim.Sec, s.Mtim.Nsec, s.Ctim.Sec, s.Ctim.Nsec))
	return fmt.Sprintf("%x", h[:12])
}

// killWhole has the end of its time reach what a command started too: docker
// runs Compose in another process, which would go on with the output open.
func killWhole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

const needsOwner = "the agent can't write %s keeping its owner and permissions, so it does not touch it (see “Changing the apps' files” in the installation page)"

// writable says beforehand what replaceFile would refuse.
func writable(real string) error {
	st, err := os.Lstat(real)
	if err != nil {
		return err
	}
	s, _ := st.Sys().(*syscall.Stat_t)
	if s == nil || s.Nlink > 1 {
		return fmt.Errorf("%s has another name on the disk (a hard link): writing it whole would part them", real)
	}
	if unix.Faccessat(unix.AT_FDCWD, filepath.Dir(real), unix.W_OK|unix.X_OK, unix.AT_EACCESS) != nil {
		return fmt.Errorf(needsOwner, real)
	}
	return nil
}

func tempName(id string) string { return ".farranest-" + id + ".tmp" }

func dropTemp(real, id string) {
	if dir, err := openReal("/", filepath.Dir(real)); err == nil {
		unix.Unlinkat(int(dir.Fd()), tempName(id), 0)
		dir.Close()
	}
}

// replaceFile puts b in place of the file at real in one step: whatever stops
// it, there is always a whole file. The new one has the owner, the permissions
// and the attributes (ACLs) of the old one, or it is not put. No link in the
// path is followed, and the file must still be the one of that version.
func replaceFile(real, id string, b []byte, version string) (err error) {
	dir, err := openReal("/", filepath.Dir(real))
	if err != nil {
		return fmt.Errorf("the folder of %s cannot be opened, or there is a link in its path", real)
	}
	defer dir.Close()
	if err := writable(real); err != nil {
		return err
	}
	name, tmp := filepath.Base(real), tempName(id)
	was, err := openAt(dir, name, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer was.Close()
	unix.Unlinkat(int(dir.Fd()), tmp, 0) // of a write cut short
	f, err := openAt(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf(needsOwner, real)
	}
	defer func() {
		f.Close()
		if err != nil {
			unix.Unlinkat(int(dir.Fd()), tmp, 0)
		}
	}()
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := likeFile(was, f); err != nil {
		return fmt.Errorf(needsOwner, real)
	}
	if err := f.Sync(); err != nil {
		return err
	}
	now, err := openAt(dir, name, unix.O_PATH, 0)
	if err != nil {
		return err
	}
	st, err := now.Stat()
	now.Close()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || fileVersion(st) != version {
		return errEdited
	}
	if err := unix.Renameat(int(dir.Fd()), tmp, int(dir.Fd()), name); err != nil {
		return failed("rename", real, err)
	}
	// The change is done: not reaching the disk yet is no reason to say it is not.
	if d, err := reopen(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// likeFile gives f the owner, the permissions and the attributes of was, and
// checks that it has them.
func likeFile(was, f *os.File) error {
	from, to := int(was.Fd()), int(f.Fd())
	var a, b unix.Stat_t
	if err := unix.Fstat(from, &a); err != nil {
		return err
	}
	// While the file is still the agent's: its owner may change all of this.
	if err := unix.Fchmod(to, a.Mode&0o7777); err != nil {
		return err
	}
	want, err := attributes(from)
	if err != nil {
		return err
	}
	have, err := attributes(to)
	if err != nil {
		return err
	}
	for k := range have { // of the folder's default ACL
		if _, ok := want[k]; !ok {
			unix.Fremovexattr(to, k)
		}
	}
	for k, v := range want {
		if !bytes.Equal(have[k], v) {
			unix.Fsetxattr(to, k, v, 0)
		}
	}
	if err := unix.Fstat(to, &b); err != nil {
		return err
	}
	if a.Uid != b.Uid || a.Gid != b.Gid {
		if err := unix.Fchown(to, int(a.Uid), int(a.Gid)); err != nil {
			return err
		}
	}
	if err := unix.Fstat(to, &b); err != nil {
		return err
	}
	if have, err = attributes(to); err != nil {
		return err
	}
	if a.Uid != b.Uid || a.Gid != b.Gid || a.Mode != b.Mode || len(have) != len(want) {
		return errors.New("it is not the same")
	}
	for k, v := range want {
		if !bytes.Equal(have[k], v) {
			return errors.New("it is not the same")
		}
	}
	return nil
}

func attributes(fd int) (map[string][]byte, error) {
	out := map[string][]byte{}
	n, err := unix.Flistxattr(fd, nil)
	if errors.Is(err, unix.ENOTSUP) || n == 0 && err == nil {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]byte, n+1024)
	if n, err = unix.Flistxattr(fd, names); err != nil {
		return nil, err
	}
	for name := range bytes.SplitSeq(bytes.TrimRight(names[:n], "\x00"), []byte{0}) {
		if len(name) == 0 {
			continue
		}
		v := make([]byte, 64<<10)
		n, err := unix.Fgetxattr(fd, string(name), v)
		if err != nil {
			return nil, err
		}
		out[string(name)] = v[:n]
	}
	return out, nil
}

func (a *Agent) size() machineSize {
	return machineSize{float64(memTotal(a.look.proc())), float64(runtime.NumCPU())}
}
