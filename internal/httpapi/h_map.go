package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/diagrams"
)

// The homelab map (internal/diagrams; website "Homelab map").
//
// The diagrams are archify pages with inline scripts. They are served from
// /map/t/<token>/<name>.html with a CSP sandbox without allow-same-origin,
// so the page runs in an opaque origin: it cannot read the session cookie,
// localStorage or the API, and it loads nothing from anywhere. That opaque
// origin cannot send the SameSite=Strict cookie either, so the URL carries a
// short-lived token bound to the person's session (auth.ScopedToken); the
// relative links between diagrams ("machine-a.html") keep it.

const (
	mapTokenPurpose = "map-diagrams"
	mapTokenTTL     = 4 * time.Hour
	mapCSP          = "sandbox allow-scripts allow-downloads; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src blob:; connect-src 'none'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"
)

func (s *Server) mapRoutes() []Route {
	return []Route{
		r("GET", "/map", "Homelab map", "mapGet", "The homelab map's diagrams (without their pages), whether the archify container and the AI are available, and the last generation", "read").with(s.mapGet).io("", "Object"),
		r("GET", "/map/summary", "Homelab map", "mapSummary", "The map in a few lines: each machine with its apps grouped by compose project, native services, counts and what is down; from the facts, without archify or AI", "read").with(s.mapSummary).io("", "Object"),
		r("POST", "/map/regenerate", "Homelab map", "mapRegenerate", "Redraws the map now: scope changed (default), one (with diagram) or all, with optional instructions for the AI (up to 1500 characters)", "admin").with(s.mapRegenerate).io("Object", "Object"),
		r("POST", "/map/token", "Homelab map", "mapToken", "A short-lived token to load the diagrams' pages in a sandboxed frame", "read").person().with(s.mapToken).io("", "Object"),
		r("GET", "/map/t/{token}/{file}", "Homelab map", "mapPage", "A diagram's page (name.html) or its story (name-story.html), with the token of POST /map/token").public(s.mapPage).stream("text/html"),
	}
}

func (s *Server) mapGet(w http.ResponseWriter, r *http.Request, c *req) {
	ctx := r.Context()
	m := s.Map
	ds, err := m.Store.List(ctx)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	type diagram struct {
		diagrams.Diagram
		Story bool `json:"story"`
	}
	out := []diagram{}
	for _, d := range ds {
		out = append(out, diagram{Diagram: d, Story: d.Story != ""})
	}
	renderer := map[string]any{"available": false}
	if h, err := m.Renderer.Health(ctx); err == nil {
		renderer = map[string]any{"available": true, "version": h.Version}
	}
	st := m.Store.State(ctx)
	writeJSON(w, 200, map[string]any{
		"diagrams": out, "renderer": renderer, "ai": m.AIOn != nil && m.AIOn(), "running": m.Running(),
		"pending": m.Pending(ctx), "next": m.NextPass(ctx), "lang": m.Lang(), "last": st.Last, "failed": st.Failed, "missing": st.Missing, "maxInstructions": diagrams.MaxInstructions,
	})
}

func (s *Server) mapSummary(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, diagrams.Summarize(s.Map.Graph()))
}

func (s *Server) mapRegenerate(w http.ResponseWriter, r *http.Request, c *req) {
	var body struct {
		Scope        string `json:"scope"`
		Diagram      string `json:"diagram"`
		Instructions string `json:"instructions"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil && r.ContentLength != 0 {
		writeErr(w, 400, "bad_request", "The request body is not valid JSON")
		return
	}
	switch body.Scope {
	case "", "changed", "all":
	case "one":
		if !diagrams.ValidName(body.Diagram) {
			writeErr(w, 400, "bad_request", "Say which diagram to regenerate")
			return
		}
	default:
		writeErr(w, 400, "bad_request", "The scope must be changed, one or all")
		return
	}
	if len([]rune(body.Instructions)) > diagrams.MaxInstructions {
		writeErr(w, 400, "bad_request", "The instructions are too long")
		return
	}
	if strings.TrimSpace(body.Instructions) != "" && !(s.Map.AIOn != nil && s.Map.AIOn()) {
		writeErr(w, 409, "no_ai", "Instructions need the diagrams agent to have a model (Automation › Pilot)")
		return
	}
	if _, err := s.Map.Renderer.Health(r.Context()); err != nil {
		writeErr(w, 409, "no_renderer", "The farranest-archify container is not running: start it with the compose profile map")
		return
	}
	err := s.Map.RegenerateNow(diagrams.Options{Scope: body.Scope, Diagram: body.Diagram, Instructions: body.Instructions})
	switch {
	case errors.Is(err, diagrams.ErrUnchanged):
		writeJSON(w, 200, map[string]any{"started": false, "message": err.Error()})
		return
	case errors.Is(err, diagrams.ErrBusy), errors.Is(err, diagrams.ErrNoFacts):
		writeErr(w, 409, "conflict", err.Error())
		return
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "map.regenerate", "map", "Regenerate the homelab map: "+strings.TrimSpace(body.Scope+" "+body.Diagram), nil)
	writeJSON(w, 202, map[string]any{"started": true})
}

func (s *Server) mapToken(w http.ResponseWriter, r *http.Request, c *req) {
	tok, exp := s.Auth.ScopedToken(mapTokenPurpose, c.User.ID, c.SessionID, mapTokenTTL)
	writeJSON(w, 200, map[string]any{"token": tok, "expiresAt": exp})
}

func (s *Server) mapPage(w http.ResponseWriter, r *http.Request) {
	if _, err := s.Auth.CheckScopedToken(r.Context(), mapTokenPurpose, r.PathValue("token")); err != nil {
		writeErr(w, 401, "unauthorized", "The link to the diagram has expired: reload the page")
		return
	}
	file := r.PathValue("file")
	name, ok := strings.CutSuffix(file, ".html")
	stage := false
	if n, isStage := strings.CutSuffix(name, "-story"); isStage {
		name, stage = n, true
	}
	if !ok || !diagrams.ValidName(name) {
		http.NotFound(w, r)
		return
	}
	page, err := s.Map.Store.Page(r.Context(), name, stage)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", mapCSP)
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "text/html; charset=utf-8")
	extra := pageFixes
	if stage {
		extra += stageThemeScript
	}
	w.Write([]byte(beforeBodyEnd(page, extra)))
}

// Fixes to archify 3.4.0's viewer, for pages shown in the panel's frame:
//   - Its zoom dock rests over the bottom-right corner of the drawing and only
//     makes room for boxes, so it could cover the end of the legend; and when
//     the drawing is taller than the frame it lifts the dock onto it. The dock
//     stays put, and gets a rail below the drawing when it meets the legend.
//     The rail shrinks the drawing (archify fits it to the frame's height),
//     so it is only added when needed.
//   - Frame titles (a machine, a compose project) are drawn at 9 px with no
//     setting for it; 12 px, with the title's backing widened to match.
const pageFixes = `<style>@media screen{.diagram-nav{translate:none!important}html[data-map-rail] .diagram-container{--archify-nav-reserve:2.75rem!important}}</style>` +
	`<script>addEventListener('load',()=>{for(const t of document.querySelectorAll('text[data-boundary-label]')){t.setAttribute('font-size','12');t.removeAttribute('textLength');t.removeAttribute('lengthAdjust');const m=t.parentNode.querySelector('[data-graph-role=structural-frame-label-mask]');const w=t.getComputedTextLength()+10;if(m&&w>m.width.baseVal.value)m.setAttribute('width',w)}` +
	`const n=document.querySelector('.diagram-nav'),l=document.querySelector('[data-legend]');if(n&&l){const a=n.getBoundingClientRect(),b=l.getBoundingClientRect();if(a.left<b.right&&b.left<a.right&&a.top<b.bottom&&b.top<a.bottom)document.documentElement.setAttribute('data-map-rail','')}})</script>`

// archify's story player bakes one theme when it is staged and, unlike the
// diagram page, ignores prefers-color-scheme (which the iframe takes from the
// panel's color-scheme). Pressing its own theme button keeps it in step.
const stageThemeScript = `<script>addEventListener('load',()=>{if(matchMedia('(prefers-color-scheme: dark)').matches!==(document.documentElement.dataset.theme==='dark')){const b=document.getElementById('stage-theme');if(b)b.click()}})</script>`

func beforeBodyEnd(page, extra string) string {
	i := strings.LastIndex(page, "</body>")
	if i < 0 {
		return page + extra
	}
	return page[:i] + extra + page[i:]
}
