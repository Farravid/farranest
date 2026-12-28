package handsoff

import (
	"strconv"
	"strings"
)

// The routes and the marks read an id with the functions of this file, so a
// change can't reach a resource by a spelling its mark does not know.

// ID reads a numeric id: from 1.
func ID(s string) (int64, bool) {
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id < 1 {
		return 0, false
	}
	return id, true
}

// ParseContainer reads "<machineId>:<name>", or a bare name: a container of the
// local machine, as with machine 0.
func ParseContainer(ref string, local int64) (machine int64, name string) {
	if a, b, ok := strings.Cut(ref, ":"); ok {
		if n, err := strconv.ParseInt(a, 10, 64); err == nil {
			if n == 0 {
				n = local
			}
			return n, b
		}
	}
	return local, ref
}

// Named says whether a runbook's target is this container: its id or its name.
func Named(id, name, target string) bool {
	target = strings.TrimSpace(target)
	return id == target || strings.EqualFold(name, target)
}
