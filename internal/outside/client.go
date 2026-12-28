package outside

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/farravid/farranest/internal/outbound"
)

const (
	protocol = "2025-06-18"
	dialTime = 5 * time.Second
	// maxBody is what one answer may weigh, already decompressed.
	maxBody = 1 << 20
	// maxList is what all the pages of a list of tools may weigh together.
	maxList  = 2 << 20
	maxPages = 10
)

// callTime covers a whole exchange: hello, list and call. The tests shorten it.
var callTime = 20 * time.Second

var (
	errTooBig   = errors.New("its answer is too big")
	errMoved    = errors.New("it redirects to another address, and Farranest does not follow it")
	errNetwork  = errors.New("its name now points to another network: check the address and save it again")
	errProtocol = errors.New("it does not answer like an MCP server")
)

// saysError is an error in the server's own words, so it is outside text.
type saysError struct{ text string }

func (e *saysError) Error() string { return "it answered with an error" }

type secret struct {
	Token   string            `json:"token,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// session is one conversation with a server. Each call opens its own, so that
// the definition checked against the approved one is the one of that call.
type session struct {
	out     *outbound.Registry
	http    *http.Client
	server  Server
	secret  secret
	id      string
	started bool
	next    int
	room    int // what the answers may still weigh
}

// special are addresses that are neither of the internet nor of the home: some
// carry an IPv4 inside (NAT64, 6to4, Teredo), which may be one of the house.
var special = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001::/32"), netip.MustParsePrefix("fec0::/10"),
}

var vpn = netip.MustParsePrefix("100.64.0.0/10")

// public: an address of the internet.
func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !homeAddr(ip) && !slices.ContainsFunc(special, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// homeAddr: an address of a private network, such as the home or a VPN. The
// machine itself and link-local, where clouds keep their metadata, are not.
func homeAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsPrivate() || vpn.Contains(ip)
}

// itself: the person wrote the address of this same machine, as it is.
func itself(host string) bool {
	ip, err := netip.ParseAddr(host)
	return strings.EqualFold(host, "localhost") || err == nil && ip.Unmap().IsLoopback()
}

// lookup resolves a name. The tests change it.
var lookup = net.DefaultResolver.LookupNetIP

// atHome: the person typed the address of something on their own network. A
// name with one address outside it is not.
func atHome(ctx context.Context, host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if itself(host) {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return homeAddr(ip)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	addrs, err := lookup(ctx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return outbound.LocalName(host) // it may be off; each connection checks its address
	}
	return !slices.ContainsFunc(addrs, func(a netip.Addr) bool { return !homeAddr(a) })
}

func newSession(out *outbound.Registry, s Server, sec secret) *session {
	c := out.NewClient(nil, callTime)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return errMoved }
	tr := c.Transport.(*http.Transport)
	tr.MaxResponseHeaderBytes = 64 << 10
	tr.DisableKeepAlives = false
	d := &net.Dialer{Timeout: dialTime}
	u, _ := url.Parse(s.URL)
	proxied := false
	if tr.Proxy != nil && u != nil {
		p, err := tr.Proxy(&http.Request{URL: u})
		proxied = p != nil && err == nil
	}
	if !proxied {
		// The name is resolved again on every connection: a server of the
		// internet that starts pointing at the house would get Farranest to
		// call something in it.
		d.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			ip := ap.Addr()
			if err == nil && (!s.Home && public(ip) || s.Home && (homeAddr(ip) || ip.Unmap().IsLoopback() && itself(u.Hostname()))) {
				return nil
			}
			return errNetwork
		}
	}
	tr.DialContext = d.DialContext
	return &session{out: out, http: c, server: s, secret: sec}
}

func (s *session) close() {
	if s.id != "" {
		ctx, cancel := context.WithTimeout(context.Background(), dialTime)
		go func() {
			defer cancel()
			if req, err := s.request(ctx, "DELETE", nil); err == nil {
				if resp, err := s.out.DoWith(ctx, s.http, s.server.dest(), !s.server.Home, req); err == nil {
					resp.Body.Close()
				}
			}
			s.http.CloseIdleConnections()
		}()
		return
	}
	s.http.CloseIdleConnections()
}

func (s *session) request(ctx context.Context, method string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.server.URL, bytes.NewReader(body))
	if err != nil {
		return nil, errProtocol
	}
	for k, v := range s.secret.Headers {
		req.Header.Set(k, v)
	}
	if s.secret.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.secret.Token)
	}
	req.Header.Set("User-Agent", "Farranest")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if s.started {
		req.Header.Set("MCP-Protocol-Version", protocol)
	}
	if s.id != "" {
		req.Header.Set("Mcp-Session-Id", s.id)
	}
	return req, nil
}

type rpcAnswer struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// rpc sends one message and waits for its answer. With no id it is a
// notification, which has none.
func (s *session) rpc(ctx context.Context, method string, params any, notify bool) (json.RawMessage, error) {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	id := ""
	if !notify {
		s.next++
		msg["id"], id = s.next, fmt.Sprint(s.next)
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	req, err := s.request(ctx, "POST", b)
	if err != nil {
		return nil, err
	}
	resp, err := s.out.DoWith(ctx, s.http, s.server.dest(), !s.server.Home, req)
	if err != nil {
		return nil, plainErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("it answered with HTTP %d", resp.StatusCode)
	}
	if notify {
		return nil, nil
	}
	if v := resp.Header.Get("Mcp-Session-Id"); method == "initialize" && len(v) <= 1024 {
		s.id = v
	}
	size := min(maxBody, s.room)
	body := &capped{r: resp.Body, left: size}
	defer func() { s.room -= size - body.left }()
	var a rpcAnswer
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		a, err = fromStream(body, id)
	} else {
		var raw []byte
		if raw, err = io.ReadAll(body); err == nil && (json.Unmarshal(raw, &a) != nil || string(a.ID) != id) {
			err = errProtocol
		}
	}
	if err != nil {
		return nil, plainErr(err)
	}
	if a.Error != nil {
		return nil, &saysError{a.Error.Message}
	}
	if a.Result == nil {
		return nil, errProtocol
	}
	return a.Result, nil
}

// capped fails instead of cutting: half an answer is not an answer.
type capped struct {
	r    io.Reader
	left int
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, errTooBig
	}
	n, err := c.r.Read(p[:min(len(p), c.left+1)])
	if c.left -= n; c.left < 0 {
		return 0, errTooBig
	}
	return n, err
}

// fromStream reads events until the answer to id. Whatever else the server
// asks for on the way (sampling, elicitation) gets nothing.
func fromStream(r io.Reader, id string) (rpcAnswer, error) {
	br := bufio.NewReader(r)
	var data strings.Builder
	for {
		line, err := br.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			data.WriteString(strings.TrimPrefix(v, " ") + "\n")
		}
		if (line == "" || err != nil) && data.Len() > 0 {
			var a rpcAnswer
			if json.Unmarshal([]byte(data.String()), &a) == nil && string(a.ID) == id && (a.Result != nil || a.Error != nil) {
				return a, nil
			}
			data.Reset()
		}
		if errors.Is(err, io.EOF) {
			return rpcAnswer{}, errProtocol
		}
		if err != nil {
			return rpcAnswer{}, err
		}
	}
}

// plainErr says what failed without the address, which may carry a key in its path.
func plainErr(err error) error {
	for _, known := range []error{errTooBig, errMoved, errNetwork, errProtocol, outbound.ErrAirgap} {
		if errors.Is(err, known) {
			return known
		}
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() {
		return errors.New("it did not answer in time")
	}
	return errors.New("it could not be reached")
}

func (s *session) start(ctx context.Context) error {
	s.room = maxBody
	_, err := s.rpc(ctx, "initialize", map[string]any{"protocolVersion": protocol, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "Farranest", "version": "1"}}, false)
	if err != nil {
		return err
	}
	s.started = true
	_, err = s.rpc(ctx, "notifications/initialized", nil, true)
	return err
}

// list returns the server's tools as Farranest keeps them. The second tool
// with the same name is left out.
func (s *session) list(ctx context.Context) ([]Definition, error) {
	var out []Definition
	seen := map[string]bool{}
	cursor := ""
	s.room = maxList
	count := 0
	for range maxPages {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		raw, err := s.rpc(ctx, "tools/list", params, false)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools      json.RawMessage `json:"tools"`
			NextCursor string          `json:"nextCursor"`
		}
		if json.Unmarshal(raw, &page) != nil {
			return nil, errProtocol
		}
		// One by one: a page of empty tools takes far more once decoded.
		dec := json.NewDecoder(bytes.NewReader(page.Tools))
		if t, err := dec.Token(); err != nil || t != json.Delim('[') {
			return nil, errProtocol
		}
		for dec.More() {
			if count++; count > maxTools {
				return nil, fmt.Errorf("it has more than %d tools", maxTools)
			}
			var t rawTool
			if dec.Decode(&t) != nil {
				return nil, errProtocol
			}
			// Cleaning a name would make it another tool's.
			if t.Name == "" || len(t.Name) > 128 || seen[t.Name] || visible(t.Name) != t.Name || strings.ContainsAny(t.Name, "\n\t") {
				continue
			}
			seen[t.Name] = true
			out = append(out, t.definition())
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	return out, nil
}

// call runs one tool and returns its text.
func (s *session) call(ctx context.Context, name string, args map[string]any) (text string, failed bool, err error) {
	s.room = maxBody
	raw, err := s.rpc(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, false)
	if err != nil {
		return "", false, err
	}
	var r struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Resource struct {
				Text string `json:"text"`
			} `json:"resource"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return "", false, errProtocol
	}
	var parts []string
	other := false
	for _, c := range r.Content {
		switch {
		case c.Text != "":
			parts = append(parts, c.Text)
		case c.Resource.Text != "":
			parts = append(parts, c.Resource.Text)
		case c.Type != "text":
			other = true
		}
	}
	if other {
		parts = append(parts, "(something that is not text was left out)")
	}
	if len(parts) == 0 && len(r.Structured) > 0 {
		parts = append(parts, string(r.Structured))
	}
	return visible(strings.Join(parts, "\n")), r.IsError, nil
}
