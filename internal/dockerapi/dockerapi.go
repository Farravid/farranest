// Package dockerapi is a minimal read-only Docker Engine API client used
// through the socket proxy (tcp://socket-proxy:2375) or a unix socket.
package dockerapi

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type Client struct {
	mu   sync.RWMutex
	base string
	hc   *http.Client
}

func New(endpoint string) *Client {
	c := &Client{}
	c.SetEndpoint(endpoint)
	return c
}

func (c *Client) SetEndpoint(endpoint string) {
	tr := &http.Transport{MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}
	base := endpoint
	switch {
	case strings.HasPrefix(endpoint, "unix://"):
		path := strings.TrimPrefix(endpoint, "unix://")
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}
		base = "http://docker"
	case strings.HasPrefix(endpoint, "tcp://"):
		base = "http://" + strings.TrimPrefix(endpoint, "tcp://")
	}
	c.mu.Lock()
	c.base = strings.TrimRight(base, "/")
	c.hc = &http.Client{Transport: tr, Timeout: 10 * time.Second}
	c.mu.Unlock()
}

func (c *Client) Get(ctx context.Context, path string, out any) error {
	c.mu.RLock()
	base, hc := c.base, c.hc
	c.mu.RUnlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("docker %s: %d %s", path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type Port struct {
	IP          string `json:"IP"`
	PrivatePort int    `json:"PrivatePort"`
	PublicPort  int    `json:"PublicPort"`
	Type        string `json:"Type"`
}

type Container struct {
	ID         string            `json:"Id"`
	Names      []string          `json:"Names"`
	Image      string            `json:"Image"`
	ImageID    string            `json:"ImageID"`
	State      string            `json:"State"`
	Labels     map[string]string `json:"Labels"`
	Ports      []Port            `json:"Ports"`
	HostConfig struct {
		NetworkMode string `json:"NetworkMode"` // "container:<id>" in another's network
	} `json:"HostConfig"`
}

func (c *Client) Containers(ctx context.Context) ([]Container, error) {
	var out []Container
	err := c.Get(ctx, "/containers/json", &out)
	return out, err
}

type Inspect struct {
	Name         string `json:"Name"`
	Created      string `json:"Created"`
	RestartCount int    `json:"RestartCount"`
	State        struct {
		Status     string `json:"Status"` // created, running, paused, restarting, removing, exited, dead
		Running    bool   `json:"Running"`
		Restarting bool   `json:"Restarting"`
		OOMKilled  bool   `json:"OOMKilled"`
		Dead       bool   `json:"Dead"`
		ExitCode   int    `json:"ExitCode"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
		Health     *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	// Phase 7 (homelab map).
	HostConfig struct {
		NetworkMode string   `json:"NetworkMode"`
		ExtraHosts  []string `json:"ExtraHosts"` // "name:address" or "name=address"
	} `json:"HostConfig"`
	Config struct {
		Image        string              `json:"Image"`
		Env          []string            `json:"Env"`
		ExposedPorts map[string]struct{} `json:"ExposedPorts"`
	} `json:"Config"`
	NetworkSettings struct {
		Networks map[string]EndpointSettings `json:"Networks"`
	} `json:"NetworkSettings"`
}

type EndpointSettings struct {
	NetworkID   string   `json:"NetworkID"`
	IPAddress   string   `json:"IPAddress"`
	IPPrefixLen int      `json:"IPPrefixLen"`
	Gateway     string   `json:"Gateway"`
	Aliases     []string `json:"Aliases"`
	DNSNames    []string `json:"DNSNames"`
}

// Network is one entry of GET /networks.
type Network struct {
	Name   string `json:"Name"`
	ID     string `json:"Id"`
	Driver string `json:"Driver"`
	IPAM   struct {
		Config []struct {
			Subnet string `json:"Subnet"`
		} `json:"Config"`
	} `json:"IPAM"`
}

// Networks lists Docker networks (the socket proxy needs NETWORKS=1).
func (c *Client) Networks(ctx context.Context) ([]Network, error) {
	var out []Network
	err := c.Get(ctx, "/networks", &out)
	return out, err
}

// ImageDigests is an image's RepoDigests ("repo@sha256:…"): the registry
// digest it was pulled as. Locally built images have none.
func (c *Client) ImageDigests(ctx context.Context, imageID string) ([]string, error) {
	var out struct {
		RepoDigests []string `json:"RepoDigests"`
	}
	if err := c.Get(ctx, "/images/"+url.PathEscape(imageID)+"/json", &out); err != nil {
		return nil, err
	}
	return out.RepoDigests, nil
}

func (c *Client) Inspect(ctx context.Context, name string) (*Inspect, error) {
	var out Inspect
	if err := c.Get(ctx, "/containers/"+name+"/json", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Logs returns the last n lines of stdout and stderr. The linuxserver proxy
// needs ALLOW_LOGS=1 for GET /containers/{id}/logs (CONTAINERS=1 is not enough).
func (c *Client) Logs(ctx context.Context, name string, n int) ([]string, error) {
	c.mu.RLock()
	base, hc := c.base, c.hc
	c.mu.RUnlock()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/containers/%s/logs?stdout=1&stderr=1&timestamps=0&tail=%d", base, url.PathEscape(name), n), nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("docker logs: %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return SplitLogs(raw), nil
}

// SplitLogs decodes Docker's multiplexed log stream (8-byte frame headers when
// the container has no TTY) or plain text, into lines.
func SplitLogs(raw []byte) []string {
	var text strings.Builder
	for len(raw) >= 8 && (raw[0] == 1 || raw[0] == 2) && raw[1] == 0 && raw[2] == 0 && raw[3] == 0 {
		size := int(binary.BigEndian.Uint32(raw[4:8]))
		if 8+size > len(raw) {
			size = len(raw) - 8
		}
		text.Write(raw[8 : 8+size])
		raw = raw[8+size:]
	}
	text.Write(raw)
	lines := strings.Split(strings.TrimRight(text.String(), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return []string{}
	}
	return lines
}

// --- phase 2: every container, stats, actions and followed logs ---

func (c *Client) client() (string, *http.Client) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.base, c.hc
}

// ContainersAll lists running and stopped containers.
func (c *Client) ContainersAll(ctx context.Context) ([]Container, error) {
	var out []Container
	err := c.Get(ctx, "/containers/json?all=1", &out)
	return out, err
}

type Stats struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs  int    `json:"online_cpus"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
}

// Stats reads one sample without streaming (one-shot skips the second
// sample Docker would otherwise wait a second for; CPU % is computed by the
// caller from two consecutive samples).
func (c *Client) Stats(ctx context.Context, id string) (*Stats, error) {
	var out Stats
	if err := c.Get(ctx, "/containers/"+url.PathEscape(id)+"/stats?stream=false&one-shot=true", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ErrNoAnswer: the order was sent and Docker's answer did not come, so it may have
// been done. The hub also looks for this text in what an agent answers.
var ErrNoAnswer = errors.New("no answer from Docker")

// send posts an order.
func send(hc *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := hc.Do(req)
	var op *net.OpError
	if err != nil && !(errors.As(err, &op) && op.Op == "dial") {
		return nil, fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	// The socket proxy answers these when Docker does not.
	if err == nil && (resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout) {
		resp.Body.Close()
		return nil, fmt.Errorf("%w: %s", ErrNoAnswer, resp.Status)
	}
	return resp, err
}

// Action posts start, stop or restart. Only these three exist here, and the
// ops socket proxy refuses every other POST anyway.
func (c *Client) Action(ctx context.Context, id, action string) error {
	switch action {
	case "start", "stop", "restart":
	default:
		return fmt.Errorf("docker: action not allowed %q", action)
	}
	base, _ := c.client()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/containers/"+url.PathEscape(id)+"/"+action+"?t=20", nil)
	if err != nil {
		return err
	}
	hc := &http.Client{Transport: c.transport(), Timeout: 90 * time.Second}
	resp, err := send(hc, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// 304: already in the requested state.
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("docker %s: %d %s", action, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func (c *Client) transport() http.RoundTripper {
	_, hc := c.client()
	return hc.Transport
}

// Follow streams log lines (stdout and stderr) until ctx ends. tail lines are
// sent first; since is unix seconds (0: no limit).
func (c *Client) Follow(ctx context.Context, id string, tail int, since int64, fn func(t time.Time, stream, line string)) error {
	base, _ := c.client()
	u := fmt.Sprintf("%s/containers/%s/logs?stdout=1&stderr=1&timestamps=1&follow=1&tail=%d", base, url.PathEscape(id), tail)
	if since > 0 {
		u += fmt.Sprintf("&since=%d", since)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	hc := &http.Client{Transport: c.transport()} // no timeout: the stream stays open
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("docker logs: %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return ReadLogStream(resp.Body, fn)
}

// ReadLogStream decodes a followed log stream: multiplexed 8-byte frames
// (no TTY) or plain text (TTY), with RFC 3339 timestamps at the start of
// each line.
func ReadLogStream(r io.Reader, fn func(t time.Time, stream, line string)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	head, err := br.Peek(8)
	muxed := err == nil && (head[0] == 1 || head[0] == 2) && head[1] == 0 && head[2] == 0 && head[3] == 0
	emit := func(stream, text string) {
		for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			ts, rest, ok := strings.Cut(line, " ")
			t, perr := time.Parse(time.RFC3339Nano, ts)
			if !ok || perr != nil {
				t, rest = time.Now(), line
			}
			fn(t, stream, rest)
		}
	}
	if !muxed {
		for {
			line, err := br.ReadString('\n')
			if line != "" {
				emit("stdout", line)
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return err
			}
		}
	}
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		size := binary.BigEndian.Uint32(hdr[4:8])
		if size > 1<<20 {
			return errors.New("docker logs: trama demasiado grande")
		}
		buf := make([]byte, size)
		if _, err := io.ReadFull(br, buf); err != nil {
			return err
		}
		stream := "stdout"
		if hdr[0] == 2 {
			stream = "stderr"
		}
		emit(stream, string(buf))
	}
}

// Tail returns the last n lines with their timestamps and stream, without
// following.
func (c *Client) Tail(ctx context.Context, id string, n int, fn func(t time.Time, stream, line string)) error {
	base, hc := c.client()
	u := fmt.Sprintf("%s/containers/%s/logs?stdout=1&stderr=1&timestamps=1&tail=%d", base, url.PathEscape(id), n)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("docker logs: %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return ReadLogStream(io.LimitReader(resp.Body, 8<<20), fn)
}

// Search passes the log lines between since and until (zero: no limit), oldest
// first, to fn. Docker counts tail from the end of the log, before looking at
// until. It reports whether the log was longer than maxBytes and was cut.
func (c *Client) Search(ctx context.Context, id string, since, until time.Time, tail int, maxBytes int64, fn func(t time.Time, stream, line string)) (cut bool, err error) {
	base, _ := c.client()
	u := fmt.Sprintf("%s/containers/%s/logs?stdout=1&stderr=1&timestamps=1&tail=%d", base, url.PathEscape(id), tail)
	if !since.IsZero() {
		u += fmt.Sprintf("&since=%d", since.Unix())
	}
	if !until.IsZero() {
		u += fmt.Sprintf("&until=%d", until.Unix()+1)
	}
	resp, err := c.stream(ctx, u)
	if err != nil {
		return false, err
	}
	defer resp.Close()
	lim := &io.LimitedReader{R: resp, N: maxBytes}
	err = ReadLogStream(lim, fn)
	if lim.N <= 0 {
		return true, nil // the last line is half a line
	}
	return false, err
}

// stream opens a GET whose answer may take longer than the client's timeout: ctx ends it.
func (c *Client) stream(ctx context.Context, u string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Transport: c.transport()}).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, &StatusError{resp.StatusCode, strings.TrimSpace(string(b))}
	}
	return resp.Body, nil
}

// StatusError is Docker, or the socket proxy, refusing a request.
type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string { return fmt.Sprintf("docker: %d %s", e.Code, e.Body) }

// Event is one entry of GET /events about a container.
type Event struct {
	Action string `json:"Action"`
	Time   int64  `json:"time"` // unix seconds
	Actor  struct {
		Attributes map[string]string `json:"Attributes"`
	} `json:"Actor"`
}

// Events lists what happened to a container between since and until, or with
// no id, everything that happened in the host. Docker
// keeps only the last few hundred events of the whole host. The socket proxy
// needs EVENTS=1 (the default of the usual ones).
func (c *Client) Events(ctx context.Context, id string, since, until time.Time, fn func(Event)) error {
	base, _ := c.client()
	f, _ := json.Marshal(map[string][]string{"type": {"container"}, "container": {id},
		"event": {"create", "start", "restart", "stop", "die", "kill", "oom", "pause", "unpause", "update", "rename", "health_status"}})
	if id == "" {
		f = []byte("{}")
	}
	body, err := c.stream(ctx, fmt.Sprintf("%s/events?since=%d&until=%d&filters=%s", base, since.Unix(), until.Unix(), url.QueryEscape(string(f))))
	if err != nil {
		return err
	}
	defer body.Close()
	dec := json.NewDecoder(io.LimitReader(body, 4<<20))
	for {
		var e Event
		if err := dec.Decode(&e); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return err
		}
		fn(e)
	}
}

// PruneResult is what a prune freed.
type PruneResult struct {
	What           string   `json:"what"`
	Deleted        []string `json:"deleted"`
	SpaceReclaimed uint64   `json:"spaceReclaimed"`
}

// Prune removes unused images (only dangling ones: no tag points at them) or
// the build cache, through the prune socket proxy. Volumes are never pruned:
// that loses data with no way back.
func (c *Client) Prune(ctx context.Context, what string) (*PruneResult, error) {
	var path string
	switch what {
	case "images":
		path = "/images/prune?filters=" + url.QueryEscape(`{"dangling":["true"]}`)
	case "builder":
		path = "/build/prune"
	default:
		return nil, errors.New("docker: only 'images' or 'builder' can be pruned")
	}
	base, _ := c.client()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, nil)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Transport: c.transport(), Timeout: 10 * time.Minute}
	resp, err := send(hc, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("docker prune: %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var raw struct {
		ImagesDeleted []struct {
			Deleted  string `json:"Deleted"`
			Untagged string `json:"Untagged"`
		} `json:"ImagesDeleted"`
		CachesDeleted  []string `json:"CachesDeleted"`
		SpaceReclaimed uint64   `json:"SpaceReclaimed"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&raw); err != nil {
		return nil, err
	}
	out := &PruneResult{What: what, SpaceReclaimed: raw.SpaceReclaimed, Deleted: []string{}}
	for _, d := range raw.ImagesDeleted {
		if d.Deleted != "" {
			out.Deleted = append(out.Deleted, d.Deleted)
		}
	}
	out.Deleted = append(out.Deleted, raw.CachesDeleted...)
	return out, nil
}
