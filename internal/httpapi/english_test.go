package httpapi

import (
	"fmt"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/l10n"
	"github.com/farravid/farranest/internal/notify"
)

// The recovery notice is English plus its Spanish translation, never a mix.
func TestRecoveryNoticeNamesTheFixInEnglish(t *testing.T) {
	c, _, _ := newFleetServer(t)
	c.setup()
	inc := openIncident(t, c)
	c.srv.Store.DB.Exec(`INSERT INTO incident_remediations(incident_id,actor,action,at,check_at) VALUES(?,'key:hermes','restart web',1,2)`, inc)
	n := notify.Notification{Event: "alert.resolved", AlertIDs: []int64{inc}, Message: "Caddy"}
	c.srv.decorate(&n)
	if want := "Caddy\nAfter: restart web (key:hermes)."; n.Message != want {
		t.Fatalf("message %q, want %q", n.Message, want)
	}
	if got := l10n.Translate("es", n.Message); !strings.HasSuffix(got, "Tras: restart web (key:hermes).") {
		t.Fatalf("Spanish %q", got)
	}
}

// The activity log stores English, like every other entry.
func TestReviewDecisionIsAuditedInEnglish(t *testing.T) {
	c, _, _ := newFleetServer(t)
	c.setup()
	tok := c.newKey("hermes", []string{"read", "destructive"}, false)
	_, out := c.bearer(tok, "DELETE", fmt.Sprintf("/api/v1/services/%d", newService(t, c, "Jellyfin")), nil)
	var rid int64
	c.srv.Store.DB.QueryRow(`SELECT review_id FROM approvals WHERE id=?`, int64(out["approval"].(map[string]any)["id"].(float64))).Scan(&rid)
	if resp, _ := c.do("POST", fmt.Sprintf("/api/v1/review/%d/reject", rid), nil, true); resp.StatusCode != 200 {
		t.Fatalf("reject: %d", resp.StatusCode)
	}
	var sum string
	c.srv.Store.DB.QueryRow(`SELECT summary FROM audit WHERE action='review.reject'`).Scan(&sum)
	if !strings.HasPrefix(sum, "Rejected: ") {
		t.Fatalf("summary %q", sum)
	}
	if got := l10n.Translate("es", sum); !strings.HasPrefix(got, "Rechazado: ") {
		t.Fatalf("Spanish %q", got)
	}
	if got := l10n.Translate("es", "Approved: Restart (requested by hermes)"); got != "Aprobado: Restart (lo pidió hermes)" {
		t.Fatalf("the longer phrase no longer matches: %q", got)
	}
}
