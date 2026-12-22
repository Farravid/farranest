package store

import (
	"testing"
	"time"
)

// A query still running when Farranest stops (or a test ends) writes the
// database's files after sql.DB.Close: Close returns when it is done.
func TestCloseWaitsForRunningQueries(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.DB.Query(`SELECT name FROM schema_migrations`)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		rows.Close()
	}()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if n := st.DB.Stats().OpenConnections; n != 0 {
		t.Errorf("%d connections open after Close", n)
	}
}
