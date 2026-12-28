package dockerapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestContainerLogs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/containers/web/logs" {
			http.Error(w, "no such container", http.StatusNotFound)
			return
		}
		for _, text := range []string{"one\n", "two\n"} {
			if r.URL.Query().Get("timestamps") == "1" {
				text = "2026-01-02T03:04:05Z " + text
			}
			w.Write(append([]byte{1, 0, 0, 0, 0, 0, 0, byte(len(text))}, text...))
		}
	}))
	defer srv.Close()
	c := New(srv.URL)
	read := func(f func(fn func(time.Time, string, string)) error) ([]string, error) {
		var out []string
		err := f(func(_ time.Time, stream, line string) { out = append(out, stream+" "+line) })
		return out, err
	}
	for _, tc := range []struct {
		name string
		want []string
		logs func(id string) ([]string, error)
	}{
		{"Logs", []string{"one", "two"}, func(id string) ([]string, error) { return c.Logs(context.Background(), id, 10) }},
		{"Tail", []string{"stdout one", "stdout two"}, func(id string) ([]string, error) {
			return read(func(fn func(time.Time, string, string)) error { return c.Tail(context.Background(), id, 10, fn) })
		}},
		{"Follow", []string{"stdout one", "stdout two"}, func(id string) ([]string, error) {
			return read(func(fn func(time.Time, string, string)) error { return c.Follow(context.Background(), id, 10, 0, fn) })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := tc.logs("web"); err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("lines %q, %v, want %q", got, err, tc.want)
			}
			var refused *StatusError
			if _, err := tc.logs("gone"); !errors.As(err, &refused) || refused.Code != http.StatusNotFound || refused.Body != "no such container" {
				t.Errorf("a container that is gone: %v", err)
			}
		})
	}
}
