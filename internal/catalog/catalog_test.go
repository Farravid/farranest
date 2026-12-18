package catalog

import "testing"

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		texts       []string
		icon, group string
	}{
		{[]string{"Photon", "photon/photon", "photon-docker"}, "photon", Infra}, // the name decides, not the image's «docker»
		{[]string{"Notify Push", "nextcloud/notify_push"}, "nextcloud", Files},
		{[]string{"Wyoming Stt", "wyoming-stt/wyoming-stt"}, "wyoming", AI},
		{[]string{"Llm", "llm.home.arpa"}, "llm", AI},
		{[]string{"Karakeep", "karakeep/web", "karakeep"}, "karakeep", Tools},
	} {
		icon, group, ok := Classify(tc.texts...)
		if !ok || icon != tc.icon || group != tc.group {
			t.Errorf("%v: %s %s %v", tc.texts, icon, group, ok)
		}
	}
	if _, _, ok := Classify("Mi app rara", "x/y"); ok {
		t.Error("unknown app classified")
	}
}

func TestName(t *testing.T) {
	for in, want := range map[string]string{"Qbittorrent": "qBittorrent", "Homeassistant": "Home Assistant", "Wyoming Stt": "Wyoming STT", "Jellyfin": "Jellyfin", "Mcp Searxng": "MCP SearXNG"} {
		if got := Name(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
