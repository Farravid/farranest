package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	var parents []string
	if err := json.Unmarshal(out.Bytes(), &parents); err != nil || len(parents) != 2 || parents[0] != data {
		t.Fatalf("parents %q %v", out.String(), err)
	}
	return data, etc, copied, func() error {
		return AppData([]string{"restore", copied, data, paths[0], data, paths[1]}, nil)
	}
}

// A container still running plants a link where root is about to write.
func TestAppDataRestoreSwaps(t *testing.T) {
	for _, tc := range []struct{ name, step, swap string }{
		{"file", "conf", "conf"},              // after the old one was deleted
		{"folder", "db", "db"},                // the same with a folder
		{"new folder", "db/", "db"},           // once root made it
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
	for _, tc := range []struct{ step, plant string }{{"db", "db/mine"}, {"db/sub/f", "db/sub/f"}} {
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
				return AppData([]string{"restore", copied, data, filepath.Join(data, "conf"), etc, filepath.Join(data, "db")}, nil)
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
	must(AppData([]string{"restore", copied, filepath.Dir(src), src}, nil))
	if after := describe(); after != before {
		t.Errorf("before\n%s\nafter\n%s", before, after)
	}
	var st unix.Stat_t
	must(unix.Stat(filepath.Join(src, "sparse"), &st))
	if st.Blocks*512 > 8<<20 {
		t.Errorf("the holes were filled: %d bytes", st.Blocks*512)
	}
}
