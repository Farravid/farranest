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
	"strings"
	"syscall"
	"time"

	"github.com/farravid/farranest/internal/outbound"
)

const (
	protocol = "2025-06-18"
	dialTime = 5 * time.Second
	// maxBody is what one answer may weigh, already decompressed.
	maxBody  = 1 << 20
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
}

// public: an address of the internet. The home, the machine itself and private
// networks such as a VPN (100.64.0.0/10) are not.
func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

// atHome: the person typed the address of something on their own network.
func atHome(ctx context.Context, host string) bool {
	if outbound.IsLocal(host) {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if !public(a) {
			return true
		}
	}
	return false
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
			if err != nil || public(ap.Addr()) == s.Home {
				return errNetwork
			}
			return nil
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
	body := &capped{r: resp.Body, left: maxBody}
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
			Tools      []rawTool `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}
		if json.Unmarshal(raw, &page) != nil {
			return nil, errProtocol
		}
		for _, t := range page.Tools {
			if t.Name == "" || len(t.Name) > 128 || seen[t.Name] {
				continue
			}
			seen[t.Name] = true
			if out = append(out, t.definition()); len(out) > maxTools {
				return nil, fmt.Errorf("it has more than %d tools", maxTools)
			}
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	return out, nil
}

// call runs one tool and returns its text.
func (s *session) call(ctx context.Context, name string, args map[string]any) (text string, failed bool, err error) {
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
	for _, c := range r.Content {
		switch {
		case c.Text != "":
			parts = append(parts, c.Text)
		case c.Resource.Text != "":
			parts = append(parts, c.Resource.Text)
		case c.Type != "text":
			parts = append(parts, "(something that is not text was left out)")
		}
	}
	if len(parts) == 0 && len(r.Structured) > 0 {
		parts = append(parts, string(r.Structured))
	}
	return visible(strings.Join(parts, "\n")), r.IsError, nil
}
