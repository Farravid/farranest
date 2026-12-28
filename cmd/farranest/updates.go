package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/agentes"
	"github.com/farravid/farranest/internal/ai"
	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/config"
	"github.com/farravid/farranest/internal/demo"
	"github.com/farravid/farranest/internal/events"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/hostcompose"
	"github.com/farravid/farranest/internal/inplace"
	"github.com/farravid/farranest/internal/notify"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/registry"
	"github.com/farravid/farranest/internal/releasenotes"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/updates"
	"github.com/farravid/farranest/internal/uptime"
	"github.com/farravid/farranest/internal/versions"
)

// gate sends a module's requests through the outbound registry's client
// (proxies), refuses optional destinations in airgap mode and records the
// last contact for «Outgoing connections».
type gate struct {
	out      *outbound.Registry
	id       string
	optional bool
}

func (g gate) RoundTrip(r *http.Request) (*http.Response, error) {
	if !g.out.Allowed(g.optional) {
		return nil, outbound.ErrAirgap
	}
	g.out.Touch(g.id)
	return g.out.Client.Transport.RoundTrip(r)
}

func gated(out *outbound.Registry, id string, optional bool, timeout time.Duration) *http.Client {
	return &http.Client{Transport: gate{out, id, optional}, Timeout: timeout}
}

// aiGate is the gate for the AI endpoint: optional (cut by airgap mode) only
// when the server is outside the person's network. A local Ollama keeps
// working with airgap on.
type aiGate struct{ out *outbound.Registry }

func (g aiGate) RoundTrip(r *http.Request) (*http.Response, error) {
	optional := !outbound.IsLocal(r.URL.Hostname())
	if g.out.Allowed(optional) {
		g.out.Touch("ai:" + r.URL.Host) // a connection that isn't the default (aiDestinations)
	}
	return gate{g.out, "ai", optional}.RoundTrip(r)
}

// Allow is the same gate for a client that makes its own connections, asked
// before it starts (the Claude Code CLI, llm.Gate).
func (g aiGate) Allow(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	optional := !outbound.IsLocal(u.Hostname())
	if !g.out.Allowed(optional) {
		return outbound.ErrAirgap
	}
	g.out.Touch("ai:" + u.Host)
	g.out.Touch("ai")
	return nil
}

func gatedAI(out *outbound.Registry, timeout time.Duration) *http.Client {
	return &http.Client{Transport: aiGate{out}, Timeout: timeout}
}

// notesGate skips GitHub when the person turned it off.
type notesGate struct {
	f   upd.NotesFetcher
	set *settings.Service
}

func (n notesGate) Notes(ctx context.Context, src, tag string) (*upd.ReleaseNotes, error) {
	if strings.Contains(src, "github.com") && !n.set.Get().Updates.ReleaseNotes.GitHub {
		return nil, nil
	}
	return n.f.Notes(ctx, src, tag)
}

type updatesDeps struct {
	cfg    *config.Config
	set    *settings.Service
	agents *agentes.Runner
	out    *outbound.Registry
	fl     *fleet.Fleet
	engine *uptime.Engine
	doer   caller.Doer
	disp   *notify.Dispatcher
	hub    *events.Hub
	audit  *audit.Log
	rev    *review.Store
	log    *slog.Logger
}

// newUpdates wires phase 5 (ARCHITECTURE.md, "Phase 5: Updates").
func newUpdates(ctx context.Context, d updatesDeps) *updates.Manager {
	set := d.set
	m := &updates.Manager{
		DB:          d.fl.DB,
		ReadOnly:    d.cfg.ReadOnly,
		DefaultAuto: d.cfg.UpdatesAuto,
		Settings:    func() settings.Updates { return set.Get().Updates },
		Airgapped:   func() bool { return set.Get().Airgap },
		Inventory: updates.FleetInventory{Fleet: d.fl, Services: func(ctx context.Context) []updates.ServiceRef {
			_, body, err := d.doer.Do(ctx, caller.System("read"), "GET", "/api/v1/services", nil, nil)
			if err != nil {
				return nil
			}
			var list []struct {
				ID                      int64
				Name, Source, SourceRef string
			}
			json.Unmarshal(body, &list)
			out := make([]updates.ServiceRef, len(list))
			for i, s := range list {
				out[i] = updates.ServiceRef{ID: s.ID, Name: s.Name, Source: s.Source, SourceRef: s.SourceRef}
			}
			return out
		}},
		ListedAt: d.fl.ContainersAt,
		Doer:     d.doer,
		MonitorStatus: func(id int64) (string, bool) {
			v, ok := d.engine.View(id)
			return string(v.Status), ok
		},
		Notify:    d.disp.Send,
		Publish:   d.hub.Publish,
		Review:    d.rev,
		Log:       d.log,
		PublicURL: func() string { return set.Get().General.PublicURL },
		Audit: func(ctx context.Context, actor, action, target, summary string, undo *audit.Undo) {
			d.audit.Record(ctx, actor, action, target, summary, undo)
		},
		Enable: func(ctx context.Context, actor string) error {
			prev, err := set.Update(ctx, func(a *settings.All) error { a.Updates.Enabled = true; return nil })
			if err == nil {
				d.audit.Record(ctx, actor, "settings.updates", "settings:updates", "Updates: checking for new versions turned on", audit.NewUndo("settings.restore", prev))
			}
			return err
		},
		Infer: versions.Infer, Select: versions.Select, Newest: versions.Newest, IsVersion: versions.IsVersion, MajorStarts: versions.MajorStarts, Classify: versions.Classify,
		AllowedWithoutApproval: versions.AllowedWithoutApproval, Eligible: versions.Eligible, IsDatabase: versions.IsDatabase,
	}
	if d.cfg.Demo {
		w := demo.NewUpdatesWorld(time.Now())
		m.Registry, m.Notes, m.Assessor, m.Fixer = w, w, w, w
		m.GitOps = func() upd.GitOps { return w }
		m.InPlace = func() upd.InPlace {
			if !set.Get().Updates.InPlace {
				return nil
			}
			return w
		}
		m.PollEvery = 3 * time.Second
		demo.SeedUpdates(ctx, m.DB, d.fl.LocalID(), time.Now())
		return m
	}

	m.Registry = registry.New(registry.Options{HTTP: gated(d.out, "registries", true, 30*time.Second), Log: d.log,
		Creds: func(host string) (string, string, bool) {
			for _, rc := range set.Get().Updates.Registries {
				if strings.EqualFold(rc.Host, host) {
					return rc.Username, set.Reveal(settings.FieldRegistryPassword, rc.Password), true
				}
			}
			return "", "", false
		}})
	m.Notes = notesGate{releasenotes.New(releasenotes.Options{HTTP: gated(d.out, "releasenotes", true, 20*time.Second),
		GitHubToken: func() string {
			return set.Reveal(settings.FieldGitHubToken, set.Get().Updates.ReleaseNotes.GitHubToken)
		},
		SelfHosted: func() (string, string) {
			g := set.Get().Updates.Git
			if g.Provider == settings.GitProviderGitHub {
				return "", ""
			}
			return g.URL, set.Reveal(settings.FieldGitToken, g.Token)
		}}), set}
	// The update agent (internal/perfiles/updates.md) in its modes:
	// the risk of a version, the reviews before and after, and the fix
	// proposals after a failed update (phase 6).
	m.Assessor = ai.NewAssessor(ai.Options{Agents: d.agents, Log: d.log})
	m.Fixer = ai.NewFixer(ai.Options{Agents: d.agents, Log: d.log})
	m.Agents = d.agents
	// The person's own git host is a destination they configured, not an
	// optional one: airgap mode doesn't cut it.
	gitHTTP := gated(d.out, "git", false, 30*time.Second)
	git := gitops.New(gitops.Options{
		Forge: func() (gitops.Forge, error) {
			g := set.Get().Updates.Git
			if g.Provider == settings.GitProviderGitHub {
				return gitops.NewGitHub(g.URL, set.Reveal(settings.FieldGitToken, g.Token), gitHTTP), nil
			}
			return gitops.NewGitea(g.URL, set.Reveal(settings.FieldGitToken, g.Token), gitHTTP), nil
		},
		Repos: func() []gitops.RepoMap {
			var out []gitops.RepoMap
			for _, r := range set.Get().Updates.Git.Repos {
				out = append(out, gitops.RepoMap{Repo: r.Repo, Branch: r.Branch, HostPath: r.HostPath, RepoPath: r.RepoPath})
			}
			return out
		}})
	m.GitOps = func() upd.GitOps {
		g := set.Get().Updates.Git
		if g.URL == "" || g.Token == "" || len(g.Repos) == 0 {
			return nil
		}
		return git
	}
	// Third-party apps: the compose on their machine, through its agent. The
	// machine's owner allows it with compose.roots in agent.yml.
	hc := &hostcompose.Client{Call: d.fl.Call}
	m.Host = func() upd.HostCompose { return hc }
	// The updater proxy is only contacted once the person turns "in place" on.
	var once sync.Once
	var ip *inplace.Client
	m.InPlace = func() upd.InPlace {
		if !set.Get().Updates.InPlace || d.cfg.DockerUpdaterHost == "" {
			return nil
		}
		once.Do(func() { ip = inplace.New(d.cfg.DockerUpdaterHost, nil) })
		return ip
	}
	d.out.AddSource(func() []outbound.Destination {
		u := set.Get().Updates
		if !u.Enabled {
			return nil
		}
		dst := []outbound.Destination{{ID: "registries", Destination: "image registries (docker.io, ghcr.io, lscr.io…)", Purpose: "Look for new versions of your containers", Module: "updates", Optional: true, Enabled: true}}
		if u.ReleaseNotes.GitHub {
			dst = append(dst, outbound.Destination{ID: "releasenotes", Destination: "api.github.com", Purpose: "Read the release notes", Module: "updates", Optional: true, Enabled: true, URL: "https://api.github.com"})
		}
		if u.Git.URL != "" {
			dst = append(dst, outbound.Destination{ID: "git", Destination: outbound.Host(u.Git.URL), Purpose: "Commits and PRs that change the tag in the compose file", Module: "updates", Enabled: true, URL: u.Git.URL})
		}
		return dst
	})
	return m
}
