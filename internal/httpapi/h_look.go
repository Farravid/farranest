package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
)

// Reads inside a machine to find out why something fails (internal/fleet/look.go).

// lookTime reads a moment: RFC 3339, unix milliseconds, or how long ago ("90m",
// "6h", "2d"). 0 when empty.
func lookTime(s string) (int64, bool) {
	if s == "" {
		return 0, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixMilli(), t.UnixMilli() > 0
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, n > 1e11 // seconds would be 1973 as milliseconds
	}
	unit := time.Duration(1)
	if d, ok := strings.CutSuffix(s, "d"); ok {
		s, unit = d+"h", 24
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 || d > 10*365*24*time.Hour/unit {
		return 0, false
	}
	return timeNow().Add(-d * unit).UnixMilli(), true
}

func lookLogsArgs(w http.ResponseWriter, r *http.Request) (agentproto.LookLogsArgs, bool) {
	v := r.URL.Query()
	q := agentproto.LookLogsArgs{Source: "system", Boot: v.Get("boot"), Priority: v.Get("priority"), Text: v.Get("q"), Lines: linesParam(r, 200)}
	switch {
	case v.Get("unit") != "":
		q.Source, q.Unit = "unit", v.Get("unit")
	case v.Get("kernel") == "1" || v.Get("kernel") == "true":
		q.Source = "kernel"
	}
	var ok1, ok2 bool
	q.Since, ok1 = lookTime(v.Get("since"))
	q.Until, ok2 = lookTime(v.Get("until"))
	if !ok1 || !ok2 {
		writeErr(w, 400, "invalid_time", "Write the times as 2026-01-31T22:00:00Z or as how long ago: 90m, 6h, 2d")
		return q, false
	}
	return q, true
}

func (s *Server) lookAnswer(w http.ResponseWriter, v any, err error) {
	if err != nil {
		if strings.Contains(err.Error(), ": 404") { // Docker's
			err = fleet.ErrNotFound
		}
		s.fleetErr(w, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) machineLogs(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	if q, ok := lookLogsArgs(w, r); ok {
		v, err := s.Fleet.LookLogs(r.Context(), id, q)
		s.lookAnswer(w, v, err)
	}
}

func (s *Server) machineProcesses(w http.ResponseWriter, r *http.Request, c *req) {
	if id, ok := machineID(w, r); ok {
		v, err := s.Fleet.LookProcesses(r.Context(), id)
		s.lookAnswer(w, v, err)
	}
}

func (s *Server) machineStorage(w http.ResponseWriter, r *http.Request, c *req) {
	if id, ok := machineID(w, r); ok {
		v, err := s.Fleet.LookDisk(r.Context(), id)
		s.lookAnswer(w, v, err)
	}
}

func (s *Server) machineStorageUsage(w http.ResponseWriter, r *http.Request, c *req) {
	if id, ok := machineID(w, r); ok {
		v, err := s.Fleet.LookUsage(r.Context(), id, r.URL.Query().Get("path"))
		s.lookAnswer(w, v, err)
	}
}

func (s *Server) machineSystemd(w http.ResponseWriter, r *http.Request, c *req) {
	if id, ok := machineID(w, r); ok {
		v, err := s.Fleet.LookUnits(r.Context(), id, agentproto.LookUnitsArgs{State: r.URL.Query().Get("state"), Type: r.URL.Query().Get("type")})
		s.lookAnswer(w, v, err)
	}
}

func (s *Server) machineSystemdUnit(w http.ResponseWriter, r *http.Request, c *req) {
	if id, ok := machineID(w, r); ok {
		v, err := s.Fleet.LookUnit(r.Context(), id, r.PathValue("unit"))
		s.lookAnswer(w, v, err)
	}
}

func (s *Server) machinePorts(w http.ResponseWriter, r *http.Request, c *req) {
	if id, ok := machineID(w, r); ok {
		v, err := s.Fleet.LookPorts(r.Context(), id)
		s.lookAnswer(w, v, err)
	}
}

func (s *Server) machineCheck(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := machineID(w, r)
	if !ok {
		return
	}
	var in fleet.CheckOnce
	if decode(w, r, &in) {
		v, err := s.Fleet.CheckFrom(r.Context(), id, in)
		s.lookAnswer(w, v, err)
	}
}

func (s *Server) containerDetail(w http.ResponseWriter, r *http.Request, c *req) {
	v, err := s.Fleet.LookContainer(r.Context(), r.PathValue("id"))
	s.lookAnswer(w, v, err)
}

func (s *Server) containerLogSearch(w http.ResponseWriter, r *http.Request, c *req) {
	if q, ok := lookLogsArgs(w, r); ok {
		v, err := s.Fleet.LookContainerLogs(r.Context(), r.PathValue("id"), q)
		s.lookAnswer(w, v, err)
	}
}

func (s *Server) containerFiles(w http.ResponseWriter, r *http.Request, c *req) {
	v, err := s.Fleet.LookFiles(r.Context(), r.PathValue("id"))
	s.lookAnswer(w, v, err)
}

func (s *Server) containerFile(w http.ResponseWriter, r *http.Request, c *req) {
	v, err := s.Fleet.LookFile(r.Context(), r.PathValue("id"), r.URL.Query().Get("path"))
	s.lookAnswer(w, v, err)
}
