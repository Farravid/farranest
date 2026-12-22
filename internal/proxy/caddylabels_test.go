package proxy

import (
	"context"
	"testing"
)

func init() {
	contractCases = append(contractCases, contractCase{
		kind: CaddyLabels, name: "labels",
		conf: Conf{Kind: CaddyLabels},
		deps: containersFixture(CaddyLabels),
		want: []Route{
			{Host: "a.example.com", Scheme: "https", Upstream: "multi", Container: "multi"},
			{Host: "app.example.com", Scheme: "https", Upstream: "192.0.2.5:8080", Protected: true, Login: "Authelia", Container: "snip"},
			{Host: "b.example.com", Scheme: "https", Upstream: "multi", Container: "multi"},
			{Host: "grafana.example.com", Scheme: "https", Upstream: "grafana:3000", Protected: true, Login: "Authelia", Container: "grafana"},
			{Host: "metrics.example.com", Scheme: "https", Upstream: "https://grafana:9443", Container: "grafana"},
			{Host: "whoami.example.com", Scheme: "https", Upstream: "whoami:80", Container: "whoami"},
		},
	})
}

func TestCaddyLabelsDockerError(t *testing.T) {
	src, err := New(Conf{Kind: CaddyLabels}, Deps{Containers: failingContainers})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := src.Routes(context.Background()); err == nil || got != nil {
		t.Fatalf("got %v, %v; want nil routes and an error", got, err)
	}
}
