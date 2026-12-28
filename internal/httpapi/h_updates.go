package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/upd"
	"github.com/farravid/farranest/internal/updates"
)

// Phase 5: container updates (ARCHITECTURE.md).
func (s *Server) updatesRoutes() []Route {
	const tag = "Updates"
	return []Route{
		r("GET", "/updates", tag, "updatesList", "Containers and their updates (state: up_to_date, available, waiting_age, awaiting_approval, scheduled, in_progress, failed, pinned, rate_limited, error, disabled)", "read").with(s.updatesList).io("", "[]UpdateItem"),
		r("POST", "/updates/check", tag, "updatesCheck", "Check for updates now", "admin").with(s.updatesCheck).io("", "Object"),
		r("GET", "/updates/runs", tag, "updateRunsList", "Update history, newest first (container, limit, before: a run id to continue after)", "read").with(s.updateRunsList).io("", "[]UpdateRun"),
		r("GET", "/updates/runs/{id}", tag, "updateRunsGet", "An update, step by step", "read").with(s.updateRunsGet).io("", "UpdateRun"),
		r("POST", "/updates/runs/{id}/revert", tag, "updateRunsRevert", "Goes back to the version that update started from, the same way (commit or in place)", "update").acts().with(s.updateRunsRevert).io("", "UpdateRun"),
		r("POST", "/updates/runs/{id}/fix", tag, "updateFixPropose", "The AI proposes a fix to the compose file or the .env for an update that failed and was rolled back (secrets reach it masked)", "update").with(s.updateFixPropose).io("", "UpdateFix"),
		r("GET", "/updates/runs/{id}/fix", tag, "updateFixGet", "The fix proposal for that update (or the one being applied, if it is the PR's)", "read").with(s.updateFixGet).io("", "UpdateFix"),
		r("POST", "/updates/fixes/{id}/pr", tag, "updateFixPR", "Opens the proposal as a pull request in the git repository (never a commit; a person merges it). It is deployed and verified like an update. A key asking for a risky change gets 202", "update").acts().with(s.updateFixPR).io("", "UpdateFix"),
		r("POST", "/updates/fixes/{id}/discard", tag, "updateFixDiscard", "Discards a fix proposal", "update").with(s.updateFixDiscard).io("", "UpdateFix"),
		r("GET", "/updates/{containerId}", tag, "updatesGet", "An update with its strategy, assessment and history", "read").with(s.updatesGet).io("", "UpdateDetail"),
		r("PUT", "/updates/{containerId}/policy", tag, "updatesPolicy", "Changes a container's strategy (digest, semver, pattern or pinned)", "admin").person().with(s.updatesPolicy).io("UpdatePolicyInput", "UpdateDetail"),
		r("POST", "/updates/{containerId}/apply", tag, "updatesApply", "Applies the new version (commit or PR in the git repository, or in place). A key asking for a major change the AI does not consider safe gets 202 and waits for a person", "update").acts().with(s.updatesApply).io("UpdateApplyInput", "UpdateRun"),
		r("POST", "/updates/{containerId}/skip", tag, "updatesSkip", "Skips a version until a newer one comes out (empty tag: stop skipping)", "admin").with(s.updatesSkip).io("UpdateSkipInput", "UpdateDetail"),
		r("GET", "/settings/updates", tag, "updatesSettingsGet", "Update settings (secrets are write-only)", "read").with(s.updatesSettingsGet).io("", "UpdatesSettings"),
		r("PUT", "/settings/updates", tag, "updatesSettingsPut", "Changes the update settings", "admin").person().with(s.updatesSettingsPut).io("UpdatesSettings", "UpdatesSettings"),
		r("GET", "/widgets/updates", "Widgets", "widgetUpdates", "Updates summary for Home", "read").with(s.widgetUpdates).io("", "UpdatesWidget"),
	}
}

func (s *Server) updatesErr(w http.ResponseWriter, err error) {
	var ae *updates.ApplyError
	switch {
	case errors.Is(err, updates.ErrNotFound):
		writeErr(w, 404, "not_found", "That container or update does not exist")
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

// updateKeys are the messages the server writes in an update or a run, for l10n.Keys.
var updateKeys = []string{"strategy.reason", "beyond.held", "stop.text", "database.why", "database.text"}

func (s *Server) updatesList(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, updateKeys...)
	st := r.URL.Query().Get("state")
	if !updStates[st] {
		writeErr(w, 400, "bad_state", "state is not an update state")
		return
	}
	writeJSON(w, 200, s.Updates.Items(r.Context(), st))
}

type updateDetail struct {
	updates.Item
	History []updates.Run `json:"history"`
}

func (s *Server) updatesGet(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, updateKeys...)
	it, runs, err := s.Updates.Item(r.Context(), r.PathValue("containerId"))
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, updateDetail{it, runs})
}

func (s *Server) detail(w http.ResponseWriter, r *http.Request, id string) {
	l10n.Keys(r, updateKeys...)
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
	l10n.Keys(r, updateKeys...)
	var in struct {
		Tag string `json:"tag"`
		// Seen: the database warning in the approval; only from one a person gave.
		Seen string `json:"seen"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Tag) > 128 {
		writeErr(w, 400, "bad_tag", "That tag is not valid")
		return
	}
	// A person, or a key whose request a person already approved, decides by
	// themselves; Farranest asks for anything else that is risky.
	person := c.User != nil || c.approved
	actor := updActor(c)
	// The autopilot applying an update a person approved: it is told how it ends.
	if c.User == nil && c.Key == nil {
		if id, err := strconv.ParseInt(r.Header.Get("X-Farranest-Pilot-Action"), 10, 64); err == nil && id > 0 {
			actor = updates.Actor{Name: "pilot", Kind: "system", PilotID: id}
		}
	}
	var run updates.Run
	var err error
	if c.approved {
		run, err = s.Updates.ApplyApproved(r.Context(), r.PathValue("containerId"), in.Tag, in.Seen, actor)
	} else {
		run, err = s.Updates.Apply(r.Context(), r.PathValue("containerId"), in.Tag, actor, person)
	}
	var ae *updates.ApplyError
	if errors.As(err, &ae) && ae.Code == "approval_required" && c.Key != nil {
		s.pinUpdate(r, in.Tag)
		s.requestApproval(w, r, c, s.routeByOp("updatesApply"))
		return
	}
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, run)
}

// pinUpdate makes the approval store the version and the warning the person
// sees, not "whatever is available" when they approve: a check may come
// meanwhile.
func (s *Server) pinUpdate(r *http.Request, tag string) {
	stored := map[string]string{"tag": tag}
	if it, _, err := s.Updates.Item(r.Context(), r.PathValue("containerId")); err == nil {
		if tag == "" && it.Available != nil {
			stored["tag"] = it.Available.Tag
		}
		if db := it.DatabaseFor(stored["tag"]); db != nil {
			stored["seen"] = db.Why
		}
	}
	body, _ := json.Marshal(stored)
	r.Body = io.NopCloser(bytes.NewReader(body))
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
		writeErr(w, 400, "bad_tag", "The tag is too long")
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
		writeErr(w, 409, "disabled", "Update checking is turned off (Settings → Updates)")
		return
	}
	s.Updates.CheckNow()
	writeJSON(w, 202, map[string]bool{"started": true})
}

func (s *Server) updateRunsList(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, updateKeys...)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	runs, err := s.Updates.RunsBefore(r.Context(), r.URL.Query().Get("container"), limit, before)
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, runs)
}

func (s *Server) updateRunsGet(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, updateKeys...)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	run, err := s.Updates.Run(r.Context(), id)
	if err != nil {
		s.updatesErr(w, err)
		return
	}
	writeJSON(w, 200, run)
}

func (s *Server) updateRunsRevert(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, updateKeys...)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	run, err := s.Updates.Revert(r.Context(), id, updActor(c), c.User != nil && !c.Unasked || c.approved)
	var ae *updates.ApplyError
	if errors.As(err, &ae) && ae.Code == "approval_required" && c.Key != nil {
		s.requestApproval(w, r, c, s.routeByOp("updateRunsRevert"))
		return
	}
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
		writeErr(w, 404, "not_found", "This update has no fix proposal")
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
	// The chat's card shows a title, not the diff, and a host fix is written
	// and brought up at once: the person applies it from the update page.
	if c.Via == "chat" && s.Updates.FixOnHost(r.Context(), fixPathID(r)) {
		writeErr(w, 409, "apply_from_update", "The chat can't apply a fix to the compose on the host: open the update and apply it there, where the diff is shown")
		return
	}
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

// fixApprovalDetail is the diff a person approves: the AI wrote it after
// reading untrusted text, so the approval shows every line it changes.
func (s *Server) fixApprovalDetail(ctx context.Context, r *http.Request) string {
	if s.Updates == nil {
		return ""
	}
	f, err := s.Updates.GetFix(ctx, fixPathID(r))
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, file := range f.Files {
		b.WriteString(file.Path + "\n")
		for _, l := range file.Diff {
			b.WriteString(l.Op + " " + l.Text + "\n")
		}
	}
	return b.String()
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
	l10n.Keys(r, updateKeys...)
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
		Token    *string               `json:"token"`
		Repos    []settings.UpdateRepo `json:"repos"`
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
		return fmt.Errorf("How often to check: from 15 minutes to 7 days")
	case in.MinAgeDays < 0 || in.MinAgeDays > 90:
		return fmt.Errorf("The minimum age goes from 0 to 90 days")
	case in.VerifySeconds < 60 || in.VerifySeconds > 7200:
		return fmt.Errorf("The verification window goes from 60 s to 2 h")
	case in.DeployTimeoutSeconds < 60 || in.DeployTimeoutSeconds > 7200:
		return fmt.Errorf("The wait for the deploy goes from 60 s to 2 h")
	case in.DefaultMode != "commit" && in.DefaultMode != "pr" && in.DefaultMode != "pr_automerge":
		return fmt.Errorf("Mode: commit, pr or pr_automerge")
	case len(in.Windows) > 14 || len(in.Git.Repos) > 50 || len(in.Registries) > 20:
		return fmt.Errorf("Too many windows, repos or registries")
	}
	for _, w := range in.Windows {
		if !hhmm.MatchString(w.From) || !hhmm.MatchString(w.To) || w.From == w.To {
			return fmt.Errorf("Each window needs \"from\" and \"to\" in HH:MM format, and they must differ")
		}
		for _, d := range w.Days {
			if d < 1 || d > 7 {
				return fmt.Errorf("Days go from 1 (Monday) to 7 (Sunday)")
			}
		}
	}
	switch in.Git.Provider {
	case "":
		in.Git.Provider = settings.GitProviderGitea
	case settings.GitProviderGitea, settings.GitProviderGitHub:
	default:
		return fmt.Errorf("Git provider: gitea or github")
	}
	if in.Git.Provider == settings.GitProviderGitHub && in.Git.URL == "" {
		in.Git.URL = settings.GitHubAPI
	}
	if in.Git.URL != "" {
		u, err := url.Parse(in.Git.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return fmt.Errorf("The git server address must be http(s)://server, without user or password")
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
			return fmt.Errorf("Each repo needs owner/name and an absolute host folder (e.g. alex/homelab → /srv/stacks)")
		}
		rp.HostPath = path.Clean(rp.HostPath)
	}
	for _, rc := range in.Registries {
		if !hostName.MatchString(rc.Host) {
			return fmt.Errorf("Each registry needs its server (e.g. ghcr.io)")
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
		if err := keepSecret(u.Git.Token, in.Git.Token, oldGitURL, u.Git.URL, "your git server", "the token"); err != nil {
			return err
		}
		if err := s.sealInto(settings.FieldGitToken, &u.Git.Token, in.Git.Token); err != nil {
			return err
		}
		if err := s.sealInto(settings.FieldGitHubToken, &u.ReleaseNotes.GitHubToken, in.ReleaseNotes.GitHubToken); err != nil {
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
			if err := s.sealInto(settings.FieldRegistryPassword, &cred.Password, rc.Password); err != nil {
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
	summary := "Updates: changes saved"
	if turnedOn {
		summary = "Updates: checking for new versions turned on"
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
	s.Updates.RegisterUndo(s.Audit)
}
