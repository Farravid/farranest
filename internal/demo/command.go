package demo

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"

	"github.com/farravid/farranest/internal/caller"
	"github.com/farravid/farranest/internal/housereview"
	"github.com/farravid/farranest/internal/pilotgate"
	"github.com/farravid/farranest/internal/review"
	"github.com/farravid/farranest/internal/vigilante"
)

const pruneImages = "docker image prune --all --force --filter until=720h"

// SeedCommand leaves a command waiting for a person, for the disk the house
// review says is filling up. It goes after the server and atlas are up, because
// what a person approves is tied to the machine as it is.
func SeedCommand(ctx context.Context, db *sql.DB, rev *review.Store, d caller.Doer, now time.Time) {
	var finding, machine int64
	var reason string
	if db.QueryRowContext(ctx, `SELECT id, machine_id, title FROM house_findings WHERE resource='disk:1:/srv' AND ended_at IS NULL
			AND NOT EXISTS(SELECT 1 FROM pilot_actions WHERE action=?)`, pilotgate.CommandRun).Scan(&finding, &machine, &reason) != nil {
		return
	}
	pre, err := vigilante.PrepareCommand(ctx, d, caller.Agent(housereview.Agent, "read", "logs"), machine, pruneImages,
		"The disk /srv fills up with old images: this deletes those no container uses and that are over 30 days old. Farranest has no tool that does it.")
	if err != nil {
		return
	}
	params, _ := json.Marshal(map[string]any{"findingId": finding, "machineId": machine, "command": pruneImages, "sha256": pre.SHA256, "seen": pre.Seen, "why": pre.Why})
	title := "Run a command on " + pre.Machine
	res, err := db.ExecContext(ctx, `INSERT INTO pilot_actions(action,target,title,reason,source,mode,state,note,params,link,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		pilotgate.CommandRun, "finding:"+strconv.FormatInt(finding, 10), title, reason, "agent:"+housereview.Agent, "ask", "awaiting", "Awaiting your approval", string(params), "/automation/review", now.UnixMilli())
	if err != nil {
		return
	}
	id, _ := res.LastInsertId()
	rid := rev.NeedsApproval(ctx, "pilot", id, title, reason, review.NewAction("pilot.approve", map[string]int64{"id": id}))
	db.ExecContext(ctx, `UPDATE pilot_actions SET review_id=? WHERE id=?`, rid, id)
}
