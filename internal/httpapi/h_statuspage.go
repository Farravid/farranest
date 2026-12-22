package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/statuspage"
)

const (
	statusMaxItems = 100
	statusMaxName  = 60
)

func (s *Server) statusPageRoutes() []Route {
	return []Route{
		r("GET", "/status-page", "Settings", "statusPageGet", "The public status page: which monitors it shows, under which names, and whether its port is open", "admin").with(s.statusPageGet).io("", "StatusPage"),
		r("PUT", "/status-page", "Settings", "statusPagePut", "Saves the public status page and opens or closes its port", "admin").person().with(s.statusPagePut).io("StatusPageInput", "StatusPage"),
	}
}

type statusItemInput struct {
	MonitorID int64  `json:"monitorId"`
	Name      string `json:"name"`
	Group     string `json:"group"`
}

func (s *Server) statusPageView(w http.ResponseWriter, r *http.Request) {
	conf := s.Settings.Get().StatusPage
	created, err := statuspage.CreatedAt(r.Context(), s.Store.DB)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	// What the page leaves out is not in the form either, so saving it again
	// never publishes a monitor that got a deleted one's id.
	items := []statusItemInput{}
	for _, it := range conf.Items {
		if statuspage.Current(it, created) {
			items = append(items, statusItemInput{it.MonitorID, it.Name, it.Group})
		}
	}
	listening, lerr := s.StatusPage.Listening()
	listenErr := ""
	if lerr != nil {
		listenErr = lerr.Error()
	}
	writeJSON(w, 200, map[string]any{"enabled": conf.Enabled, "title": conf.Title, "items": items,
		"address": s.StatusPage.Addr, "listening": listening, "listenError": listenErr})
}

func (s *Server) statusPageGet(w http.ResponseWriter, r *http.Request, c *req) {
	s.statusPageView(w, r)
}

func (s *Server) statusPagePut(w http.ResponseWriter, r *http.Request, c *req) {
	var in struct {
		Enabled bool              `json:"enabled"`
		Title   string            `json:"title"`
		Items   []statusItemInput `json:"items"`
	}
	if !decode(w, r, &in) {
		return
	}
	next, err := s.statusPageConf(in.Enabled, in.Title, in.Items, time.Now())
	var fe *fieldErr
	if errors.As(err, &fe) {
		writeErr(w, 400, fe.code, fe.msg)
		return
	}
	prev, err := s.Settings.Update(r.Context(), func(a *settings.All) error { a.StatusPage = next; return nil })
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	msg := "Public status page: changes saved"
	if next.Enabled != prev.StatusPage.Enabled {
		msg = "Public status page turned off"
		if next.Enabled {
			msg = "Public status page turned on"
		}
	}
	s.Audit.Record(r.Context(), c.actor(), "settings.statuspage", "settings:statuspage", msg, audit.NewUndo("settings.restore", prev))
	s.Hub.Publish("settings", map[string]string{"section": "statuspage"})
	s.statusPageView(w, r)
}

func (s *Server) statusPageConf(enabled bool, title string, in []statusItemInput, now time.Time) (settings.StatusPage, error) {
	next := settings.StatusPage{Enabled: enabled, Title: strings.TrimSpace(title), Items: []settings.StatusItem{}}
	tooLong := &fieldErr{"too_long", fmt.Sprintf("Titles, names and groups can have up to %d characters", statusMaxName)}
	if utf8.RuneCountInString(next.Title) > statusMaxName {
		return next, tooLong
	}
	if len(in) > statusMaxItems {
		return next, &fieldErr{"too_many", fmt.Sprintf("The status page can show up to %d monitors", statusMaxItems)}
	}
	seen := map[int64]bool{}
	for _, it := range in {
		cfg, _, ok := s.Engine.Snapshot(it.MonitorID)
		if !ok || seen[it.MonitorID] {
			return next, &fieldErr{"unknown_monitor", "One of the chosen monitors no longer exists or is repeated: reload the page"}
		}
		seen[it.MonitorID] = true
		item := settings.StatusItem{MonitorID: it.MonitorID, Name: strings.TrimSpace(it.Name), Group: strings.TrimSpace(it.Group), Since: now}
		if item.Name == "" {
			return next, &fieldErr{"name_required", fmt.Sprintf("Write the public name of %q", cfg.Name)}
		}
		if utf8.RuneCountInString(item.Name) > statusMaxName || utf8.RuneCountInString(item.Group) > statusMaxName {
			return next, tooLong
		}
		next.Items = append(next.Items, item)
	}
	if enabled && len(next.Items) == 0 {
		return next, &fieldErr{"nothing_chosen", "Choose at least one monitor before turning the page on"}
	}
	return next, nil
}
