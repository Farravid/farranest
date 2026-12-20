package httpapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/farravid/farranest/internal/kumaimport"
	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/settings"
)

// kumaMaxUpload bounds the kuma.db a person can upload (a var for tests).
var kumaMaxUpload int64 = 256 << 20

func (s *Server) importRoutes() []Route {
	return []Route{
		r("POST", "/import/uptime-kuma/preview", "Import", "kumaImportPreview", "Reads an Uptime Kuma 2 database (multipart field \"file\") and lists what would be created and what has no equivalent; changes nothing", "admin").person().upload().with(s.kumaPreview).io("", "KumaReport"),
		r("POST", "/import/uptime-kuma", "Import", "kumaImport", "Imports the monitors, notification channels and maintenance windows of an Uptime Kuma 2 database (multipart field \"file\")", "admin").person().upload().with(s.kumaApply).io("", "KumaReport"),
	}
}

func (s *Server) kumaPreview(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, "reason")
	if p, ok := s.kumaPlan(w, r); ok {
		writeJSON(w, 200, p.Report)
	}
}

// kumaPlan copies the upload to a private temporary file (the importer never
// opens a path the person chose), reads it and plans the import against what
// Farranest already has.
func (s *Server) kumaPlan(w http.ResponseWriter, r *http.Request) (kumaimport.Plan, bool) {
	limit := kumaMaxUpload
	r.Body = http.MaxBytesReader(w, r.Body, limit+1<<20)
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, 400, "no_file", "Send the kuma.db file in the \"file\" field")
		return kumaimport.Plan{}, false
	}
	tmp, err := os.CreateTemp("", "farranest-kuma-*.db")
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return kumaimport.Plan{}, false
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	found := false
	for {
		part, err := mr.NextPart()
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				writeErr(w, 413, "too_large", fmt.Sprintf("The file is larger than %d MiB", limit>>20))
				return kumaimport.Plan{}, false
			}
			break
		}
		if part.FormName() != "file" {
			continue
		}
		n, err := io.Copy(tmp, io.LimitReader(part, limit+1))
		var mbe *http.MaxBytesError
		if n > limit || errors.As(err, &mbe) {
			writeErr(w, 413, "too_large", fmt.Sprintf("The file is larger than %d MiB", limit>>20))
			return kumaimport.Plan{}, false
		}
		if err != nil {
			writeErr(w, 400, "no_file", "The upload was cut off")
			return kumaimport.Plan{}, false
		}
		found = n > 0
		break
	}
	if !found {
		writeErr(w, 400, "no_file", "Send the kuma.db file in the \"file\" field")
		return kumaimport.Plan{}, false
	}
	tmp.Close()
	k, err := kumaimport.Read(r.Context(), tmp.Name())
	switch {
	case errors.Is(err, kumaimport.ErrTooOld):
		writeErr(w, 400, "kuma_too_old", "This is an Uptime Kuma 1 database: open it once with Uptime Kuma 2 to migrate it, then import it")
		return kumaimport.Plan{}, false
	case err != nil:
		writeErr(w, 400, "not_kuma", "The file is not an Uptime Kuma database")
		return kumaimport.Plan{}, false
	}
	ex := kumaimport.Existing{PushTokens: map[string]bool{}}
	for _, v := range s.Engine.Views() {
		ex.Monitors = append(ex.Monitors, v.Config)
	}
	// Deleted monitors keep their token (it is unique in the table).
	if rows, err := s.Store.DB.QueryContext(r.Context(), `SELECT push_token FROM monitors WHERE push_token IS NOT NULL`); err == nil {
		for rows.Next() {
			var t string
			rows.Scan(&t)
			ex.PushTokens[t] = true
		}
		rows.Close()
	}
	for _, ch := range s.Settings.Get().Notifications.Shoutrrr {
		ex.Channels = append(ex.Channels, ch.Name)
	}
	return kumaimport.Build(k, ex, time.Local, time.Now()), true
}

func (s *Server) kumaApply(w http.ResponseWriter, r *http.Request, c *req) {
	l10n.Keys(r, "reason")
	p, ok := s.kumaPlan(w, r)
	if !ok {
		return
	}
	rep := &p.Report
	fail := func(items []kumaimport.Item, i int, err error) {
		items[i].Action, items[i].Reason = "skip", "invalid"
		items[i].Notes = append(items[i].Notes, kumaimport.Note{Code: "invalid", Value: err.Error()})
	}
	ids := map[int64]int64{}
	var monitors, channels, windows int
	for _, pm := range p.Monitors {
		v, err := s.Engine.Import(r.Context(), pm.Config, pm.Token)
		if err != nil {
			fail(rep.Monitors, pm.Item, err)
			continue
		}
		ids[pm.KumaID] = v.ID
		rep.Monitors[pm.Item].ID = v.ID
		monitors++
	}
	if len(p.Channels) > 0 {
		_, err := s.Settings.Update(r.Context(), func(a *settings.All) error {
			for _, pc := range p.Channels {
				sealed, err := s.Settings.Seal(settings.FieldShoutrrrURL, pc.URL)
				if err != nil {
					return err
				}
				id := newShoutrrrID()
				a.Notifications.Shoutrrr = append(a.Notifications.Shoutrrr, settings.ShoutrrrConf{ID: id, Name: pc.Name, URL: sealed, Enabled: pc.Enabled})
				rep.Notifications[pc.Item].ID = id
			}
			return nil
		})
		if err != nil {
			for _, pc := range p.Channels {
				fail(rep.Notifications, pc.Item, errors.New("not_saved"))
			}
		} else {
			channels = len(p.Channels)
			s.Hub.Publish("settings", map[string]string{"section": "notifications"})
		}
	}
	for _, pw := range p.Windows {
		win := pw.Window
		for _, k := range pw.KumaMonitors {
			if id, ok := ids[k]; ok {
				win.MonitorIDs = append(win.MonitorIDs, id)
			}
		}
		// No monitors would mean every monitor.
		if len(win.MonitorIDs) == 0 {
			rep.Maintenance[pw.Item].Action, rep.Maintenance[pw.Item].Reason = "skip", "maintenance_no_monitors"
			continue
		}
		id, err := s.Engine.OpenWindow(r.Context(), win)
		if err != nil {
			fail(rep.Maintenance, pw.Item, err)
			continue
		}
		rep.Maintenance[pw.Item].ID = id
		windows++
	}
	rep.Applied = true
	s.Audit.Record(r.Context(), c.actor(), "import.kuma", "import:uptime-kuma",
		fmt.Sprintf("Imported from Uptime Kuma: %d monitors, %d notification channels, %d maintenance windows", monitors, channels, windows), nil)
	s.Hub.Publish("monitor", map[string]any{"import": monitors})
	writeJSON(w, 200, rep)
}
