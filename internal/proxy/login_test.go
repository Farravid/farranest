package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/dockerapi"
)

// The mark is about the front page: a sign-in on another path, or one that
// only some visitors go through, does not count.

const authelia = "http://authelia:9091/api/authz/forward-auth"

// marks lists the routes as "host=login", "host=?" for an unnamed sign-in and
// "host" without one.
func marks(rs []Route) string {
	var out []string
	for _, r := range rs {
		s := r.Host
		if r.Protected {
			s += "="
			if s += r.Login; r.Login == "" {
				s += "?"
			}
		} else if r.Login != "" {
			s += " names " + r.Login + " without asking"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func TestCaddyfileFrontPage(t *testing.T) {
	const snippet = "(authelia) {\n forward_auth authelia:9091 {\n uri /api/authz/forward-auth\n }\n}\n"
	for name, c := range map[string]struct{ src, want string }{
		"only a path":               {"app.example.com {\n handle /admin* {\n forward_auth authelia:9091\n reverse_proxy app:80\n }\n handle {\n reverse_proxy app:80\n }\n}", "app.example.com"},
		"path on the directive":     {"app.example.com {\n forward_auth /admin* authelia:9091\n reverse_proxy app:80\n}", "app.example.com"},
		"path in a matcher":         {"app.example.com {\n @admin path /admin*\n forward_auth @admin authelia:9091\n reverse_proxy app:80\n}", "app.example.com"},
		"every path":                {"app.example.com {\n forward_auth /* authelia:9091\n reverse_proxy app:80\n}", "app.example.com=Authelia"},
		"open path before the rest": {"app.example.com {\n handle /api/* {\n reverse_proxy api:80\n }\n handle {\n forward_auth authelia:9091\n reverse_proxy app:80\n }\n}", "app.example.com=Authelia"},
		"catch-all written first":   {"app.example.com {\n handle {\n forward_auth authelia:9091\n reverse_proxy app:80\n }\n handle /api/* {\n reverse_proxy api:80\n }\n}", "app.example.com=Authelia"},
		"all but the API":           {"app.example.com {\n @noapi not path /api/*\n handle @noapi {\n forward_auth authelia:9091\n reverse_proxy app:80\n }\n handle {\n reverse_proxy app:80\n }\n}", "app.example.com=Authelia"},
		"all but the API, alone":    {"app.example.com {\n @noapi {\n not path /api/*\n }\n handle @noapi {\n forward_auth authelia:9091\n reverse_proxy app:80\n }\n}", "app.example.com=Authelia"},
		"home addresses go in":      {"app.example.com {\n @home remote_ip 192.0.2.0/24\n handle @home {\n reverse_proxy app:80\n }\n handle {\n forward_auth authelia:9091\n reverse_proxy app:80\n }\n}", "app.example.com"},
		"asks only outsiders":       {"app.example.com {\n @out not remote_ip 192.0.2.0/24\n forward_auth @out authelia:9091\n reverse_proxy app:80\n}", "app.example.com"},
		"snippet in a snippet":      {snippet + "(secure) {\n encode gzip\n import authelia\n}\napp.example.com {\n import secure\n reverse_proxy app:80\n}", "app.example.com=Authelia"},
		"snippet with arguments":    {"(site) {\n forward_auth {args[0]} authelia:9091\n reverse_proxy {args[1]}\n}\napp.example.com {\n import site /admin* app:80\n}\nweb.example.com {\n import site /* web:80\n}", "app.example.com web.example.com=Authelia"},
		"snippet with a path":       {"(site) {\n handle /admin* {\n forward_auth authelia:9091\n }\n}\napp.example.com {\n import site\n reverse_proxy app:80\n}", "app.example.com"},
		"redirect from http first":  {"http://app.example.com {\n redir https://app.example.com{uri}\n}\napp.example.com {\n forward_auth authelia:9091\n reverse_proxy app:80\n}", "app.example.com=Authelia"},
		"password of Caddy":         {"app.example.com {\n basic_auth {\n ana $2a$14$x\n }\n reverse_proxy app:80\n}", "app.example.com=?"},
		"password on a path":        {"app.example.com {\n basic_auth /admin* {\n ana $2a$14$x\n }\n reverse_proxy app:80\n}", "app.example.com"},
		"wildcard site":             {"*.example.com {\n forward_auth authelia:9091\n @app host app.example.com\n handle @app {\n reverse_proxy app:80\n }\n}", "app.example.com=Authelia"},
		"other host's sign-in":      {"*.example.com {\n @one host one.example.com\n @two host two.example.com\n forward_auth @one authelia:9091\n handle @one {\n reverse_proxy one:80\n }\n handle @two {\n reverse_proxy two:80\n }\n}", "one.example.com=Authelia two.example.com"},
		"served before asking":      {"app.example.com {\n route {\n reverse_proxy app:80\n forward_auth authelia:9091\n }\n}", "app.example.com"},
		"IPv6 address":              {"https://[fd00::5], [fd00::6]:443, https://[fd00::7]:8443 {\n forward_auth authelia:9091\n reverse_proxy app:80\n}", "[fd00::5]=Authelia [fd00::6]=Authelia [fd00::7]:8443=Authelia"},
		"errors page":               {"app.example.com {\n reverse_proxy app:80\n handle_errors {\n forward_auth authelia:9091\n }\n}", "app.example.com"},
	} {
		if got := marks(ParseCaddyfile(c.src)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func labelled(t *testing.T, kind Kind, containers ...map[string]string) []Route {
	t.Helper()
	src, err := New(Conf{Kind: kind}, Deps{Containers: func(context.Context) ([]dockerapi.Container, error) {
		var out []dockerapi.Container
		for i, l := range containers {
			out = append(out, dockerapi.Container{ID: string(rune('a' + i)), Names: []string{"/c" + string(rune('0'+i))}, State: "running", Labels: l})
		}
		return out, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := src.Routes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCaddyLabelsFrontPage(t *testing.T) {
	site := func(kv ...string) map[string]string {
		l := map[string]string{"caddy": "app.example.com", "caddy.reverse_proxy": "{{upstreams 80}}"}
		for i := 0; i < len(kv); i += 2 {
			l[kv[i]] = kv[i+1]
		}
		return l
	}
	snippet := map[string]string{"caddy_1": "(authelia)", "caddy_1.forward_auth": "authelia:9091", "caddy_1.forward_auth.uri": "/api/authz/forward-auth"}
	for name, c := range map[string]struct {
		containers []map[string]string
		want       string
	}{
		"any host":                     {[]map[string]string{{"caddy": ":80", "caddy.forward_auth": "authelia:9091", "caddy.reverse_proxy": "{{upstreams 80}}"}}, ""},
		"snippet of another container": {[]map[string]string{site("caddy.import", "authelia"), snippet}, "app.example.com=Authelia"},
		"snippet that nobody declares": {[]map[string]string{site("caddy.import", "authelia")}, "app.example.com"},
		"in a handle":                  {[]map[string]string{{"caddy": "app.example.com", "caddy.handle.forward_auth": "authelia:9091", "caddy.handle.reverse_proxy": "{{upstreams 80}}"}}, "app.example.com=Authelia"},
		"in the handle of a path":      {[]map[string]string{site("caddy.handle", "/admin*", "caddy.handle.forward_auth", "authelia:9091")}, "app.example.com"},
		"on a path":                    {[]map[string]string{site("caddy.forward_auth", "/admin* authelia:9091")}, "app.example.com"},
		"password":                     {[]map[string]string{site("caddy.basic_auth", "", "caddy.basic_auth.ana", "x")}, "app.example.com=?"},
		"password, before Caddy 2.8":   {[]map[string]string{site("caddy.basicauth.ana", "x")}, "app.example.com=?"},
		"password on a path":           {[]map[string]string{site("caddy.basic_auth", "/admin*", "caddy.basic_auth.ana", "x")}, "app.example.com"},
		"the API in another container": {[]map[string]string{{"caddy": "app.example.com", "caddy.handle": "/api/*", "caddy.handle.reverse_proxy": "{{upstreams 81}}"}, site("caddy.forward_auth", "authelia:9091")}, "app.example.com=Authelia"},
	} {
		if got := marks(labelled(t, CaddyLabels, c.containers...)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	got := labelled(t, CaddyLabels, map[string]string{"caddy": "app.example.com", "caddy.handle.forward_auth": "authelia:9091", "caddy.handle.reverse_proxy": "{{upstreams 80}}"})
	if len(got) != 1 || got[0].Upstream != "c0:80" || got[0].Container != "c0" {
		t.Errorf("handle: %+v", got)
	}
}

// Each case runs through both adapters, as labels and as the API tells it.
func TestTraefikFrontPage(t *testing.T) {
	type router struct {
		name, rule, middlewares string
		tls                     bool
		priority                string
	}
	const host = "Host(`app.example.com`)"
	middlewares := map[string]string{
		"authelia.forwardAuth.address":  authelia,
		"secure.chain.middlewares":      "headers,inner",
		"inner.chain.middlewares":       "authelia@docker",
		"loop.chain.middlewares":        "loop",
		"password.basicAuth.users":      "ana:x",
		"digest.digestauth.usersfile":   "/users",
		"tohttps.redirectscheme.scheme": "https",
		"headers.headers.framedeny":     "true",
	}
	for name, c := range map[string]struct {
		routers []router
		want    string
	}{
		"redirect first":          {[]router{{"app-http", host, "tohttps", false, ""}, {"app-z", host, "authelia", true, ""}}, "app.example.com=Authelia"},
		"redirect, TLS elsewhere": {[]router{{"app-http", host, "tohttps", false, ""}, {"app-z", host, "authelia", false, ""}}, "app.example.com=Authelia"},
		"open API first":          {[]router{{"app-api", host + " && PathPrefix(`/api`)", "", true, ""}, {"app-z", host, "authelia", true, ""}}, "app.example.com=Authelia"},
		"admin path only":         {[]router{{"app-admin", host + " && PathPrefix(`/admin`)", "authelia", true, ""}, {"app-z", host, "", true, ""}}, "app.example.com"},
		"admin path, no root":     {[]router{{"app-admin", host + " && (Path(`/a`) || PathPrefix(`/b`))", "authelia", true, ""}}, "app.example.com"},
		"all but a path":          {[]router{{"app", host + " && !PathPrefix(`/api`)", "authelia", true, ""}, {"app-api", host, "", true, ""}}, "app.example.com=Authelia"},
		"home addresses go in":    {[]router{{"app-home", host + " && ClientIP(`192.0.2.0/24`)", "", true, ""}, {"app-z", host, "authelia", true, ""}}, "app.example.com"},
		"priority":                {[]router{{"app-a", host, "", true, "5"}, {"app-z", host, "authelia", true, "9"}}, "app.example.com=Authelia"},
		"no telling which":        {[]router{{"app-a", host, "authelia", true, ""}, {"app-z", host, "", true, ""}}, "app.example.com"},
		"chain of chains":         {[]router{{"app", host, "secure", true, ""}}, "app.example.com=Authelia"},
		"chain in a loop":         {[]router{{"app", host, "loop", true, ""}}, "app.example.com"},
		"password":                {[]router{{"app", host, "password", true, ""}}, "app.example.com=?"},
		"digest password":         {[]router{{"app", host, "digest", true, ""}}, "app.example.com=?"},
	} {
		labels := map[string]string{}
		var routers, mws []map[string]any
		for k, v := range middlewares {
			labels["traefik.http.middlewares."+k] = v
			name, rest, _ := strings.Cut(k, ".")
			kind, field, _ := strings.Cut(rest, ".")
			m := map[string]any{"name": name + "@docker", "type": strings.ToLower(kind), kind: map[string]any{field: v}}
			if kind == "chain" {
				m[kind] = map[string]any{field: strings.Split(v, ",")}
			}
			mws = append(mws, m)
		}
		for _, r := range c.routers {
			p := "traefik.http.routers." + r.name
			labels[p+".rule"] = r.rule
			api := map[string]any{"name": r.name + "@docker", "rule": r.rule, "service": "app", "status": "enabled"}
			if r.middlewares != "" {
				labels[p+".middlewares"] = r.middlewares
				api["middlewares"] = strings.Split(r.middlewares, ",")
			}
			if r.tls {
				labels[p+".tls"] = "true"
				api["tls"] = map[string]any{}
			}
			if r.priority != "" {
				labels[p+".priority"] = r.priority
				api["priority"] = json.Number(r.priority)
			}
			routers = append(routers, api)
		}
		if got := marks(labelled(t, TraefikLabels, labels)); got != c.want {
			t.Errorf("labels, %s: %q, want %q", name, got, c.want)
		}
		src, _ := New(traefikConf, Deps{HTTP: proxyHandlerClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/http/routers":
				writeJSON(w, routers)
			case "/api/http/middlewares":
				writeJSON(w, mws)
			default:
				writeJSON(w, []any{})
			}
		}))})
		got, err := src.Routes(context.Background())
		if err != nil || marks(got) != c.want {
			t.Errorf("API, %s: %q %v, want %q", name, marks(got), err, c.want)
		}
	}
}

func TestNPMFrontPage(t *testing.T) {
	const include = "include /snippets/authelia-location.conf;\n"
	type location struct {
		Path string `json:"path"`
		Conf string `json:"advanced_config"`
	}
	for name, c := range map[string]struct {
		advanced  string
		locations []location
		want      string
	}{
		"Authelia's guide":          {include + "location / {\n include /snippets/proxy.conf;\n include /snippets/authelia-authrequest.conf;\n proxy_pass $forward_scheme://$server:$port;\n}", nil, "app.example.com=Authelia"},
		"only declares where":       {include, nil, "app.example.com"},
		"commented out":             {"# auth_request /authelia;\nlocation / {\n  #auth_request /authelia;\n}", nil, "app.example.com"},
		"commented include":         {"#include /snippets/authelia-authrequest.conf;", nil, "app.example.com"},
		"another name in a comment": {"# was authentik\nauth_request /gate;", nil, "app.example.com=?"},
		"comment after":             {"auth_request /gate; # like authelia", nil, "app.example.com=?"},
		"off":                       {"auth_request off;", nil, "app.example.com"},
		"off for the front page":    {"auth_request /authelia;\nlocation / {\n auth_request off;\n}", nil, "app.example.com"},
		"only a path":               {"location /admin {\n auth_request /authelia;\n}", nil, "app.example.com"},
		"path of its own is open":   {"auth_request /authelia;\nlocation /api {\n auth_request off;\n}", nil, "app.example.com=Authelia"},
		"custom location":           {"", []location{{"/", "include /snippets/authelia-authrequest.conf;"}}, "app.example.com=Authelia"},
		"custom location, comment":  {"", []location{{"/", "# auth_request /authelia;"}}, "app.example.com"},
		"custom location of a path": {"", []location{{"/admin", "auth_request /authelia;"}}, "app.example.com"},
	} {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/tokens" {
				writeJSON(w, map[string]string{"token": "x"})
				return
			}
			writeJSON(w, []map[string]any{{"domain_names": []string{"app.example.com"}, "forward_scheme": "http", "forward_host": "app", "forward_port": 80,
				"access_list_id": 0, "certificate_id": 1, "enabled": true, "advanced_config": c.advanced, "locations": c.locations}})
		})
		src, _ := New(npmConf, Deps{HTTP: proxyHandlerClient(h)})
		got, err := src.Routes(context.Background())
		if err != nil || marks(got) != c.want {
			t.Errorf("%s: %q %v, want %q", name, marks(got), err, c.want)
		}
	}
}
