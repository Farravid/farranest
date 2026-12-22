package fleet

import "testing"

// The app keys of a typical homelab, with their container counts.
func TestGroupAppsHomelab(t *testing.T) {
	keys := map[string]int{
		"pihole": 2, "downloads": 9, "stirling-pdf": 1, "netdata": 1, "dozzle": 1, "freshrss": 2,
		"uptime": 1, "farranest": 3, "gitea": 3, "gitea-runner": 1, "vpn-gateway": 2, "zigbee2mqtt": 1,
		"authentik-server": 3, "authentik-worker": 2, "notify-bot": 1, "linkwarden": 3, "registry": 1,
		"mosquitto": 1, "node-red": 1, "seafile": 5, "firefly": 4, "audiobookshelf": 1, "navidrome": 1,
		"ollama-cpu": 1, "ollama-gpu": 1, "ollama-webui": 1, "syncthing": 1, "calibre": 2, "calibre-web": 1,
	}
	got := groupApps(keys)
	want := map[string]string{
		"ollama-cpu": "ollama", "ollama-gpu": "ollama", "ollama-webui": "ollama",
		"gitea-runner": "gitea", "gitea": "gitea", "calibre-web": "calibre", "calibre": "calibre",
		"authentik-server": "authentik-server", "authentik-worker": "authentik-worker",
		"vpn-gateway": "vpn-gateway", "firefly": "firefly", "notify-bot": "notify-bot", "downloads": "downloads",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %q, want %q", k, got[k], w)
		}
	}
	for k, g := range got {
		if _, checked := want[k]; !checked && g != k {
			t.Errorf("%s moved to %q; only the cases above should move", k, g)
		}
	}
}

func TestGroupAppsShortWordStaysApart(t *testing.T) {
	got := groupApps(map[string]int{"db-a": 1, "db-b": 1})
	if got["db-a"] != "db-a" || got["db-b"] != "db-b" {
		t.Errorf("a two-letter first word grouped them: %v", got)
	}
}

// farranest.group is the card's group: two apps in "Tools" are two apps.
func TestGroupLabelIsNotTheApp(t *testing.T) {
	tools := map[string]string{"farranest.group": "Tools"}
	notes := "notes"
	if got := appKey(ContainerView{Name: "notes-web", ComposeProject: &notes, Labels: tools}); got != "notes" {
		t.Errorf("got %q, want its compose project", got)
	}
	if got := appKey(ContainerView{Name: "wiki", Labels: tools}); got != "wiki" {
		t.Errorf("got %q, want its name", got)
	}
}
