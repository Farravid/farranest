package auth_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/auth"
)

// fakeIdP serves discovery, JWKS and a token endpoint whose ID token carries
// the given claims plus the nonce of the last authorization request.
func fakeIdP(t *testing.T, claims map[string]any) (*httptest.Server, *string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	nonce := new(string)
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": srv.URL, "authorization_endpoint": srv.URL + "/auth", "token_endpoint": srv.URL + "/token",
			"jwks_uri": srv.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k1",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		c := map[string]any{"iss": srv.URL, "aud": "farranest", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": *nonce}
		for k, v := range claims {
			c[k] = v
		}
		h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
		p, _ := json.Marshal(c)
		signing := b64(h) + "." + b64(p)
		sum := sha256.Sum256([]byte(signing))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": signing + "." + b64(sig)})
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, nonce
}

func oidcSignIn(t *testing.T, m *auth.Manager, claims map[string]any) (*auth.User, error) {
	t.Helper()
	idp, nonce := fakeIdP(t, claims)
	c := auth.OIDCConfig{Issuer: idp.URL, ClientID: "farranest", RedirectURL: "https://farranest.home.arpa/api/v1/auth/oidc/callback"}
	rec := httptest.NewRecorder()
	if err := m.OIDCStart(rec, httptest.NewRequest("GET", "/api/v1/auth/oidc/start", nil), c); err != nil {
		t.Fatal(err)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	*nonce = loc.Query().Get("nonce")
	req := httptest.NewRequest("GET", "/api/v1/auth/oidc/callback?code=c&state="+url.QueryEscape(loc.Query().Get("state")), nil)
	for _, ck := range rec.Result().Cookies() {
		req.AddCookie(ck)
	}
	return m.OIDCCallback(httptest.NewRecorder(), req, c)
}

// With a shared provider anyone can have bob@<somewhere>: the email's local
// part must not pick the local account.
func TestOIDCEmailLocalPartIsNotUsername(t *testing.T) {
	m := newManager(t)
	if _, err := m.CreateUser(context.Background(), "bob", "", "admin", nil, false); err != nil {
		t.Fatal(err)
	}
	u, err := oidcSignIn(t, m, map[string]any{"sub": "4711", "email": "bob@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != "4711" || u.Admin() {
		t.Fatalf("signed in as %q (admin %v), want the subject as a new viewer", u.Username, u.Admin())
	}
}
