package scanner

import (
	"context"
	"net"
	"sync"
	"time"
)

// sweepARP sends a request to every target and collects the replies until
// wait has passed since the last request. recv returns an error when nothing
// arrives for a short while (the socket's receive timeout).
func sweepARP(ctx context.Context, recv func([]byte) (int, error), send func(net.IP), targets []net.IP, wait time.Duration) map[string]Hit {
	want := map[string]bool{}
	for _, t := range targets {
		want[t.String()] = true
	}
	// sent, last and finished are written while sending and read by the
	// receiver at the same time.
	var mu sync.Mutex
	sent := map[string]time.Time{}
	last, finished := time.Now(), false
	listening := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return !finished || time.Since(last) < wait
	}
	hits := map[string]Hit{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 1500)
		for listening() && ctx.Err() == nil {
			n, err := recv(buf)
			if err != nil {
				continue
			}
			ip, mac, err := ParseARPReply(buf[:n])
			if err != nil || !want[ip.String()] {
				continue
			}
			if _, ok := hits[ip.String()]; ok {
				continue
			}
			h := Hit{MAC: mac.String()}
			mu.Lock()
			t, ok := sent[ip.String()]
			mu.Unlock()
			if ok {
				h.RTT = time.Since(t)
			}
			hits[ip.String()] = h
		}
	}()
	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}
		mu.Lock()
		sent[t.String()], last = time.Now(), time.Now()
		mu.Unlock()
		send(t)
		time.Sleep(time.Millisecond) // ~1000 requests/s: gentle on small switches and Wi-Fi
	}
	mu.Lock()
	finished = true
	mu.Unlock()
	<-done
	return hits
}
