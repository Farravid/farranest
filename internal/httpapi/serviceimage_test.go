package httpapi

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const hostileSVG = `<?xml version="1.0"?>
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" onload="alert(1)">
<script>alert(2)</script><image xlink:href="https://tracker.example.com/x.png"/>
<foreignObject><iframe xmlns="http://www.w3.org/1999/xhtml" src="https://tracker.example.com/"/></foreignObject></svg>`

func rawImage(c *client, address any) (*http.Response, string) {
	c.t.Helper()
	res, err := c.hc.Get(fmt.Sprintf("%s/%v", c.base, address))
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func imageServer(t *testing.T) (c *client, id, path string) {
	c = newServer(t)
	c.setup()
	_, svc := c.do("POST", "/api/v1/services", map[string]any{"name": "Notes", "url": "https://notes.example.com"}, true)
	id = serviceID(svc)
	return c, id, "/api/v1/services/" + id + "/image"
}

func TestHostileSVGIsServedConfined(t *testing.T) {
	c, _, path := imageServer(t)
	res, out := c.upload(path, []byte(hostileSVG))
	if res.StatusCode != 200 {
		t.Fatalf("%d %v", res.StatusCode, out)
	}
	res, body := rawImage(c, out["image"])
	if res.StatusCode != 200 || body != hostileSVG {
		t.Fatalf("it is kept as it came: %d %s", res.StatusCode, body)
	}
	for k, want := range map[string]string{
		"Content-Type":            "image/svg+xml",
		"Content-Security-Policy": "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox",
		"Content-Disposition":     "attachment",
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Cache-Control":           "private, max-age=31536000, immutable",
	} {
		if got := res.Header.Values(k); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %q", k, got)
		}
	}
	// Only the address of this very image is kept by the browser.
	if res, _ := rawImage(c, strings.TrimPrefix(path, "/")+"?v=old"); res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("another address: %q", res.Header.Get("Cache-Control"))
	}
}

func TestImageTypeGoesByContent(t *testing.T) {
	for _, x := range []struct{ data, want string }{
		{"\x89PNG\r\n\x1a\n....", "image/png"},
		{"\xff\xd8\xff\xe0....", "image/jpeg"},
		{"RIFF....WEBPVP8 ", "image/webp"},
		{`<svg xmlns="http://www.w3.org/2000/svg"/>`, "image/svg+xml"},
		{"\xef\xbb\xbf<?xml version=\"1.0\" encoding=\"iso-8859-1\"?>\n<!-- a -->\n" +
			`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "svg11.dtd" [<!ENTITY ns "http://www.w3.org/2000/svg">]><svg xmlns="&ns;"/>`, "image/svg+xml"},
		{"<!doctype html><html><body><svg></svg></body></html>", ""},
		{"<script>alert(1)</script>", ""},
		{"GIF89a....", ""},
		{"svg", ""},
		{"", ""},
	} {
		if got := imageType([]byte(x.data)); got != x.want {
			t.Errorf("%q: %q, want %q", x.data, got, x.want)
		}
	}
}

func TestImageRefusals(t *testing.T) {
	c, _, path := imageServer(t)
	png := []byte("\x89PNG\r\n\x1a\n")
	full := append(bytes.Clone(png), make([]byte, maxServiceImage-len(png))...)
	for _, x := range []struct {
		what string
		path string
		file []byte
		code int
		err  string
	}{
		{"HTML in a file called .png", path, []byte("<!doctype html><script>alert(1)</script>"), 400, "bad_image"},
		{"no file", path, nil, 400, "no_file"},
		{"one byte over", path, append(bytes.Clone(full), 0), 413, "too_large"},
		{"far over", path, make([]byte, 2*maxServiceImage), 413, "too_large"},
		{"no such service", "/api/v1/services/999/image", png, 404, "not_found"},
	} {
		if res, out := c.upload(x.path, x.file); res.StatusCode != x.code || out["error"] != x.err {
			t.Errorf("%s: %d %v", x.what, res.StatusCode, out)
		}
	}
	if svc := services(c, "")[0]; svc["image"] != nil {
		t.Fatalf("nothing kept: %v", svc["image"])
	}
	if res, out := c.upload(path, full); res.StatusCode != 200 {
		t.Fatalf("exactly at the limit: %d %v", res.StatusCode, out)
	}
}

func TestImagePermissions(t *testing.T) {
	c, _, path := imageServer(t)
	c.upload(path, []byte(hostileSVG))
	reader, blind := c.newKey("reader", []string{"read"}, false), c.newKey("blind", []string{"logs"}, false)
	for _, x := range []struct {
		key, method string
		code        int
	}{{reader, "GET", 200}, {reader, "POST", 403}, {reader, "DELETE", 403}, {blind, "GET", 403}, {"", "GET", 401}} {
		if code, _ := c.bearer(x.key, x.method, path, nil); code != x.code {
			t.Errorf("%q %s: %d, want %d", x.key, x.method, code, x.code)
		}
	}
}

// Uploading, changing and removing are each undone; the card itself is not
// touched, nor a later card with the same id.
func TestImageUndo(t *testing.T) {
	c, id, path := imageServer(t)
	shown := func() any { return services(c, "")[0]["image"] }
	_, a := c.upload(path, []byte("\x89PNG\r\n\x1a\nA"))
	_, b := c.upload(path, []byte("\x89PNG\r\n\x1a\nB"))
	if a["image"] == b["image"] || shown() != b["image"] {
		t.Fatalf("the address changes with the image: %v %v %v", a, b, shown())
	}
	c.do("PATCH", "/api/v1/services/"+id, map[string]any{"name": "Mine"}, true)
	if shown() != b["image"] {
		t.Fatal("editing the card loses its image")
	}
	if code := undoLast(c, "service.image"); code != 204 || shown() != a["image"] || services(c, "")[0]["name"] != "Mine" {
		t.Fatalf("back to the first: %d %v", code, services(c, "")[0])
	}
	if res, _ := c.do("DELETE", path, nil, true); res.StatusCode != 204 || shown() != nil {
		t.Fatalf("removed: %d %v", res.StatusCode, shown())
	}
	if res, _ := rawImage(c, strings.TrimPrefix(path, "/")); res.StatusCode != 404 {
		t.Fatalf("no image: %d", res.StatusCode)
	}
	if code := undoLast(c, "service.image"); code != 204 || shown() != a["image"] {
		t.Fatalf("back after removing: %d %v", code, shown())
	}

	c.do("DELETE", path, nil, true)
	c.do("DELETE", "/api/v1/services/"+id, nil, true)
	c.do("POST", "/api/v1/services", map[string]any{"name": "Wiki", "url": "https://wiki.example.com"}, true)
	var entry int64
	c.srv.Store.DB.QueryRow(`SELECT max(id) FROM audit WHERE action='service.image'`).Scan(&entry)
	req, _ := http.NewRequest("POST", fmt.Sprintf("%s/api/v1/audit/%d/undo", c.base, entry), nil)
	req.Header.Set("X-Farranest-CSRF", c.csrf)
	req.Header.Set("Accept-Language", "es")
	res, err := c.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	msg, _ := io.ReadAll(res.Body)
	if res.StatusCode != 400 || shown() != nil {
		t.Fatalf("another card: %d %v", res.StatusCode, shown())
	}
	if !strings.Contains(string(msg), "Ese servicio ya no existe") { // spanish:ok
		t.Fatalf("the reason is not translated: %s", msg)
	}
}

func TestImageGoesWithItsService(t *testing.T) {
	c, id, path := imageServer(t)
	_, up := c.upload(path, []byte(hostileSVG))
	c.do("DELETE", "/api/v1/services/"+id, nil, true)
	var left int
	c.srv.Store.DB.QueryRow(`SELECT count(*) FROM service_images`).Scan(&left)
	if left != 0 {
		t.Fatalf("%d images left", left)
	}
	if code := undoLast(c, "service.delete"); code != 204 || services(c, "")[0]["image"] != up["image"] {
		t.Fatalf("undoing the deletion brings it back: %d %v", code, services(c, "")[0]["image"])
	}
	c.do("DELETE", "/api/v1/services/"+id, nil, true)
	_, svc := c.do("POST", "/api/v1/services", map[string]any{"name": "Wiki", "url": "https://wiki.example.com"}, true)
	if serviceID(svc) != id || services(c, "")[0]["image"] != nil {
		t.Fatalf("a new card with that id has none: %v", services(c, "")[0])
	}
}
