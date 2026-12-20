package settings

import (
	"context"
	"testing"

	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/store"
)

// An undo keeps the current secret of the same entry only: two registries on
// one host are told apart by user, and identical entries get nothing rather
// than one another's secret.
func TestKeepUnreadableMatchesTheSameEntry(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	s, err := Load(ctx, st, box, "")
	if err != nil {
		t.Fatal(err)
	}
	seal := func(field, v string) string { out, _ := box.Seal(field, v); return out }
	s.Update(ctx, func(a *All) error {
		a.Updates.Registries = []RegistryCred{
			{Host: "registry.example.com", Username: "alex", Password: seal(FieldRegistryPassword, "pw-alex")},
			{Host: "registry.example.com", Username: "sam", Password: seal(FieldRegistryPassword, "pw-sam")},
		}
		a.Discovery.Proxies = []ProxyConf{
			{Kind: "npm", Endpoint: "http://npm.home.arpa", User: "u", Secret: seal(FieldProxySecret, "p1")},
			{Kind: "npm", Endpoint: "http://npm.home.arpa", User: "u", Secret: seal(FieldProxySecret, "p2")},
		}
		return nil
	})
	next := s.Get()
	next.Updates.Registries = []RegistryCred{{Host: "registry.example.com", Username: "sam", Password: "v2:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}
	next.Discovery.Proxies = []ProxyConf{{Kind: "npm", Endpoint: "http://npm.home.arpa", User: "u", Secret: "v2:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}
	kept, cleared := s.KeepUnreadable(&next)
	if len(kept) != 1 || len(cleared) != 1 || cleared[0] != FieldProxySecret {
		t.Fatalf("kept %v, cleared %v", kept, cleared)
	}
	if v, _ := box.Open(FieldRegistryPassword, next.Updates.Registries[0].Password); v != "pw-sam" {
		t.Fatalf("registry sam got %q", v)
	}
	if v := next.Discovery.Proxies[0].Secret; v != "" {
		t.Fatalf("an ambiguous proxy got another entry's secret: %q", v)
	}
}
