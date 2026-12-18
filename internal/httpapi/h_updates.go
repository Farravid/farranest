package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/updates"
)

// Phase 5: container updates (ARCHITECTURE.md, «Fase 5: Actualizaciones»).
func (s *Server) updatesRoutes() []Route {
	const tag = "Actualizaciones"
	return []Route{
		r("GET", "/updates", tag, "updatesList", "Contenedores y sus actualizaciones (state: up_to_date, available, waiting_age, awaiting_approval, scheduled, in_progress, failed, pinned, rate_limited, error, disabled)", "read").with(s.updatesList).io("", "[]UpdateItem"),
		r("POST", "/updates/check", tag, "updatesCheck", "Buscar actualizaciones ahora", "admin").with(s.updatesCheck).io("", "Object"),
		r("GET", "/updates/runs", tag, "updateRunsList", "Historial de actualizaciones, la más reciente primero (container, limit)", "read").with(s.updateRunsList).io("", "[]UpdateRun"),
		r("GET", "/updates/runs/{id}", tag, "updateRunsGet", "Una actualización paso a paso", "read").with(s.updateRunsGet).io("", "UpdateRun"),
		r("POST", "/updates/runs/{id}/revert", tag, "updateRunsRevert", "Vuelve a la versión de la que partió esa actualización, por el mismo camino (commit o en el sitio)", "update").acts().with(s.updateRunsRevert).io("", "UpdateRun"),
		r("POST", "/updates/runs/{id}/fix", tag, "updateFixPropose", "La IA propone un arreglo del compose o del .env para una actualización que falló y se deshizo (los secretos le llegan tapados)", "update").with(s.updateFixPropose).io("", "UpdateFix"),
		r("GET", "/updates/runs/{id}/fix", tag, "updateFixGet", "La propuesta de arreglo de esa actualización (o la que aplica, si es la del PR)", "read").with(s.updateFixGet).io("", "UpdateFix"),
		r("POST", "/updates/fixes/{id}/pr", tag, "updateFixPR", "Abre la propuesta como pull request en el repositorio git (nunca un commit; lo fusiona una persona). Se despliega y verifica como una actualización. Una clave que lo pide para un cambio de riesgo recibe 202", "update").acts().with(s.updateFixPR).io("", "UpdateFix"),
		r("POST", "/updates/fixes/{id}/discard", tag, "updateFixDiscard", "Descarta una propuesta de arreglo", "update").with(s.updateFixDiscard).io("", "UpdateFix"),
		r("GET", "/updates/{containerId}", tag, "updatesGet", "Una actualización con su estrategia, evaluación e historial", "read").with(s.updatesGet).io("", "UpdateDetail"),
		r("PUT", "/updates/{containerId}/policy", tag, "updatesPolicy", "Cambia la estrategia de un contenedor (digest, semver, patrón o fijo)", "admin").person().with(s.updatesPolicy).io("UpdatePolicyInput", "UpdateDetail"),
		r("POST", "/updates/{containerId}/apply", tag, "updatesApply", "Aplica la versión nueva (commit o PR en el repositorio git, o en el sitio). Una clave que pide un cambio mayor que la IA no da por seguro recibe 202 y espera a una persona", "update").acts().with(s.updatesApply).io("UpdateApplyInput", "UpdateRun"),
		r("POST", "/updates/{containerId}/skip", tag, "updatesSkip", "Salta una versión hasta que salga otra más nueva (tag vacío: deja de saltarla)", "admin").with(s.updatesSkip).io("UpdateSkipInput", "UpdateDetail"),
		r("GET", "/settings/updates", tag, "updatesSettingsGet", "Ajustes de actualizaciones (los secretos solo se pueden escribir)", "read").with(s.updatesSettingsGet).io("", "UpdatesSettings"),
		r("PUT", "/settings/updates", tag, "updatesSettingsPut", "Cambia los ajustes de actualizaciones", "admin").person().with(s.updatesSettingsPut).io("UpdatesSettings", "UpdatesSettings"),
		r("GET", "/widgets/updates", "Widgets", "widgetUpdates", "Resumen de actualizaciones para Inicio", "read").with(s.widgetUpdates).io("", "UpdatesWidget"),
	}
}

func (s *Server) updatesErr(w http.ResponseWriter, err error) {
	var ae *updates.ApplyError
	switch {
	case errors.Is(err, updates.ErrNotFound):
		writeErr(w, 404, "not_found", "No existe ese contenedor o esa actualización")
	case errors.Is(err, upd.ErrAIOff):
		writeErr(w, 503, "ai_off", err.Error())
	case errors.As(err, &ae):
		status := 409
		if strings.HasPrefix(ae.Code, "invalid_") {
			status = 400
		}
		writeErr(w, status, ae.Code, ae.Message)
	default:
		writeErr(w, 500, "internal", err.Error())
	}
}

func updActor(c *req) updates.Actor {
	switch {
	case c.Key != nil:
		return updates.Actor{Name: c.actor(), Kind: "apikey"}
	case c.User != nil:
		return updates.Actor{Name: c.actor(), Kind: "user"}
	}
	return updates.System
}

var updStates = map[string]bool{"": true, updates.StUpToDate: true, updates.StAvailable: true, updates.StWaitingAge: true, updates.StAwaiting: true, updates.StSkipped: true,
	updates.StScheduled: true, updates.StInProgress: true, updates.StFailed: true, updates.StPinned: true, updates.StRateLimit: true, updates.StError: true, updates.StDisabled: true}

func (s *Server) updatesList(w http.ResponseWriter, r *http.Request, c *req) {
	st := r.URL.Query().Get("state")
	if !updStates[st] {
		writeErr(w, 400, "bad_state", "state no es un estado de actualización")
		return
	}
	writeJSON(w, 200, s.Updates.Items(r.Context(), st))
}

type updateDetail struct {
	updates.Item
	History []updates.Run `json:"history"`
}

func (s *Server) updatesGet(w http.ResponseWriter, r *http.Request, c *req) {
	it, runs, err := s.Updates.Item(r.Context(), r.PathValue("containerId"))
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, updateDetail{it, runs})
}

func (s *Server) detail(w http.ResponseWriter, r *http.Request, id string) {
	it, runs, err := s.Updates.Item(r.Context(), id)
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, updateDetail{it, runs})
}

func (s *Server) updatesPolicy(w http.ResponseWriter, r *http.Request, c *req) {
	var in updates.PolicyInput
	if !decode(w, r, &in) {
		return
	}
	if _, err := s.Updates.SetPolicy(r.Context(), r.PathValue("containerId"), in, c.actor()); err != nil {
		s.updatesErr(w, err)
		return
	}
	s.detail(w, r, r.PathValue("containerId"))
}

func (s *Server) updatesApply(w http.ResponseWriter, r *http.Request, c *req) {
	var in struct {
		Tag string `json:"tag"`
	}
	// Keep the body: an approval stores and replays it.
	body := readBody(r)
	if !decode(w, r, &in) {
		return
	}
	if len(in.Tag) > 128 {
		writeErr(w, 400, "bad_tag", "Ese tag no es válido")
		return
	}
	// A person, or a key whose request a person already approved, decides by
	// themselves; Farranest asks for anything else that is risky.
	person := c.User != nil || c.approved
	actor := updActor(c)
	// The autopilot applying an update a person approved: it is told how it ends.
	if c.User == nil && c.Key == nil {
		if id, err := strconv.ParseInt(r.Header.Get("X-Farranest-Pilot-Action"), 10, 64); err == nil && id > 0 {
			actor = updates.Actor{Name: "piloto", Kind: "system", PilotID: id}
		}
	}
	run, err := s.Updates.Apply(r.Context(), r.PathValue("containerId"), in.Tag, actor, person)
	var ae *updates.ApplyError
	if errors.As(err, &ae) && ae.Code == "approval_required" && c.Key != nil {
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.requestApproval(w, r, c, s.routeByOp("updatesApply"))
		return
	}
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, run)
}

func (s *Server) routeByOp(op string) Route {
	for _, rt := range s.mounted {
		if rt.OperationID == op {
			return rt
		}
	}
	return Route{OperationID: op, Summary: op}
}

func (s *Server) updatesSkip(w http.ResponseWriter, r *http.Request, c *req) {
	var in struct {
		Tag string `json:"tag"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Tag) > 128 { // "" = stop skipping
		writeErr(w, 400, "bad_tag", "El tag es demasiado largo")
		return
	}
	if _, err := s.Updates.Skip(r.Context(), r.PathValue("containerId"), in.Tag, c.actor()); err != nil {
		s.updatesErr(w, err)
		return
	}
	s.detail(w, r, r.PathValue("containerId"))
}

func (s *Server) updatesCheck(w http.ResponseWriter, r *http.Request, c *req) {
	if !s.Settings.Get().Updates.Enabled {
		writeErr(w, 409, "disabled", "La búsqueda de actualizaciones está apagada (Ajustes → Actualizaciones)")
		return
	}
	s.Updates.CheckNow()
	writeJSON(w, 202, map[string]bool{"started": true})
}

func (s *Server) updateRunsList(w http.ResponseWriter, r *http.Request, c *req) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := s.Updates.Runs(r.Context(), r.URL.Query().Get("container"), limit)
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, runs)
}

func (s *Server) updateRunsGet(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	run, err := s.Updates.Run(r.Context(), id)
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, run)
}

func (s *Server) updateRunsRevert(w http.ResponseWriter, r *http.Request, c *req) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	run, err := s.Updates.Revert(r.Context(), id, updActor(c))
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, run)
}

func fixPathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func (s *Server) updateFixPropose(w http.ResponseWriter, r *http.Request, c *req) {
	fix, err := s.Updates.ProposeFix(r.Context(), fixPathID(r), updActor(c))
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, fix)
}

func (s *Server) updateFixGet(w http.ResponseWriter, r *http.Request, c *req) {
	fix, err := s.Updates.FixForRun(r.Context(), fixPathID(r))
	if errors.Is(err, updates.ErrNotFound) {
		writeErr(w, 404, "not_found", "Esta actualización no tiene propuesta de arreglo")
		return
	}
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, fix)
}

func (s *Server) updateFixPR(w http.ResponseWriter, r *http.Request, c *req) {
	body := readBody(r)
	person := c.User != nil || c.approved
	fix, err := s.Updates.OpenFixPR(r.Context(), fixPathID(r), updActor(c), person)
	var ae *updates.ApplyError
	if errors.As(err, &ae) && ae.Code == "approval_required" && c.Key != nil {
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.requestApproval(w, r, c, s.routeByOp("updateFixPR"))
		return
	}
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, fix)
}

func (s *Server) updateFixDiscard(w http.ResponseWriter, r *http.Request, c *req) {
	fix, err := s.Updates.DiscardFix(r.Context(), fixPathID(r), updActor(c))
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, fix)
}

func (s *Server) widgetUpdates(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, s.Updates.Widget(r.Context()))
}

// --- settings ---

func publicUpdates(u settings.Updates) map[string]any {
	regs := make([]map[string]any, 0, len(u.Registries))
	for _, rc := range u.Registries {
		regs = append(regs, map[string]any{"host": rc.Host, "username": rc.Username, "hasPassword": rc.Password != ""})
	}
	repos := u.Git.Repos
	if repos == nil {
		repos = []settings.UpdateRepo{}
	}
	windows := u.Windows
	if windows == nil {
		windows = []settings.UpdateWindow{}
	}
	return map[string]any{
		"enabled": u.Enabled, "checkEveryMinutes": u.CheckEveryMinutes, "windows": windows, "minAgeDays": u.MinAgeDays,
		"verifySeconds": u.VerifySeconds, "deployTimeoutSeconds": u.DeployTimeoutSeconds, "defaultMode": u.DefaultMode,
		"git":          map[string]any{"provider": u.Git.Provider, "url": u.Git.URL, "hasToken": u.Git.Token != "", "repos": repos},
		"registries":   regs,
		"releaseNotes": map[string]any{"github": u.ReleaseNotes.GitHub, "hasGithubToken": u.ReleaseNotes.GitHubToken != ""},
		"inPlace":      u.InPlace,
	}
}

func (s *Server) updatesSettingsGet(w http.ResponseWriter, r *http.Request, c *req) {
	writeJSON(w, 200, publicUpdates(s.Settings.Get().Updates))
}

// updatesIn is PUT /settings/updates. Secrets are write-only: absent keeps
// the stored one, "" clears it.
type updatesIn struct {
	Enabled              bool                    `json:"enabled"`
	CheckEveryMinutes    int                     `json:"checkEveryMinutes"`
	Windows              []settings.UpdateWindow `json:"windows"`
	MinAgeDays           int                     `json:"minAgeDays"`
	VerifySeconds        int                     `json:"verifySeconds"`
	DeployTimeoutSeconds int                     `json:"deployTimeoutSeconds"`
	DefaultMode          string                  `json:"defaultMode"`
	Git                  struct {
		Provider string                `json:"provider"`
		URL      string                `json:"url"`
		Token *string               `json:"token"`
		Repos []settings.UpdateRepo `json:"repos"`
	} `json:"git"`
	Registries []struct {
		Host     string  `json:"host"`
		Username string  `json:"username"`
		Password *string `json:"password"`
	} `json:"registries"`
	ReleaseNotes struct {
		GitHub      bool    `json:"github"`
		GitHubToken *string `json:"githubToken"`
	} `json:"releaseNotes"`
	InPlace bool `json:"inPlace"`
}

var (
	hhmm     = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	hostName = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]{1,5})?$`)
)

func validateUpdates(in *updatesIn) error {
	switch {
	case in.CheckEveryMinutes < 15 || in.CheckEveryMinutes > 10080:
		return fmt.Errorf("Cada cuánto se busca: de 15 minutos a 7 días")
	case in.MinAgeDays < 0 || in.MinAgeDays > 90:
		return fmt.Errorf("La antigüedad mínima va de 0 a 90 días")
	case in.VerifySeconds < 60 || in.VerifySeconds > 7200:
		return fmt.Errorf("La ventana de verificación va de 60 s a 2 h")
	case in.DeployTimeoutSeconds < 60 || in.DeployTimeoutSeconds > 7200:
		return fmt.Errorf("La espera al despliegue va de 60 s a 2 h")
	case in.DefaultMode != "commit" && in.DefaultMode != "pr" && in.DefaultMode != "pr_automerge":
		return fmt.Errorf("Modo: commit, pr o pr_automerge")
	case len(in.Windows) > 14 || len(in.Git.Repos) > 50 || len(in.Registries) > 20:
		return fmt.Errorf("Demasiadas ventanas, repos o registros")
	}
	for _, w := range in.Windows {
		if !hhmm.MatchString(w.From) || !hhmm.MatchString(w.To) || w.From == w.To {
			return fmt.Errorf("Cada ventana necesita «desde» y «hasta» en formato HH:MM, distintos")
		}
		for _, d := range w.Days {
			if d < 1 || d > 7 {
				return fmt.Errorf("Los días van de 1 (lunes) a 7 (domingo)")
			}
		}
	}
	switch in.Git.Provider {
	case "":
		in.Git.Provider = settings.GitProviderGitea
	case settings.GitProviderGitea, settings.GitProviderGitHub:
	default:
		return fmt.Errorf("Proveedor git: gitea o github")
	}
	if in.Git.Provider == settings.GitProviderGitHub && in.Git.URL == "" {
		in.Git.URL = settings.GitHubAPI
	}
	if in.Git.URL != "" {
		u, err := url.Parse(in.Git.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return fmt.Errorf("La dirección del servidor git debe ser http(s)://servidor, sin usuario ni contraseña")
		}
	}
	for i := range in.Git.Repos {
		rp := &in.Git.Repos[i]
		rp.Repo, rp.Branch = strings.TrimSpace(rp.Repo), strings.TrimSpace(rp.Branch)
		if rp.Branch == "" {
			rp.Branch = "main"
		}
		rp.RepoPath = strings.Trim(path.Clean("/"+strings.TrimSpace(rp.RepoPath)), "/")
		if !repoName.MatchString(rp.Repo) || !strings.HasPrefix(rp.HostPath, "/") || strings.Contains(rp.HostPath, "..") || strings.Contains(rp.RepoPath, "..") {
			return fmt.Errorf("Cada repo necesita dueño/nombre y una carpeta absoluta del host (p. ej. alex/homelab → /srv/stacks)")
		}
		rp.HostPath = path.Clean(rp.HostPath)
	}
	for _, rc := range in.Registries {
		if !hostName.MatchString(rc.Host) {
			return fmt.Errorf("Cada registro necesita su servidor (p. ej. ghcr.io)")
		}
	}
	return nil
}

func (s *Server) updatesSettingsPut(w http.ResponseWriter, r *http.Request, c *req) {
	var in updatesIn
	if !decode(w, r, &in) {
		return
	}
	if err := validateUpdates(&in); err != nil {
		writeErr(w, 400, "invalid_updates", err.Error())
		return
	}
	var turnedOn bool
	prev, err := s.Settings.Update(r.Context(), func(a *settings.All) error {
		old := a.Updates.Clone()
		u := settings.Updates{Enabled: in.Enabled, CheckEveryMinutes: in.CheckEveryMinutes, Windows: in.Windows, MinAgeDays: in.MinAgeDays,
			VerifySeconds: in.VerifySeconds, DeployTimeoutSeconds: in.DeployTimeoutSeconds, DefaultMode: in.DefaultMode, InPlace: in.InPlace,
			Git:          settings.Git{Provider: in.Git.Provider, URL: strings.TrimRight(in.Git.URL, "/"), Token: old.Git.Token, Repos: in.Git.Repos},
			ReleaseNotes: settings.ReleaseNotesConf{GitHub: in.ReleaseNotes.GitHub, GitHubToken: old.ReleaseNotes.GitHubToken}}
		if u.Windows == nil {
			u.Windows = []settings.UpdateWindow{}
		}
		if u.Git.Repos == nil {
			u.Git.Repos = []settings.UpdateRepo{}
		}
		// A token is bound to its provider too: one for Gitea must not travel
		// to GitHub just because the address was left alone.
		oldGitURL := old.Git.URL
		if old.Git.Provider != u.Git.Provider {
			oldGitURL = ""
		}
		if err := keepSecret(u.Git.Token, in.Git.Token, oldGitURL, u.Git.URL, "tu servidor git", "el token"); err != nil {
			return err
		}
		if err := s.sealInto(&u.Git.Token, in.Git.Token); err != nil {
			return err
		}
		if err := s.sealInto(&u.ReleaseNotes.GitHubToken, in.ReleaseNotes.GitHubToken); err != nil {
			return err
		}
		u.Registries = []settings.RegistryCred{}
		for _, rc := range in.Registries {
			cred := settings.RegistryCred{Host: strings.ToLower(rc.Host), Username: rc.Username}
			for _, o := range old.Registries {
				if o.Host == cred.Host && o.Username == cred.Username {
					cred.Password = o.Password
				}
			}
			if err := s.sealInto(&cred.Password, rc.Password); err != nil {
				return err
			}
			u.Registries = append(u.Registries, cred)
		}
		turnedOn = u.Enabled && !old.Enabled
		a.Updates = u
		return nil
	})
	var fe *fieldErr
	if errors.As(err, &fe) {
		writeErr(w, 400, fe.code, fe.msg)
		return
	}
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	summary := "Actualizaciones: cambios guardados"
	if turnedOn {
		summary = "Actualizaciones: activada la búsqueda de versiones nuevas"
	}
	s.Audit.Record(r.Context(), c.actor(), "settings.updates", "settings:updates", summary, audit.NewUndo("settings.restore", prev))
	s.Hub.Publish("settings", map[string]string{"section": "updates"})
	s.Hub.Publish("update", map[string]any{"settings": true})
	if turnedOn {
		s.Updates.CheckNow()
	}
	writeJSON(w, 200, publicUpdates(s.Settings.Get().Updates))
}

func (s *Server) wireUpdates() {
	if s.Updates == nil {
		return
	}
	s.Updates.RegisterReview()
}
