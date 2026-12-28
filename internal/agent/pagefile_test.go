package agent

import (
	"encoding/binary"
	"testing"
)

func TestPageFiles(t *testing.T) {
	entry := func(next, total, used uint32) []byte {
		b := make([]byte, 40)
		binary.LittleEndian.PutUint32(b, next)
		binary.LittleEndian.PutUint32(b[4:], total)
		binary.LittleEndian.PutUint32(b[8:], used)
		return b
	}
	m := pageFiles(append(entry(40, 1000, 100), entry(0, 3000, 300)...), 4096)
	if m.TotalBytes != 4000*4096 || m.UsedBytes != 400*4096 || m.Pct == nil || *m.Pct != 10 {
		t.Errorf("two page files: %+v", m)
	}
	if m := pageFiles(nil, 4096); m.TotalBytes != 0 || m.Pct != nil {
		t.Errorf("no page file: %+v", m)
	}
}
