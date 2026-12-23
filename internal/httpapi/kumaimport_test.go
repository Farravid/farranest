package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/farravid/farranest/internal/settings"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/uptime"
)

func (c *client) upload(path string, file []byte) (*http.Response, map[string]any) {
	c.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if file != nil {
		fw, _ := mw.CreateFormFile("file", "kuma.db")
		fw.Write(file)
	}
	mw.Close()
	req, _ := http.NewRequest("POST", c.base+path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Farranest-CSRF", c.csrf)
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	json.Unmarshal(raw, &out)
	return resp, out
}

func kumaFixture(t *testing.T) []byte {
	b, err := os.ReadFile("../kumaimport/testdata/kuma-2.5.13.db")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func countAction(items any, action string) int {
	n := 0
	for _, it := range items.([]any) {
		if it.(map[string]any)["action"] == action {
			n++
		}
	}
	return n
}

func TestKumaImportPreviewThenApply(t *testing.T) {
	c := newServer(t)
	c.setup()
	db := kumaFixture(t)
	before := len(c.srv.Engine.Views())

	resp, rep := c.upload("/api/v1/import/uptime-kuma/preview", db)
	if resp.StatusCode != 200 || rep["applied"] != false {
		t.Fatalf("preview: %d %v", resp.StatusCode, rep)
	}
	if n := countAction(rep["monitors"], "create"); n != 12 {
		t.Fatalf("preview monitors to create: %d", n)
	}
	if len(c.srv.Engine.Views()) != before {
		t.Fatal("preview created monitors")
	}

	resp, rep = c.upload("/api/v1/import/uptime-kuma", db)
	if resp.StatusCode != 200 || rep["applied"] != true {
		t.Fatalf("apply: %d %v", resp.StatusCode, rep)
	}
	if got := len(c.srv.Engine.Views()) - before; got != 12 {
		t.Fatalf("created %d monitors", got)
	}
	var push *uptime.View
	for _, v := range c.srv.Engine.Views() {
		if v.Type == "push" {
			push = &v
		}
	}
	if push == nil || !strings.HasSuffix(push.PushURL, "/api/v1/push/pushTokenExample0123456789abcdef") {
		t.Fatalf("push token not kept: %+v", push)
	}
	for _, it := range rep["monitors"].([]any) {
		m := it.(map[string]any)
		if m["action"] == "create" && m["id"] == nil {
			t.Fatalf("created monitor without id: %v", m)
		}
	}

	// Kuma's basic auth and credential headers arrive sealed and stay out of the API.
	var post *uptime.View
	for _, v := range c.srv.Engine.Views() {
		if v.Name == "POST API" {
			post = &v
		}
	}
	if post == nil || post.Method != "POST" || post.Auth != "basic" || !post.HasAuthSecret || post.AuthSecret != "" {
		t.Fatalf("POST API monitor: %+v", post)
	}
	var stored string
	c.srv.Store.DB.QueryRow(`SELECT config FROM monitors WHERE id=?`, post.ID).Scan(&stored)
	if strings.Contains(stored, "Bearer x") || !strings.Contains(stored, `"authSecret":"v2:`) {
		t.Fatalf("stored config: %s", stored)
	}
	_, got := c.do("GET", fmt.Sprintf("/api/v1/monitors/%d", post.ID), nil, false)
	if b, _ := json.Marshal(got); strings.Contains(string(b), "Bearer x") || strings.Contains(string(b), "v2:") {
		t.Fatalf("API returns a secret: %s", b)
	}

	// Channels are stored sealed, like the ones added by hand.
	sh := c.srv.Settings.Get().Notifications.Shoutrrr
	if len(sh) != 10 {
		t.Fatalf("channels: %d", len(sh))
	}
	for _, ch := range sh {
		if !strings.HasPrefix(ch.URL, "v2:") || !strings.Contains(c.srv.Settings.Reveal(settings.FieldShoutrrrURL, ch.URL), "://") {
			t.Fatalf("channel %s not sealed", ch.Name)
		}
	}

	ws, _ := uptime.ListWindows(context.Background(), c.srv.Store.DB, time.Now())
	if len(ws) != 3 {
		t.Fatalf("windows: %+v", ws)
	}
	for _, w := range ws {
		if len(w.MonitorIDs) == 0 {
			t.Fatalf("a window with no monitors silences every monitor: %+v", w)
		}
	}

	// A second run finds everything already there.
	_, rep = c.upload("/api/v1/import/uptime-kuma/preview", db)
	if n := countAction(rep["monitors"], "create"); n != 0 {
		t.Fatalf("second preview still creates %d monitors", n)
	}
	if n := countAction(rep["notifications"], "create"); n != 0 {
		t.Fatalf("second preview still creates %d channels", n)
	}
}

func TestKumaImportRefusals(t *testing.T) {
	c := newServer(t)
	c.setup()
	if resp, out := c.upload("/api/v1/import/uptime-kuma/preview", nil); resp.StatusCode != 400 || out["error"] != "no_file" {
		t.Fatalf("no file: %d %v", resp.StatusCode, out)
	}
	if resp, out := c.upload("/api/v1/import/uptime-kuma/preview", []byte("not a database at all")); resp.StatusCode != 400 || out["error"] != "not_kuma" {
		t.Fatalf("text: %d %v", resp.StatusCode, out)
	}
	old := kumaMaxUpload
	kumaMaxUpload = 1000
	defer func() { kumaMaxUpload = old }()
	if resp, out := c.upload("/api/v1/import/uptime-kuma/preview", kumaFixture(t)); resp.StatusCode != 413 || out["error"] != "too_large" {
		t.Fatalf("too large: %d %v", resp.StatusCode, out)
	}
}

func TestKumaImportNeedsAdminSession(t *testing.T) {
	for _, rt := range newServer(t).srv.Routes() {
		if strings.HasPrefix(rt.Path, "/api/v1/import/") && (!rt.PersonOnly || len(rt.Scopes) != 1 || rt.Scopes[0] != "admin") {
			t.Fatalf("%s must be admin and person only: %+v", rt.Path, rt.Scopes)
		}
	}
}
