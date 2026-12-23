package mcp

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/farravid/farranest/internal/agentproto"
	"github.com/farravid/farranest/internal/caller"
)

func TestMachineToolsCallTheirRoute(t *testing.T) {
	var got string
	s := &Server{Doer: &fakeDoer{handle: func(method, path string, _ any) (int, any) {
		got = method + " " + strings.TrimPrefix(path, "/api/v1")
		return 200, map[string]any{}
	}}}
	for want, c := range map[string]struct {
		tool string
		args map[string]any
	}{
		"GET /machines/3/logs?boot=previous&priority=err&q=a+b&since=2d&unit=docker.service": {"search_machine_logs", map[string]any{"machineId": 3.0, "unit": "docker.service", "boot": "previous", "priority": "err", "since": "2d", "query": "a b"}},
		"GET /machines/3/logs?kernel=1":                          {"search_machine_logs", map[string]any{"machineId": 3.0, "kernel": true}},
		"GET /machines/3/logs?lines=5&kernel=1":                  {"search_machine_logs", map[string]any{"machineId": 3.0, "lines": 5.0, "kernel": true}},
		"GET /containers/3:web/logs/search?until=90m":            {"search_container_logs", map[string]any{"container": "3:web", "until": "90m"}},
		"GET /machines/3/storage/usage?path=%2Fsrv%3Fx%3D1":      {"folder_sizes", map[string]any{"machineId": 3.0, "path": "/srv?x=1"}},
		"GET /machines/3/systemd?state=failed":                   {"search_units", map[string]any{"machineId": 3.0, "state": "failed"}},
		"GET /machines/3/systemd/..%2Fcheck":                     {"get_unit", map[string]any{"machineId": 3.0, "unit": "../check"}},
		"GET /containers/3:web/files/content?path=%2Fsrv%2F.env": {"read_app_file", map[string]any{"container": "3:web", "path": "/srv/.env"}},
		"POST /machines/3/check":                                 {"check_from_machine", map[string]any{"machineId": 3.0, "type": "tcp", "target": "127.0.0.1:22"}},
	} {
		if _, err := s.Invoke(context.Background(), caller.System("read", "logs", "admin"), c.tool, c.args); err != nil || got != want {
			t.Errorf("%s: %v\n got %s\nwant %s", c.tool, err, got, want)
		}
	}
}

// A check that leaves the house could carry what was read out of it.
func TestCheckOutsideTheHouseAsks(t *testing.T) {
	for _, c := range []struct {
		typ, target string
		want        Class
	}{
		{"http", "http://127.0.0.1:8096", Look}, {"http", "https://192.168.1.5/", Look}, {"http", "http://[::1]:80/", Look},
		// Half of an IPv6 address is free: it can carry data to a router that logs it.
		{"http", "http://[fd00::1]:80/", Ask}, {"tcp", "[fd00::7365:6372:6574]:80", Ask}, {"ping", "fd00::7365:6372:6574", Ask}, {"tcp", "[::1]:22", Look}, {"ping", "::1", Look}, {"ping", "::ffff:192.168.1.1", Look},
		{"tcp", "10.0.0.2:5432", Look}, {"tcp", "localhost:22", Look}, {"ping", "192.168.1.1", Look},
		{"http", "http://192.168.1.5/reboot", Ask}, {"http", "http://127.0.0.1:8096/health", Ask}, {"http", "http://192.168.1.5//", Ask},
		{"http", "http://192.168.1.5/%2e", Ask}, {"http", "http://192.168.1.5/?", Ask}, {"http", "http://192.168.1.5?a=b", Ask}, {"http", "http://192.168.1.5/#a", Ask},
		{"http", "http://sam:pw@192.168.1.5/", Ask}, {"http", "http:192.168.1.5", Ask},
		{"http", "https://203.0.113.9/", Ask}, {"http", "https://203.0.113.9/stolen", Ask}, {"http", "http://192.168.1.5.example.com/", Ask}, {"http", "http://192.168.1.5@example.com/", Ask},
		{"http", "http://nas/", Ask}, {"tcp", "example.com:443", Ask}, {"tcp", "192.168.1.5", Ask}, {"ping", "example.com", Ask},
		{"dns", "192.168.1.1", Ask}, {"dns", "stolen.example.com", Ask}, {"http", "::", Ask}, {"", "", Ask},
	} {
		if got := find("check_from_machine").class(args{"type": c.typ, "target": c.target}); got != c.want {
			t.Errorf("%s %s: %s", c.typ, c.target, got)
		}
	}
}

// Names and paths of a machine are read there, so they need the same as its logs.
func TestFolderSizesNeedLogs(t *testing.T) {
	if s := find("folder_sizes").Scopes; !slices.Equal(s, []string{"logs"}) {
		t.Errorf("%v", s)
	}
}

// Every text an agent sends about its machine is marked as coming from outside.
func TestLookToolsMarkEveryText(t *testing.T) {
	for name, v := range map[string]any{
		"search_machine_logs": agentproto.LookLogs{}, "search_container_logs": agentproto.LookLogs{},
		"machine_processes": agentproto.LookProcesses{}, "machine_storage": agentproto.LookDisk{},
		"folder_sizes": agentproto.LookUsage{}, "search_units": agentproto.LookUnits{}, "get_unit": agentproto.LookUnit{},
		"listening_ports": agentproto.LookPorts{}, "inspect_container": agentproto.LookContainer{},
		"list_app_files": agentproto.LookFiles{}, "read_app_file": agentproto.LookFile{},
	} {
		for _, f := range reflect.VisibleFields(reflect.TypeOf(v)) {
			switch f.Type.Kind() {
			case reflect.String, reflect.Slice, reflect.Map, reflect.Pointer:
				field, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				if !slices.Contains(find(name).Untrusted, "$."+field) {
					t.Errorf("%s: %s is not marked", name, field)
				}
			}
		}
	}
}
