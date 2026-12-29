// Package oui finds a device's maker from its MAC address with the IEEE
// registries (MA-L, MA-M, MA-S) bundled in the binary. It never queries
// anything outside (docs/architecture/network-scanner.md).
package oui

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"sort"
	"strings"
	"sync"
)

//go:embed oui.csv.gz
var packed []byte

// table keeps the decompressed text (~1.7 MB) and, per prefix length, a
// sorted index of (prefix, offset of the vendor name). About 2.4 MB in all,
// decoded once on first use.
type entry struct {
	prefix uint64
	start  uint32
	end    uint32
}

var (
	once  sync.Once
	text  []byte
	index [3][]entry // 0: 36-bit (MA-S), 1: 28-bit (MA-M), 2: 24-bit (MA-L)
)

var bitsFor = [3]int{36, 28, 24}

func load() {
	zr, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return
	}
	text, _ = io.ReadAll(zr)
	for off := 0; off < len(text); {
		nl := bytes.IndexByte(text[off:], '\n')
		if nl < 0 {
			nl = len(text) - off
		}
		line := text[off : off+nl]
		if tab := bytes.IndexByte(line, '\t'); tab > 0 {
			hex := string(line[:tab])
			if p, ok := parseHex(hex); ok {
				e := entry{prefix: p, start: uint32(off + tab + 1), end: uint32(off + nl)}
				switch len(hex) {
				case 9:
					index[0] = append(index[0], e)
				case 7:
					index[1] = append(index[1], e)
				case 6:
					index[2] = append(index[2], e)
				}
			}
		}
		off += nl + 1
	}
	for i := range index {
		sort.Slice(index[i], func(a, b int) bool { return index[i][a].prefix < index[i][b].prefix })
	}
}

func parseHex(s string) (uint64, bool) {
	var v uint64
	for _, c := range s {
		var d uint64
		switch {
		case c >= '0' && c <= '9':
			d = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint64(c-'A') + 10
		default:
			return 0, false
		}
		v = v<<4 | d
	}
	return v, true
}

// macBits returns the 48 bits of a MAC written with :, - or . separators, or none.
func macBits(mac string) (uint64, bool) {
	clean := strings.NewReplacer(":", "", "-", "", ".", "").Replace(strings.TrimSpace(mac))
	if len(clean) != 12 {
		return 0, false
	}
	return parseHex(clean)
}

// Lookup returns the registered vendor for mac, using the longest matching
// prefix (36, then 28, then 24 bits). Random (locally administered) MACs have
// no vendor.
func Lookup(mac string) (string, bool) {
	v, ok := macBits(mac)
	if !ok || v>>40&0x02 != 0 {
		return "", false
	}
	once.Do(load)
	for i, bits := range bitsFor {
		p := v >> (48 - bits)
		list := index[i]
		j := sort.Search(len(list), func(k int) bool { return list[k].prefix >= p })
		if j < len(list) && list[j].prefix == p {
			name := string(text[list[j].start:list[j].end])
			// The IEEE itself (a block it splits, with this part not in the
			// table yet) or an owner that asked not to be listed.
			if name == "IEEE Registration Authority" || name == "Private" {
				return "", false
			}
			return name, true
		}
	}
	return "", false
}

// Random reports whether mac has the locally administered bit set (0x02 of
// the first octet): phones and laptops use such addresses for privacy.
func Random(mac string) bool {
	v, ok := macBits(mac)
	return ok && v>>40&0x02 != 0
}

// Len is how many prefixes are loaded (for diagnostics).
func Len() int {
	once.Do(load)
	return len(index[0]) + len(index[1]) + len(index[2])
}
