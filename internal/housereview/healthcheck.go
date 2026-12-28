package housereview

import (
	"context"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

// checkTakes is how long after its start a check's request may be in the log.
const checkTakes = 10 * time.Second

// ownLine says whether a line of a log is of the container's own healthcheck,
// which passes with that answer: it is what whoever wrote it expects.
type ownLine func(line string) bool

func notOwn(string) bool { return false }

var (
	// checkURL is an address of the container itself in the command of its
	// healthcheck, and its path.
	checkURL    = regexp.MustCompile(`(?i)(?:localhost|127\.[0-9]+\.[0-9]+\.[0-9]+|\[::1\]|0\.0\.0\.0)(?::[^\s/"'` + "`" + `]+)?(/[^\s"'` + "`" + `;|&)?#]*)?`)
	keyedStatus = regexp.MustCompile(`(?i)status(?:_?code)?["'\\]*\s*[:=]\s*["'\\]*([1-5][0-9][0-9])\b`)
	httpStatus  = regexp.MustCompile(`HTTP/[0-9.]+["'\\]*\s+([1-5][0-9][0-9])\b`)
	bareStatus  = regexp.MustCompile(`^[1-5][0-9][0-9]$`)
	address     = regexp.MustCompile(`[0-9]+(?:\.[0-9]+){3}|[0-9A-Fa-f]*:[0-9A-Fa-f:.]+`)
)

// ownLines tells the lines of c's healthcheck by what is known of it: a 4xx to
// the path it asks for, from the container itself, when its last checks passed
// and each left such a line. Anything that can't be told counts as an error.
func (s *Service) ownLines(ctx context.Context, c fleet.ContainerView, read reader) ownLine {
	if c.Health == nil {
		return notOwn
	}
	paths := sync.OnceValue(func() map[string]bool { return s.expected(ctx, c.ID, read) })
	return func(line string) bool {
		return refused(line) && fromItself(line) && asksFor(line, paths())
	}
}

// expected are the paths whose 4xx the healthcheck of a container takes as good.
func (s *Service) expected(ctx context.Context, container string, read reader) map[string]bool {
	h, err := s.Health(ctx, container)
	if err != nil || h == nil || h.Status != "healthy" || len(h.Checks) == 0 {
		return nil
	}
	var starts []time.Time
	for _, k := range h.Checks {
		at, err := time.Parse(time.RFC3339Nano, k.At)
		if err != nil || k.ExitCode != 0 {
			return nil
		}
		starts = append(starts, at)
	}
	out := map[string]bool{}
	for _, m := range checkURL.FindAllStringSubmatch(h.Test, -1) {
		path := m[1]
		if path == "" {
			path = "/"
		}
		l, err := read(agentproto.LookLogsArgs{Since: starts[0].UnixMilli(), Text: path, Lines: readLines})
		if err != nil {
			return nil
		}
		all := true
		for _, at := range starts {
			left := false
			for _, x := range l.Lines {
				after := time.UnixMilli(x.T).Sub(at.Truncate(time.Millisecond))
				left = left || after >= 0 && after < checkTakes && refused(x.Line) && fromItself(x.Line) && asksFor(x.Line, map[string]bool{path: true})
			}
			all = all && left
		}
		if all {
			out[path] = true
		}
	}
	return out
}

func words(line string) []string {
	return strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(" \t\"'`\\,;|=()[]{}", r) })
}

// refused says whether a line tells of an HTTP answer 4xx and of no 5xx.
func refused(line string) bool {
	var codes []string
	for _, re := range []*regexp.Regexp{keyedStatus, httpStatus} {
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			codes = append(codes, m[1])
		}
	}
	if len(codes) == 0 {
		// Any number of three digits may be the status: all must agree.
		for _, w := range words(line) {
			if bareStatus.MatchString(w) {
				codes = append(codes, w)
			}
		}
	}
	for _, c := range codes {
		if c[0] != '4' {
			return false
		}
	}
	return len(codes) > 0
}

// fromItself says whether the only addresses of a line are the container's own.
func fromItself(line string) bool {
	own := false
	for _, s := range address.FindAllString(line, -1) {
		a, err := netip.ParseAddr(s)
		if err != nil {
			continue // a time, or a port
		}
		switch a = a.Unmap(); {
		case a.IsLoopback():
			own = true
		case !a.IsUnspecified():
			return false
		}
	}
	return own
}

func asksFor(line string, paths map[string]bool) bool {
	if len(paths) == 0 {
		return false
	}
	for _, w := range words(line) {
		if _, rest, ok := strings.Cut(w, "://"); ok {
			_, path, _ := strings.Cut(rest, "/")
			w = "/" + path
		}
		if w, _, _ = strings.Cut(w, "?"); paths[w] {
			return true
		}
	}
	return false
}
