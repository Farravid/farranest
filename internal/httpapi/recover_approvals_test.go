package httpapi

import (
	"context"
	"strings"
	"testing"
)

// The hub stopped between marking an approval and saving how it went.
func TestRecoverApprovalsFailsTheUnfinished(t *testing.T) {
	c := newServer(t)
	insert := func(status string, result any) int64 {
		res, err := c.srv.Store.DB.Exec(`INSERT INTO approvals(key_id,key_name,method,path,summary,requested_at,expires_at,status,result_status) VALUES(1,'hermes','DELETE','/api/v1/services/1','x',1,2,?,?)`, status, result)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	cut, done, rejected := insert("approved", nil), insert("approved", 200), insert("rejected", nil)
	c.srv.RecoverApprovals(context.Background())
	for id, want := range map[int64]string{cut: "failed", done: "approved", rejected: "rejected"} {
		var status, body string
		c.srv.Store.DB.QueryRow(`SELECT status, coalesce(result_body,'') FROM approvals WHERE id=?`, id).Scan(&status, &body)
		if status != want || (id == cut) != strings.Contains(body, "unknown whether") {
			t.Errorf("approval %d: %s %q, want %s", id, status, body, want)
		}
	}
}
