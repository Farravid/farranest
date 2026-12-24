package httpapi

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/farravid/farranest/internal/dockerapi"
	"github.com/farravid/farranest/internal/fleet"
)

// dockerPrune frees space on the hub's own host: dangling images or the build
// cache. Asked with an API key it never reaches here without a person's
// approval (the route is Destructive).
func (s *Server) dockerPrune(w http.ResponseWriter, r *http.Request, c *req) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, 400, "bad_id", "")
		return
	}
	if id != s.Fleet.LocalID() {
		writeErr(w, 400, "host_only", "Docker can only be pruned on Farranest's host")
		return
	}
	var in struct {
		What string `json:"what"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.What != "images" && in.What != "builder" {
		writeErr(w, 400, "bad_what", "what must be \"images\" or \"builder\"; volumes are not pruned from Farranest")
		return
	}
	var res *dockerapi.PruneResult
	switch {
	case s.Cfg.Demo:
		res = &dockerapi.PruneResult{What: in.What, Deleted: []string{"sha256:3f1c…", "sha256:9ab0…"}, SpaceReclaimed: 3_221_225_472}
	case s.Prune == nil:
		writeErr(w, 503, "prune_unavailable", "There is no socket proxy to prune with (FARRANEST_DOCKER_PRUNE_HOST)")
		return
	default:
		res, err = s.Prune.Prune(r.Context(), in.What)
		if fleet.NoAnswer(err) {
			s.fleetErr(w, err)
			return
		}
		if err != nil {
			writeErr(w, 502, "docker", err.Error())
			return
		}
	}
	s.Audit.Record(r.Context(), c.actor(), "docker.prune", fmt.Sprintf("machine:%d", id),
		pruneAudit(in.What, len(res.Deleted), float64(res.SpaceReclaimed)/1e9), nil)
	writeJSON(w, 200, res)
}

func pruneAudit(what string, items int, gb float64) string {
	if what == "images" {
		return fmt.Sprintf("Pruned unused images: %d items, %.1f GB freed", items, gb)
	}
	return fmt.Sprintf("Pruned the build cache: %d items, %.1f GB freed", items, gb)
}
