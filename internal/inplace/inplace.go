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
	"net"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/farravid/farranest/internal/upd"
)

type Client struct {
	base string
	http *http.Client
	now  func() time.Time
}

// New: endpoint is tcp://host:port, http(s)://… or unix:///path.
func New(endpoint string, hc *http.Client) *Client {
	c := &Client{now: time.Now}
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
	ID         string         `json:"Id"`
	Name       string         `json:"Name"`
	Image      string         `json:"Image"`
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

func (c *Client) stamp() string { return c.now().UTC().Format("20060102150405") }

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
		c.remove(bg, newID)
		return "", fmt.Errorf("could not stop %s: %w", name, err)
	}
	oldName := name + "-farranest-old-" + ts
	restore := func(cause error, newRenamed bool) (string, error) {
		var undo []error
		if newRenamed {
			undo = append(undo, c.rename(bg, newID, name+"-farranest-failed-"+ts))
		}
		c.stop(bg, newID, 5)
		undo = append(undo, c.rename(bg, in.ID, name), c.start(bg, in.ID))
		c.remove(bg, newID) // a leftover new container doesn't keep the old one down
		if err := errors.Join(undo...); err != nil {
			return "", &upd.UndoFailedError{Err: cause, Undo: err}
		}
		return "", fmt.Errorf("%w; the previous container was started again", cause)
	}
	if err := c.rename(ctx, in.ID, oldName); err != nil {
		c.remove(bg, newID)
		if serr := c.start(bg, in.ID); serr != nil {
			return "", &upd.UndoFailedError{Err: err, Undo: serr}
		}
		return "", err
	}
	if err := c.rename(ctx, newID, name); err != nil {
		return restore(err, false)
	}
	if err := c.start(ctx, newID); err != nil {
		return restore(fmt.Errorf("the new container does not start: %w", err), true)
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

// Rollback puts back the container Recreate kept. If it is gone, it
// recreates from oldImageID with the current configuration.
func (c *Client) Rollback(ctx context.Context, containerID, oldImageID string) (string, error) {
	in, err := c.inspect(ctx, containerID)
	if err != nil {
		return "", err
	}
	ids, err := c.kept(ctx, in.Name)
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		if oldImageID == "" {
			return "", errors.New("the previous container and its image are gone: cannot roll back")
		}
		return c.swap(ctx, in, oldImageID)
	}
	old := ids[0]
	bg := context.WithoutCancel(ctx)
	ts := c.stamp()
	if err := c.stop(ctx, in.ID, stopTimeout(in.Config)); err != nil {
		return "", err
	}
	if err := c.rename(ctx, in.ID, in.Name+"-farranest-failed-"+ts); err != nil {
		c.start(bg, in.ID)
		return "", err
	}
	if err := c.rename(ctx, old, in.Name); err != nil {
		c.rename(bg, in.ID, in.Name)
		c.start(bg, in.ID)
		return "", err
	}
	if err := c.start(ctx, old); err != nil {
		c.rename(bg, old, in.Name+"-farranest-old-"+ts)
		c.rename(bg, in.ID, in.Name)
		c.start(bg, in.ID)
		return "", fmt.Errorf("the previous container does not start: %w", err)
	}
	if err := c.remove(ctx, in.ID); err != nil {
		return old, fmt.Errorf("rolled back, but the failed container could not be removed: %w", err)
	}
	return old, nil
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
