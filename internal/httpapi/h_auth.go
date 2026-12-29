package httpapi

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/auth"
	"github.com/farravid/farranest/internal/handsoff"
	"github.com/farravid/farranest/internal/settings"
)

func (s *Server) bootstrap(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	out := map[string]any{
		"setupRequired":  !s.setupDone(r.Context()),
		"setupCompleted": st.Setup.Completed,
		"authenticated":  false,
		"demo":           s.Cfg.Demo,
		"airgap":         st.Airgap,
		"version":        s.Version,
		// FARRANEST_READ_ONLY: the web disables the actions the server would refuse.
		"readOnly": s.Cfg.ReadOnly,
		// Secure cookies are dropped by browsers on plain http (except localhost): sign-in would silently fail.
		"cookieWarning": s.Cfg.CookieSecure && !s.secureRequest(r),
		"authMethods": map[string]bool{
			"password": true,
			"oidc":     st.Auth.OIDC.Enabled && st.Auth.OIDC.Issuer != "",
			"proxy":    st.Auth.Proxy.Enabled,
		},
	}
	if !out["setupRequired"].(bool) {
		if c := s.identify(r); c.User != nil {
			out["authenticated"], out["user"], out["csrf"] = true, c.User, c.CSRF
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) secureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if s.trusted(host) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	h := r.Host
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "[::1]"
}

const maxUsername = auth.MaxUsername

const usernameRule = "A username cannot contain a comma, end with “)”, be “system” or start with “key:” or “agent:”"

func (s *Server) setupAdmin(w http.ResponseWriter, r *http.Request) {
	var body struct{ Username, Password, Language string }
	if !decode(w, r, &body) {
		return
	}
	body.Username = strings.TrimSpace(body.Username)
	if body.Username == "" || len(body.Username) > maxUsername {
		writeErr(w, 400, "invalid_username", "Enter a username of up to 64 characters")
		return
	}
	if !auth.ActorSafeName(body.Username) {
		writeErr(w, 400, "invalid_username", usernameRule)
		return
	}
	u, err := s.Auth.CreateFirstAdmin(r.Context(), body.Username, body.Password, body.Language)
	switch {
	case errors.Is(err, auth.ErrSetupDone):
		writeErr(w, 409, "setup_done", "The admin account already exists")
		return
	case errors.Is(err, auth.ErrWeakPassword):
		writeErr(w, 400, "weak_password", "The password needs at least 10 characters and cannot be the username")
		return
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.hasUsers.Store(true)
	csrf, err := s.Auth.Create(r.Context(), w, u.ID, s.clientIP(r), r.UserAgent())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), u.Username, "setup.admin", "user:"+u.Username, "Admin account created", nil)
	writeJSON(w, 201, map[string]any{"user": u, "csrf": csrf})
}

func (s *Server) setupComplete(w http.ResponseWriter, r *http.Request, c *req) {
	if _, err := s.Settings.Update(r.Context(), func(a *settings.All) error { a.Setup.Completed = true; return nil }); err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "setup.complete", "", "First-run wizard finished", nil)
	w.WriteHeader(204)
}

// rateLimited answers 429 when err is a password limit, and says so.
func rateLimited(w http.ResponseWriter, err error) bool {
	var rl *auth.RateLimitError
	if !errors.As(err, &rl) {
		return false
	}
	secs := int(rl.RetryAfter.Seconds()) + 1
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeJSON(w, 429, map[string]any{"error": "rate_limited", "message": "Too many attempts. Wait a bit before trying again.", "retryAfter": secs})
	return true
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.setupDone(r.Context()) {
		writeErr(w, 409, "setup_required", "The admin account has not been created yet")
		return
	}
	var body struct{ Username, Password, TOTP string }
	if !decode(w, r, &body) {
		return
	}
	// No account has a longer name (setup and usersCreate refuse it); without
	// this cap each attempt would keep a key of up to 1 MiB in the limiter.
	if len(strings.TrimSpace(body.Username)) > maxUsername {
		writeErr(w, 401, "invalid_credentials", "Wrong username or password")
		return
	}
	ip := s.clientIP(r)
	u, err := s.Auth.Authenticate(r.Context(), strings.TrimSpace(body.Username), body.Password, body.TOTP, ip)
	switch {
	case rateLimited(w, err):
		return
	case errors.Is(err, auth.ErrTOTPRequired):
		writeErr(w, 401, "totp_required", "Enter the code from your authenticator app")
		return
	case errors.Is(err, auth.ErrInvalidCredentials):
		s.Log.Warn("login failed", "user", body.Username, "ip", ip)
		writeErr(w, 401, "invalid_credentials", "Wrong username or password")
		return
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
		return
	}
	csrf, err := s.Auth.Create(r.Context(), w, u.ID, ip, r.UserAgent())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	s.Audit.Record(r.Context(), u.Username, "auth.login", "", fmt.Sprintf("Signed in from %s", ip), nil)
	writeJSON(w, 200, map[string]any{"user": u, "csrf": csrf})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, c *req) {
	s.Auth.Destroy(r.Context(), w, r)
	w.WriteHeader(204)
}

func (s *Server) oidcConfig() auth.OIDCConfig {
	st := s.Settings.Get()
	return auth.OIDCConfig{
		Issuer:       st.Auth.OIDC.Issuer,
		ClientID:     st.Auth.OIDC.ClientID,
		ClientSecret: s.Settings.Reveal(settings.FieldOIDCSecret, st.Auth.OIDC.Secret),
		RedirectURL:  strings.TrimRight(st.General.PublicURL, "/") + "/api/v1/auth/oidc/callback",
		HTTPClient:   s.Out.Client,
		KnownOnly:    st.Auth.OIDC.KnownOnly,
	}
}

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	if !st.Auth.OIDC.Enabled || st.General.PublicURL == "" {
		writeErr(w, 404, "oidc_disabled", "OIDC sign-in is not enabled (it needs the public URL)")
		return
	}
	s.Out.Touch("oidc")
	if err := s.Auth.OIDCStart(w, r, s.oidcConfig()); err != nil {
		s.Log.Warn("oidc start", "err", err)
		http.Redirect(w, r, "/#/login?error=oidc", http.StatusFound)
	}
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if !s.Settings.Get().Auth.OIDC.Enabled {
		writeErr(w, 404, "oidc_disabled", "")
		return
	}
	u, err := s.Auth.OIDCCallback(w, r, s.oidcConfig())
	if err != nil {
		s.Log.Warn("oidc callback", "err", err)
		code := "oidc"
		if errors.Is(err, auth.ErrExternalNoAccount) {
			code = "oidc_no_account"
		}
		http.Redirect(w, r, "/#/login?error="+code, http.StatusFound)
		return
	}
	if _, err := s.Auth.Create(r.Context(), w, u.ID, s.clientIP(r), r.UserAgent()); err != nil {
		http.Redirect(w, r, "/#/login?error=oidc", http.StatusFound)
		return
	}
	s.Audit.Record(r.Context(), u.Username, "auth.login", "", "Signed in with OIDC", nil)
	http.Redirect(w, r, "/#/", http.StatusFound)
}

func (s *Server) accountPatch(w http.ResponseWriter, r *http.Request, c *req) {
	var body struct {
		Language *string `json:"language"`
		Theme    *string `json:"theme"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.Auth.UpdatePrefs(r.Context(), c.User.ID, body.Language, body.Theme); err != nil {
		writeErr(w, 400, err.Error(), "")
		return
	}
	u, _ := s.Auth.UserByID(r.Context(), c.User.ID)
	writeJSON(w, 200, u)
}

func (s *Server) accountPassword(w http.ResponseWriter, r *http.Request, c *req) {
	var body struct{ Current, Next string }
	if !decode(w, r, &body) {
		return
	}
	err := s.Auth.ChangePassword(r.Context(), c.User.ID, c.SessionID, body.Current, body.Next)
	switch {
	case rateLimited(w, err):
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeErr(w, 400, "invalid_credentials", "The current password is not correct")
	case errors.Is(err, auth.ErrExternalAccount):
		writeErr(w, 400, "external_account", "This account signs in through OIDC or the trusted header and has no password to change")
	case errors.Is(err, auth.ErrWeakPassword):
		writeErr(w, 400, "weak_password", "The password needs at least 10 characters and cannot be the username")
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
	default:
		s.Audit.Record(r.Context(), c.actor(), "account.password", "user:"+c.User.Username, "Password changed; the other sessions were closed", nil)
		w.WriteHeader(204)
	}
}

func (s *Server) totpBegin(w http.ResponseWriter, r *http.Request, c *req) {
	secret, err := s.Auth.BeginTOTP(r.Context(), c.User.ID)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"secret": secret, "uri": auth.TOTPURI(secret, c.User.Username)})
}

func (s *Server) totpConfirm(w http.ResponseWriter, r *http.Request, c *req) {
	var body struct{ Code string }
	if !decode(w, r, &body) {
		return
	}
	if err := s.Auth.ConfirmTOTP(r.Context(), c.User.ID, body.Code); err != nil {
		writeErr(w, 400, "invalid_code", "The code is not correct; check your phone's clock")
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "account.totp.enable", "user:"+c.User.Username, "Two-step verification enabled", nil)
	w.WriteHeader(204)
}

func (s *Server) totpDisable(w http.ResponseWriter, r *http.Request, c *req) {
	var body struct{ Password string }
	if !decode(w, r, &body) {
		return
	}
	if err := s.Auth.DisableTOTP(r.Context(), c.User.ID, body.Password); err != nil {
		if !rateLimited(w, err) {
			writeErr(w, 400, "invalid_credentials", "The password is not correct")
		}
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "account.totp.disable", "user:"+c.User.Username, "Two-step verification disabled", nil)
	w.WriteHeader(204)
}

func (s *Server) sessionsList(w http.ResponseWriter, r *http.Request, c *req) {
	out, err := s.Auth.Sessions(r.Context(), c.User.ID, c.SessionID)
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func pathID(r *http.Request) (int64, bool) {
	return handsoff.ID(r.PathValue("id"))
}

// idOf is pathID for a handler that answers a bad one with a 400.
func idOf(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
	}
	return id, ok
}

func (s *Server) sessionRevoke(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := idOf(w, r)
	if !ok {
		return
	}
	s.Auth.RevokeSession(r.Context(), c.User.ID, id)
	s.Audit.Record(r.Context(), c.actor(), "account.session.revoke", "session:"+strconv.FormatInt(id, 10), "Session closed remotely", nil)
	w.WriteHeader(204)
}

func (s *Server) usersList(w http.ResponseWriter, r *http.Request, c *req) {
	us, err := s.Auth.Users(r.Context())
	if err != nil {
		writeErr(w, 500, "internal", err.Error())
		return
	}
	writeJSON(w, 200, us)
}

func (s *Server) usersCreate(w http.ResponseWriter, r *http.Request, c *req) {
	var body struct {
		Username, Password, Role    string
		Scopes                      []string
		AllowRestartWithDestructive bool
	}
	if !decode(w, r, &body) {
		return
	}
	if name := strings.TrimSpace(body.Username); name == "" || len(name) > maxUsername {
		writeErr(w, 400, "invalid_username", "Enter a username of up to 64 characters")
		return
	}
	if !auth.ActorSafeName(strings.TrimSpace(body.Username)) {
		writeErr(w, 400, "invalid_username", usernameRule)
		return
	}
	u, err := s.Auth.CreateUser(r.Context(), strings.TrimSpace(body.Username), body.Password, body.Role, body.Scopes, body.AllowRestartWithDestructive)
	if err != nil {
		writeErr(w, 400, err.Error(), scopeErrMessage(err))
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "user.create", "user:"+u.Username, fmt.Sprintf("User %s created (%s)", u.Username, strings.Join(u.Scopes, ", ")), nil)
	writeJSON(w, 201, u)
}

func scopeErrMessage(err error) string {
	switch {
	case errors.Is(err, auth.ErrRestartDestructiveTogether):
		return "\"restart\" and \"destructive\" do not go together unless you confirm with allowRestartWithDestructive"
	case errors.Is(err, auth.ErrUnknownScope):
		return "Valid permissions: read, logs, restart, update, destructive, admin"
	case errors.Is(err, auth.ErrNoScopes):
		return "Choose at least one permission"
	case errors.Is(err, auth.ErrWeakPassword):
		return "The password needs at least 10 characters and cannot be the username"
	}
	return ""
}

func (s *Server) usersDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok || (c.User != nil && id == c.User.ID) {
		writeErr(w, 400, "cannot_delete_self", "You cannot delete your own account")
		return
	}
	var admins int
	s.Store.DB.QueryRowContext(r.Context(), `SELECT count(*) FROM users WHERE scopes LIKE '%"admin"%' AND id<>?`, id).Scan(&admins)
	if admins == 0 {
		writeErr(w, 400, "last_admin", "At least one admin account must remain")
		return
	}
	u, err := s.Auth.UserByID(r.Context(), id)
	if err != nil {
		writeErr(w, 404, "not_found", "")
		return
	}
	s.Store.DB.ExecContext(r.Context(), `DELETE FROM users WHERE id=?`, id)
	s.Audit.Record(r.Context(), c.actor(), "user.delete", "user:"+u.Username, fmt.Sprintf("User %s deleted", u.Username), nil)
	w.WriteHeader(204)
}
