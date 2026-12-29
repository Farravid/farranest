package discovery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/dockerapi"
)

func TestDockerLabelsAndDefaults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{
			{"Id": "aaaaaaaaaaaaaaaa", "Names": []string{"/media-jellyfin-1"}, "Image": "jellyfin/jellyfin:10.10", "Labels": map[string]string{"com.docker.compose.project": "media", "com.docker.compose.service": "jellyfin"}, "Ports": []map[string]any{{"PublicPort": 8096, "PrivatePort": 8096, "Type": "tcp"}}},
			{"Id": "bbbbbbbbbbbbbbbb", "Names": []string{"/x"}, "Image": "lscr.io/linuxserver/sonarr:latest", "Labels": map[string]string{"farranest.name": "Series", "farranest.group": "Media", "farranest.url": "https://sonarr.home.arpa", "farranest.icon": "sonarr"}},
			{"Id": "cccccccccccccccc", "Names": []string{"/hidden"}, "Image": "redis", "Labels": map[string]string{"farranest.enable": "false"}, "Ports": []map[string]any{{"PublicPort": 6379, "Type": "tcp"}}},
			{"Id": "dddddddddddddddd", "Names": []string{"/worker"}, "Image": "busybox", "Labels": map[string]string{}},
		})
	}))
	defer srv.Close()
	d := &Docker{Client: dockerapi.New("tcp://" + srv.Listener.Addr().String()), HostName: func() string { return "atlas.lan" }}
	got, err := d.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d candidates: %+v", len(got), got)
	}
	if got[0].Name != "Jellyfin" || got[0].URL != "http://atlas.lan:8096" || got[0].Group != "Media" || got[0].Icon != "jellyfin" || got[0].SourceRef != "media/jellyfin" {
		t.Fatalf("compose container: %+v", got[0])
	}
	if got[1].Name != "Series" || got[1].URL != "https://sonarr.home.arpa" || got[1].Group != "Media" {
		t.Fatalf("labelled container: %+v", got[1])
	}
	if got[0].CheckURL != "http://host.docker.internal:8096" || got[1].CheckURL != "https://sonarr.home.arpa" {
		t.Fatalf("check targets: %q %q", got[0].CheckURL, got[1].CheckURL)
	}
}

// Farranest checks from its own container: the card link (for the browser) and the
// check target (for Farranest) differ.
func TestDockerCheckTarget(t *testing.T) {
	port := func(ip string, n int) dockerapi.Port {
		return dockerapi.Port{IP: ip, PrivatePort: n, PublicPort: n, Type: "tcp"}
	}
	for _, tc := range []struct {
		name    string
		ports   []dockerapi.Port
		check   string
		noCheck bool
	}{
		{"every interface", []dockerapi.Port{port("0.0.0.0", 8096), port("::", 8096)}, "http://host.docker.internal:8096", false},
		{"no IP reported", []dockerapi.Port{port("", 8096)}, "http://host.docker.internal:8096", false},
		{"only ::", []dockerapi.Port{port("::", 8096)}, "http://host.docker.internal:8096", false},
		{"loopback", []dockerapi.Port{port("127.0.0.1", 2283)}, "", true},
		{"loopback v6", []dockerapi.Port{port("::1", 2283)}, "", true},
		{"one address", []dockerapi.Port{port("127.0.0.1", 8080), port("192.168.1.10", 8080)}, "http://192.168.1.10:8080", false},
	} {
		check, noCheck := checkTarget("http", tc.ports[0].PublicPort, tc.ports)
		if check != tc.check || (noCheck != "") != tc.noCheck {
			t.Errorf("%s: %q %q", tc.name, check, noCheck)
		}
	}
}

// AdGuard publishes DNS on 53 before its web: the HTTP check goes to the web
// port, and a container with no web port gets a TCP check instead.
func TestDockerWebPort(t *testing.T) {
	port := func(ip string, n int, typ string) dockerapi.Port {
		return dockerapi.Port{IP: ip, PrivatePort: n, PublicPort: n, Type: typ}
	}
	lan := "192.168.1.10"
	for _, tc := range []struct {
		name, image, label string
		ports              []dockerapi.Port
		web, other         int
	}{
		{"adguard", "adguard/adguardhome", "", []dockerapi.Port{port(lan, 53, "tcp"), port(lan, 53, "udp"), port(lan, 3000, "tcp"), port(lan, 80, "tcp")}, 80, 0},
		{"dns only", "adguard/adguardhome", "", []dockerapi.Port{port(lan, 53, "tcp"), port(lan, 53, "udp")}, 0, 53},
		{"label wins", "adguard/adguardhome", "3000", []dockerapi.Port{port(lan, 80, "tcp"), port(lan, 3000, "tcp")}, 3000, 0},
		{"label is the container port", "x", "80", []dockerapi.Port{{PrivatePort: 80, PublicPort: 8083, Type: "tcp"}}, 8083, 0},
		{"first not excluded", "jellyfin/jellyfin", "", []dockerapi.Port{port("", 22, "tcp"), port("", 8096, "tcp"), port("", 8920, "tcp")}, 8096, 0},
		{"minio api", "quay.io/minio/minio:latest", "", []dockerapi.Port{port("", 9000, "tcp"), port("", 9001, "tcp")}, 9001, 0},
		{"9000 is a web elsewhere", "portainer/portainer-ce", "", []dockerapi.Port{port("", 9000, "tcp")}, 9000, 0},
		{"database", "postgres:16", "", []dockerapi.Port{port("", 5432, "tcp")}, 0, 5432},
		{"udp only", "wireguard", "", []dockerapi.Port{port("", 51820, "udp")}, 0, 0},
	} {
		web, other := webPort(tc.ports, tc.image, tc.label)
		if web != tc.web || other != tc.other {
			t.Errorf("%s: web %d other %d", tc.name, web, other)
		}
	}
}

func TestDockerOnlyNonWebPorts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{
			{"Id": "aaaaaaaaaaaaaaaa", "Names": []string{"/blocker2"}, "Image": "adguard/adguardhome", "Labels": map[string]string{},
				"Ports": []map[string]any{{"IP": "192.168.1.10", "PublicPort": 53, "PrivatePort": 53, "Type": "tcp"}, {"IP": "192.168.1.10", "PublicPort": 53, "PrivatePort": 53, "Type": "udp"}}},
			{"Id": "bbbbbbbbbbbbbbbb", "Names": []string{"/db"}, "Image": "postgres:16", "Labels": map[string]string{},
				"Ports": []map[string]any{{"IP": "127.0.0.1", "PublicPort": 5432, "PrivatePort": 5432, "Type": "tcp"}}},
		})
	}))
	defer srv.Close()
	d := &Docker{Client: dockerapi.New("tcp://" + srv.Listener.Addr().String())}
	got, err := d.Discover(context.Background())
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if got[0].CheckURL != "tcp://192.168.1.10:53" || !strings.Contains(got[0].NoCheck, "is not a web port") {
		t.Fatalf("DNS only: a TCP check, never HTTP: %+v", got[0])
	}
	if got[1].CheckURL != "" || !strings.Contains(got[1].NoCheck, "127.0.0.1") {
		t.Fatalf("a database on loopback: no check at all: %+v", got[1])
	}
}

// farranest.url alone is link and check; farranest.check moves the check or removes it.
func TestDockerCheckLabel(t *testing.T) {
	for label, want := range map[string]string{
		"":                       "https://app.example.com",
		"typo":                   "https://app.example.com",
		"http://app:8080/health": "http://app:8080/health",
		"tcp://app:8080":         "tcp://app:8080",
		" False":                 "",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode([]map[string]any{{"Id": "aaaaaaaaaaaaaaaa", "Names": []string{"/app"}, "Image": "app",
				"Labels": map[string]string{"farranest.url": "https://app.example.com", "farranest.check": label}}})
		}))
		d := &Docker{Client: dockerapi.New("tcp://" + srv.Listener.Addr().String())}
		got, err := d.Discover(context.Background())
		srv.Close()
		if err != nil || len(got) != 1 {
			t.Fatalf("%q: %+v %v", label, got, err)
		}
		if got[0].URL != "https://app.example.com" || got[0].CheckURL != want || (got[0].NoCheck != "") != (want == "") {
			t.Errorf("%q: %+v", label, got[0])
		}
	}
}

func TestListLeavesOutWhatIsGone(t *testing.T) {
	r := newRunner(t)
	ctx, now := context.Background(), time.Now()
	here := Candidate{Name: "Wiki", Source: "docker", SourceRef: "wiki"}
	gone := Candidate{Name: "Trial", Source: "docker", SourceRef: "happy_turing"}
	r.upsert(ctx, here, now)
	r.upsert(ctx, gone, now.Add(-8*24*time.Hour))
	if l, err := List(ctx, r.DB); err != nil || len(l) != 1 || l[0].Name != "Wiki" {
		t.Fatalf("only what was seen this week: %+v %v", l, err)
	}
	r.upsert(ctx, gone, now)
	if l, err := List(ctx, r.DB); err != nil || len(l) != 2 {
		t.Fatalf("back when it is seen again: %+v %v", l, err)
	}
}
