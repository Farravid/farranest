package agent

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/agentproto"
)

// A journal entry too long to read ends the reading with an error: waiting for
// a journalctl nobody reads would hang the log view for good.
func TestLogsEndAtAnEndlessLine(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
case " $* " in *" --all "*) ;; *) exit 3 ;; esac
echo '{"__REALTIME_TIMESTAMP":"1796093444786043","MESSAGE":"hello"}'
head -c 2000000 /dev/zero | tr '\0' x
exec sleep 30
`
	if err := os.WriteFile(filepath.Join(bin, "journalctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got []string
	err := (&Systemd{}).Logs(ctx, "app.service", 10, true, func(l agentproto.LogLine) { got = append(got, l.Line) })
	if !errors.Is(err, bufio.ErrTooLong) || len(got) != 1 {
		t.Errorf("%v, lines %q", err, got)
	}
}
