package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func put(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func content(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return "missing"
	}
	return string(b)
}

// attack runs f once, when AppData gets to step.
func attack(t *testing.T, step string, f func()) {
	t.Helper()
	done := false
	appDataStep = func(p string) {
		if p == step && !done {
			done = true
			f()
		}
	}
	t.Cleanup(func() {
		appDataStep = func(string) {}
		if !done {
			t.Errorf("never got to %s", step)
		}
	})
}

// dataFixture: data/db/sub/f and data/conf, copied, and a folder outside
// (etc) that a container wants root to write in or to read.
func dataFixture(t *testing.T) (data, etc, copied string, restore func() error) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, etc, copied = filepath.Join(base, "data"), filepath.Join(base, "etc"), filepath.Join(base, "copy")
	put(t, filepath.Join(data, "db", "sub", "f"), "v1")
	put(t, filepath.Join(data, "conf"), "v1")
	put(t, filepath.Join(etc, "f"), "etc")
	var out bytes.Buffer
	paths := []string{filepath.Join(data, "conf"), filepath.Join(data, "db")}
	if err := AppData(append([]string{"copy", copied}, paths...), &out); err != nil {
		t.Fatal(err)
	}
	var was whereWas
	if err := json.Unmarshal(out.Bytes(), &was); err != nil || len(was.Parents) != 2 || was.Parents[0] != data || len(was.Mounts) != 2 {
		t.Fatalf("where it was: %q %v", out.String(), err)
	}
	return data, etc, copied, func() error {
		return AppData([]string{"restore", copied, data, paths[0], was.Mounts[0], data, paths[1], was.Mounts[1]}, nil)
	}
}

// A container still running plants a link where root is about to write.
func TestAppDataRestoreSwaps(t *testing.T) {
	for _, tc := range []struct{ name, step, swap string }{
		{"file", "conf", "conf"},              // after the old one was deleted
		{"folder", "db/", "db"},               // once root emptied it
		{"folder in use", "db/sub/f", "db"},   // while root fills it
		{"inner folder", "db/sub/", "db/sub"}, // the same, deeper
		{"inner file", "db/sub/f", "db/sub/f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, etc, _, restore := dataFixture(t)
			target := etc
			if tc.name == "file" || tc.name == "inner file" {
				target = filepath.Join(etc, "new")
			}
			attack(t, tc.step, func() {
				at := filepath.Join(data, tc.swap)
				os.Rename(at, at+".moved")
				if err := os.Symlink(target, at); err != nil {
					t.Fatal(err)
				}
			})
			err := restore()
			if ents, _ := os.ReadDir(etc); len(ents) != 1 || content(filepath.Join(etc, "f")) != "etc" {
				t.Errorf("root wrote through the link: %v", ents)
			}
			if tc.step != "db/sub/f" || tc.swap == "db/sub/f" {
				if err == nil {
					t.Error("the restore said it went well")
				}
			}
		})
	}
}

// What a container puts where root is about to create something is not written
// into: it may be a hard link, or a file the container keeps open.
func TestAppDataRestoreRefusesWhatIsAlreadyThere(t *testing.T) {
	for _, tc := range []struct{ step, plant string }{{"db/", "db/sub/f"}, {"db/sub/f", "db/sub/f"}} {
		data, _, _, restore := dataFixture(t)
		attack(t, tc.step, func() { put(t, filepath.Join(data, tc.plant), "x") })
		if err := restore(); err == nil {
			t.Errorf("%s: restored over what it did not create", tc.plant)
		}
		if got := content(filepath.Join(data, tc.plant)); got != "x" {
			t.Errorf("%s: wrote %q", tc.plant, got)
		}
		if got := content(filepath.Join(data, "db", "sub", "f")); got == "v1" {
			t.Errorf("%s: went on", tc.plant)
		}
	}
}

// A folder may give what is made in it an ACL that says neither 0700 nor 0600.
// It is still put back, and closed to the others while it is filled.
func TestAppDataRestoreUnderAnotherMode(t *testing.T) {
	data, _, copied, restore := dataFixture(t)
	if err := syscall.Mkfifo(filepath.Join(copied+data, "db", "pipe"), 0o640); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(data, "db", "sub")
	appDataStep = func(p string) {
		switch p {
		case "db/sub/", "db/pipe/":
			os.Chmod(filepath.Join(data, strings.TrimSuffix(p, "/")), 0o555)
		case "db/sub/f":
			if st, err := os.Stat(sub); err != nil || st.Mode().Perm() != 0o700 {
				t.Errorf("open while it is filled: %v %v", st.Mode(), err)
			}
		}
	}
	t.Cleanup(func() { appDataStep = func(string) {} })
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if got := content(filepath.Join(sub, "f")); got != "v1" {
		t.Errorf("put back %q", got)
	}
}

// A restore that this filesystem would not let finish is refused before
// anything is deleted.
func TestAppDataRestoreRehearses(t *testing.T) {
	for _, now := range []string{"folder", "nothing"} {
		data, _, _, restore := dataFixture(t)
		db := filepath.Join(data, "db")
		at := "db/.farranest-restore"
		if now == "nothing" {
			os.RemoveAll(db)
			at = ".farranest-restore"
		}
		put(t, filepath.Join(data, "conf"), "v2")
		attack(t, at+"/", func() { put(t, filepath.Join(data, at, "x"), "x") })
		if err := restore(); !errors.Is(err, errNotOurs) || !strings.Contains(err.Error(), filepath.Join(data, at)) {
			t.Errorf("%s: %v", now, err)
		}
		if now == "folder" && content(filepath.Join(db, "sub", "f")) != "v1" || content(filepath.Join(data, "conf")) != "v2" {
			t.Errorf("%s: something was already deleted", now)
		}
	}
	data, _, _, restore := dataFixture(t)
	os.MkdirAll(filepath.Join(data, "db", ".farranest-restore"), 0o700) // of one cut short
	if err := restore(); err != nil {
		t.Error(err)
	}
	if ents, _ := os.ReadDir(data); len(ents) != 2 {
		t.Errorf("left behind: %v", ents)
	}
}

// The folder or the FIFO root has just made is swapped for one of the
// container's, which would keep writing in it or gain the owner of another file.
func TestAppDataRestoreRefusesWhatItDidNotMake(t *testing.T) {
	chmod := func(p string, mode os.FileMode) {
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		step string
		swap func(at string)
	}{
		"folder with something": {"db/sub/", func(at string) { put(t, filepath.Join(at, "mine"), "x"); chmod(at, 0o700) }},
		"FIFO for a file":       {"db/pipe/", func(at string) { put(t, at, "x") }},
		"FIFO with two names":   {"db/pipe/", func(at string) { syscall.Mkfifo(at, 0o600); os.Link(at, at+"2") }},
	} {
		t.Run(name, func(t *testing.T) {
			data, _, copied, restore := dataFixture(t)
			if err := syscall.Mkfifo(filepath.Join(copied+data, "db", "pipe"), 0o600); err != nil {
				t.Fatal(err)
			}
			at := filepath.Join(data, strings.TrimSuffix(tc.step, "/"))
			attack(t, tc.step, func() {
				if err := os.Rename(at, at+".moved"); err != nil {
					t.Fatal(err)
				}
				tc.swap(at)
			})
			if err := restore(); !errors.Is(err, errNotOurs) || !strings.Contains(err.Error(), at) {
				t.Errorf("restored into it: %v", err)
			}
		})
	}
}

// A folder that is gone, or that is now a file or a link, is made again.
func TestAppDataRestoreMakesTheFolderAgain(t *testing.T) {
	for _, now := range []string{"nothing", "file", "link"} {
		data, etc, _, restore := dataFixture(t)
		db := filepath.Join(data, "db")
		if err := os.RemoveAll(db); err != nil {
			t.Fatal(err)
		}
		switch now {
		case "file":
			put(t, db, "x")
		case "link":
			if err := os.Symlink(etc, db); err != nil {
				t.Fatal(err)
			}
		}
		if err := restore(); err != nil {
			t.Errorf("%s: %v", now, err)
		}
		if got := content(filepath.Join(db, "sub", "f")); got != "v1" || content(filepath.Join(etc, "f")) != "etc" {
			t.Errorf("%s: %q", now, got)
		}
	}
}

// The copy of a link would hold no data. One that an older agent made is not
// given as put back.
func TestAppDataRefusesALink(t *testing.T) {
	data, etc, copied, restore := dataFixture(t)
	link := filepath.Join(data, "link")
	if err := os.Symlink(etc, link); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"check", "copy"} {
		err := AppData([]string{cmd, copied + "2", link}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), link+" is a link to "+etc) {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	db := filepath.Join(copied+data, "db")
	os.RemoveAll(db)
	os.Symlink(etc, db)
	put(t, filepath.Join(data, "conf"), "v2")
	if err := restore(); err == nil || !strings.Contains(err.Error(), "only holds a link") {
		t.Errorf("restore: %v", err)
	}
	if got := content(filepath.Join(data, "conf")); got != "v2" {
		t.Errorf("something was already changed: %q", got)
	}
}

func TestMountProblem(t *testing.T) {
	mounts := []string{"/", "/srv/app/db", "/srv/app/db2/photos", "/srv/app/conf"}
	for _, tc := range []struct {
		p      string
		folder bool
		ok     bool
	}{
		{"/srv/app/db", true, true}, {"/srv/app/conf", false, false}, {"/srv/app/db2", true, false},
		{"/srv/app", true, false}, {"/srv/app/other", true, true}, {"/srv/app/file", false, true},
	} {
		if err := mountProblem(tc.p, tc.folder, mounts); (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.p, err)
		}
	}
	if got := mountEscapes.Replace(`/srv/my\040app\134x`); got != `/srv/my app\x` {
		t.Errorf("unescaped %q", got)
	}
}

// asRoot says whether this is the process that runs the test: it runs the test
// again as root in a mount namespace of its own,
// in a user namespace when the tests don't run as root. Where neither can be
// had it is skipped, except in the CI step that is there to run it.
func asRoot(t *testing.T) bool {
	t.Helper()
	if os.Getenv("FARRANEST_TEST_NS") != "" {
		return true
	}
	args := []string{"--mount"}
	if os.Geteuid() != 0 {
		args = append(args, "--user", "--map-auto", "--map-root-user")
	}
	if out, err := exec.Command("unshare", append(args, "true")...).CombinedOutput(); err != nil {
		if os.Getenv("FARRANEST_TEST_ROOT") != "" {
			t.Fatalf("no namespaces: %v %s", err, out)
		}
		t.Skipf("no namespaces here: %v %s", err, out)
	}
	cmd := exec.Command("unshare", append(args, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")...)
	cmd.Env = append(os.Environ(), "FARRANEST_TEST_NS=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("as root: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Fatalf("as root it did not run:\n%s", out)
	}
	return false
}

// Each app writes as its own user: the copy and the data put back keep every
// owner, that of a link included.
func TestAppDataKeepsOwners(t *testing.T) {
	if !asRoot(t) {
		return
	}
	base := t.TempDir()
	db := filepath.Join(base, "data", "db")
	put(t, filepath.Join(db, "sub", "f"), "v1")
	put(t, filepath.Join(db, "suid"), "v1")
	os.Symlink("sub/f", filepath.Join(db, "link"))
	syscall.Mkfifo(filepath.Join(db, "pipe"), 0o640)
	owners := map[string][2]int{"": {70, 71}, "sub": {999, 1000}, "sub/f": {1001, 33}, "suid": {1002, 5}, "link": {34, 35}, "pipe": {6, 7}}
	for p, o := range owners {
		if err := os.Lchown(filepath.Join(db, p), o[0], o[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(db, "suid"), 0o755|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	check := func(when, dir string) {
		t.Helper()
		for p, o := range owners {
			var st unix.Stat_t
			if err := unix.Lstat(filepath.Join(dir, p), &st); err != nil || int(st.Uid) != o[0] || int(st.Gid) != o[1] {
				t.Errorf("%s: %q is of %d:%d, want %v (%v)", when, p, st.Uid, st.Gid, o, err)
			}
			if p == "suid" && st.Mode&0o7777 != 0o4755 {
				t.Errorf("%s: %q has mode %o", when, p, st.Mode)
			}
		}
	}
	copied := filepath.Join(base, "copy")
	if err := AppData([]string{"copy", copied, db}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	check("copied", copied+db)
	// While it is filled no container gets in, not even the one that owns it.
	attack(t, "db/", func() {
		var st unix.Stat_t
		if err := unix.Stat(db, &st); err != nil || st.Uid != 0 || st.Mode&0o777 != 0o700 {
			t.Errorf("open while it is filled: %d %o %v", st.Uid, st.Mode, err)
		}
	})
	if err := AppData([]string{"restore", copied, filepath.Dir(db), db, ""}, nil); err != nil {
		t.Fatal(err)
	}
	check("put back", db)
	// Its folder made by another user, though it looks the same.
	attack(t, "db/sub/", func() {
		sub := filepath.Join(db, "sub")
		os.Rename(sub, sub+".moved")
		os.Mkdir(sub, 0o700)
		os.Chown(sub, 1000, 1000)
	})
	restore := func() error { return AppData([]string{"restore", copied, filepath.Dir(db), db, ""}, nil) }
	if err := restore(); !errors.Is(err, errNotOurs) {
		t.Errorf("restored into another user's folder: %v", err)
	}
	// Where whoever creates a file may not show as its owner, that proves nothing.
	var fs unix.Statfs_t
	if err := unix.Statfs(db, &fs); err != nil {
		t.Fatal(err)
	}
	defer func(was []uint32) { noOwners = was }(noOwners)
	noOwners = append(noOwners[:len(noOwners):len(noOwners)], uint32(fs.Type))
	attack(t, "db/sub/", func() { os.Chown(filepath.Join(db, "sub"), 1000, 1000) })
	if err := restore(); err != nil {
		t.Errorf("on a filesystem without owners: %v", err)
	}
	check("put back without owners", db)

	// Where root can't give files to others, as in a share that squashes it, the
	// restore could not finish: it does not start.
	if err := os.Lchown(db, 0, 0); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(db, "new"), "kept")
	runtime.LockOSThread() // and never unlocked: the thread ends with the test
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if err := unix.Capget(&hdr, &caps[0]); err != nil {
		t.Fatal(err)
	}
	caps[0].Effective &^= 1 << unix.CAP_CHOWN
	if err := unix.Capset(&hdr, &caps[0]); err != nil {
		t.Fatal(err)
	}
	if err := restore(); !errors.Is(err, unix.EPERM) {
		t.Errorf("restored without the owners: %v", err)
	}
	if got := content(filepath.Join(db, "new")); got != "kept" {
		t.Errorf("the data was deleted before finding out: %q", got)
	}
}

func TestAppDataMountPoints(t *testing.T) {
	if !asRoot(t) {
		return
	}
	mount := func(at string) {
		t.Helper()
		if err := unix.Mount("tmpfs", at, "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unix.Unmount(at, unix.MNT_DETACH) })
	}
	base := t.TempDir()
	db := filepath.Join(base, "my data", "db")
	copied := filepath.Join(base, "copy")
	os.MkdirAll(db, 0o755)
	mount(db)
	put(t, filepath.Join(db, "sub", "f"), "v1")
	if err := AppData([]string{"copy", copied, db}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(db, "sub", "f"), "v2")
	put(t, filepath.Join(db, "new"), "v2")
	restore := func() error { return AppData([]string{"restore", copied, filepath.Dir(db), db, ""}, nil) }
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	var in, out unix.Stat_t
	unix.Stat(db, &in)
	unix.Stat(filepath.Dir(db), &out)
	if in.Dev == out.Dev || content(filepath.Join(db, "sub", "f")) != "v1" || content(filepath.Join(db, "new")) != "missing" {
		t.Errorf("not put back in what is mounted")
	}

	// Read-only, what is there can't be deleted.
	if err := unix.Mount("", db, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
		t.Fatal(err)
	}
	for cmd, err := range map[string]error{"restore": restore(), "check": AppData([]string{"check", copied + "2", db}, nil)} {
		if err == nil || !strings.Contains(err.Error(), db+" is read-only") {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	if err := unix.Mount("", db, "", unix.MS_REMOUNT, ""); err != nil {
		t.Fatal(err)
	}

	// A file mounted on its own: it can be neither deleted nor filled again.
	conf := filepath.Join(base, "my data", "conf")
	put(t, conf, "v1")
	if err := AppData([]string{"copy", copied, conf}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	over := filepath.Join(base, "over")
	put(t, over, "v2")
	if err := unix.Mount(over, conf, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Unmount(conf, unix.MNT_DETACH) })
	if err := AppData([]string{"restore", copied, filepath.Dir(conf), conf, ""}, nil); err == nil || !strings.Contains(err.Error(), "is a mount point and not a folder") {
		t.Errorf("a file mounted on its own: %v", err)
	}
	if content(conf) != "v2" {
		t.Error("the mounted file was changed")
	}

	// A volume of the NFS kind. In a /var/lib of this test's own.
	mount("/var/lib")
	vol := "/var/lib/docker/volumes/app_db/_data"
	os.MkdirAll(vol, 0o755)
	if err := AppData([]string{"check", copied + "2", vol}, nil); err != nil {
		t.Errorf("a plain volume: %v", err)
	}
	if err := AppData([]string{"copy", copied, vol}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	mount(vol)
	put(t, filepath.Join(vol, "f"), "v2")
	if err := AppData([]string{"restore", copied, filepath.Dir(vol), vol, ""}, nil); err == nil || !strings.Contains(err.Error(), "mounts from elsewhere") || content(filepath.Join(vol, "f")) != "v2" {
		t.Errorf("restored over a volume mounted from elsewhere: %v", err)
	}
	if err := AppData([]string{"check", copied + "2", vol}, nil); err == nil || !strings.Contains(err.Error(), "mounts from elsewhere") {
		t.Errorf("a volume mounted from elsewhere: %v", err)
	}

	// Something mounted inside: nothing is touched, and it is not copied.
	put(t, filepath.Join(db, "sub", "f"), "v3")
	inner := filepath.Join(db, "photos")
	os.Mkdir(inner, 0o755)
	mount(inner)
	put(t, filepath.Join(inner, "p"), "v3")
	for cmd, err := range map[string]error{"restore": restore(), "check": AppData([]string{"check", copied + "2", db}, nil), "copy": AppData([]string{"copy", copied + "2", db}, &bytes.Buffer{})} {
		if err == nil || !strings.Contains(err.Error(), inner+" is mounted inside "+db) {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	if content(filepath.Join(db, "sub", "f")) != "v3" || content(filepath.Join(inner, "p")) != "v3" {
		t.Error("the restore had already deleted something")
	}
}

// The disk with the data was not mounted when it was copied, so the copy holds
// the empty folder under it: putting it back would empty the disk.
func TestAppDataMountChanges(t *testing.T) {
	if !asRoot(t) {
		return
	}
	base := t.TempDir()
	disk := filepath.Join(base, "disk")
	copied := filepath.Join(base, "copy")
	mount := func(t *testing.T, at string) {
		t.Helper()
		if err := unix.Mount("tmpfs", at, "tmpfs", 0, ""); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unix.Unmount(at, unix.MNT_DETACH) })
	}
	// The data is the disk, or a folder in it that Docker made while it was away.
	for _, db := range []string{disk, filepath.Join(disk, "app", "db")} {
		t.Run(filepath.Base(db), func(t *testing.T) {
			os.RemoveAll(copied)
			os.MkdirAll(db, 0o755)
			var out bytes.Buffer
			if err := AppData([]string{"copy", copied, db}, &out); err != nil {
				t.Fatal(err)
			}
			var was whereWas
			if err := json.Unmarshal(out.Bytes(), &was); err != nil {
				t.Fatal(err)
			}
			restore := func(under string) error {
				return AppData([]string{"restore", copied, was.Parents[0], db, under}, nil)
			}
			if err := restore(was.Mounts[0]); err != nil {
				t.Fatalf("nothing changed: %v", err)
			}

			// Mounted between the check and the emptying.
			os.Chmod(db, 0o751)
			attack(t, filepath.Base(db), func() { mount(t, disk) })
			if err := restore(was.Mounts[0]); err == nil || !strings.Contains(err.Error(), "while its data was being put back") {
				t.Errorf("mounted meanwhile: %v", err)
			}
			unix.Unmount(disk, unix.MNT_DETACH)
			if st, err := os.Stat(db); err != nil || st.Mode().Perm() != 0o751 {
				t.Errorf("left closed: %v %v", st, err)
			}
			attack(t, filepath.Base(db), func() { mount(t, disk) })
			if err := AppData([]string{"copy", copied + "2", db}, &bytes.Buffer{}); err == nil {
				t.Error("copied while its disk was being mounted")
			}
			unix.Unmount(disk, unix.MNT_DETACH)

			mount(t, disk)
			put(t, filepath.Join(db, "f"), "all there is")
			if err := restore(was.Mounts[0]); err == nil || !strings.Contains(err.Error(), "was on the disk mounted at") {
				t.Errorf("restored over the disk: %v", err)
			}
			if content(filepath.Join(db, "f")) != "all there is" {
				t.Error("the disk was emptied")
			}
			// The empty copy of an older agent, which doesn't say where it was.
			if err := restore(""); err == nil || !strings.Contains(err.Error(), "doesn't say which disk") {
				t.Errorf("an empty copy over data: %v", err)
			}
			if content(filepath.Join(db, "f")) != "all there is" {
				t.Error("the disk was emptied by an older copy")
			}
			// With data in it, or over an empty folder, it is put back as before.
			put(t, filepath.Join(copied+db, "f"), "copied")
			if err := restore(""); err != nil || content(filepath.Join(db, "f")) != "copied" {
				t.Errorf("a copy of an older agent: %v", err)
			}
			os.Remove(filepath.Join(copied+db, "f"))
			os.Remove(filepath.Join(db, "f"))
			if err := restore(""); err != nil {
				t.Errorf("empty over empty: %v", err)
			}
		})
	}
}

// systemd's automount and autofs list their mount point while the disk is away.
func TestParseMountsAutofs(t *testing.T) {
	const root = "22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n"
	const auto = "40 22 0:35 / /mnt/my\\040disk rw,relatime shared:2 - autofs systemd-1 rw,fd=51\n"
	const disk = "41 40 8:17 / /mnt/my\\040disk rw,relatime shared:3 - ext4 /dev/sdb1 rw\n"
	for _, tc := range []struct{ info, under string }{
		{root + auto, "/"},
		{root + auto + disk, "/mnt/my disk"},
	} {
		all, disks := parseMounts(tc.info)
		if got := mountOf("/mnt/my disk/db", disks); got != tc.under {
			t.Errorf("under %q, want %q", got, tc.under)
		}
		// It can't be deleted, with the disk or without it.
		if mountProblem("/mnt", true, all) == nil {
			t.Errorf("a mount point inside went unnoticed: %q", all)
		}
	}
}

// A folder that can't be changed inside the data, like a read-only btrfs
// subvolume: the restore would stop halfway.
func TestAppDataImmutableFolder(t *testing.T) {
	data, _, copied, restore := dataFixture(t)
	db := filepath.Join(data, "db")
	sub, err := os.Open(filepath.Join(db, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sub.Close() })
	const immutable = 0x10
	flags := func(v int) error { return unix.IoctlSetPointerInt(int(sub.Fd()), unix.FS_IOC_SETFLAGS, v) }
	if err := flags(immutable); err != nil {
		if os.Getenv("FARRANEST_TEST_ROOT") != "" {
			t.Fatal(err)
		}
		t.Skipf("only root can make it: %v", err)
	}
	t.Cleanup(func() {
		if err := flags(0); err != nil {
			t.Error(err)
		}
	})
	put(t, filepath.Join(data, "conf"), "v2")
	for cmd, err := range map[string]error{"restore": restore(), "check": AppData([]string{"check", copied + "2", db}, nil)} {
		if err == nil || !strings.Contains(err.Error(), "db/sub is read-only") {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	if content(filepath.Join(data, "conf")) != "v2" {
		t.Error("something was already changed")
	}
}

// A container still running swaps a folder being copied for a link: what it
// leads to must not end in the copy, where the container gets it at a restore.
func TestAppDataCopySwaps(t *testing.T) {
	for _, tc := range []struct{ name, step string }{
		{"before it is opened", "db/sub"}, {"after it was opened", "db/sub/f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, etc, _, _ := dataFixture(t)
			again := filepath.Join(filepath.Dir(data), "copy2")
			attack(t, tc.step, func() {
				os.Rename(filepath.Join(data, "db", "sub"), filepath.Join(data, "moved"))
				if err := os.Symlink(etc, filepath.Join(data, "db", "sub")); err != nil {
					t.Fatal(err)
				}
			})
			if err := AppData([]string{"copy", again, filepath.Join(data, "db")}, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			at := filepath.Join(again+data, "db", "sub")
			if tc.step == "db/sub" {
				if l, err := os.Readlink(at); err != nil || l != etc {
					t.Errorf("a link is copied as a link: %q %v", l, err)
				}
			} else if got := content(filepath.Join(at, "f")); got != "v1" {
				t.Errorf("copied %q", got)
			}
		})
	}
}

// Every path is checked before any is changed.
func TestAppDataRestoreChecksEveryPathFirst(t *testing.T) {
	for _, bad := range []string{"moved", "missing"} {
		data, etc, copied, restore := dataFixture(t)
		put(t, filepath.Join(data, "conf"), "v2")
		run := restore
		if bad == "missing" {
			if err := os.RemoveAll(filepath.Join(copied+data, "db")); err != nil {
				t.Fatal(err)
			}
		} else {
			run = func() error {
				return AppData([]string{"restore", copied, data, filepath.Join(data, "conf"), "", etc, filepath.Join(data, "db"), ""}, nil)
			}
		}
		if err := run(); err == nil {
			t.Errorf("%s: restored", bad)
		}
		if got := content(filepath.Join(data, "conf")); got != "v2" {
			t.Errorf("%s: the first path was already changed: %q", bad, got)
		}
	}
}

// What cp -a keeps is kept, there and back.
func TestAppDataKeepsWhatCpDoes(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(base, "data", "db")
	put(t, filepath.Join(src, "a"), "same file")
	put(t, filepath.Join(src, "d", "exec"), "#!/bin/sh")
	put(t, filepath.Join(src, "line\nbreak ${HOME} $x"), "name")
	put(t, filepath.Join(src, "empty"), "")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Link(filepath.Join(src, "a"), filepath.Join(src, "d", "b")))
	must(os.Symlink("../nowhere", filepath.Join(src, "d", "link")))
	must(syscall.Mkfifo(filepath.Join(src, "fifo"), 0o622))
	must(os.Chmod(filepath.Join(src, "fifo"), 0o622))
	must(os.Chmod(filepath.Join(src, "d", "exec"), 0o755|os.ModeSetuid))
	sparse, err := os.Create(filepath.Join(src, "sparse"))
	must(err)
	_, err = sparse.WriteAt([]byte("middle"), 32<<20)
	must(err)
	must(sparse.Truncate(64 << 20))
	must(sparse.Close())
	attrsWork := unix.Setxattr(filepath.Join(src, "a"), "user.note", []byte("kept"), 0) == nil
	acls := exec.Command("setfacl", "-m", "u:12345:r", filepath.Join(src, "empty")).Run() == nil &&
		exec.Command("setfacl", "-d", "-m", "u:12345:rwx", filepath.Join(src, "d")).Run() == nil
	old := []unix.Timespec{{Sec: 1e9, Nsec: 5}, {Sec: 1e9, Nsec: 7}}
	for _, p := range []string{"d/link", "d/exec", "d", "sparse", "fifo", ""} {
		must(unix.UtimesNanoAt(unix.AT_FDCWD, filepath.Join(src, p), old, unix.AT_SYMLINK_NOFOLLOW))
	}
	must(os.Chmod(filepath.Join(src, "d"), 0o550))
	t.Cleanup(func() {
		filepath.Walk(base, func(p string, i os.FileInfo, _ error) error {
			if i != nil && i.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	describe := func() string {
		var b strings.Builder
		inos := map[uint64]string{}
		must(filepath.Walk(src, func(p string, _ os.FileInfo, err error) error {
			must(err)
			var st unix.Stat_t
			must(unix.Lstat(p, &st))
			link, _ := os.Readlink(p)
			body := ""
			if st.Mode&unix.S_IFMT == unix.S_IFREG {
				body = sum([]byte(content(p)))
			}
			if inos[st.Ino] == "" {
				inos[st.Ino] = p
			}
			fmt.Fprintf(&b, "%q %o %d:%d %d %d.%d %s %s first=%q", p, st.Mode, st.Uid, st.Gid, st.Nlink, st.Mtim.Sec, st.Mtim.Nsec, link, body, inos[st.Ino])
			if st.Mode&unix.S_IFMT != unix.S_IFLNK {
				f, err := os.OpenFile(p, unix.O_PATH, 0)
				must(err)
				a, err := attrs(f)
				must(err)
				f.Close()
				fmt.Fprintf(&b, " %q", a)
			}
			b.WriteString("\n")
			return nil
		}))
		return b.String()
	}
	before := describe()
	if attrsWork && !strings.Contains(before, "kept") || acls && !strings.Contains(before, "posix_acl") {
		t.Fatalf("the fixture lost its attributes:\n%s", before)
	}
	copied := filepath.Join(base, "copy")
	must(AppData([]string{"copy", copied, src}, &bytes.Buffer{}))
	must(os.Chmod(filepath.Join(src, "d"), 0o750)) // so a person who isn't root can delete it
	if acls {
		// The folder now gives an ACL to what is created in it.
		must(exec.Command("setfacl", "-d", "-m", "u:54321:rwx", filepath.Dir(src)).Run())
	}
	must(AppData([]string{"restore", copied, filepath.Dir(src), src, ""}, nil))
	if after := describe(); after != before {
		t.Errorf("before\n%s\nafter\n%s", before, after)
	}
	var st unix.Stat_t
	must(unix.Stat(filepath.Join(src, "sparse"), &st))
	if st.Blocks*512 > 8<<20 {
		t.Errorf("the holes were filled: %d bytes", st.Blocks*512)
	}
}
