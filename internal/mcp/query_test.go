package mcp

import "testing"

func TestTextParamQueries(t *testing.T) {
	for _, c := range []struct {
		tool string
		in   args
		want string
	}{
		{"list_devices", args{}, "/api/v1/devices"},
		{"list_devices", args{"filter": "new", "query": "tv"}, "/api/v1/devices?filter=new&q=tv"},
		{"list_approvals", args{}, "/api/v1/approvals"},
		{"list_approvals", args{"status": "pending"}, "/api/v1/approvals?status=pending"},
		{"get_homelab_map", args{}, "/api/v1/homelab"},
		{"get_homelab_map", args{"layer": "route", "zone": "lan", "query": "photos"}, "/api/v1/homelab?layer=route&q=photos&zone=lan"},
		{"homelab_changes", args{}, "/api/v1/homelab/changes"},
		{"homelab_changes", args{"since": "7d"}, "/api/v1/homelab/changes?since=7d"},
		{"list_updates", args{}, "/api/v1/updates"},
		{"list_updates", args{"state": "failed"}, "/api/v1/updates?state=failed"},
	} {
		if got := find(c.tool).Build(c.in).Path; got != c.want {
			t.Errorf("%s %v: %s, want %s", c.tool, c.in, got, c.want)
		}
	}
}
