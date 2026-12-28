package agent

import (
	"encoding/binary"

	"github.com/farravid/farranest/internal/agentproto"
)

// pageFiles adds up a list of SYSTEM_PAGEFILE_INFORMATION, one per page file:
// NextEntryOffset, TotalSize and TotalInUse, both in pages, and fields that
// don't matter here.
func pageFiles(b []byte, pageSize uint64) agentproto.Mem {
	var total, used uint64
	for len(b) >= 16 {
		total += uint64(binary.LittleEndian.Uint32(b[4:])) * pageSize
		used += uint64(binary.LittleEndian.Uint32(b[8:])) * pageSize
		next := binary.LittleEndian.Uint32(b)
		if next == 0 || uint64(next) > uint64(len(b)) {
			break
		}
		b = b[next:]
	}
	if total == 0 {
		return agentproto.Mem{}
	}
	return agentproto.Mem{UsedBytes: used, TotalBytes: total, Pct: f64(100 * float64(used) / float64(total))}
}
