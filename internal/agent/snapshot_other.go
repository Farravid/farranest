//go:build !linux

package agent

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// rootRunner: the copies run as a one-off systemd unit, Linux only.
func rootRunner() ResticRunner { return nil }

func freeBytes(string) (int64, error) { return 0, errors.New("Linux only") }

func AppData([]string, io.Writer) error { return errors.New("Linux only") }

func openedAt(f *os.File, real string) bool {
	at, err := os.Lstat(real)
	if err != nil {
		return false
	}
	st, err := f.Stat()
	return err == nil && os.SameFile(at, st)
}

func pathBytes(p string) int64 {
	var n int64
	filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}
