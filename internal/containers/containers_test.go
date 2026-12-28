package containers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/dockerapi"
)

// When a tag is pulled again and points to another image, `docker ps` shows
// the old image's id; the container's own config still has the name. Farranest
// needs the name to look for updates.
func TestApplyInspectKeepsTheImageName(t *testing.T) {
	ct := &agentproto.Container{Image: "sha256:123b17998ccaf47e53b502e8c6a1e79afd8f579c6f3eec83c563da026f957395"}
	in := &dockerapi.Inspect{}
	in.Config.Image = "postgres:18-alpine"
	ApplyInspect(ct, in)
	if ct.Image != "postgres:18-alpine" {
		t.Fatalf("image %q", ct.Image)
	}
	ct = &agentproto.Container{Image: "ghcr.io/x/y:1"}
	in.Config.Image = "ghcr.io/x/y:1@sha256:abc"
	ApplyInspect(ct, in)
	if ct.Image != "ghcr.io/x/y:1" {
		t.Fatalf("a name from the list stays: %q", ct.Image)
	}
}

// A poll whose inspect fails says nothing about restarts: a count of 0 there
// would read as a container started again from scratch, and the next good poll
// as five restarts at once.
func TestSnapshotKeepsTheRestartCountWhenInspectFails(t *testing.T) {
	fail := false
	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/containers/json":
			fmt.Fprint(w, `[{"Id":"0123456789abcdef","Names":["/web"],"State":"exited"}]`)
		case r.URL.Path == "/containers/0123456789abcdef/json" && !fail:
			fmt.Fprint(w, `{"RestartCount":5}`)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer docker.Close()
	c := &Collector{Client: dockerapi.New(docker.URL)}
	for i, f := range []bool{false, true, false} {
		fail = f
		list, err := c.Snapshot(context.Background())
		if err != nil || len(list) != 1 || list[0].RestartCount != 5 {
			t.Fatalf("poll %d: %v %+v", i, err, list)
		}
	}
}
