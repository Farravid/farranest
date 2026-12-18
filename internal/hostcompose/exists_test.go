package hostcompose

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// The agent answers a missing file with the os error; anything else is not
// knowing.
func TestExists(t *testing.T) {
	answer := map[string]error{
		"/srv/a/compose.yaml": nil,
		"/srv/b/compose.yaml": errors.New("lstat /srv/b/compose.yaml: no such file or directory"),
		"/srv/c/compose.yaml": errors.New("/srv/c/compose.yaml está fuera de compose.roots"),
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
		ok, err := c.Exists(context.Background(), 1, p)
		if ok != want[0] || (err == nil) != want[1] {
			t.Errorf("%s: %v %v", p, ok, err)
		}
	}
}
