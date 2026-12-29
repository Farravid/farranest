package inplace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

type ctr struct {
	ID, Name, Image string
	Running         bool
	Config          map[string]any
	HostConfig      map[string]any
	Networks        map[string]map[string]any
	Volumes         bool
	Mounts          []map[string]any // what docker inspect says is mounted
	Created         time.Time
	Finished        time.Time // when it last stopped
	Started         bool      // at some time
}

// fakeDocker is the slice of the Engine API in-place updates use.
type fakeDocker struct {
	mu        sync.Mutex
	ctrs      map[string]*ctr
	seq       int
	calls     []string
	failStart string // image that won't start
	noPolicy  string // ID whose restart policy can't be set again
	pullError string
	images    map[string]map[string]any // image → its Config (ENV, CMD… it sets)
	clock     int                       // seconds since fakeStart: one per call
	onStop    func()                    // runs when a stop arrives, before it ends
	lives     int                       // with dies: how many changes go through before the caller is cut off
	dies      bool
	together  string // two containers that ran at once
}

// alone notes when more than one container runs: they share their data.
func (f *fakeDocker) alone() {
	var up []string
	for _, c := range f.ctrs {
		if c.Running {
			up = append(up, c.Name)
		}
	}
	if len(up) > 1 {
		f.together = strings.Join(up, " and ")
	}
}

func (c *ctr) restart() string {
	p, _ := c.HostConfig["RestartPolicy"].(map[string]any)
	return fmt.Sprintf("%v:%v", p["Name"], p["MaximumRetryCount"])
}

// cut lets only n more changes through; revive ends that, and says whether
// some were left.
func (f *fakeDocker) cut(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dies, f.lives = true, n
}

func (f *fakeDocker) revive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dies = false
	return f.lives > 0
}

// reboot restarts Docker: whatever ever ran comes up again, even if someone
// had stopped it, unless its restart policy is "no".
func (f *fakeDocker) reboot() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clock++
	for _, c := range f.ctrs {
		if c.Running {
			c.Finished = f.time()
		}
		p, _ := c.HostConfig["RestartPolicy"].(map[string]any)
		c.Running = c.Started && p != nil && p["Name"] != "no" && c.Image != f.failStart
	}
	f.alone()
}

var fakeStart = time.Date(2026, 11, 27, 3, 0, 0, 0, time.UTC)

func (f *fakeDocker) time() time.Time { return fakeStart.Add(time.Duration(f.clock) * time.Second) }

func (f *fakeDocker) find(idOrName string) *ctr {
	if c, ok := f.ctrs[idOrName]; ok {
		return c
	}
	for _, c := range f.ctrs {
		if c.Name == idOrName {
			return c
		}
	}
	return nil
}

func (f *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	q := r.URL.Query()
	f.clock++
	if f.dies && r.Method != "GET" {
		if f.lives == 0 {
			panic(http.ErrAbortHandler) // the hub is gone: nothing else gets here
		}
		f.lives--
	}
	call := r.Method + " " + p
	if n := q.Get("name"); n != "" {
		call += " " + n
	}
	f.calls = append(f.calls, call)
	js := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case p == "/images/create":
		w.WriteHeader(200)
		fmt.Fprintln(w, `{"status":"Pulling from library"}`)
		if f.pullError != "" {
			fmt.Fprintf(w, `{"error":%q}`+"\n", f.pullError)
		}
	case strings.HasPrefix(p, "/images/") && strings.HasSuffix(p, "/tag"):
		f.calls[len(f.calls)-1] += " " + q.Get("repo") + ":" + q.Get("tag")
		w.WriteHeader(201)
	case strings.HasPrefix(p, "/images/") && strings.HasSuffix(p, "/json"):
		name := strings.TrimSuffix(strings.TrimPrefix(p, "/images/"), "/json")
		name = strings.TrimPrefix(name, "sha256:img-")
		js(200, map[string]any{"Id": "sha256:img-" + name, "Config": f.images[name]})
	case p == "/containers/json":
		var flt map[string][]string
		json.Unmarshal([]byte(q.Get("filters")), &flt)
		var out []map[string]any
		for _, c := range f.ctrs {
			if len(flt["name"]) == 0 || strings.Contains(c.Name, flt["name"][0]) {
				out = append(out, map[string]any{"Id": c.ID, "Names": []string{"/" + c.Name}})
			}
		}
		js(200, out)
	case p == "/containers/create":
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.seq++
		c := &ctr{ID: fmt.Sprintf("new%02d%s", f.seq, strings.Repeat("0", 20)), Name: q.Get("name"), Image: body["Image"].(string), Config: body, Networks: map[string]map[string]any{}, Created: f.time()}
		c.HostConfig, _ = body["HostConfig"].(map[string]any)
		if nc, ok := body["NetworkingConfig"].(map[string]any); ok {
			for n, ep := range nc["EndpointsConfig"].(map[string]any) {
				c.Networks[n] = ep.(map[string]any)
			}
		}
		f.ctrs[c.ID] = c
		js(201, map[string]string{"Id": c.ID})
	case parts[0] == "networks" && len(parts) == 3 && parts[2] == "connect":
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.find(body["Container"].(string)).Networks[parts[1]] = body["EndpointConfig"].(map[string]any)
		w.WriteHeader(200)
	case parts[0] == "containers" && len(parts) >= 2:
		c := f.find(parts[1])
		if c == nil {
			js(404, map[string]string{"message": "No such container: " + parts[1]})
			return
		}
		switch {
		case r.Method == "DELETE":
			if q.Get("v") != "0" {
				js(400, map[string]string{"message": "test: volumes must never be removed"})
				return
			}
			delete(f.ctrs, c.ID)
			w.WriteHeader(204)
		case len(parts) == 3 && parts[2] == "json":
			nets := map[string]any{}
			for n, ep := range c.Networks {
				full := map[string]any{"IPAddress": "172.20.0.9", "EndpointID": "ep", "Gateway": "172.20.0.1"}
				for k, v := range ep {
					full[k] = v
				}
				nets[n] = full
			}
			js(200, map[string]any{"Id": c.ID, "Name": "/" + c.Name, "Image": "sha256:img-" + strings.TrimPrefix(c.Image, "sha256:img-"), "Config": c.Config, "HostConfig": c.HostConfig,
				"Created": c.Created, "State": map[string]any{"Running": c.Running, "FinishedAt": c.Finished},
				"Mounts": c.Mounts, "NetworkSettings": map[string]any{"Networks": nets}})
		case parts[2] == "stop":
			if f.onStop != nil {
				f.onStop()
			}
			if !c.Running {
				w.WriteHeader(304)
				return
			}
			c.Running, c.Finished = false, f.time()
			w.WriteHeader(204)
		case parts[2] == "start":
			if f.failStart != "" && strings.HasPrefix(c.Image, f.failStart) {
				js(500, map[string]string{"message": "exec format error"})
				return
			}
			c.Running, c.Started = true, true
			f.alone()
			w.WriteHeader(204)
		case parts[2] == "update":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if p, _ := body["RestartPolicy"].(map[string]any); c.ID == f.noPolicy && p["Name"] != "no" {
				js(500, map[string]string{"message": "cannot update container"})
				return
			}
			hc := map[string]any{}
			for k, v := range c.HostConfig {
				hc[k] = v
			}
			hc["RestartPolicy"] = body["RestartPolicy"]
			c.HostConfig = hc
			js(200, map[string]any{"Warnings": nil})
		case parts[2] == "rename":
			if other := f.find(q.Get("name")); other != nil && other != c {
				js(409, map[string]string{"message": "name in use"})
				return
			}
			c.Name = q.Get("name")
			w.WriteHeader(204)
		}
	default:
		js(404, map[string]string{"message": "no route " + p})
	}
}

func setup(t *testing.T) (*fakeDocker, *Client) {
	f := &fakeDocker{ctrs: map[string]*ctr{}}
	f.ctrs["old0123456789abcdef"] = &ctr{ID: "old0123456789abcdef", Name: "jellyfin", Image: "jellyfin/jellyfin:10.11.2", Running: true, Started: true, Created: fakeStart.Add(-240 * time.Hour),
		Config: map[string]any{"Image": "jellyfin/jellyfin:10.11.2", "Hostname": "old012345678", "StopTimeout": 30.0,
			"Labels": map[string]any{"com.docker.compose.project": "media", "com.docker.compose.service": "jellyfin"}, "Env": []any{"TZ=Europe/Berlin"}},
		HostConfig: map[string]any{"NetworkMode": "media_default", "Binds": []any{"/srv/media:/media"}, "RestartPolicy": map[string]any{"Name": "always", "MaximumRetryCount": 0}},
		Networks: map[string]map[string]any{
			"media_default": {"Aliases": []any{"jellyfin"}},
			"proxy":         {"Aliases": []any{"jf"}, "IPAMConfig": map[string]any{"IPv4Address": "172.30.0.5"}},
		}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := New("tcp://"+strings.TrimPrefix(srv.URL, "http://"), nil)
	c.now = func() time.Time { return fakeStart }
	return f, c
}

func ref(t *testing.T, s string) upd.ImageRef {
	r, err := upd.ParseImageRef(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPull(t *testing.T) {
	f, c := setup(t)
	id, err := c.Pull(context.Background(), ref(t, "jellyfin/jellyfin:10.11.3"))
	if err != nil || id != "sha256:img-jellyfin/jellyfin:10.11.3" {
		t.Fatalf("%q %v", id, err)
	}
	// The digest that was assessed, tagged so the container keeps name:tag.
	f.calls = nil
	digest := "sha256:" + strings.Repeat("b", 64)
	if _, err := c.Pull(context.Background(), ref(t, "jellyfin/jellyfin:latest@"+digest)); err != nil {
		t.Fatal(err)
	}
	if want := "POST /images/jellyfin/jellyfin@" + digest + "/tag jellyfin/jellyfin:latest"; len(f.calls) < 2 || f.calls[1] != want {
		t.Fatalf("calls: %v", f.calls)
	}
	f.pullError = "manifest unknown"
	if _, err := c.Pull(context.Background(), ref(t, "jellyfin/jellyfin:99")); err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Fatal(err)
	}
}

func TestRecreateKeepsConfigAndOldContainer(t *testing.T) {
	f, c := setup(t)
	newID, oldImage, err := c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
	if err != nil {
		t.Fatal(err)
	}
	if oldImage != "sha256:img-jellyfin/jellyfin:10.11.2" {
		t.Errorf("old image %q", oldImage)
	}
	n := f.ctrs[newID]
	if n.Name != "jellyfin" || !n.Running || n.Image != "jellyfin/jellyfin:10.11.3" {
		t.Fatalf("new: %+v", n)
	}
	if _, has := n.Config["Hostname"]; has {
		t.Error("default hostname copied")
	}
	if n.Config["Labels"].(map[string]any)["com.docker.compose.project"] != "media" || n.HostConfig["Binds"] == nil {
		t.Error("labels or binds lost")
	}
	if n.Networks["proxy"]["IPAMConfig"] == nil || n.Networks["media_default"] == nil || n.Networks["proxy"]["IPAddress"] != nil {
		t.Errorf("networks %+v", n.Networks)
	}
	old := f.ctrs["old0123456789abcdef"]
	if old.Running || old.Name != "jellyfin-farranest-old-20261127030000" {
		t.Fatalf("old: %+v", old)
	}
	want := []string{
		"GET /containers/jellyfin/json",
		"GET /images/sha256:img-jellyfin/jellyfin:10.11.2/json",
		"POST /containers/create jellyfin-farranest-new-20261127030000",
		"POST /networks/proxy/connect",
		"POST /containers/old0123456789abcdef/stop",
		"POST /containers/old0123456789abcdef/update",
		"POST /containers/old0123456789abcdef/rename jellyfin-farranest-old-20261127030000",
		"POST /containers/" + newID + "/rename jellyfin",
		"POST /containers/" + newID + "/start",
	}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(f.calls, "\n"))
	}

	// Verified: Cleanup removes the kept copy, never volumes.
	if err := c.Cleanup(context.Background(), newID); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.ctrs["old0123456789abcdef"]; ok || len(f.ctrs) != 1 {
		t.Fatalf("cleanup left %d containers", len(f.ctrs))
	}
}

// What the container only had from its old image (ENV, CMD, ENTRYPOINT,
// LABEL…) is left to the new image; what someone set stays.
func TestRecreateLeavesImageDefaultsToTheNewImage(t *testing.T) {
	f, c := setup(t)
	old := f.ctrs["old0123456789abcdef"]
	old.Config["Env"] = []any{"TZ=Europe/Berlin", "PATH=/opt/jf-10.11.2/bin", "JELLYFIN_VERSION=10.11.2"}
	old.Config["Entrypoint"] = []any{"/jellyfin/start-10.11.2.sh"}
	old.Config["Cmd"] = []any{"--serve"}
	old.Config["WorkingDir"] = "/jellyfin"
	old.Config["Labels"].(map[string]any)["org.opencontainers.image.version"] = "10.11.2"
	f.images = map[string]map[string]any{"jellyfin/jellyfin:10.11.2": {
		"Env":        []any{"PATH=/opt/jf-10.11.2/bin", "JELLYFIN_VERSION=10.11.2"},
		"Entrypoint": []any{"/jellyfin/start-10.11.2.sh"}, "Cmd": []any{"--serve"}, "WorkingDir": "/jellyfin",
		"Labels": map[string]any{"org.opencontainers.image.version": "10.11.2"},
	}}
	newID, _, err := c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
	if err != nil {
		t.Fatal(err)
	}
	n := f.ctrs[newID].Config
	if fmt.Sprint(n["Env"]) != "[TZ=Europe/Berlin]" {
		t.Errorf("env: %v", n["Env"])
	}
	for _, k := range []string{"Entrypoint", "Cmd", "WorkingDir"} {
		if _, has := n[k]; has {
			t.Errorf("%s of the old image copied: %v", k, n[k])
		}
	}
	ls := n["Labels"].(map[string]any)
	if _, has := ls["org.opencontainers.image.version"]; has || ls["com.docker.compose.service"] != "jellyfin" {
		t.Errorf("labels: %v", ls)
	}
}

func TestWithoutImageDefaultsKeepsWhatWasSet(t *testing.T) {
	img := map[string]any{"Entrypoint": []any{"/init"}, "Cmd": []any{"serve"}, "User": "app"}
	// A custom entrypoint stays, and so does the CMD (Docker would drop the
	// image's CMD once an entrypoint is given).
	got := withoutImageDefaults(map[string]any{"Entrypoint": []any{"/custom"}, "Cmd": []any{"serve"}, "User": "root"}, img)
	if fmt.Sprintf("%v %v %v", got["Entrypoint"], got["Cmd"], got["User"]) != "[/custom] [serve] root" {
		t.Errorf("%v", got)
	}
}

// The image's VOLUME gave the old container an anonymous volume with its
// data: the new one mounts the same volume at the same place (a new empty
// one would lose the data), going back keeps it, and Cleanup never removes it.
func TestRecreateKeepsAnonymousVolumes(t *testing.T) {
	f, c := setup(t)
	anon, compose := strings.Repeat("3f", 32), strings.Repeat("a1", 32)
	f.ctrs["old0123456789abcdef"].Mounts = []map[string]any{
		{"Type": "bind", "Source": "/srv/media", "Destination": "/media", "RW": true},
		{"Type": "volume", "Name": anon, "Destination": "/config", "RW": true},
		{"Type": "volume", "Name": "media_cache", "Destination": "/cache", "RW": true},
		{"Type": "volume", "Name": compose, "Destination": "/data", "RW": true},
	}
	// A compose `volumes: - /data` is a Mounts entry with a Target and no Source.
	f.ctrs["old0123456789abcdef"].HostConfig["Mounts"] = []any{
		map[string]any{"Type": "volume", "Source": "media_cache", "Target": "/cache"},
		map[string]any{"Type": "volume", "Target": "/data"},
	}
	newID, oldImage, err := c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprint([]any{map[string]any{"Type": "volume", "Source": "media_cache", "Target": "/cache"},
		map[string]any{"Type": "volume", "Source": compose, "Target": "/data"},
		map[string]any{"Type": "volume", "Source": anon, "Target": "/config", "ReadOnly": false}})
	if got := fmt.Sprint(f.ctrs[newID].HostConfig["Mounts"]); got != want {
		t.Fatalf("mounts:\n%s\nwant\n%s", got, want)
	}
	if fmt.Sprint(f.ctrs[newID].HostConfig["Binds"]) != "[/srv/media:/media]" {
		t.Fatalf("binds: %v", f.ctrs[newID].HostConfig["Binds"])
	}
	// Cleanup removes the kept copy with v=0 (the fake refuses anything else).
	if err := c.Cleanup(context.Background(), newID); err != nil {
		t.Fatal(err)
	}
	// With the kept copy gone, going back from the old image keeps the volume.
	f.ctrs[newID].Mounts = []map[string]any{{"Type": "volume", "Name": anon, "Destination": "/config", "RW": true}}
	back, err := c.Rollback(context.Background(), newID, oldImage)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(f.ctrs[back].HostConfig["Mounts"]); !strings.Contains(got, anon) {
		t.Fatalf("back without the volume: %s", got)
	}
}

func TestRecreateFailureRestoresOld(t *testing.T) {
	f, c := setup(t)
	f.failStart = "jellyfin/jellyfin:10.11.3"
	_, _, err := c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
	if err == nil || !strings.Contains(err.Error(), "previous container") {
		t.Fatalf("err %v", err)
	}
	if len(f.ctrs) != 1 {
		t.Fatalf("new container left behind: %d", len(f.ctrs))
	}
	old := f.ctrs["old0123456789abcdef"]
	if !old.Running || old.Name != "jellyfin" {
		t.Fatalf("old not restored: %+v", old)
	}
}

func TestRollback(t *testing.T) {
	f, c := setup(t)
	newID, oldImage, err := c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
	if err != nil {
		t.Fatal(err)
	}
	back, err := c.Rollback(context.Background(), newID, oldImage)
	if err != nil || back != "old0123456789abcdef" {
		t.Fatalf("%q %v", back, err)
	}
	old := f.ctrs["old0123456789abcdef"]
	if !old.Running || old.Name != "jellyfin" || len(f.ctrs) != 1 || old.restart() != "always:0" {
		t.Fatalf("rollback: %+v (%d containers)", old, len(f.ctrs))
	}

	// The kept copy is gone (someone removed it): recreate from the old image.
	f2, c2 := setup(t)
	newID, oldImage, _ = c2.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
	delete(f2.ctrs, "old0123456789abcdef")
	back, err = c2.Rollback(context.Background(), newID, oldImage)
	if err != nil || f2.ctrs[back] == nil || f2.ctrs[back].Image != oldImage || f2.ctrs[back].Name != "jellyfin" {
		t.Fatalf("from image: %q %v", back, err)
	}
}

// The previous container starts, but Docker refuses its restart policy: the new
// one comes back, alone.
func TestRollbackWithoutItsPolicyLeavesOneRunning(t *testing.T) {
	f, c := setup(t)
	newID, oldImage, err := c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
	if err != nil {
		t.Fatal(err)
	}
	f.noPolicy = "old0123456789abcdef"
	if _, err := c.Rollback(context.Background(), newID, oldImage); err == nil {
		t.Fatal("no error")
	}
	old, app := f.ctrs[f.noPolicy], f.ctrs[newID]
	if f.together != "" || old.Running || !app.Running || app.Name != "jellyfin" || app.restart() != "always:0" {
		t.Fatalf("%q ran at once, old %+v, new %+v", f.together, old, app)
	}
}

func TestProxyRefusalIsExplained(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer srv.Close()
	c := New(srv.URL, nil)
	_, _, err := c.Recreate(context.Background(), "x", upd.ImageRef{Registry: "docker.io", Repository: "library/x", Tag: "1"})
	if err == nil || !strings.Contains(err.Error(), "updater") {
		t.Fatal(err)
	}
}

// S49: the new container doesn't start and neither does the old one when put
// back: the error says so, typed, instead of "started again".
func TestRecreateUndoFailureIsReported(t *testing.T) {
	f, c := setup(t)
	f.failStart = "jellyfin/jellyfin:10.11"
	_, _, err := c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
	var uf *upd.UndoFailedError
	if !errors.As(err, &uf) || strings.Contains(err.Error(), "started again") {
		t.Fatalf("err %v", err)
	}
}

// Farranest stops while Docker stops the app: Docker goes on, so the app has
// to be started again.
func TestRecreateCancelledDuringTheStopStartsTheOldOne(t *testing.T) {
	f, c := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onStop = func() {
		if ctx.Err() == nil {
			cancel()
			time.Sleep(20 * time.Millisecond) // the caller gives up before the app has stopped
		}
	}
	if _, _, err := c.Recreate(ctx, "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3")); err == nil {
		t.Fatal("no error")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if old := f.ctrs["old0123456789abcdef"]; len(f.ctrs) != 1 || !old.Running || old.Name != "jellyfin" {
		t.Fatalf("%d containers, old: %+v", len(f.ctrs), old)
	}
}

// Farranest dies (power, SIGKILL) after each change a swap makes, whether the
// new container works or its failure is being undone, and Docker may restart
// too. Whatever is left, the next start leaves the app up under its name, with
// one version or the other, and the two never run at once.
func TestRecoverFromEveryPointOfASwap(t *testing.T) {
	const old = "old0123456789abcdef"
	for _, x := range []struct {
		bad, boot bool
		policy    string
		retries   int
	}{
		{false, false, "always", 0}, {true, false, "always", 0},
		{false, true, "always", 0}, {true, true, "always", 0},
		{false, true, "on-failure", 5}, {true, true, "on-failure", 5},
		{false, true, "no", 0}, {true, true, "no", 0},
	} {
		for lives := 0; ; lives++ {
			f, c := setup(t)
			policy := fmt.Sprintf("%s:%d", x.policy, x.retries)
			f.ctrs[old].HostConfig["RestartPolicy"] = map[string]any{"Name": x.policy, "MaximumRetryCount": x.retries}
			if x.bad {
				f.failStart = "jellyfin/jellyfin:10.11.3"
			}
			// A copy that an older update could not delete.
			f.ctrs["stale"] = &ctr{ID: "stale", Name: "jellyfin-farranest-old-20261001030000", Image: "jellyfin/jellyfin:10.10.0", Created: fakeStart.Add(-900 * time.Hour), Finished: fakeStart.Add(-800 * time.Hour)}
			f.cut(lives)
			c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
			ended := f.revive()
			if x.boot {
				f.reboot()
			}
			at := fmt.Sprintf("%+v, dead after %d changes", x, lives)
			left := map[string]bool{}
			for _, x := range f.ctrs {
				left[x.Name] = x.Running
			}
			if ended && x.boot && f.together != "" {
				t.Fatalf("%+v: after the swap, %s run at once", x, f.together)
			}
			if ended {
				break
			}
			if x.policy == "no" && len(f.ctrs) == 2 {
				continue // down because of the reboot, not of the update
			}
			c.second = time.Millisecond
			rec, err := c.Recover(context.Background(), "jellyfin", fakeStart)
			app := f.find("jellyfin")
			if err != nil || app == nil || !app.Running {
				t.Fatalf("%s, left %v: %+v %v, app %+v", at, left, rec, err, app)
			}
			if f.ctrs["stale"] == nil || f.ctrs["stale"].Running {
				t.Fatalf("%s: the older copy was touched", at)
			}
			if rec.NewID != "" {
				if app.ID != rec.NewID || rec.OldImageID != "sha256:img-jellyfin/jellyfin:10.11.2" || f.find("jellyfin-farranest-old-20261127030000") == nil {
					t.Fatalf("%s: %+v", at, rec)
				}
			} else if app.ID != old || len(f.ctrs) != 2 {
				t.Fatalf("%s, left %v: app %+v, %d containers", at, left, app, len(f.ctrs))
			}
			if down := !left["jellyfin"]; down && !rec.Restored {
				t.Fatalf("%s, left %v: not said that it was down", at, left)
			}
			f.reboot()
			if f.together != "" || app.restart() != policy {
				t.Fatalf("%s, left %v: %q ran at once; restart policy %s", at, left, f.together, app.restart())
			}
		}
	}
}

// The recovery is cut too, after each of its changes, and Docker restarts.
func TestRecoverCutHalfwayGoesOn(t *testing.T) {
	for lives := 1; lives <= 6; lives++ { // the new container exists, but does not run
		for again := 0; ; again++ {
			f, c := setup(t)
			c.second = time.Millisecond
			f.cut(lives)
			c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
			f.cut(again)
			c.Recover(context.Background(), "jellyfin", fakeStart)
			ended := f.revive()
			f.reboot()
			_, err := c.Recover(context.Background(), "jellyfin", fakeStart)
			f.reboot()
			app := f.find("jellyfin")
			if err != nil || app == nil || !app.Running || app.ID != "old0123456789abcdef" || len(f.ctrs) != 1 || f.together != "" || app.restart() != "always:0" {
				t.Fatalf("dead after %d and %d changes: %v, app %+v, %d containers, %q ran at once", lives, again, err, app, len(f.ctrs), f.together)
			}
			if ended {
				break
			}
		}
	}
}

// The same while it goes back after a failed verification, with the previous
// container kept or gone (it is then recreated from its image). The hub calls
// Recover, and Rollback again if the image is still the new one.
func TestRollbackCutHalfwayGoesOn(t *testing.T) {
	const old = "old0123456789abcdef"
	for _, x := range []struct {
		kept, boot bool
		policy     string
		retries    int
	}{
		{true, false, "always", 0}, {true, true, "always", 0}, {true, true, "on-failure", 5}, {true, true, "no", 0},
		{false, false, "always", 0}, {false, true, "always", 0},
	} {
		for lives := 0; ; lives++ {
			f, c := setup(t)
			c.second = time.Millisecond
			f.ctrs[old].HostConfig["RestartPolicy"] = map[string]any{"Name": x.policy, "MaximumRetryCount": x.retries}
			id, image, err := c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
			if err != nil {
				t.Fatal(err)
			}
			if !x.kept {
				delete(f.ctrs, old)
			}
			c.now = func() time.Time { return fakeStart.Add(10 * time.Minute) }
			f.cut(lives)
			c.Rollback(context.Background(), id, image)
			ended := f.revive()
			if x.boot {
				f.reboot()
			}
			if x.policy == "no" && len(f.ctrs) == 1 {
				break // it was back; the app is down because of the reboot
			}
			at := fmt.Sprintf("%+v, dead after %d changes", x, lives)
			var left []string
			for _, x := range f.ctrs {
				left = append(left, fmt.Sprintf("%s running %v", x.Name, x.Running))
			}
			rec, err := c.Recover(context.Background(), "jellyfin", fakeStart)
			if err == nil && rec.Image != image {
				_, err = c.Rollback(context.Background(), "jellyfin", image)
			}
			f.reboot()
			app := f.find("jellyfin")
			if err != nil || app == nil || x.kept && (app.ID != old || len(f.ctrs) != 1) || strings.TrimPrefix(app.Image, "sha256:img-") != "jellyfin/jellyfin:10.11.2" {
				t.Fatalf("%s, left %v: %+v %v, app %+v, %d containers", at, left, rec, err, app, len(f.ctrs))
			}
			if f.together != "" || app.Running != (x.policy != "no") || app.restart() != fmt.Sprintf("%s:%d", x.policy, x.retries) {
				t.Fatalf("%s, left %v: %q ran at once, app %+v", at, left, f.together, app)
			}
			if ended {
				break
			}
		}
	}
}

// Docker restarts while the new container is being verified, and then it goes
// back: only one version runs at a time, and the policy is the app's own.
func TestDockerRestartsDuringTheVerification(t *testing.T) {
	f, c := setup(t)
	newID, image, err := c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
	if err != nil {
		t.Fatal(err)
	}
	f.reboot()
	if f.together != "" || !f.ctrs[newID].Running {
		t.Fatalf("%q run at once", f.together)
	}
	id, err := c.Rollback(context.Background(), newID, image)
	if err != nil {
		t.Fatal(err)
	}
	f.reboot()
	if f.together != "" || !f.ctrs[id].Running || f.ctrs[id].restart() != "always:0" {
		t.Fatalf("%q run at once, back: %+v", f.together, f.ctrs[id])
	}
}

// The stop was asked for, Farranest died, and Docker stops the app later.
func TestRecoverWaitsForAStopUnderWay(t *testing.T) {
	f, c := setup(t)
	f.cut(2) // create, connect
	c.Recreate(context.Background(), "jellyfin", ref(t, "jellyfin/jellyfin:10.11.3"))
	f.revive()
	c.second = 5 * time.Millisecond
	go func() {
		time.Sleep(15 * time.Millisecond)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.ctrs["old0123456789abcdef"].Running, f.ctrs["old0123456789abcdef"].Finished = false, f.time()
	}()
	rec, err := c.Recover(context.Background(), "jellyfin", fakeStart)
	if err != nil || !rec.Restored || !f.find("jellyfin").Running || len(f.ctrs) != 1 {
		t.Fatalf("%+v %v", rec, err)
	}
}

// Someone was here first, or it can't be told: nothing is touched.
func TestRecoverInDoubtTouchesNothing(t *testing.T) {
	const old, fresh = "jellyfin-farranest-old-20261127030000", "jellyfin-farranest-new-20261127030000"
	at := func(s int) time.Time { return fakeStart.Add(time.Duration(s) * time.Second) }
	for name, ctrs := range map[string][]*ctr{
		"stopped, with no trace of a swap":   {{Name: "jellyfin", Finished: at(5)}},
		"gone, with no trace of a swap":      {},
		"gone, with an older update's copy":  {{Name: "jellyfin-farranest-old-20261001030000"}},
		"stopped before the update":          {{Name: "jellyfin", Finished: at(-60)}, {Name: fresh, Created: at(1)}},
		"recreated by hand and running":      {{Name: "jellyfin", Created: at(90), Running: true}, {Name: old, Finished: at(3)}},
		"recreated by hand and stopped":      {{Name: "jellyfin", Created: at(90), Finished: at(95)}, {Name: old, Finished: at(3)}},
		"recreated by hand, new one waiting": {{Name: "jellyfin", Created: at(90), Finished: at(95)}, {Name: fresh, Created: at(1)}},
		"the copy was started by hand":       {{Name: old, Finished: at(3), Running: true}},
		"the new one was started by hand":    {{Name: "jellyfin", Finished: at(3)}, {Name: fresh, Created: at(1), Running: true}},
		"started by hand, no app":            {{Name: old, Finished: at(3)}, {Name: fresh, Created: at(1), Running: true}},
		"the failed one was started by hand": {{Name: old, Finished: at(3)}, {Name: "jellyfin-farranest-failed-20261127030000-always.0", Created: at(1), Running: true}},
		"the new one was removed":            {{Name: old, Finished: at(3)}},
		"two copies":                         {{Name: old, Finished: at(3)}, {Name: "jellyfin-farranest-old-20261127040000", Finished: at(3600)}},
		"a name that only looks like a mark": {{Name: "jellyfin-farranest-old-photos", Finished: at(3)}},
		"a mark of another app":              {{Name: "my-" + old, Finished: at(3)}},
	} {
		t.Run(name, func(t *testing.T) {
			f, c := setup(t)
			c.second = time.Microsecond
			f.ctrs = map[string]*ctr{}
			for i, x := range ctrs {
				x.ID = fmt.Sprintf("id%d", i)
				if x.Created.IsZero() {
					x.Created = at(-3600)
				}
				f.ctrs[x.ID] = x
			}
			if rec, err := c.Recover(context.Background(), "jellyfin", fakeStart); err == nil {
				t.Errorf("no error: %+v", rec)
			}
			for _, call := range f.calls {
				if !strings.HasPrefix(call, "GET ") {
					t.Errorf("touched: %s", call)
				}
			}
		})
	}
}
