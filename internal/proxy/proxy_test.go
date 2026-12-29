package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/farravid/farranest/internal/dockerapi"
)

// contractCase is one fixture an adapter must turn into exactly these routes.
// Other adapters add their rows to contractCases.
type contractCase struct {
	kind Kind
	name string
	conf Conf
	deps func(t *testing.T) Deps
	want []Route
}

// fixtureFile serves files from testdata/<kind>/ through Deps.ReadFile.
func fixtureFile(kind Kind) func(t *testing.T) Deps {
	return func(t *testing.T) Deps {
		return Deps{ReadFile: func(path string) ([]byte, error) {
			return os.ReadFile(filepath.Join("testdata", string(kind), path))
		}}
	}
}

// containersFixture serves testdata/<kind>/containers.json through Deps.Containers.
func containersFixture(kind Kind) func(t *testing.T) Deps {
	return func(t *testing.T) Deps {
		b, err := os.ReadFile(filepath.Join("testdata", string(kind), "containers.json"))
		if err != nil {
			t.Fatal(err)
		}
		var cs []dockerapi.Container
		if err := json.Unmarshal(b, &cs); err != nil {
			t.Fatal(err)
		}
		return Deps{Containers: func(context.Context) ([]dockerapi.Container, error) { return cs, nil }}
	}
}

func failingContainers(context.Context) ([]dockerapi.Container, error) {
	return nil, errors.New("docker unreachable")
}

var contractCases = []contractCase{
	{
		kind: Caddyfile, name: "sites",
		conf: Conf{Kind: Caddyfile, Endpoint: "sites.Caddyfile"},
		deps: fixtureFile(Caddyfile),
		want: []Route{
			{Host: "cine.home.arpa", Scheme: "https", Upstream: "jellyfin:8096"},
			{Host: "git.apps.home.arpa", Scheme: "https", Upstream: "forgejo:3000"},
			{Host: "grafana.apps.home.arpa", Scheme: "https", Upstream: "grafana:3000", Protected: true, Login: "Authelia"},
			{Host: "jellyfin.home.arpa", Scheme: "https", Upstream: "jellyfin:8096"},
			{Host: "papeles.home.arpa", Scheme: "https", Upstream: "paperless:8000", Protected: true, Login: "Authelia"},
			{Host: "router.home.arpa", Scheme: "http", Upstream: "192.0.2.1"},
			{Host: "wiki.home.arpa", Scheme: "https", Upstream: "http://bookstack:80", Protected: true, Login: "Authelia"},
		},
	},
	{
		kind: Caddyfile, name: "forward_auth authelia",
		conf: Conf{Kind: Caddyfile, Endpoint: "authelia.Caddyfile"},
		deps: fixtureFile(Caddyfile),
		want: []Route{
			{Host: "farranest.example.com", Scheme: "https", Upstream: "http://127.0.0.1:8180", Protected: true, Login: "Authelia"},
			{Host: "karakeep.example.com", Scheme: "https", Upstream: "http://127.0.0.1:3110"},
			{Host: "nc.example.com", Scheme: "https", Upstream: "http://127.0.0.1:8282"},
			{Host: "sonarr.example.com", Scheme: "https", Upstream: "http://127.0.0.1:8989", Protected: true, Login: "Authelia"},
		},
	},
}

func TestSourceContract(t *testing.T) {
	for _, kind := range Kinds {
		t.Run(string(kind), func(t *testing.T) {
			ran := false
			for _, c := range contractCases {
				if c.kind != kind {
					continue
				}
				ran = true
				t.Run(c.name, func(t *testing.T) {
					src, err := New(c.conf, c.deps(t))
					if err != nil {
						t.Fatal(err)
					}
					got, err := src.Routes(context.Background())
					if err != nil {
						t.Fatal(err)
					}
					sort.Slice(got, func(i, j int) bool { return got[i].Host < got[j].Host })
					if !reflect.DeepEqual(got, c.want) {
						t.Errorf("got  %+v\nwant %+v", got, c.want)
					}
				})
			}
			if !ran {
				t.Skip("adapter not implemented yet")
			}
		})
	}
}

// Which sign-in a Caddyfile route names, when it names one.
func TestCaddyfileLogin(t *testing.T) {
	for block, want := range map[string]Route{
		"forward_auth ak:9000 {\n\t\turi /outpost.goauthentik.io/auth/caddy\n\t}": {Protected: true, Login: "Authentik"},
		"forward_auth 127.0.0.1:9091 {\n\t\turi /api/authz/forward-auth\n\t}":     {Protected: true, Login: "Authelia"},
		"forward_auth gate:8080 {\n\t\turi /check\n\t}":                           {Protected: true},
		"encode gzip": {},
	} {
		file := []byte("app.example.com {\n\t" + block + "\n\treverse_proxy app:80\n}\n")
		src, _ := New(Conf{Kind: Caddyfile, Endpoint: "Caddyfile"}, Deps{ReadFile: func(string) ([]byte, error) { return file, nil }})
		got, err := src.Routes(context.Background())
		if err != nil || len(got) != 1 || got[0].Protected != want.Protected || got[0].Login != want.Login {
			t.Errorf("%s: %+v %v", block, got, err)
		}
	}
}

func TestCaddyfileMissingFile(t *testing.T) {
	src, err := New(Conf{Kind: Caddyfile, Endpoint: "absent.Caddyfile"}, fixtureFile(Caddyfile)(t))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := src.Routes(context.Background()); err == nil || got != nil {
		t.Fatalf("got %v, %v; want nil routes and an error", got, err)
	}
}

func TestNewUnknownKind(t *testing.T) {
	if src, err := New(Conf{Kind: "haproxy"}, Deps{}); err == nil || src != nil {
		t.Fatalf("got %v, %v; want an error", src, err)
	}
}

func TestUpstreamURL(t *testing.T) {
	for in, want := range map[string]string{
		"paperless:8000":      "http://paperless:8000",
		"http://bookstack:80": "http://bookstack:80",
		"h2c://grpc:9000":     "http://grpc:9000",
		":8080":               "http://localhost:8080",
		"unix//run/x.sock":    "",
		"{upstream}":          "",
		"":                    "",
	} {
		if got := UpstreamURL(in); got != want {
			t.Errorf("UpstreamURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// A host in two matchers gets the first block's upstream, in every pass.
func TestCaddyfileHostInTwoMatchers(t *testing.T) {
	const src = `*.home.arpa {
	@zeta host app.home.arpa
	@alfa host app.home.arpa
	@mid host app.home.arpa
	handle @zeta {
		reverse_proxy 192.0.2.1:80
	}
	handle @alfa {
		reverse_proxy 192.0.2.2:80
	}
	handle @mid {
		reverse_proxy 192.0.2.3:80
	}
}`
	for range 50 {
		if got := ParseCaddyfile(src); len(got) != 1 || got[0].Upstream != "192.0.2.1:80" {
			t.Fatalf("%+v", got)
		}
	}
}

// Caddy also takes the destination inside the block.
func TestCaddyUpstreamInTo(t *testing.T) {
	got := ParseCaddyfile("app.example.com {\n\treverse_proxy {\n\t\tto app:80\n\t}\n}\n")
	if len(got) != 1 || got[0].Upstream != "app:80" {
		t.Fatalf("%+v", got)
	}
}

// Caddy lets one site take several lines of addresses.
func TestCaddyAddressesOverSeveralLines(t *testing.T) {
	got := ParseCaddyfile("a.example.com,\nb.example.com {\n\tforward_auth authelia:9091 {\n\t\turi /api/authz/forward-auth\n\t}\n\treverse_proxy app:80\n}\n")
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	for _, r := range got {
		if r.Upstream != "app:80" || !r.Protected {
			t.Errorf("%+v", r)
		}
	}
}

// With a single site, Caddy lets the braces be left out.
func TestCaddyOneSiteWithoutBraces(t *testing.T) {
	got := ParseCaddyfile("example.com\nreverse_proxy app:80\n")
	if len(got) != 1 || got[0].Host != "example.com" || got[0].Upstream != "app:80" {
		t.Fatalf("%+v", got)
	}
}

// The value of a variable is not known, so its host cannot be opened.
func TestCaddyHostWithVariableIsLeftOut(t *testing.T) {
	got := ParseCaddyfile("app.{$DOMAIN} {\n\treverse_proxy app:80\n}\nwiki.example.com {\n\treverse_proxy wiki:80\n}\n")
	if len(got) != 1 || got[0].Host != "wiki.example.com" {
		t.Fatalf("%+v", got)
	}
}
