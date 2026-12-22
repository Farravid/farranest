package httpapi

import "testing"

// A 204 without saving left the wizard open with no reason shown.
func TestSetupCompleteSaysWhenItWasNotSaved(t *testing.T) {
	c := newServer(t)
	c.setup()
	for _, on := range []string{"INSERT", "UPDATE"} {
		if _, err := c.srv.Store.DB.Exec(`CREATE TRIGGER full_` + on + ` BEFORE ` + on + ` ON kv BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
			t.Fatal(err)
		}
	}
	if resp, _ := c.do("POST", "/api/v1/setup/complete", nil, true); resp.StatusCode != 500 {
		t.Fatalf("got %d, want 500", resp.StatusCode)
	}
}
