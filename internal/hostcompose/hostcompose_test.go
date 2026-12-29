package hostcompose

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/fleet"
	"github.com/farravid/farranest/internal/gitops"
	"github.com/farravid/farranest/internal/upd"
)

func agent(files map[string]string, refuse error) *Client {
	return &Client{Call: func(_ context.Context, _ int64, name string, args any) (json.RawMessage, error) {
		if refuse != nil {
			return nil, refuse
		}
		p := args.(agentproto.ComposeReadArgs).Path
		c, ok := files[p]
		if !ok {
			return nil, errors.New("no such file")
		}
		return json.Marshal(agentproto.ComposeFile{Path: p, Content: []byte(c)})
	}}
}

func TestLocate(t *testing.T) {
	ctx := context.Background()
	files := map[string]string{
		"/opt/appdata/nc/compose.yml":  "services:\n  db:\n    image: postgres:18-alpine\n",
		"/opt/appdata/nc/override.yml": "services:\n  app:\n    image: nextcloud:35.0.1-apache\n",
		"/opt/appdata/im/compose.yml":  "services:\n  server:\n    image: ghcr.io/immich-app/immich-server:${IMMICH_VERSION}\n",
	}
	c := agent(files, nil)
	loc, err := c.Locate(ctx, 1, "nc", "/opt/appdata/nc", []string{"/opt/appdata/nc/compose.yml", "override.yml"}, "app", "nextcloud:35.0.1-apache")
	if err != nil || loc == nil || loc.Path != "/opt/appdata/nc/override.yml" || loc.Line != 3 || len(loc.Files) != 2 {
		t.Fatalf("%+v %v", loc, err)
	}
	// A variable in image: Farranest must not edit it.
	loc, err = c.Locate(ctx, 1, "im", "/opt/appdata/im", []string{"/opt/appdata/im/compose.yml"}, "server", "ghcr.io/immich-app/immich-server:v3")
	if err == nil || loc == nil || loc.Line != 0 {
		t.Fatalf("variable: %+v %v", loc, err)
	}
	// A stack split over files: the version that runs is in the second one
	// (atlas has two docker-compose.prod.yml stacks).
	files["/opt/appdata/web/docker-compose.yml"] = "services:\n  app:\n    image: acme/app:1.0\n"
	files["/opt/appdata/web/docker-compose.prod.yml"] = "services:\n  app:\n    image: acme/app:1.1\n"
	loc, err = c.Locate(ctx, 1, "web", "/opt/appdata/web", []string{"/opt/appdata/web/docker-compose.yml", "/opt/appdata/web/docker-compose.prod.yml"}, "app", "acme/app:1.1")
	if err != nil || loc == nil || loc.Path != "/opt/appdata/web/docker-compose.prod.yml" || loc.Line != 3 {
		t.Fatalf("two files: %+v %v", loc, err)
	}
	// Compose takes the image from the last file that sets it: with the same
	// line in both, the override is the one to change.
	files["/opt/appdata/web/docker-compose.yml"] = "services:\n  app:\n    image: acme/app:1.1\n"
	loc, err = c.Locate(ctx, 1, "web", "/opt/appdata/web", []string{"/opt/appdata/web/docker-compose.yml", "/opt/appdata/web/docker-compose.prod.yml"}, "app", "acme/app:1.1")
	if err != nil || loc == nil || loc.Path != "/opt/appdata/web/docker-compose.prod.yml" || len(loc.Files) != 2 || loc.Files[0] != "/opt/appdata/web/docker-compose.yml" {
		t.Fatalf("both set it: %+v %v", loc, err)
	}
	// An override that only adds environment doesn't set the image.
	files["/opt/appdata/web/docker-compose.prod.yml"] = "services:\n  app:\n    environment:\n      - A=1\n"
	loc, err = c.Locate(ctx, 1, "web", "/opt/appdata/web", []string{"/opt/appdata/web/docker-compose.yml", "/opt/appdata/web/docker-compose.prod.yml"}, "app", "acme/app:1.1")
	if err != nil || loc == nil || loc.Path != "/opt/appdata/web/docker-compose.yml" || loc.Line != 3 {
		t.Fatalf("override without image: %+v %v", loc, err)
	}
	// The override's image line uses a variable: it decides, so a person.
	files["/opt/appdata/web/docker-compose.prod.yml"] = "services:\n  app:\n    image: acme/app:${TAG}\n"
	loc, err = c.Locate(ctx, 1, "web", "/opt/appdata/web", []string{"/opt/appdata/web/docker-compose.yml", "/opt/appdata/web/docker-compose.prod.yml"}, "app", "acme/app:1.1")
	if !gitops.IsNeedsPerson(err) || loc == nil || loc.Path != "/opt/appdata/web/docker-compose.prod.yml" || loc.Line != 0 {
		t.Fatalf("override with a variable: %+v %v", loc, err)
	}
	// The override can't be read: it may be the one that sets the image, and
	// a change of the first file would do nothing.
	files["/opt/appdata/web/docker-compose.yml"] = "services:\n  app:\n    image: acme/app:1.1\n"
	delete(files, "/opt/appdata/web/docker-compose.prod.yml")
	loc, err = c.Locate(ctx, 1, "web", "/opt/appdata/web", []string{"/opt/appdata/web/docker-compose.yml", "/opt/appdata/web/docker-compose.prod.yml"}, "app", "acme/app:1.1")
	if err == nil || loc != nil {
		t.Fatalf("unreadable override: %+v %v", loc, err)
	}
	// The default names are alternatives: one that isn't there says nothing.
	files["/opt/appdata/env/compose.yml"] = "services:\n  app:\n    environment:\n      - A=1\n"
	loc, err = c.Locate(ctx, 1, "env", "/opt/appdata/env", nil, "app", "acme/app:1.1")
	if !gitops.IsNoImageLine(err) || loc == nil || loc.Path != "/opt/appdata/env/compose.yml" {
		t.Fatalf("default name without image: %+v %v", loc, err)
	}
	// The machine doesn't let Farranest change composes.
	off := agent(files, errors.New("this machine does not allow changing compose files (compose.roots empty in agent.yml)"))
	if loc, err := off.Locate(ctx, 1, "nc", "/opt/appdata/nc", []string{"/opt/appdata/nc/compose.yml"}, "db", "postgres:18-alpine"); loc != nil || err != nil {
		t.Fatalf("off: %+v %v", loc, err)
	}
}

// The files given with --env-file reach docker compose, and only through an
// agent that knows what to do with them.
func TestEnvFiles(t *testing.T) {
	ctx := context.Background()
	loc := upd.HostLocation{MachineID: 1, Project: "app", WorkingDir: "/opt/app", Files: []string{"/opt/app/compose.yml"}, Service: "app"}
	var ups []agentproto.ComposeUpArgs
	var readErr error
	knows := true
	c := &Client{Knows: func(_ int64, f string) bool { return knows && f == agentproto.FeatureComposeEnv },
		Call: func(_ context.Context, _ int64, name string, args any) (json.RawMessage, error) {
			if a, ok := args.(agentproto.ComposeUpArgs); ok {
				ups = append(ups, a)
			}
			return json.RawMessage("{}"), readErr
		}}
	got, err := c.EnvFiles(ctx, loc, []string{"prod.env", "/opt/shared/common.env"})
	if err != nil || len(got) != 2 || got[0] != "/opt/app/prod.env" || got[1] != "/opt/shared/common.env" {
		t.Fatalf("%v %v", got, err)
	}
	loc.EnvFiles = got
	if err := c.Up(ctx, loc, "", ""); err != nil || len(ups) != 1 || len(ups[0].EnvFiles) != 2 {
		t.Fatalf("%v %+v", err, ups)
	}

	knows = false
	if _, err := c.EnvFiles(ctx, loc, got); !gitops.IsNeedsPerson(err) || !strings.Contains(err.Error(), "too old") {
		t.Errorf("old agent: %v", err)
	}
	if err := c.Up(ctx, loc, "", ""); err == nil || len(ups) != 1 {
		t.Errorf("an old agent would empty the variables: %v %+v", err, ups)
	}
	loc.EnvFiles = nil
	if err := c.Up(ctx, loc, "", ""); err != nil {
		t.Errorf("an app without --env-file needs nothing new: %v", err)
	}

	knows = true
	readErr = &fleet.RemoteError{Msg: "/srv/prod.env is outside compose.roots"}
	if _, err := c.EnvFiles(ctx, loc, []string{"/srv/prod.env"}); !gitops.IsNeedsPerson(err) || !strings.Contains(err.Error(), "outside compose.roots") {
		t.Errorf("out of reach: %v", err)
	}
	readErr = fleet.ErrNotConnected
	if _, err := c.EnvFiles(ctx, loc, []string{"/opt/app/prod.env"}); err == nil || gitops.IsNeedsPerson(err) {
		t.Errorf("not connected is not a person's job: %v", err)
	}
}
