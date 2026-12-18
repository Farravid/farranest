// Package releasenotes fetches the release notes of a version from GitHub or
// Gitea-compatible hosts (Codeberg included), given the repo URL an image declares in its
// org.opencontainers.image.source label (ARCHITECTURE.md, «Container updates»).
//
// All traffic goes through the injected *http.Client, which the hub builds
// from the outbound registry (proxy and air-gap apply). The notes body is
// untrusted text: it is capped and never interpreted.
package releasenotes

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

const (
	maxBody  = 64 << 10
	cacheTTL = 6 * time.Hour
)

type Options struct {
	HTTP *http.Client
	// GitHubToken is optional (raises GitHub's anonymous rate limit).
	GitHubToken func() string
	// SelfHosted is the configured Gitea-compatible instance (empty when git
	// is on GitHub): its releases are read with its token. Codeberg is read
	// anonymously without configuration.
	SelfHosted func() (baseURL, token string)
	// GitHubAPI overrides https://api.github.com (tests).
	GitHubAPI string
	Now       func() time.Time
}

type Fetcher struct {
	o     Options
	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	notes *upd.ReleaseNotes
	at    time.Time
}

func New(o Options) *Fetcher {
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 20 * time.Second}
	}
	if o.GitHubAPI == "" {
		o.GitHubAPI = "https://api.github.com"
	}
	return &Fetcher{o: o, cache: map[string]cached{}}
}

func (f *Fetcher) now() time.Time {
	if f.o.Now != nil {
		return f.o.Now()
	}
	return time.Now()
}

// endpoint says where the releases of sourceURL live, or ok=false when the
// host is neither GitHub, Codeberg nor the configured Gitea-compatible host.
type endpoint struct {
	api, owner, repo, auth, source string
}

func (f *Fetcher) endpointFor(sourceURL string) (endpoint, bool) {
	s := strings.TrimSpace(sourceURL)
	if s == "" {
		return endpoint{}, false
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return endpoint{}, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return endpoint{}, false
	}
	owner, repo := parts[0], strings.TrimSuffix(parts[1], ".git")
	host := strings.ToLower(u.Host)
	switch host {
	case "github.com", "www.github.com":
		auth := ""
		if f.o.GitHubToken != nil {
			if t := f.o.GitHubToken(); t != "" {
				auth = "Bearer " + t
			}
		}
		return endpoint{api: strings.TrimRight(f.o.GitHubAPI, "/"), owner: owner, repo: repo, auth: auth, source: "github"}, true
	case "codeberg.org":
		return endpoint{api: "https://codeberg.org/api/v1", owner: owner, repo: repo, source: "gitea"}, true
	}
	if f.o.SelfHosted != nil {
		base, token := f.o.SelfHosted()
		if fu, err := url.Parse(base); err == nil && fu.Host != "" && strings.EqualFold(fu.Host, u.Host) {
			auth := ""
			if token != "" {
				auth = "token " + token
			}
			return endpoint{api: strings.TrimRight(base, "/") + "/api/v1", owner: owner, repo: repo, auth: auth, source: "gitea"}, true
		}
	}
	return endpoint{}, false
}

// tagVariants tries the tag as given, then with and without a leading v:
// images are often tagged 1.2.3 while releases are v1.2.3 (or the reverse).
func tagVariants(tag string) []string {
	out := []string{tag}
	if strings.HasPrefix(tag, "v") {
		out = append(out, strings.TrimPrefix(tag, "v"))
	} else {
		out = append(out, "v"+tag)
	}
	return out
}

// Notes implements upd.NotesFetcher: nil, nil when there are none.
func (f *Fetcher) Notes(ctx context.Context, sourceURL, tag string) (*upd.ReleaseNotes, error) {
	ep, ok := f.endpointFor(sourceURL)
	if !ok || tag == "" {
		return nil, nil
	}
	key := sourceURL + "|" + tag
	f.mu.Lock()
	if c, ok := f.cache[key]; ok && f.now().Sub(c.at) < cacheTTL {
		f.mu.Unlock()
		return c.notes, nil
	}
	f.mu.Unlock()

	var found *upd.ReleaseNotes
	for _, t := range tagVariants(tag) {
		n, err := f.fetch(ctx, ep, t)
		if err != nil {
			return nil, err
		}
		if n != nil {
			found = n
			break
		}
	}
	f.mu.Lock()
	f.cache[key] = cached{notes: found, at: f.now()}
	f.mu.Unlock()
	return found, nil
}

func (f *Fetcher) fetch(ctx context.Context, ep endpoint, tag string) (*upd.ReleaseNotes, error) {
	u := fmt.Sprintf("%s/repos/%s/%s/releases/tags/%s", ep.api, url.PathEscape(ep.owner), url.PathEscape(ep.repo), url.PathEscape(tag))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if ep.source == "github" {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	if ep.auth != "" {
		req.Header.Set("Authorization", ep.auth)
	}
	resp, err := f.o.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("notas de versión de %s/%s: HTTP %d", ep.owner, ep.repo, resp.StatusCode)
	}
	var r struct {
		HTMLURL string `json:"html_url"`
		Name    string `json:"name"`
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r); err != nil {
		return nil, fmt.Errorf("notas de versión de %s/%s: %w", ep.owner, ep.repo, err)
	}
	body := r.Body
	if len(body) > maxBody {
		body = body[:maxBody]
	}
	title := r.Name
	if title == "" {
		title = r.TagName
	}
	return &upd.ReleaseNotes{URL: r.HTMLURL, Title: title, Body: body, Source: ep.source}, nil
}
