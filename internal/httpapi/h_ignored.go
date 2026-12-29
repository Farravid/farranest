package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/audit"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/search"
)

// ignoredItem is something Farranest would add on its own and does not, because
// a person removed it.
type ignoredItem struct {
	Kind      string    `json:"kind"` // service | container | threshold
	Ref       string    `json:"ref"`
	Name      string    `json:"name"`
	MachineID int64     `json:"machineId,omitempty"`
	Machine   string    `json:"machine,omitempty"`
	Metric    string    `json:"metric,omitempty"`
	Target    string    `json:"target,omitempty"`
	Severity  string    `json:"severity,omitempty"`
	At        time.Time `json:"at"`
}

// ignoredKinds are the ones this list gives back. The table also remembers a
// rejected machine (only its own enrolment brings it back), a discovery source
// switched off (it has its switch in Settings) and questions already asked.
var ignoredKinds = []string{"service", "container", "threshold"}

func (s *Server) ignored(ctx context.Context) ([]ignoredItem, error) {
	rows, err := s.Store.DB.QueryContext(ctx, `SELECT i.resource, i.ref, i.at, coalesce(d.name,'') FROM ignored i
		LEFT JOIN discovered d ON i.resource='service' AND d.source||':'||d.source_ref=i.ref ORDER BY i.at DESC, i.ref`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ignoredItem{}
	for rows.Next() {
		var it ignoredItem
		var at int64
		if err := rows.Scan(&it.Kind, &it.Ref, &at, &it.Name); err != nil {
			return nil, err
		}
		if !slices.Contains(ignoredKinds, it.Kind) {
			continue
		}
		it.At = time.UnixMilli(at)
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // ReadIgnored may query
	for i := range out {
		it := &out[i]
		if it.Kind == "service" {
			_, ref, _ := strings.Cut(it.Ref, ":")
			it.Name = cmp.Or(it.Name, ref)
		} else if s.Fleet != nil {
			if d, ok := s.Fleet.ReadIgnored(it.Kind, it.Ref); ok {
				it.Name, it.MachineID, it.Machine = d.Name, d.MachineID, d.Machine
				it.Metric, it.Target, it.Severity = d.Metric, d.Target, d.Severity
			}
		}
		it.Name = cmp.Or(it.Name, it.Ref)
	}
	return out, nil
}

func (s *Server) ignoredList(w http.ResponseWriter, r *http.Request, c *req) {
	list, err := s.ignored(r.Context())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	q := r.URL.Query().Get("q")
	out := slices.DeleteFunc(list, func(it ignoredItem) bool { return !search.Matches(q, it.Name, it.Ref, it.Machine) })
	writeJSON(w, 200, out)
}

// ignoredUndo: since tells what came back because of this from what was there.
type ignoredUndo struct {
	Kind  string    `json:"kind"`
	Ref   string    `json:"ref"`
	Since time.Time `json:"since"`
}

// ignoredStop lets Farranest add it again. It creates nothing here: the next
// reading of the machine, or the discovery it starts, does.
func (s *Server) ignoredStop(w http.ResponseWriter, r *http.Request, c *req) {
	var in struct{ Kind, Ref string }
	if !decode(w, r, &in) {
		return
	}
	ctx := r.Context()
	list, err := s.ignored(ctx)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	i := slices.IndexFunc(list, func(it ignoredItem) bool { return it.Kind == in.Kind && it.Ref == in.Ref })
	if i < 0 {
		writeErr(w, 404, "not_found", "Farranest is not ignoring that: use the kind and ref of the ignored list")
		return
	}
	it, now := list[i], time.Now()
	if _, err := s.Store.DB.ExecContext(ctx, `DELETE FROM ignored WHERE resource=? AND ref=?`, it.Kind, it.Ref); err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	if it.Kind == "service" {
		s.Store.DB.ExecContext(ctx, `UPDATE discovered SET state='pending' WHERE state='dismissed' AND source||':'||source_ref=?`, it.Ref)
		s.Hub.Publish("discovered", map[string]any{})
		s.Discovery.Trigger()
	}
	s.Audit.Record(ctx, c.actor(), "ignored.stop", "ignored:"+it.Kind+":"+it.Ref, fmt.Sprintf("“%s” is no longer ignored: Farranest adds it again when it finds it", it.Name),
		audit.NewUndo("ignored.restore", ignoredUndo{it.Kind, it.Ref, now}))
	writeJSON(w, 200, it)
}

// restoreIgnored ignores it again and removes what came back meanwhile.
func (s *Server) restoreIgnored(ctx context.Context, data json.RawMessage) error {
	var d ignoredUndo
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	if d.Kind != "service" {
		review.Ignore(ctx, s.Store.DB, d.Kind, d.Ref)
		if s.Fleet != nil {
			s.Fleet.ForgetReturned(ctx, d.Kind, d.Ref, d.Since)
		}
		return nil
	}
	item := autoItem{Ref: d.Ref}
	s.Store.DB.QueryRowContext(ctx, `SELECT id FROM discovered WHERE source||':'||source_ref=?`, d.Ref).Scan(&item.DiscoveredID)
	s.Store.DB.QueryRowContext(ctx, `SELECT id FROM services WHERE source||':'||source_ref=? AND created_at>=?`, d.Ref, d.Since.UnixMilli()).Scan(&item.ServiceID)
	if item.ServiceID != 0 {
		// Not every monitor of the card: accepting it also takes in the one its container
		// had, and a person may have added another.
		rows, err := s.Store.DB.QueryContext(ctx, `SELECT id FROM monitors WHERE deleted_at IS NULL AND created_at>=? AND json_valid(config) AND json_extract(config,'$.serviceId')=?
			AND NOT EXISTS (SELECT 1 FROM audit WHERE action='monitor.create' AND target='monitor:'||monitors.id)`, d.Since.UnixMilli(), item.ServiceID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				item.MonitorIDs = append(item.MonitorIDs, id)
			}
		}
		rows.Close()
	}
	b, _ := json.Marshal(map[string]any{"items": []autoItem{item}})
	return s.forgetServices(ctx, b)
}
