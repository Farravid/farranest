package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckConfig(t *testing.T) {
	dir := t.TempDir()
	good, bad := filepath.Join(dir, "good.yaml"), filepath.Join(dir, "bad.yaml")
	// A CI has no secrets: that the variable is unset is not an error here.
	os.WriteFile(good, []byte("version: 1\nmonitors:\n  a: {name: A, type: http, target: https://a.example.com, auth: {type: bearer, token: {env: UNSET_IN_CI}}}\n"), 0o600)
	os.WriteFile(bad, []byte("version: 1\nmonitors:\n  a: {name: A, type: htp}\n"), 0o600)
	for _, c := range []struct {
		args []string
		code int
		says string
	}{
		{[]string{"validate", good}, 0, "monitors: 1"},
		{[]string{"validate", bad}, 1, bad + ":3: monitors.a: "},
		{[]string{"validate", filepath.Join(dir, "none.yaml")}, 1, "does not exist"},
		{[]string{"validate"}, 2, "usage"},
		{nil, 2, "usage"},
	} {
		var out bytes.Buffer
		if code := checkConfig(c.args, &out, &out); code != c.code || !strings.Contains(out.String(), c.says) {
			t.Errorf("%v: %d %s", c.args, code, out.String())
		}
	}
}
