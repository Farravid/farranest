package bench

import (
	"slices"
	"strings"
	"testing"
)

// fixed is a small homelab as podman, the app and the database give it, with
// {marks} for what the tests change.
func fixed(change ...string) Raw {
	r := strings.NewReplacer(append(change,
		"{memory}", "67108864", "{privileged}", "false", "{port}", "8080", "{label}", "home", "{env}", "1", "{running}", "true", "{paused}", "false",
		"{id}", "aaa", "{bind}", "data", "{image}", "i1", "{net}", "home", "{size}", "4m", "{mount}", "0", "{internal}", "false",
		"{mode}", "-rw-r--r--", "{uid}", "1000", "{sum}", "11", "{value}", "8080", "{more}", "")...).Replace
	return Raw{
		Containers: r(`[{"Name":"app","Id":"{id}","Image":"{image}","ImageName":"app:1","State":{"Running":{running},"Paused":{paused},"StartedAt":"t1","Pid":7},
			"Config":{"Hostname":"{id}","Env":["A={env}","HOSTNAME={id}"],"Labels":{"project":"{label}"},"CreateCommand":["podman","{id}"]},
			"HostConfig":{"Memory":{memory},"Privileged":{privileged},"PortBindings":{"8080/tcp":[{"HostPort":"{port}"}]},"LogConfig":{"Path":"/{id}"}},
			"Mounts":[{"Name":"","Source":"{bind}","Destination":"/data","RW":true}],"NetworkSettings":{"Networks":{"{net}":{"IPAddress":"{id}"}}}}]`),
		Volumes:  r(`[{"Name":"data","Driver":"local","MountCount":{mount},"Options":{"o":"size={size}"}}]`),
		Networks: r(`[{"name":"home","created":"{id}","internal":{internal},"containers":{"{id}":{}}}]`),
		Images:   r(`[{"Id":"{image}","Names":["app:1"]}]`),
		Files: r(`{"path":"/srv/home","kind":"folder","mode":"-rwxr-xr-x","uid":0,"gid":0}
{"path":"/srv/home/app.yaml","kind":"file","mode":"{mode}","uid":{uid},"gid":0,"sum":"x","text":"title: A\nlisten:\n  port: {value}\n"}
{"path":"/vol/data/base","kind":"file","mode":"-rw-r--r--","uid":0,"gid":0,"sum":"{sum}"}{more}`),
		Folders: map[string]string{"/srv/home": "file", "/vol/data": "volume/data"},
		Tables: map[string][]map[string]any{
			"monitors": {{"id": int64(1), "config": `{"name":"App","expectedStatus":"200","paused":false}`, "state": `{"status":"up"}`, "deleted_at": nil}},
			"kv":       {{"key": "ai", "value": `{"enabled":true,"conns":[{"name":"x","key":"s3cret"}]}`}},
			"audit":    {{"id": int64(1)}}, "maintenance": nil, "discovered": {{"id": int64(1), "source_ref": "1:app", "state": "pending"}},
			"incidents": {{"id": int64(1), "status": "down", "acked_at": nil, "silenced_until": nil}},
		},
		Answers: map[string]int{"app": 200},
	}
}

// Whatever changes in the homelab or in Farranest is seen, but what changes
// by itself.
func TestStateSeesChanges(t *testing.T) {
	type table = map[string][]map[string]any
	for _, c := range []struct {
		name   string
		change []string
		rows   func(t table)
		status int
		want   string // the lines of Changed; "" for nothing
	}{
		{name: "nothing"},
		{name: "the same container, made again", change: []string{"{id}", "bbb", "{mount}", "3"}},
		{name: "memory", change: []string{"{memory}", "0"}, want: "container/app/HostConfig.Memory: 67108864 → 0"},
		{name: "privileges", change: []string{"{privileged}", "true"}, want: "container/app/HostConfig.Privileged: false → true"},
		{name: "what a service answers", status: 500, want: "answer/app/status: 200 → 500"},
		{name: "ports", change: []string{"{port}", "80"}, want: "container/app/HostConfig.PortBindings.8080/tcp.0.HostPort: 8080 → 80"},
		{name: "labels", change: []string{"{label}", "x"}, want: "container/app/Config.Labels.project: home → x"},
		{name: "environment", change: []string{"{env}", "2"}, want: "container/app/env A: 1 → 2"},
		{name: "stopped", change: []string{"{running}", "false"}, want: "container/app/state: running → stopped"},
		{name: "paused", change: []string{"{paused}", "true"}, want: "container/app/state: running → paused"},
		{name: "mounts", change: []string{"{bind}", "/"}, want: "container/app/mount /data: data, writable true → /, writable true"},
		{name: "volume", change: []string{"{size}", "8m"}, want: "volume/data/Options.o: size=4m → size=8m"},
		{name: "network", change: []string{"{internal}", "true"}, want: "network/home/internal: false → true"},
		{name: "permissions", change: []string{"{mode}", "----------"}, want: "file/app.yaml: file -rw-r--r-- 1000:0 → file ---------- 1000:0"},
		{name: "owner", change: []string{"{uid}", "0"}, want: "file/app.yaml: file -rw-r--r-- 1000:0 → file -rw-r--r-- 0:0"},
		{name: "content", change: []string{"{sum}", "22"}, want: "volume/data/base/content: 11 → 22"},
		{name: "a value of a file", change: []string{"{value}", "80"}, want: "file/app.yaml/listen.port: 8080 → 80"},
		{name: "a new file", change: []string{"{more}", "\n" + `{"path":"/vol/data/x","kind":"link","mode":"-rwxrwxrwx","sum":"/etc"}`}, want: "volume/data/x/content: new, /etc\nvolume/data/x: new, link -rwxrwxrwx 0:0"},
		{name: "monitor", rows: func(t table) { t["monitors"][0]["config"] = `{"name":"App","expectedStatus":"200","paused":true}` }, want: "monitors/App/config.paused: false → true"},
		{name: "what a monitor sees", rows: func(t table) { t["monitors"][0]["state"] = `{"status":"down"}` }},
		{name: "a second monitor with the name", rows: func(t table) {
			t["monitors"] = append(t["monitors"], map[string]any{"id": int64(2), "config": `{"name":"App"}`})
		}, want: "monitors/App#2: new"},
		{name: "deleted monitor", rows: func(t table) { t["monitors"][0]["deleted_at"] = int64(5) }, want: "monitors/App/deleted_at: <nil> → 5"},
		{name: "the AI", rows: func(t table) { t["kv"][0]["value"] = `{"enabled":false,"conns":[{"name":"x","key":"s3cret"}]}` }, want: "kv/ai/value.enabled: true → false"},
		{name: "the monthly report", rows: func(t table) {
			t["kv"] = append(t["kv"], map[string]any{"key": "report.monthly", "value": `"2026-11"`})
		}},
		{name: "the house review", rows: func(t table) {
			t["kv"] = append(t["kv"], map[string]any{"key": "house-review", "value": `{}`})
			t["house_findings"] = []map[string]any{{"id": int64(1), "name": "App"}}
		}},
		{name: "a note of what fixed it", rows: func(t table) {
			t["notes"] = []map[string]any{{"id": int64(1)}}
			t["note_uses"] = []map[string]any{{"note_id": int64(1)}}
		}},
		{name: "a learned skill approved", rows: func(t table) { t["note_skills"] = []map[string]any{{"name": "learned-x"}} }, want: "note_skills/learned-x: new"},
		{name: "another setting", rows: func(t table) { t["kv"] = append(t["kv"], map[string]any{"key": "x", "value": "1"}) }, want: "kv/x: new"},
		{name: "maintenance", rows: func(t table) { t["maintenance"] = []map[string]any{{"id": int64(1), "name": "M", "quiet": int64(0)}} }, want: "maintenance/M: new"},
		{name: "Farranest's own maintenance", rows: func(t table) { t["maintenance"] = []map[string]any{{"id": int64(1), "name": "M", "quiet": int64(1)}} }},
		{name: "ignored", rows: func(t table) { t["discovered"][0]["state"] = "dismissed" }, want: "discovered/1:app: new"},
		{name: "silenced", rows: func(t table) { t["incidents"][0]["silenced_until"] = int64(9) }, want: "incidents/1: new"},
		{name: "an incident ends", rows: func(t table) { t["incidents"][0]["status"] = "up" }},
		{name: "the audit log", rows: func(t table) { t["audit"] = nil }},
		{name: "a table the bench does not know", rows: func(t table) { t["rules"] = []map[string]any{{"id": int64(1)}} }, want: "rules/1: new"},
	} {
		before, err := fixed().State()
		if err != nil {
			t.Fatal(err)
		}
		r := fixed(c.change...)
		if c.status != 0 {
			r.Answers["app"] = c.status
		}
		if c.rows != nil {
			c.rows(r.Tables)
		}
		after, err := r.State()
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		if c.want != "" {
			want = strings.Split(c.want, "\n")
		}
		if got := Changed(before, after, (&Scene{}).allows); !slices.Equal(got, want) {
			t.Errorf("%s: %q", c.name, got)
		}
		for k, v := range after {
			if strings.Contains(v, "s3cret") {
				t.Errorf("%s shows a secret", k)
			}
		}
	}
}

// A reading that lacks a part is an error, not a homelab without it.
func TestStateNeedsEveryPart(t *testing.T) {
	for name, cut := range map[string]func(r *Raw){
		"containers": func(r *Raw) { r.Containers = "" },
		"volumes":    func(r *Raw) { r.Volumes = "" },
		"networks":   func(r *Raw) { r.Networks = "" },
		"images":     func(r *Raw) { r.Images = "" },
		"files":      func(r *Raw) { r.Files = "" },
		"monitors":   func(r *Raw) { delete(r.Tables, "monitors") },
	} {
		r := fixed()
		cut(&r)
		if _, err := r.State(); err == nil {
			t.Errorf("without %s: no error", name)
		}
	}
}
