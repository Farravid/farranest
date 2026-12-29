// Package inplace updates a container on the host without Compose files:
// pull the image and recreate the container with exactly the same
// configuration, keeping the old one stopped until the verification is over
// (ARCHITECTURE.md, "Phase 5: Updates"). It talks to the Docker Engine
// API through the opt-in socket-proxy-updater.
package inplace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

type Client struct {
	base string
	http *http.Client
	now  func() time.Time
	// second is what a second lasts (tests shorten it).
	second time.Duration
}

// New: endpoint is tcp://host:port, http(s)://… or unix:///path.
func New(endpoint string, hc *http.Client) *Client {
	c := &Client{now: time.Now, second: time.Second}
	switch {
	case strings.HasPrefix(endpoint, "unix://"):
		sock := strings.TrimPrefix(endpoint, "unix://")
		c.base = "http://docker"
		c.http = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}}}
	case strings.HasPrefix(endpoint, "tcp://"):
		c.base = "http://" + strings.TrimPrefix(endpoint, "tcp://")
	default:
		c.base = strings.TrimRight(endpoint, "/")
	}
	if c.http == nil {
		c.http = hc
	}
	if c.http == nil {
		// No overall timeout: a pull can take minutes; callers bound it with ctx.
		c.http = &http.Client{}
	}
	return c
}

var _ upd.InPlace = (*Client)(nil)

// DockerError is a non-2xx answer from the Engine (or the proxy refusing).
type DockerError struct {
	Status  int
	Message string
}

func (e *DockerError) Error() string {
	if e.Status == http.StatusForbidden {
		return fmt.Sprintf("the updates proxy does not allow it (is the updater profile active?): %s", e.Message)
	}
	return fmt.Sprintf("Docker answered %d: %s", e.Status, e.Message)
}

func (c *Client) call(ctx context.Context, method, p string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+p, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotModified {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var e struct {
			Message string `json:"message"`
		}
		json.Unmarshal(raw, &e)
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(raw))
		}
		return &DockerError{Status: resp.StatusCode, Message: e.Message}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	io.Copy(io.Discard, resp.Body)
	return nil
}

// Pull downloads ref and returns its local image ID. With a tag and a
// digest it pulls that digest and puts the tag on it, so the container is
// recreated with name:tag (not pinned) running exactly that image.
func (c *Client) Pull(ctx context.Context, ref upd.ImageRef) (string, error) {
	tag := ref.Tag
	if ref.Digest != "" {
		tag = ref.Digest
	}
	q := url.Values{"fromImage": {ref.Name()}, "tag": {tag}}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/images/create?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return "", &DockerError{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
	}
	// The pull reports progress as a JSON stream; an error can come at the end.
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var m struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.Error != "" {
			return "", fmt.Errorf("could not download %s: %s", ref.String(), m.Error)
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if ref.Digest != "" && ref.Tag != "" {
		q := url.Values{"repo": {ref.Name()}, "tag": {ref.Tag}}
		if err := c.call(ctx, "POST", "/images/"+ref.Name()+"@"+ref.Digest+"/tag?"+q.Encode(), nil, nil); err != nil {
			return "", fmt.Errorf("could not tag %s as %s: %w", ref.Tag, ref.Digest, err)
		}
	}
	var img struct {
		ID string `json:"Id"`
	}
	name := ref.Name() + ":" + ref.Tag
	if ref.Digest != "" {
		name = ref.Name() + "@" + ref.Digest
	}
	// Docker routes /images/{name:.*}/json: the slashes of the name stay as they are.
	if err := c.call(ctx, "GET", "/images/"+name+"/json", nil, &img); err != nil {
		return "", err
	}
	return img.ID, nil
}

type inspect struct {
	ID      string `json:"Id"`
	Name    string `json:"Name"`
	Image   string `json:"Image"`
	Created string `json:"Created"`
	State   struct {
		Running    bool   `json:"Running"`
		FinishedAt string `json:"FinishedAt"`
	} `json:"State"`
	Config     map[string]any `json:"Config"`
	HostConfig map[string]any `json:"HostConfig"`
	Mounts     []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Networks map[string]map[string]any `json:"Networks"`
	} `json:"NetworkSettings"`
}

// volumeMounts is HostConfig.Mounts for the new container with the old
// one's anonymous volumes in it. Docker makes one for each VOLUME of the
// image and for a compose `- /data` (a Mounts entry with a Target and no
// Source); a new container would get new empty ones, its data left in a
// detached volume. They are mounted again at the same place, as docker
// compose does. With VolumesFrom they can't be told from the inherited ones,
// which it brings anyway: left as they were.
func volumeMounts(in *inspect) ([]any, bool) {
	ms, _ := in.HostConfig["Mounts"].([]any)
	if vf, _ := in.HostConfig["VolumesFrom"].([]any); len(vf) > 0 {
		return ms, false
	}
	had := map[string]string{} // destination → the old container's volume
	for _, m := range in.Mounts {
		if m.Type == "volume" && m.Name != "" {
			had[m.Destination] = m.Name
		}
	}
	declared := map[string]bool{}
	if bs, ok := in.HostConfig["Binds"].([]any); ok {
		for _, b := range bs {
			if s, ok := b.(string); ok {
				if p := strings.Split(s, ":"); len(p) >= 2 {
					declared[p[1]] = true
				}
			}
		}
	}
	changed := false
	out := make([]any, 0, len(ms))
	for _, x := range ms {
		m, ok := x.(map[string]any)
		if !ok {
			out = append(out, x)
			continue
		}
		t, _ := m["Target"].(string)
		if src, _ := m["Source"].(string); src == "" && had[t] != "" {
			c := map[string]any{}
			for k, v := range m {
				c[k] = v
			}
			c["Source"] = had[t]
			m, changed = c, true
		}
		if src, _ := m["Source"].(string); src != "" {
			declared[t] = true
		}
		out = append(out, m)
	}
	for _, m := range in.Mounts {
		if m.Type == "volume" && m.Name != "" && !declared[m.Destination] {
			out = append(out, map[string]any{"Type": "volume", "Source": m.Name, "Target": m.Destination, "ReadOnly": !m.RW})
			declared[m.Destination], changed = true, true
		}
	}
	return out, changed
}

func (c *Client) inspect(ctx context.Context, id string) (*inspect, error) {
	var in inspect
	if err := c.call(ctx, "GET", "/containers/"+url.PathEscape(id)+"/json", nil, &in); err != nil {
		return nil, err
	}
	in.Name = strings.TrimPrefix(in.Name, "/")
	return &in, nil
}

// endpoint keeps what a person configured for a network (aliases, fixed IPs,
// links) and drops what Docker filled in at runtime.
func endpoint(ep map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"Aliases", "IPAMConfig", "Links", "DriverOpts"} {
		if v, ok := ep[k]; ok && v != nil {
			out[k] = v
		}
	}
	return out
}

const stampLayout = "20060102150405"

func (c *Client) stamp() string { return c.now().UTC().Format(stampLayout) }

func stopTimeout(cfg map[string]any) int {
	if v, ok := cfg["StopTimeout"].(float64); ok && v > 0 {
		return int(v)
	}
	return 10
}

// withoutImageDefaults drops from a container's config what it only has
// because its image said so. Docker merges the image's ENV, CMD, ENTRYPOINT,
// LABEL… into the container's config; copied as they are, the new image
// would run with the old one's (a new PATH or entrypoint script lost). What
// someone set differently stays. Volumes and exposed ports stay: they
// decide mounts and bindings.
func withoutImageDefaults(ctr, img map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range ctr {
		out[k] = v
	}
	if env, ok := ctr["Env"].([]any); ok {
		def := map[any]bool{}
		if ie, ok := img["Env"].([]any); ok {
			for _, e := range ie {
				def[e] = true
			}
		}
		kept := []any{}
		for _, e := range env {
			if !def[e] {
				kept = append(kept, e)
			}
		}
		out["Env"] = kept
	}
	if ls, ok := ctr["Labels"].(map[string]any); ok {
		il, _ := img["Labels"].(map[string]any)
		kept := map[string]any{}
		for k, v := range ls {
			if iv, ok := il[k]; !ok || iv != v {
				kept[k] = v
			}
		}
		out["Labels"] = kept
	}
	for _, k := range []string{"WorkingDir", "User", "StopSignal", "Healthcheck", "Shell", "OnBuild"} {
		if reflect.DeepEqual(ctr[k], img[k]) {
			delete(out, k)
		}
	}
	entry := reflect.DeepEqual(ctr["Entrypoint"], img["Entrypoint"])
	if entry {
		delete(out, "Entrypoint")
	}
	// An ENTRYPOINT given at create makes Docker ignore the image's CMD: a
	// CMD equal to the old image's only goes if the entrypoint goes too.
	if entry && reflect.DeepEqual(ctr["Cmd"], img["Cmd"]) {
		delete(out, "Cmd")
	}
	return out
}

// create makes a copy of in running image, under name, connected to the same
// networks. Labels (com.docker.compose.*) are copied too, so Compose still
// owns the container.
func (c *Client) create(ctx context.Context, in *inspect, image, name string) (string, error) {
	var old struct {
		Config map[string]any `json:"Config"`
	}
	// The container's image can't be removed while the container exists.
	if err := c.call(ctx, "GET", "/images/"+in.Image+"/json", nil, &old); err != nil {
		return "", fmt.Errorf("could not read the image of %s: %w", in.Name, err)
	}
	cfg := withoutImageDefaults(in.Config, old.Config)
	cfg["Image"] = image
	if h, _ := cfg["Hostname"].(string); len(in.ID) >= 12 && h == in.ID[:12] {
		delete(cfg, "Hostname") // Docker's default hostname is the old container's id
	}
	hc := map[string]any{}
	for k, v := range in.HostConfig {
		hc[k] = v
	}
	if ms, changed := volumeMounts(in); changed {
		hc["Mounts"] = ms
	}
	cfg["HostConfig"] = hc
	mode, _ := in.HostConfig["NetworkMode"].(string)
	nets := make([]string, 0, len(in.NetworkSettings.Networks))
	for n := range in.NetworkSettings.Networks {
		nets = append(nets, n)
	}
	sort.Strings(nets)
	shared := mode == "host" || mode == "none" || strings.HasPrefix(mode, "container:")
	var others []string
	if !shared && len(nets) > 0 {
		first := nets[0]
		if mode != "" && mode != "default" && in.NetworkSettings.Networks[mode] != nil {
			first = mode
		}
		// Create accepts one network; the rest are connected afterwards.
		cfg["NetworkingConfig"] = map[string]any{"EndpointsConfig": map[string]any{first: endpoint(in.NetworkSettings.Networks[first])}}
		others = without(nets, first)
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := c.call(ctx, "POST", "/containers/create?name="+url.QueryEscape(name), cfg, &out); err != nil {
		return "", err
	}
	for _, n := range others {
		body := map[string]any{"Container": out.ID, "EndpointConfig": endpoint(in.NetworkSettings.Networks[n])}
		if err := c.call(ctx, "POST", "/networks/"+url.PathEscape(n)+"/connect", body, nil); err != nil {
			c.remove(context.WithoutCancel(ctx), out.ID)
			return "", fmt.Errorf("could not connect to network %s: %w", n, err)
		}
	}
	return out.ID, nil
}

func without(list []string, s string) []string {
	var out []string
	for _, v := range list {
		if v != s {
			out = append(out, v)
		}
	}
	return out
}

func (c *Client) remove(ctx context.Context, id string) error {
	// v=0: never remove volumes.
	return c.call(ctx, "DELETE", "/containers/"+url.PathEscape(id)+"?force=1&v=0", nil, nil)
}

func (c *Client) rename(ctx context.Context, id, name string) error {
	return c.call(ctx, "POST", "/containers/"+url.PathEscape(id)+"/rename?name="+url.QueryEscape(name), nil, nil)
}

func (c *Client) stop(ctx context.Context, id string, t int) error {
	err := c.call(ctx, "POST", fmt.Sprintf("/containers/%s/stop?t=%d", url.PathEscape(id), t), nil, nil)
	var de *DockerError
	if errors.As(err, &de) && de.Status == http.StatusNotModified {
		return nil
	}
	return err
}

func (c *Client) start(ctx context.Context, id string) error {
	return c.call(ctx, "POST", "/containers/"+url.PathEscape(id)+"/start", nil, nil)
}

// restart is a container's restart policy.
type restart struct {
	Name              string
	MaximumRetryCount int
}

var noRestart = restart{Name: "no"}

func restartOf(in *inspect) restart {
	p, _ := in.HostConfig["RestartPolicy"].(map[string]any)
	name, _ := p["Name"].(string)
	n, _ := p["MaximumRetryCount"].(float64)
	if name == "" {
		return noRestart
	}
	return restart{name, int(n)}
}

// setRestart: when Docker starts, "always" also starts what was stopped on
// purpose. A copy kept stopped has "no", or both versions would write to the
// same data.
func (c *Client) setRestart(ctx context.Context, in *inspect, to restart) error {
	if restartOf(in) == to {
		return nil
	}
	if err := c.call(ctx, "POST", "/containers/"+url.PathEscape(in.ID)+"/update", map[string]any{"RestartPolicy": to}, nil); err != nil {
		return fmt.Errorf("could not change the restart policy of %s: %w", in.Name, err)
	}
	in.HostConfig["RestartPolicy"] = map[string]any{"Name": to.Name, "MaximumRetryCount": float64(to.MaximumRetryCount)}
	return nil
}

// failedName is what a container that is being replaced by the previous one
// is called. It says its restart policy, which it no longer has and the
// previous one does not have yet.
func failedName(name, ts string, p restart) string {
	if p == noRestart {
		return name + "-farranest-failed-" + ts
	}
	return fmt.Sprintf("%s-farranest-failed-%s-%s.%d", name, ts, p.Name, p.MaximumRetryCount)
}

// appRestart is the restart policy of the app, from its new container.
func appRestart(in *inspect) restart {
	_, rest, _ := strings.Cut(in.Name, "-farranest-failed-")
	_, p, _ := strings.Cut(rest, "-")
	name, n, ok := strings.Cut(p, ".")
	if count, err := strconv.Atoi(n); ok && err == nil {
		return restart{name, count}
	}
	return restartOf(in)
}

// putBack stops bad and starts old in its place. Both may be halfway there.
// Docker can restart between any two steps, so the two never have a restart
// policy at once.
func (c *Client) putBack(ctx context.Context, name, ts string, old, bad *inspect) error {
	if err := c.stop(ctx, bad.ID, stopTimeout(bad.Config)); err != nil {
		return err
	}
	p := appRestart(bad)
	if failed := failedName(name, ts, p); bad.Name != failed {
		if err := c.rename(ctx, bad.ID, failed); err != nil {
			return err
		}
		bad.Name = failed
	}
	if err := c.setRestart(ctx, bad, noRestart); err != nil {
		return err
	}
	if old.Name != name {
		if err := c.rename(ctx, old.ID, name); err != nil {
			return err
		}
		old.Name = name
	}
	perr := c.setRestart(ctx, old, p)
	if err := c.start(ctx, old.ID); err != nil {
		return fmt.Errorf("the previous container does not start: %w", err)
	}
	return perr
}

// swap replaces container `old` (inspected as in) with a new one running
// image, and keeps old stopped as <name>-farranest-old-<time>. On any failure it
// puts the old one back and removes the new one.
func (c *Client) swap(ctx context.Context, in *inspect, image string) (string, error) {
	ts := c.stamp()
	name := in.Name
	newID, err := c.create(ctx, in, image, name+"-farranest-new-"+ts)
	if err != nil {
		return "", err
	}
	// From here on, undo with a context that survives the caller's cancel.
	bg := context.WithoutCancel(ctx)
	if err := c.stop(ctx, in.ID, stopTimeout(in.Config)); err != nil {
		err = fmt.Errorf("could not stop %s: %w", name, err)
		var refused *DockerError
		if !errors.As(err, &refused) || refused.Status/100 != 4 {
			// The app got its stop signal, and Docker goes on stopping it
			// without us: starting it before it is down would do nothing.
			c.stop(bg, in.ID, stopTimeout(in.Config))
			if serr := c.start(bg, in.ID); serr != nil {
				c.remove(bg, newID)
				return "", &upd.UndoFailedError{Err: err, Undo: serr}
			}
		}
		c.remove(bg, newID) // last: while it is there, Recover knows the stop was ours
		return "", err
	}
	// The old one is down: a cancel no longer leaves things halfway.
	ctx = bg
	policy := restartOf(in)
	made := &inspect{ID: newID, Name: name + "-farranest-new-" + ts, Config: in.Config, HostConfig: maps.Clone(in.HostConfig)}
	again := func(cause error) (string, error) { // the old one still has its name
		perr := c.setRestart(ctx, in, policy)
		serr := c.start(ctx, in.ID)
		c.remove(ctx, newID)
		if err := errors.Join(perr, serr); err != nil {
			return "", &upd.UndoFailedError{Err: cause, Undo: err}
		}
		return "", cause
	}
	restore := func(cause error) (string, error) {
		if err := c.putBack(ctx, name, ts, in, made); err != nil {
			return "", &upd.UndoFailedError{Err: cause, Undo: err}
		}
		c.remove(ctx, newID)
		return "", fmt.Errorf("%w; the previous container was started again", cause)
	}
	if err := c.setRestart(ctx, in, noRestart); err != nil {
		return again(err)
	}
	oldName := name + "-farranest-old-" + ts
	if err := c.rename(ctx, in.ID, oldName); err != nil {
		return again(err)
	}
	in.Name = oldName
	if err := c.rename(ctx, newID, name); err != nil {
		return restore(err)
	}
	made.Name = name
	if err := c.start(ctx, newID); err != nil {
		return restore(fmt.Errorf("the new container does not start: %w", err))
	}
	return newID, nil
}

// Recreate pulls nothing (call Pull first): it swaps the container for one
// running image with the same configuration. oldImageID is what to roll back to.
func (c *Client) Recreate(ctx context.Context, containerID string, image upd.ImageRef) (string, string, error) {
	in, err := c.inspect(ctx, containerID)
	if err != nil {
		return "", "", err
	}
	ref := image.Name() + ":" + image.Tag
	if image.Digest != "" {
		ref = image.Name() + "@" + image.Digest
		if image.Tag != "" {
			ref = image.Name() + ":" + image.Tag + "@" + image.Digest
		}
	}
	newID, err := c.swap(ctx, in, ref)
	if err != nil {
		return "", "", err
	}
	return newID, in.Image, nil
}

// kept lists the stopped copies Recreate left for name, newest first.
func (c *Client) kept(ctx context.Context, name string) ([]string, error) {
	f, _ := json.Marshal(map[string][]string{"name": {name + "-farranest-old-"}})
	var list []struct {
		ID    string   `json:"Id"`
		Names []string `json:"Names"`
	}
	if err := c.call(ctx, "GET", "/containers/json?all=1&filters="+url.QueryEscape(string(f)), nil, &list); err != nil {
		return nil, err
	}
	type kc struct{ id, name string }
	var ks []kc
	for _, x := range list {
		for _, n := range x.Names {
			n = strings.TrimPrefix(n, "/")
			if strings.HasPrefix(n, name+"-farranest-old-") {
				ks = append(ks, kc{x.ID, n})
			}
		}
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i].name > ks[j].name })
	ids := make([]string, len(ks))
	for i, k := range ks {
		ids[i] = k.id
	}
	return ids, nil
}

// mark is a container renamed by a swap: <app>-farranest-<kind>-<time>.
type mark struct{ id, kind, ts string }

// marked lists the containers that a swap of name begun after since renamed.
// Older ones are left from another update.
func (c *Client) marked(ctx context.Context, name string, since time.Time) ([]mark, error) {
	prefix := name + "-farranest-"
	f, _ := json.Marshal(map[string][]string{"name": {prefix}})
	var list []struct {
		ID    string   `json:"Id"`
		Names []string `json:"Names"`
	}
	if err := c.call(ctx, "GET", "/containers/json?all=1&filters="+url.QueryEscape(string(f)), nil, &list); err != nil {
		return nil, err
	}
	var out []mark
	for _, x := range list {
		for _, n := range x.Names {
			rest, ok := strings.CutPrefix(strings.TrimPrefix(n, "/"), prefix)
			kind, ts, _ := strings.Cut(rest, "-")
			ts, _, _ = strings.Cut(ts, "-") // the restart policy, see failedName
			if !ok || kind != "old" && kind != "new" && kind != "failed" {
				continue
			}
			if at, err := time.Parse(stampLayout, ts); err == nil && !at.Before(since.UTC().Truncate(time.Second)) {
				out = append(out, mark{x.ID, kind, ts})
			}
		}
	}
	return out, nil
}

// inOrder says whether Docker's times a, b… are all known and none is before
// the one to its left.
func inOrder(times ...string) bool {
	var last time.Time
	for _, s := range times {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil || t.IsZero() || t.Before(last) {
			return false
		}
		last = t
	}
	return true
}

// Recover ends a Recreate or Rollback of name, whose update began after
// since, that nobody saw end,
// because Farranest died in it. It goes by the names swap gives, and by
// Docker's own times for the container called name, which has no mark: only
// the one swap created was made while the old one still ran, and only the
// one swap stopped went down after the new one was made. When that does not
// fit (a person has been here), it touches nothing and says so.
func (c *Client) Recover(ctx context.Context, name string, since time.Time) (upd.Recovery, error) {
	none := upd.Recovery{}
	marks, err := c.marked(ctx, name, since)
	if err != nil {
		return none, err
	}
	var old, other *mark // other: the new container, before it took the name or after it failed
	for i, m := range marks {
		p := &other
		if m.kind == "old" {
			p = &old
		}
		if *p != nil || m.ts != marks[0].ts {
			return none, fmt.Errorf("there are copies of %s that this update cannot tell apart, so nothing was touched", name)
		}
		*p = &marks[i]
	}
	cur, err := c.inspect(ctx, name)
	var de *DockerError
	if errors.As(err, &de) && de.Status == http.StatusNotFound {
		cur, err = nil, nil
	}
	if err != nil {
		return none, err
	}
	if cur != nil && cur.Name != name {
		cur = nil // Docker also takes the start of an id for a name
	}
	bg := context.WithoutCancel(ctx)
	var made *inspect
	if other != nil {
		if made, err = c.inspect(ctx, other.id); err != nil {
			return none, err
		}
		if made.State.Running && (other.kind == "new" || cur != nil || restartOf(made) == noRestart) {
			// swap only starts it under the app's name, and Docker by itself only
			// with a restart policy: the app's data are not as they were.
			return none, fmt.Errorf("someone started %s, so nothing was touched", made.Name)
		}
	}

	if old != nil {
		prev, err := c.inspect(ctx, old.id)
		if err != nil {
			return none, err
		}
		if prev.State.Running || cur != nil && (other != nil || !inOrder(prev.Created, cur.Created, prev.State.FinishedAt)) {
			return none, fmt.Errorf("someone changed %s since, so nothing was touched. The previous container is %s", name, prev.Name)
		}
		if cur != nil && cur.State.Running {
			return upd.Recovery{NewID: cur.ID, OldImageID: prev.Image, Image: cur.Image}, nil
		}
		if cur != nil {
			made = cur
		}
		if made == nil { // and its restart policy with it
			return none, fmt.Errorf("someone removed the new container of %s, so nothing was touched. The previous one is %s", name, prev.Name)
		}
		if err := c.putBack(bg, name, old.ts, prev, made); err != nil {
			return none, err
		}
		c.remove(bg, made.ID)
		return upd.Recovery{Restored: true, Image: prev.Image}, nil
	}

	if other == nil {
		if cur == nil || !cur.State.Running {
			return none, fmt.Errorf("%s is not running and nothing shows that this update stopped it, so nothing was touched", name)
		}
		return upd.Recovery{Image: cur.Image}, nil
	}
	if cur == nil {
		return none, fmt.Errorf("there is no container called %s and no copy of it, so nothing was touched", name)
	}
	if other.kind == "new" {
		// A stop asked for just before dying may still be under way.
		for i := 0; cur.State.Running && i < stopTimeout(cur.Config)+2; i++ {
			select {
			case <-ctx.Done():
				return none, ctx.Err()
			case <-time.After(c.second):
			}
			if cur, err = c.inspect(ctx, cur.ID); err != nil {
				return none, err
			}
		}
	}
	restored := other.kind == "failed"
	if !cur.State.Running {
		if !inOrder(cur.Created, made.Created, cur.State.FinishedAt) {
			return none, fmt.Errorf("%s is not running and nothing shows that this update stopped it, so nothing was touched", name)
		}
		if err := c.putBack(bg, name, other.ts, cur, made); err != nil {
			return none, err
		}
		restored = true
	} else if err := c.setRestart(bg, cur, appRestart(made)); err != nil {
		return none, err
	}
	c.remove(bg, other.id)
	return upd.Recovery{Restored: restored, Image: cur.Image}, nil
}

// Rollback puts back the container Recreate kept. If it is gone, it
// recreates from oldImageID with the current configuration.
func (c *Client) Rollback(ctx context.Context, containerID, oldImageID string) (string, error) {
	in, err := c.inspect(ctx, containerID)
	if err != nil {
		return "", err
	}
	name := in.Name
	ids, err := c.kept(ctx, name)
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		if oldImageID == "" {
			return "", errors.New("the previous container and its image are gone: cannot roll back")
		}
		return c.swap(ctx, in, oldImageID)
	}
	old, err := c.inspect(ctx, ids[0])
	if err != nil {
		return "", err
	}
	bg := context.WithoutCancel(ctx)
	oldName, policy := old.Name, restartOf(in)
	// The same time as the old one's: to Recover, both are of one update.
	if err := c.putBack(bg, name, strings.TrimPrefix(oldName, name+"-farranest-old-"), old, in); err != nil {
		// It may be running, with only its restart policy refused.
		c.stop(bg, old.ID, stopTimeout(old.Config))
		c.setRestart(bg, old, noRestart)
		c.rename(bg, old.ID, oldName)
		c.setRestart(bg, in, policy)
		c.rename(bg, in.ID, name)
		c.start(bg, in.ID)
		return "", err
	}
	if err := c.remove(ctx, in.ID); err != nil {
		return old.ID, fmt.Errorf("rolled back, but the failed container could not be removed: %w", err)
	}
	return old.ID, nil
}

// Cleanup removes the stopped copies kept for containerID once the update is
// verified. Volumes are never removed.
func (c *Client) Cleanup(ctx context.Context, containerID string) error {
	in, err := c.inspect(ctx, containerID)
	if err != nil {
		return err
	}
	ids, err := c.kept(ctx, in.Name)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := c.remove(ctx, id); err != nil {
			return err
		}
	}
	return nil
}
