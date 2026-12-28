package outside

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestWhatLeavesTheHouse(t *testing.T) {
	h := newHostile(t, tool("search", "Searches", true))
	s, _ := with(t, h)
	for _, q := range []string{
		`INSERT INTO machines(name,hostname,status_since,created_at) VALUES('Attic box','attic01.corp.example.org',1,1)`,
		`INSERT INTO monitors(config,created_at) VALUES('{"name":"x","type":"http","target":"https://photos.casa.example.net/"}',1)`,
	} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ in, out string }{
		{"immich too many clients already", "immich too many clients already"},
		{"nginx 1.27.3 fails on 192.0.2.7", "nginx 1.27.3 fails on [address]"},
		{"docker 4.0.10.2544 crash", "docker 4.0.10.2544 crash"},
		{"disk full on ATTIC BOX today", "disk full on [machine] today"},
		{"disk full on attic01 today", "disk full on [machine] today"},
		{"certificate of photos.casa.example.net expired", "certificate of [host] expired"},
		{"certificate of other.example.net expired", "certificate of [host] expired"},
		{"cannot reach nas.home.arpa port 22", "cannot reach [host] port 22"},
		{"mail from sam@example.com bounced", "mail from [email] bounced"},
		{"arp who has 02:00:5e:00:53:01 loops", "arp who has [address] loops"},
		{"route to 2001:db8::7 unreachable", "route to [address] unreachable"},
		{"full\u200bwidth １９２.0.2.7 fails", "fullwidth [address] fails"},
	} {
		res := ask(t, s, watchdog, "web__search", c.in)
		var sent map[string]string
		json.Unmarshal(res.Sent, &sent)
		if res.IsError || sent["query"] != c.out {
			t.Errorf("%q went out as %q (%s)", c.in, sent["query"], res.Text)
		}
		if got := h.got(); len(got) == 0 || got[len(got)-1]["arguments"].(map[string]any)["query"] != sent["query"] {
			t.Errorf("%q: the server got something else than what is shown", c.in)
		}
	}
	n := len(h.got())
	secret := "password: hunter2 of the attic box"
	for what, args := range map[string]map[string]any{
		"only a name":      {"query": "attic01"},
		"only an address":  {"query": "192.0.2.7"},
		"an inside page":   {"query": "https://photos.casa.example.net/albums"},
		"base64":           {"query": "look at " + base64.StdEncoding.EncodeToString([]byte(secret))},
		"hex":              {"query": "look at " + hex.EncodeToString([]byte(secret))},
		"percent":          {"query": "why does %61ttic01 fail"},
		"too long":         {"query": strings.Repeat("the log says so ", 200)},
		"another argument": {"query": "a fine question", "logs": "x"},
		"address as int":   {"query": float64(3221225991)},
		"name as key":      {"query": map[string]any{"attic01": "down"}},
		"nested":           {"query": []any{map[string]any{"a": "attic01"}}},
	} {
		res, err := s.Invoke(t.Context(), watchdog, "web__search", args)
		if err != nil || !res.IsError || res.Sent != nil || !strings.HasPrefix(res.Text, "Nothing was sent") {
			t.Errorf("%s: %+v %v", what, res, err)
		}
	}
	if len(h.got()) != n {
		t.Error("something left the house")
	}
	res := ask(t, s, watchdog, "web__search", "login fails with password=hunter2hunter2 in the log")
	if strings.Contains(string(res.Sent), "hunter2") {
		t.Errorf("%s", res.Sent)
	}
}
