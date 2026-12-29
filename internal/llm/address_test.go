package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The server refuses a large limit and is asked again with a small one,
// also when the key is a word of its answer.
func TestKeyInsideTheRefusal(t *testing.T) {
	for _, key := range []string{"made-up-0123456789", "token"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				MaxTokens int `json:"max_tokens"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			if in.MaxTokens > 2000 {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"max_tokens must be at most 2000"}`)
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}))
		p := mustNew(t, Conn{Provider: OpenAI, BaseURL: srv.URL + "/v1", Model: "m", Key: key})
		m, err := p.Stream(context.Background(), Request{Messages: []Msg{{Role: "user", Text: "hi"}}, MaxTokens: 500}, func(string) {})
		if err != nil || m.Text != "ok" {
			t.Errorf("key %q: %q %v", key, m.Text, err)
		}
		srv.Close()
	}
}

// What the address carries, a user alone or with its password, stays out of
// the errors: the network's and those of a server that repeats the header.
func TestAddressInTheErrors(t *testing.T) {
	drop := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if drop {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, "not valid: %s", r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	for _, user := range []string{"hunter" + "22", "sam:hunter" + "22%40x"} {
		for _, drop = range []bool{true, false} {
			p := mustNew(t, Conn{Provider: OpenAI, BaseURL: strings.Replace(srv.URL, "://", "://"+user+"@", 1) + "/v1", Model: "m"})
			_, err := p.Stream(context.Background(), Request{Messages: []Msg{{Role: "user", Text: "hi"}}}, func(string) {})
			// "aHVudGVy" and "c2Ft" start the header of each one.
			if err == nil || strings.Contains(err.Error(), "hunter") || strings.Contains(err.Error(), "aHVudGVy") || strings.Contains(err.Error(), "c2Ft") {
				t.Errorf("%s, cut off %v: %v", user, drop, err)
			}
		}
	}
}
