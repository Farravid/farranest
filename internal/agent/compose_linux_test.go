package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// docker runs Compose in another process: out of time, both stop, and nobody
// waits for the output the second one still has open.
func TestRunProgramStopsWhatItStarted(t *testing.T) {
	t.Parallel()
	late := filepath.Join(t.TempDir(), "late")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := runProgram(ctx, "sh", "-c", `(sleep 2; touch "$0") & wait`, late); err == nil {
		t.Error("a command cut short gave no error")
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Errorf("it returned after %v", d)
	}
	time.Sleep(time.Until(start.Add(2500 * time.Millisecond)))
	if _, err := os.Stat(late); err == nil {
		t.Error("the child went on after the time was over")
	}
}

// A compose file can name any variable: the agent's own never reach it.
func TestRunProgramHidesTheAgentsEnvironment(t *testing.T) {
	t.Setenv("FARRANEST_AGENT_EXAMPLE", "secret")
	t.Setenv("DOCKER_HOST", "tcp://192.0.2.10:2375")
	out, err := runProgram(context.Background(), "env")
	if err != nil || strings.Contains(string(out), "FARRANEST_AGENT_EXAMPLE") || !strings.Contains(string(out), "DOCKER_HOST=tcp://192.0.2.10:2375") {
		t.Errorf("%v: %s", err, out)
	}
}
