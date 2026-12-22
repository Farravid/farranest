package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type OIDCConfig struct {
	Issuer, ClientID, ClientSecret, RedirectURL string
	HTTPClient                                  *http.Client
	// KnownOnly refuses an identity without an account instead of creating one.
	KnownOnly bool
}

type oidcPending struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Nonce    string `json:"n"`
	Exp      int64  `json:"e"`
}

const oidcCookie = "farranest_oidc"

func (m *Manager) oauth(ctx context.Context, c OIDCConfig) (*oidc.Provider, *oauth2.Config, error) {
	if c.Issuer == "" || c.ClientID == "" || c.RedirectURL == "" {
		return nil, nil, errors.New("oidc_not_configured")
	}
	if c.HTTPClient != nil {
		ctx = oidc.ClientContext(ctx, c.HTTPClient)
	}
	p, err := oidc.NewProvider(ctx, c.Issuer)
	if err != nil {
		return nil, nil, err
	}
	return p, &oauth2.Config{ClientID: c.ClientID, ClientSecret: c.ClientSecret, RedirectURL: c.RedirectURL, Endpoint: p.Endpoint(), Scopes: []string{oidc.ScopeOpenID, "profile", "email"}}, nil
}

// OIDCStart redirects to the identity provider (authorization code + PKCE).
func (m *Manager) OIDCStart(w http.ResponseWriter, r *http.Request, c OIDCConfig) error {
	_, oc, err := m.oauth(r.Context(), c)
	if err != nil {
		return err
	}
	p := oidcPending{State: randToken(24), Verifier: oauth2.GenerateVerifier(), Nonce: randToken(24), Exp: time.Now().Add(10 * time.Minute).Unix()}
	b, _ := json.Marshal(p)
	sealed, err := m.Box.Seal(oidcCookie, string(b))
	if err != nil {
		return err
	}
	// Lax: the IdP brings the browser back with a top-level GET.
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: sealed, Path: "/api/v1/auth/oidc", MaxAge: 600, HttpOnly: true, Secure: m.Secure, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, oc.AuthCodeURL(p.State, oidc.Nonce(p.Nonce), oauth2.S256ChallengeOption(p.Verifier)), http.StatusFound)
	return nil
}

// OIDCCallback finishes the flow and returns the signed-in user.
func (m *Manager) OIDCCallback(w http.ResponseWriter, r *http.Request, c OIDCConfig) (*User, error) {
	ck, err := r.Cookie(oidcCookie)
	if err != nil {
		return nil, errors.New("oidc_state_missing")
	}
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Path: "/api/v1/auth/oidc", MaxAge: -1, HttpOnly: true, Secure: m.Secure})
	plain, err := m.Box.Open(oidcCookie, ck.Value)
	if err != nil {
		return nil, err
	}
	var p oidcPending
	if json.Unmarshal([]byte(plain), &p) != nil || time.Now().Unix() > p.Exp || r.URL.Query().Get("state") != p.State {
		return nil, errors.New("oidc_state_mismatch")
	}
	ctx := r.Context()
	if c.HTTPClient != nil {
		ctx = oidc.ClientContext(ctx, c.HTTPClient)
	}
	prov, oc, err := m.oauth(ctx, c)
	if err != nil {
		return nil, err
	}
	tok, err := oc.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(p.Verifier))
	if err != nil {
		return nil, err
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok {
		return nil, errors.New("oidc_no_id_token")
	}
	idt, err := prov.Verifier(&oidc.Config{ClientID: c.ClientID}).Verify(ctx, raw)
	if err != nil {
		return nil, err
	}
	if idt.Nonce != p.Nonce {
		return nil, errors.New("oidc_nonce_mismatch")
	}
	var claims struct {
		PreferredUsername string `json:"preferred_username"`
	}
	idt.Claims(&claims)
	// Not the email's local part: with a shared provider such as Google,
	// bob@anywhere would sign in as the local "bob".
	name := claims.PreferredUsername
	if name == "" {
		name = idt.Subject
	}
	return m.externalUser(ctx, name, c.Issuer+"|"+idt.Subject, !c.KnownOnly)
}
