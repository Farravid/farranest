package gitops

import (
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/upd"
)

func ref(t *testing.T, s string) upd.ImageRef {
	t.Helper()
	r, err := upd.ParseImageRef(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

const stack = `# Photo stack
x-common: &common
  image: ghcr.io/immich-app/immich-server:v2.2.3 # anchor, not touched
  restart: unless-stopped

services:
  immich-server:
    <<: *common
    container_name: immich_server
    image: ghcr.io/immich-app/immich-server:v2.2.3   # version pinned by Farranest
    volumes:
      - ./upload:/usr/src/app/upload
  immich-machine-learning:
    image: "ghcr.io/immich-app/immich-machine-learning:v2.2.3"
  database:
    image: 'postgres:16.4'
    environment:
      POSTGRES_USER: immich
  redis:
    image: redis:7@sha256:a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90
  proxy:
    image: ${PROXY_IMAGE:-caddy:2.10}
  other:
    image: nginx:1.27

volumes:
  image: not-a-service
`

func TestEditImageLine(t *testing.T) {
	cases := []struct {
		name, service, from, to string
		wantLine                int
		wantSub, err            string
		person                  bool
	}{
		{"unquoted with comment", "immich-server", "ghcr.io/immich-app/immich-server:v2.2.3", "ghcr.io/immich-app/immich-server:v2.3.1", 10,
			"    image: ghcr.io/immich-app/immich-server:v2.3.1   # version pinned by Farranest\n", "", false},
		{"double quoted", "immich-machine-learning", "ghcr.io/immich-app/immich-machine-learning:v2.2.3", "ghcr.io/immich-app/immich-machine-learning:v2.3.1", 14,
			`    image: "ghcr.io/immich-app/immich-machine-learning:v2.3.1"` + "\n", "", false},
		{"single quoted short name", "database", "postgres:16.4", "postgres:16.6", 16, "    image: 'postgres:16.6'\n", "", false},
		{"pinned digest", "redis", "redis:7", "redis:7.4", 0, "", "pinned by digest", true},
		{"variable", "proxy", "caddy:2.10", "caddy:2.11", 0, "", "variable", true},
		{"name mismatch", "other", "httpd:1.27", "httpd:1.28", 0, "", "nginx", true},
		{"line changed", "database", "postgres:16.3", "postgres:16.6", 0, "", "someone changed it", false},
		{"missing service", "nope", "nginx:1", "nginx:2", 0, "", "is not in this compose", false},
	}
	for _, c := range cases {
		out, line, err := EditImageLine([]byte(stack), c.service, ref(t, c.from), ref(t, c.to))
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) || IsNeedsPerson(err) != c.person {
				t.Errorf("%s: err %v (person=%v)", c.name, err, IsNeedsPerson(err))
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if line != c.wantLine || !strings.Contains(string(out), c.wantSub) {
			t.Errorf("%s: line %d\n%s", c.name, line, out)
		}
		// Byte for byte elsewhere: only one line differs, and only in the tag.
		a, b := strings.Split(stack, "\n"), strings.Split(string(out), "\n")
		diff := 0
		for i := range a {
			if a[i] != b[i] {
				diff++
			}
		}
		if diff != 1 || len(a) != len(b) {
			t.Errorf("%s: %d lines changed", c.name, diff)
		}
		if !strings.Contains(string(out), "image: ghcr.io/immich-app/immich-server:v2.2.3 # anchor") {
			t.Errorf("%s: anchor touched", c.name)
		}
	}
}

func TestEditImageLineCRLFAndNoTag(t *testing.T) {
	in := "services:\r\n  web:\r\n    image: jellyfin/jellyfin\r\n    ports:\r\n      - 8096:8096\r\n"
	out, line, err := EditImageLine([]byte(in), "web", ref(t, "jellyfin/jellyfin"), ref(t, "jellyfin/jellyfin:10.11.3"))
	if err != nil || line != 3 {
		t.Fatalf("%v %d", err, line)
	}
	want := strings.Replace(in, "image: jellyfin/jellyfin\r\n", "image: jellyfin/jellyfin:10.11.3\r\n", 1)
	if string(out) != want {
		t.Fatalf("got %q", out)
	}
}

func TestEditImageLineIgnoresNestedImageKeys(t *testing.T) {
	in := "services:\n  app:\n    build:\n      image: should-not-touch:1\n    image: registry.home.arpa:5000/app:1.0\n"
	out, line, err := EditImageLine([]byte(in), "app", ref(t, "registry.home.arpa:5000/app:1.0"), ref(t, "registry.home.arpa:5000/app:1.1"))
	if err != nil || line != 5 || !strings.Contains(string(out), "image: registry.home.arpa:5000/app:1.1\n") || !strings.Contains(string(out), "should-not-touch:1") {
		t.Fatalf("%v %d %s", err, line, out)
	}
}

// A compose that says another version than the one running is there but
// can't be changed by Farranest: a person decides (not an error to retry).
func TestImageLineOtherVersionNeedsPerson(t *testing.T) {
	c := []byte("services:\n  app:\n    image: acme/app:1.2.4\n")
	if line, err := ImageLine(c, "app", "acme/app:1.2.4"); err != nil || line != 3 {
		t.Fatalf("same version: %d %v", line, err)
	}
	if _, err := ImageLine(c, "app", "acme/app:1.2.3"); !IsNeedsPerson(err) {
		t.Fatalf("other version: %v", err)
	}
}
