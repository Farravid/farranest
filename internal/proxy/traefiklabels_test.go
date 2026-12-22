package proxy

func init() {
	contractCases = append(contractCases, contractCase{
		kind: TraefikLabels, name: "labels",
		conf: Conf{Kind: TraefikLabels},
		deps: containersFixture(TraefikLabels),
		want: []Route{
			{Host: "admin.example.com", Scheme: "http", Upstream: "https://multi:9000", Container: "multi"},
			{Host: "auth.example.com", Scheme: "https", Upstream: "http://authelia:9091", Container: "authelia"},
			{Host: "cine.example.com", Scheme: "http", Upstream: "http://jellyfin:8096", Container: "jellyfin"},
			{Host: "grafana.example.com", Scheme: "https", Upstream: "http://grafana:3000", Protected: true, Login: "Authelia", Container: "grafana"},
			{Host: "jellyfin.example.com", Scheme: "http", Upstream: "http://jellyfin:8096", Container: "jellyfin"},
			{Host: "wiki.example.com", Scheme: "http", Upstream: "http://wiki", Container: "wiki"},
			{Host: "www.example.com", Scheme: "http", Upstream: "http://multi:8000", Container: "multi"},
		},
	})
}
