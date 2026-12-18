//go:build linux

package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// EgressWatcher samples which processes hold connections to public addresses.
// It needs CAP_SYS_PTRACE (read other users' /proc/<pid>/fd and ns/net) and
// CAP_DAC_READ_SEARCH, which the agent's unit already grants; without them it
// still sees the agent's own processes and nothing else.
type EgressWatcher struct {
	Proc  string        // default /proc
	Every time.Duration // default 15 s
	acc   egressAcc
}

func NewEgressWatcher() *EgressWatcher { return &EgressWatcher{} }

func (w *EgressWatcher) Run(ctx context.Context) {
	every := w.Every
	if every <= 0 {
		every = 15 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		w.acc.add(time.Now(), w.sample())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Take returns what was seen since the previous call (nil before the first sample).
func (w *EgressWatcher) Take() *agentproto.Egress { return w.acc.take() }

func (w *EgressWatcher) proc() string {
	if w.Proc != "" {
		return w.Proc
	}
	return "/proc"
}

// sample: group processes by network namespace, read each namespace's socket
// tables once, and only for namespaces with a public connection walk the
// processes' descriptors to find who owns each socket.
func (w *EgressWatcher) sample() map[owner][]sock {
	root := w.proc()
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	byNS := map[string][]string{}
	for _, e := range ents {
		pid := e.Name()
		if pid[0] < '0' || pid[0] > '9' {
			continue
		}
		ns, err := os.Readlink(filepath.Join(root, pid, "ns", "net"))
		if err != nil {
			continue
		}
		byNS[ns] = append(byNS[ns], pid)
	}
	out := map[owner][]sock{}
	for _, pids := range byNS {
		socks := map[string]sock{}
		for _, pid := range pids {
			ok := false
			for _, p := range []struct{ file, proto string }{{"tcp", "tcp"}, {"tcp6", "tcp"}, {"udp", "udp"}, {"udp6", "udp"}} {
				b, err := os.ReadFile(filepath.Join(root, pid, "net", p.file))
				if err != nil {
					continue
				}
				ok = true
				for _, s := range parseProcNet(string(b), p.proto) {
					socks[s.inode] = s
				}
			}
			if ok {
				break // one process is enough to read the namespace's tables
			}
		}
		if len(socks) == 0 {
			continue
		}
		for _, pid := range pids {
			fds, err := os.ReadDir(filepath.Join(root, pid, "fd"))
			if err != nil {
				continue
			}
			var o *owner
			for _, fd := range fds {
				l, err := os.Readlink(filepath.Join(root, pid, "fd", fd.Name()))
				if err != nil || !strings.HasPrefix(l, "socket:[") {
					continue
				}
				s, hit := socks[strings.TrimSuffix(strings.TrimPrefix(l, "socket:["), "]")]
				if !hit {
					continue
				}
				if o == nil {
					o = w.ownerOfPid(root, pid)
				}
				out[*o] = append(out[*o], s)
			}
		}
	}
	return out
}

func (w *EgressWatcher) ownerOfPid(root, pid string) *owner {
	cg, _ := os.ReadFile(filepath.Join(root, pid, "cgroup"))
	c, u := ownerOf(string(cg))
	o := &owner{container: c, unit: u}
	if c == "" && u == "" {
		comm, _ := os.ReadFile(filepath.Join(root, pid, "comm"))
		o.process = strings.TrimSpace(string(comm))
	}
	return o
}
