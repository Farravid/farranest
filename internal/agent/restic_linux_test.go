package agent

import (
	"strings"
	"testing"
)

func TestIsTransient(t *testing.T) {
	for name, want := range map[string]bool{
		"farranest-restic-3f712555338c.service":       true,
		"farranest-copia-borra-0123456789ab.service":  true,
		"farranest-task-fotos-a-nas.service":          false,
		"farranest-task-x-0123456789ab.service":       false, // a task named like a transient
		"farranest-restic-3f712555338c.timer":         false,
		"farranest-restic-3F712555338C.service":       false,
		"farranest-agent.service":                     false,
		"docker.service":                              false,
		"farranest-restic-3f712555338c.service.extra": false,
	} {
		if got := isTransient(name); got != want {
			t.Errorf("isTransient(%q) = %v, quería %v", name, got, want)
		}
	}
}

func TestFailureError(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		b.WriteString("línea " + string(rune('A'+i%26)) + "\n")
	}
	msg := failureError("restic", []byte(b.String()), nil).Error()
	if got := strings.Count(msg, "\n") + 1; got != 20 {
		t.Errorf("líneas = %d, quería 20", got)
	}
	if !strings.HasPrefix(msg, "restic falló: ") {
		t.Errorf("prefijo: %q", msg)
	}
	if m := failureError("x", nil, []byte("solo stdout")).Error(); !strings.Contains(m, "solo stdout") {
		t.Errorf("sin recurrir a stdout: %q", m)
	}
	if m := failureError("x", nil, nil).Error(); !strings.Contains(m, "sin salida") {
		t.Errorf("vacío: %q", m)
	}
}
