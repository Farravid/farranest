package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"testing"
	"testing/fstest"
)

func TestStaticCompressed(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	io.WriteString(zw, "body{}")
	zw.Close()
	c := newServerWith(t, func(_ context.Context, s *Server) {
		s.Dist = fstest.MapFS{
			"index.html":          {Data: []byte("<html>farranest</html>")},
			"assets/app-1.css":    {Data: []byte("body{}")},
			"assets/app-1.css.gz": {Data: gz.Bytes()},
		}
	})
	get := func(path, accept string) (*http.Response, string) {
		req, _ := http.NewRequest("GET", c.base+path, nil)
		req.Header.Set("Accept-Encoding", accept) // set by hand, the client leaves the body as it came
		res, err := c.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, string(b)
	}
	for accept, compressed := range map[string]bool{"gzip, deflate, br": true, "gzip;q=0.5": true, "br": false, "gzip;q=0": false, "identity": false} {
		res, body := get("/assets/app-1.css", accept)
		want, enc := "body{}", ""
		if compressed {
			want, enc = gz.String(), "gzip"
		}
		if body != want || res.Header.Get("Content-Encoding") != enc {
			t.Errorf("Accept-Encoding %q: Content-Encoding %q, %d bytes", accept, res.Header.Get("Content-Encoding"), len(body))
		}
		if ct := res.Header.Get("Content-Type"); ct != "text/css; charset=utf-8" {
			t.Errorf("Accept-Encoding %q: Content-Type %q", accept, ct)
		}
		if res.Header.Get("Vary") != "Accept-Encoding" {
			t.Errorf("Accept-Encoding %q: Vary %q", accept, res.Header.Get("Vary"))
		}
	}
	req, _ := http.NewRequest("GET", c.base+"/assets/app-1.css", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Range", "bytes=0-3")
	res, err := c.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); string(b) != "body" || res.Header.Get("Content-Encoding") != "" {
		t.Errorf("a part of a file has to be of the uncompressed one: %q", b)
	}
	if res, _ := get("/assets/app-0.js", "gzip"); res.StatusCode != http.StatusNotFound {
		t.Errorf("a file of an old version answers %d", res.StatusCode)
	}
	if res, body := get("/some/page", "gzip"); res.StatusCode != 200 || body != "<html>farranest</html>" {
		t.Errorf("a page answers %d %q", res.StatusCode, body)
	}
}
