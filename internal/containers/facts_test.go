package containers

import (
	"reflect"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/dockerapi"
)

func TestEnvHints(t *testing.T) {
	got := EnvHints([]string{
		"DB_HOSTNAME=immich-postgres",
		"DB_PASSWORD=hunter2",
		"REDIS_HOSTNAME=immich-redis",
		"DATABASE_URL=postgres://user:pa55@db:5432/app?sslmode=disable",
		"ZIGBEE2MQTT_CONFIG_MQTT_SERVER=mqtt://mosquitto:1883",
		"SMTP_HOST=smtp.home.arpa:587",
		"REDIS_AUTH=redis-host",        // secret-looking key
		"API_KEY_SERVER=example.org",   // secret-looking key
		"DB_PORT=5432",                 // a number
		"DB_SSL=true",                  // a boolean
		"UPLOAD_LOCATION=/data/upload", // a path
		"HOST_LIST=a,b",                // a list
		"TZ=Europe/Berlin",             // not a host key
		"PUID=1000",
		"S3_ACCESS_KEY=AKIAEXAMPLE123", // a bare word is host-like: the key decides
		"DB_USER=immich",
		"SERVER_URL=https://photos.home.arpa/api?x=1",
		"BACKEND=10.0.0.5",
		"NOEQUALS",
	})
	want := []agentproto.EnvHint{
		{Key: "BACKEND", Value: "10.0.0.5"},
		{Key: "DATABASE_URL", Value: "postgres://db:5432"},
		{Key: "DB_HOSTNAME", Value: "immich-postgres"},
		{Key: "REDIS_HOSTNAME", Value: "immich-redis"},
		{Key: "SERVER_URL", Value: "https://photos.home.arpa"},
		{Key: "SMTP_HOST", Value: "smtp.home.arpa:587"},
		{Key: "ZIGBEE2MQTT_CONFIG_MQTT_SERVER", Value: "mqtt://mosquitto:1883"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	for _, h := range got {
		if h.Value == "hunter2" || h.Value == "pa55" {
			t.Fatal("secret leaked")
		}
	}
}

func TestEnvHintsCap(t *testing.T) {
	var env []string
	for i := 0; i < 40; i++ {
		env = append(env, "HOST_"+string(rune('A'+i%26))+string(rune('A'+i/26))+"=h"+string(rune('a'+i%26)))
	}
	if n := len(EnvHints(env)); n != maxHints {
		t.Fatalf("got %d hints", n)
	}
}

func TestResolveNetworkMode(t *testing.T) {
	names := map[string]string{"0123456789abcdef0123": "gluetun"}
	for in, want := range map[string]string{
		"container:0123456789abcdef0123": "container:gluetun",
		"container:0123456789ab":         "container:gluetun",
		"container:ffffffffffff":         "container:ffffffffffff",
		"host":                           "host",
		"bridge":                         "bridge",
		"photos_default":                 "photos_default",
	} {
		if got := ResolveNetworkMode(in, names); got != want {
			t.Errorf("%s → %s, want %s", in, got, want)
		}
	}
}

func TestApplyFacts(t *testing.T) {
	in := &dockerapi.Inspect{}
	in.HostConfig.NetworkMode = "photos_default"
	in.HostConfig.ExtraHosts, in.Created = []string{"nas:192.0.2.5", "db=2001:db8::5", "odd"}, "2026-11-01T10:00:00.5Z"
	in.Config.ExposedPorts = map[string]struct{}{"3001/tcp": {}, "2283/tcp": {}}
	in.Config.Env = []string{"DB_HOSTNAME=immich-postgres", "DB_PASSWORD=x"}
	in.NetworkSettings.Networks = map[string]dockerapi.EndpointSettings{
		"photos_default": {NetworkID: "n1", IPAddress: "172.21.0.3", IPPrefixLen: 16, Gateway: "172.21.0.1", Aliases: []string{"immich-server", "abc123def456", "server"}},
		"proxy":          {NetworkID: "n2", IPAddress: "172.20.0.9", IPPrefixLen: 16},
	}
	nets := map[string]dockerapi.Network{"n1": {Name: "photos_default", ID: "n1", Driver: "bridge"}}
	nets["n1"] = func(n dockerapi.Network) dockerapi.Network {
		n.IPAM.Config = append(n.IPAM.Config, struct {
			Subnet string `json:"Subnet"`
		}{Subnet: "172.21.0.0/16"})
		return n
	}(nets["n1"])
	ct := agentproto.Container{ID: "abc123def456", Name: "immich-server"}
	ApplyFacts(&ct, in, nets, nil)
	if !reflect.DeepEqual(ct.ExposedPorts, []string{"2283/tcp", "3001/tcp"}) {
		t.Fatalf("ports %v", ct.ExposedPorts)
	}
	want := []agentproto.ContainerNet{
		{Name: "photos_default", Driver: "bridge", IP: "172.21.0.3", Subnet: "172.21.0.0/16", Gateway: "172.21.0.1", Aliases: []string{"server"}},
		{Name: "proxy", IP: "172.20.0.9", Subnet: "172.20.0.0/16"},
	}
	if !reflect.DeepEqual(ct.ExtraHosts, []string{"nas", "db"}) || ct.Created != in.Created {
		t.Fatalf("extra hosts %v, created %q", ct.ExtraHosts, ct.Created)
	}
	if !reflect.DeepEqual(ct.Networks, want) {
		t.Fatalf("networks %+v", ct.Networks)
	}
	if len(ct.EnvHints) != 1 || ct.EnvHints[0].Value != "immich-postgres" {
		t.Fatalf("hints %+v", ct.EnvHints)
	}

	// A client behind a VPN container has no networks of its own.
	in2 := &dockerapi.Inspect{}
	in2.HostConfig.NetworkMode = "container:0123456789abcdef"
	in2.NetworkSettings.Networks = map[string]dockerapi.EndpointSettings{}
	ct2 := agentproto.Container{ID: "q", Name: "qbittorrent"}
	ApplyFacts(&ct2, in2, nil, map[string]string{"0123456789abcdef": "gluetun"})
	if ct2.NetworkMode != "container:gluetun" || len(ct2.Networks) != 0 {
		t.Fatalf("%+v", ct2)
	}
}
