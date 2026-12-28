package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// What a copy of the data takes: holes take nothing and a file with two names
// is one file.
func TestPathBytesCountsWhatTheDiskHolds(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "disk.img")
	if err := os.WriteFile(img, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(img, 64<<20); err != nil {
		t.Fatal(err)
	}
	one := filepath.Join(dir, "one")
	if err := os.WriteFile(one, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(one, filepath.Join(dir, "two")); err != nil {
		t.Fatal(err)
	}
	if n := pathBytes(dir); n < 1<<20 || n > 1<<20+64<<10 {
		t.Fatalf("%d bytes", n)
	}
}
