// Package registry reads tags and manifests from OCI/Docker registries
// (Docker Hub, GHCR, lscr.io, Quay, Codeberg, any v2) with anonymous or
// basic-credential bearer tokens, a cache with ETag revalidation, and
// per-registry backoff when a registry rate-limits (never an alert).
package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

type Options struct {
	HTTP  *http.Client
	Creds func(host string) (user, pass string, ok bool)
	Now   func() time.Time
	Log   *slog.Logger
	// Endpoint maps a registry host to its API base URL (default
	// https://<host>, with docker.io → https://registry-1.docker.io). Tests
	// point it at an httptest server.
	Endpoint func(registry string) string
	// Platform picks the image of an index (default linux/<host arch>).
	Platform func() (os, arch string)
}

const (
	tagsTTL     = 30 * time.Minute
	manifestTTL = 30 * time.Minute
	maxPages    = 50
	maxBody     = 4 << 20
)

// Accept lists every manifest type we understand, indexes first.
var accept = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

type Client struct {
	o Options

	mu       sync.Mutex
	tokens   map[string]token // registry|repo → token
	tags     map[string]*tagsEntry
	byTag    map[string]*manEntry
	byDigest map[string]upd.Manifest
	backoff  map[string]time.Time // registry → retry at
}

type token struct {
	value string
	until time.Time
}

type tagsEntry struct {
	tags  []string
	etag  string
	until time.Time
}

type manEntry struct {
	m     upd.Manifest
	until time.Time
}

func New(o Options) *Client {
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Endpoint == nil {
		o.Endpoint = func(r string) string {
			if r == "docker.io" {
				return "https://registry-1.docker.io"
			}
			return "https://" + r
		}
	}
	if o.Platform == nil {
		o.Platform = func() (string, string) { return "linux", runtime.GOARCH }
	}
	return &Client{o: o, tokens: map[string]token{}, tags: map[string]*tagsEntry{}, byTag: map[string]*manEntry{},
		byDigest: map[string]upd.Manifest{}, backoff: map[string]time.Time{}}
}

// Tags lists every tag of the repository (all pages), cached 30 min and
// revalidated with ETag after that.
func (c *Client) Tags(ctx context.Context, ref upd.ImageRef) ([]string, error) {
	key := ref.Registry + "/" + ref.Repository
	c.mu.Lock()
	e := c.tags[key]
	c.mu.Unlock()
	now := c.o.Now()
	if e != nil && now.Before(e.until) {
		return e.tags, nil
	}
	if err := c.blocked(ref.Registry); err != nil {
		return nil, err
	}
	path := "/v2/" + ref.Repository + "/tags/list?n=1000"
	var all []string
	etag := ""
	for page := 0; page < maxPages && path != ""; page++ {
		hdr := http.Header{}
		if page == 0 && e != nil && e.etag != "" {
			hdr.Set("If-None-Match", e.etag)
		}
		resp, err := c.do(ctx, ref, http.MethodGet, path, hdr)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusNotModified && e != nil {
			resp.Body.Close()
			c.mu.Lock()
			e.until = now.Add(tagsTTL)
			c.mu.Unlock()
			return e.tags, nil
		}
		if resp.StatusCode != http.StatusOK {
			return nil, statusErr(ref.Registry, "tags", resp)
		}
		if page == 0 {
			etag = resp.Header.Get("ETag")
		}
		var body struct {
			Tags []string `json:"tags"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&body)
		next := nextLink(resp.Header.Get("Link"))
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: invalid tag list response: %w", ref.Registry, err)
		}
		all = append(all, body.Tags...)
		path = next
	}
	c.mu.Lock()
	c.tags[key] = &tagsEntry{tags: all, etag: etag, until: now.Add(tagsTTL)}
	c.mu.Unlock()
	return all, nil
}

var linkRe = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="?next"?`)

func nextLink(h string) string {
	m := linkRe.FindStringSubmatch(h)
	if m == nil {
		return ""
	}
	u, err := url.Parse(m[1])
	if err != nil {
		return ""
	}
	return u.RequestURI()
}

// Resolve returns the manifest digest of a tag (or digest) and, from the
// image config of this platform, its creation date and labels. By tag it is
// cached 30 min and then revalidated with a HEAD; by digest, forever.
func (c *Client) Resolve(ctx context.Context, ref upd.ImageRef) (upd.Manifest, error) {
	ident := ref.Tag
	if ref.Digest != "" {
		ident = ref.Digest
		c.mu.Lock()
		m, ok := c.byDigest[ref.Registry+"/"+ref.Repository+"@"+ref.Digest]
		c.mu.Unlock()
		if ok {
			return m, nil
		}
	}
	key := ref.Registry + "/" + ref.Repository + ":" + ident
	now := c.o.Now()
	c.mu.Lock()
	e := c.byTag[key]
	c.mu.Unlock()
	if ref.Digest == "" && e != nil && now.Before(e.until) {
		return e.m, nil
	}
	if err := c.blocked(ref.Registry); err != nil {
		return upd.Manifest{}, err
	}
	if ref.Digest == "" && e != nil {
		// Revalidate: an unchanged digest means an unchanged image.
		resp, err := c.do(ctx, ref, http.MethodHead, "/v2/"+ref.Repository+"/manifests/"+ident, http.Header{"Accept": {accept}})
		if err != nil {
			return upd.Manifest{}, err
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK && resp.Header.Get("Docker-Content-Digest") == e.m.Digest {
			c.mu.Lock()
			e.until = now.Add(manifestTTL)
			c.mu.Unlock()
			return e.m, nil
		}
	}
	m, err := c.fetch(ctx, ref, ident)
	if err != nil {
		return upd.Manifest{}, err
	}
	c.mu.Lock()
	c.byDigest[ref.Registry+"/"+ref.Repository+"@"+m.Digest] = m
	if ref.Digest == "" {
		c.byTag[key] = &manEntry{m: m, until: now.Add(manifestTTL)}
	}
	c.mu.Unlock()
	return m, nil
}

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Platform  *struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		Variant      string `json:"variant"`
	} `json:"platform"`
}

type manifestDoc struct {
	MediaType string       `json:"mediaType"`
	Manifests []descriptor `json:"manifests"`
	Config    *descriptor  `json:"config"`
}

func (c *Client) getManifest(ctx context.Context, ref upd.ImageRef, ident string) (manifestDoc, string, error) {
	resp, err := c.do(ctx, ref, http.MethodGet, "/v2/"+ref.Repository+"/manifests/"+ident, http.Header{"Accept": {accept}})
	if err != nil {
		return manifestDoc{}, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return manifestDoc{}, "", statusErr(ref.Registry, "manifest "+ident, resp)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return manifestDoc{}, "", err
	}
	digest := resp.Header.Get("Docker-Content-Digest")
	if digest == "" {
		sum := sha256.Sum256(b)
		digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	var doc manifestDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return manifestDoc{}, "", fmt.Errorf("%s: invalid manifest: %w", ref.Registry, err)
	}
	if doc.MediaType == "" && resp.Header.Get("Content-Type") != "" {
		doc.MediaType = strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
	}
	return doc, digest, nil
}

func (c *Client) fetch(ctx context.Context, ref upd.ImageRef, ident string) (upd.Manifest, error) {
	doc, digest, err := c.getManifest(ctx, ref, ident)
	if err != nil {
		return upd.Manifest{}, err
	}
	m := upd.Manifest{Digest: digest, Labels: map[string]string{}, Env: map[string]string{}}
	if len(doc.Manifests) > 0 {
		os, arch := c.o.Platform()
		var pick string
		for _, d := range doc.Manifests {
			if d.Platform != nil && d.Platform.OS == os && d.Platform.Architecture == arch {
				pick = d.Digest
				break
			}
		}
		if pick == "" {
			for _, d := range doc.Manifests {
				if d.Platform != nil && d.Platform.OS == "linux" && d.Platform.Architecture == "amd64" {
					pick = d.Digest
					break
				}
			}
		}
		if pick == "" {
			// No usable platform: the digest is still known, date and labels are not.
			return m, nil
		}
		doc, _, err = c.getManifest(ctx, ref, pick)
		if err != nil {
			return upd.Manifest{}, err
		}
	}
	if doc.Config == nil || doc.Config.Digest == "" {
		return m, nil
	}
	resp, err := c.do(ctx, ref, http.MethodGet, "/v2/"+ref.Repository+"/blobs/"+doc.Config.Digest, nil)
	if err != nil {
		return upd.Manifest{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return upd.Manifest{}, statusErr(ref.Registry, "config", resp)
	}
	var cfg struct {
		Created time.Time `json:"created"`
		Config  struct {
			Labels map[string]string `json:"Labels"`
			Env    []string          `json:"Env"`
		} `json:"config"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&cfg); err != nil {
		return upd.Manifest{}, fmt.Errorf("%s: invalid config: %w", ref.Registry, err)
	}
	m.Created = cfg.Created
	for k, v := range cfg.Config.Labels {
		m.Labels[k] = v
	}
	for _, e := range cfg.Config.Env {
		if k, v, ok := strings.Cut(e, "="); ok {
			m.Env[k] = v
		}
	}
	return m, nil
}

// --- transport, auth and rate limits ---

// blocked fails fast, without touching the network, while a registry asked
// to wait. It is checked when an operation starts, so a request that spends
// the last allowed call still finishes the operation it belongs to.
func (c *Client) blocked(registry string) error {
	c.mu.Lock()
	until := c.backoff[registry]
	c.mu.Unlock()
	if c.o.Now().Before(until) {
		return &upd.RateLimitedError{Registry: registry, RetryAfter: until}
	}
	return nil
}

// do sends one request with the cached token, gets a token on a 401
// challenge, and turns a 429 into *upd.RateLimitedError (and a backoff).
func (c *Client) do(ctx context.Context, ref upd.ImageRef, method, path string, hdr http.Header) (*http.Response, error) {
	now := c.o.Now()
	tkKey := ref.Registry + "|" + ref.Repository
	send := func(auth string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, c.o.Endpoint(ref.Registry)+path, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range hdr {
			req.Header[k] = v
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		return c.o.HTTP.Do(req)
	}
	c.mu.Lock()
	tk := c.tokens[tkKey]
	c.mu.Unlock()
	auth := ""
	if tk.value != "" && now.Before(tk.until) {
		auth = tk.value
	}
	resp, err := send(auth)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		chal := resp.Header.Get("WWW-Authenticate")
		resp.Body.Close()
		auth, err = c.authorize(ctx, ref, chal)
		if err != nil {
			return nil, err
		}
		resp, err = send(auth)
		if err != nil {
			return nil, err
		}
	}
	if err := c.checkLimits(ref.Registry, resp); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

func (c *Client) checkLimits(registry string, resp *http.Response) error {
	now := c.o.Now()
	if resp.StatusCode == http.StatusTooManyRequests {
		at := retryAt(resp.Header, now)
		c.setBackoff(registry, at)
		return &upd.RateLimitedError{Registry: registry, RetryAfter: at}
	}
	// Docker Hub: "ratelimit-remaining: 0;w=21600" means the next one is 429.
	if rem := resp.Header.Get("Ratelimit-Remaining"); rem != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(strings.Split(rem, ";")[0])); err == nil && n <= 0 {
			c.setBackoff(registry, retryAt(resp.Header, now))
		}
	}
	return nil
}

func (c *Client) setBackoff(registry string, at time.Time) {
	c.mu.Lock()
	if at.After(c.backoff[registry]) {
		c.backoff[registry] = at
	}
	c.mu.Unlock()
	c.o.Log.Info("registry rate limited; retrying later", "registry", registry, "retryAt", at.Format(time.RFC3339))
}

var windowRe = regexp.MustCompile(`w=(\d+)`)

func retryAt(h http.Header, now time.Time) time.Time {
	if v := h.Get("Retry-After"); v != "" {
		if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && s > 0 {
			return now.Add(time.Duration(s) * time.Second)
		}
		if t, err := http.ParseTime(v); err == nil && t.After(now) {
			return t
		}
	}
	if v := h.Get("Ratelimit-Reset"); v != "" {
		if s, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && s > 0 {
			// Seconds from now, or a Unix time.
			if s > 1_000_000_000 {
				return time.Unix(s, 0)
			}
			return now.Add(time.Duration(s) * time.Second)
		}
	}
	if m := windowRe.FindStringSubmatch(h.Get("Ratelimit-Remaining")); m != nil {
		if s, err := strconv.Atoi(m[1]); err == nil && s > 0 && s <= 86400 {
			return now.Add(time.Duration(s) * time.Second)
		}
	}
	return now.Add(time.Hour)
}

var challengeRe = regexp.MustCompile(`(\w+)="([^"]*)"`)

// authorize answers a WWW-Authenticate challenge: Bearer (token endpoint,
// anonymous or with basic credentials) or Basic with credentials.
func (c *Client) authorize(ctx context.Context, ref upd.ImageRef, chal string) (string, error) {
	user, pass, hasCreds := "", "", false
	if c.o.Creds != nil {
		user, pass, hasCreds = c.o.Creds(ref.Registry)
	}
	scheme := strings.ToLower(strings.TrimSpace(strings.SplitN(chal, " ", 2)[0]))
	switch scheme {
	case "basic":
		if !hasCreds {
			return "", fmt.Errorf("%s asks for a username and password", ref.Registry)
		}
		req, _ := http.NewRequest("GET", "/", nil)
		req.SetBasicAuth(user, pass)
		return req.Header.Get("Authorization"), nil
	case "bearer":
	default:
		return "", fmt.Errorf("%s: unsupported authentication (%q)", ref.Registry, chal)
	}
	params := map[string]string{}
	for _, m := range challengeRe.FindAllStringSubmatch(chal, -1) {
		params[strings.ToLower(m[1])] = m[2]
	}
	realm := params["realm"]
	if realm == "" {
		return "", fmt.Errorf("%s: challenge without realm", ref.Registry)
	}
	q := url.Values{}
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + ref.Repository + ":pull"
	}
	q.Set("scope", scope)
	u := realm
	if strings.Contains(u, "?") {
		u += "&" + q.Encode()
	} else {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	if hasCreds {
		req.SetBasicAuth(user, pass)
	}
	resp, err := c.o.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if err := c.checkLimits(ref.Registry, resp); err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", statusErr(ref.Registry, "token", resp)
	}
	var tb struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tb); err != nil {
		return "", fmt.Errorf("%s: invalid token: %w", ref.Registry, err)
	}
	tok := tb.Token
	if tok == "" {
		tok = tb.AccessToken
	}
	if tok == "" {
		return "", fmt.Errorf("%s: the registry gave no token", ref.Registry)
	}
	ttl := time.Duration(tb.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	ttl -= 10 * time.Second
	if ttl < 10*time.Second {
		ttl = 10 * time.Second
	}
	auth := "Bearer " + tok
	c.mu.Lock()
	c.tokens[ref.Registry+"|"+ref.Repository] = token{value: auth, until: c.o.Now().Add(ttl)}
	c.mu.Unlock()
	return auth, nil
}

func statusErr(registry, what string, resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden:
		return &upd.NoAccessError{Registry: registry, What: what, Status: resp.StatusCode}
	}
	return fmt.Errorf("%s: %s answered %d", registry, what, resp.StatusCode)
}
