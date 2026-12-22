package hostcompose

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/farravid/farranest/internal/upd"
)

// The agent answers a missing file with the os error; anything else is not
// knowing.
func TestHasServiceWithoutOneLooksForTheFile(t *testing.T) {
	answer := map[string]error{
		"/srv/a/compose.yaml": nil,
		"/srv/b/compose.yaml": errors.New("lstat /srv/b/compose.yaml: no such file or directory"),
		"/srv/c/compose.yaml": errors.New("/srv/c/compose.yaml is outside compose.roots"),
	}
	c := Client{}
	c.Call = func(ctx context.Context, machineID int64, name string, args any) (json.RawMessage, error) {
		b, _ := json.Marshal(args)
		var a struct{ Path string }
		json.Unmarshal(b, &a)
		if err := answer[a.Path]; err != nil {
			return nil, err
		}
		return json.RawMessage(`{"path":"` + a.Path + `"}`), nil
	}
	for p, want := range map[string][2]bool{"/srv/a/compose.yaml": {true, true}, "/srv/b/compose.yaml": {false, true}, "/srv/c/compose.yaml": {false, false}} {
		ok, err := c.HasService(context.Background(), 1, p, "")
		if ok != want[0] || (err == nil) != want[1] {
			t.Errorf("%s: %v %v", p, ok, err)
		}
	}
}

// A compose file with several apps outlives each of them: an app is gone when
// its service leaves the file.
func TestHasServiceLooksInsideTheFile(t *testing.T) {
	files := map[string]string{
		"/srv/media/compose.yaml":   "services:\n  player:\n    image: acme/player:1\n  # indexer:\n  #   image: acme/indexer:1\n",
		"/srv/media/include.yaml":   "include:\n  - indexer/compose.yaml\nservices:\n  player:\n    image: acme/player:1\n",
		"/srv/media/malformed.yaml": "services:\n  player: [\n",
	}
	c := agent(files, nil)
	for _, x := range []struct {
		file, service string
		want          bool
	}{
		{"/srv/media/compose.yaml", "player", true},
		{"/srv/media/compose.yaml", "indexer", false},
		{"/srv/media/include.yaml", "indexer", true},
		{"/srv/media/malformed.yaml", "indexer", true},
	} {
		if ok, err := c.HasService(context.Background(), 1, x.file, x.service); ok != x.want || err != nil {
			t.Errorf("%s in %s: %v %v", x.service, x.file, ok, err)
		}
	}
}

// The agent drops its copy when a write fails, so no copy means nothing was
// written: going back has nothing to do. Any other error is still one.
func TestRestoreWithoutCopyIsNothingToDo(t *testing.T) {
	for msg, ok := range map[string]bool{
		"there is no saved copy with id run-7":                                 true,
		"/srv/a/compose.yaml has changed since Farranest wrote it: left alone": false,
	} {
		c := Client{Call: func(context.Context, int64, string, any) (json.RawMessage, error) { return nil, errors.New(msg) }}
		if err := c.Restore(context.Background(), upd.HostEdit{ID: "run-7", MachineID: 1}); (err == nil) != ok {
			t.Errorf("%s: %v", msg, err)
		}
	}
}
