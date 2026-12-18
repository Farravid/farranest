package containers

import (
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
