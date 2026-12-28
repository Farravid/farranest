package agent

import (
	"io/fs"
	"path/filepath"
	"syscall"
)

func rootRunner() ResticRunner { return runTransient }

func freeBytes(p string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(p, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * st.Bsize, nil
}

// pathBytes is what a copy of p takes: the copy keeps holes and hard links, so
// a sparse file counts what it holds and a file with two names once.
func pathBytes(p string) int64 {
	var n int64
	linked := map[[2]uint64]bool{}
	filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		i, err := d.Info()
		if err != nil {
			return nil
		}
		s := i.Sys().(*syscall.Stat_t)
		if s.Nlink > 1 {
			k := [2]uint64{uint64(s.Dev), s.Ino}
			if linked[k] {
				return nil
			}
			linked[k] = true
		}
		// The smaller of the two: the blocks of a small file are rounded up.
		n += min(i.Size(), s.Blocks*512)
		return nil
	})
	return n
}
