package httpapi

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/auth"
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

const maxUsername = 64

func (s *Server) setupAdmin(w http.ResponseWriter, r *http.Request) {
	var body struct{ Username, Password, Language string }
	if !decode(w, r, &body) {
		return
	}
	body.Username = strings.TrimSpace(body.Username)
	if body.Username == "" || len(body.Username) > maxUsername {
		writeErr(w, 400, "invalid_username", "Escribe un nombre de usuario")
		return
	}
	u, err := s.Auth.CreateFirstAdmin(r.Context(), body.Username, body.Password, body.Language)
	switch {
	case errors.Is(err, auth.ErrSetupDone):
		writeErr(w, 409, "setup_done", "La cuenta de administración ya existe")
		return
	case errors.Is(err, auth.ErrWeakPassword):
		writeErr(w, 400, "weak_password", "La contraseña necesita al menos 10 caracteres y no puede ser el nombre de usuario")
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
	s.Audit.Record(r.Context(), u.Username, "setup.admin", "user:"+u.Username, "Cuenta de administración creada", nil)
	writeJSON(w, 201, map[string]any{"user": u, "csrf": csrf})
}

func (s *Server) setupComplete(w http.ResponseWriter, r *http.Request, c *req) {
	s.Settings.Update(r.Context(), func(a *settings.All) error { a.Setup.Completed = true; return nil })
	s.Audit.Record(r.Context(), c.actor(), "setup.complete", "", "Asistente de primer arranque terminado", nil)
	w.WriteHeader(204)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.setupDone(r.Context()) {
		writeErr(w, 409, "setup_required", "Falta crear la cuenta de administración")
		return
	}
	var body struct{ Username, Password, TOTP string }
	if !decode(w, r, &body) {
		return
	}
	// No account has a longer name (setup and usersCreate refuse it); without
	// this cap each attempt would keep a key of up to 1 MiB in the limiter.
	if len(strings.TrimSpace(body.Username)) > maxUsername {
		writeErr(w, 401, "invalid_credentials", "Usuario o contraseña incorrectos")
		return
	}
	ip := s.clientIP(r)
	u, err := s.Auth.Authenticate(r.Context(), strings.TrimSpace(body.Username), body.Password, body.TOTP, ip)
	var rl *auth.RateLimitError
	switch {
	case errors.As(err, &rl):
		secs := int(rl.RetryAfter.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSON(w, 429, map[string]any{"error": "rate_limited", "message": "Demasiados intentos. Espera un poco antes de volver a probar.", "retryAfter": secs})
		return
	case errors.Is(err, auth.ErrTOTPRequired):
		writeErr(w, 401, "totp_required", "Escribe el código de tu aplicación de autenticación")
		return
	case errors.Is(err, auth.ErrInvalidCredentials):
		s.Log.Warn("login failed", "user", body.Username, "ip", ip)
		writeErr(w, 401, "invalid_credentials", "Usuario o contraseña incorrectos")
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
	s.Audit.Record(r.Context(), u.Username, "auth.login", "", "Inicio de sesión desde "+ip, nil)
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
		ClientSecret: s.Settings.Reveal(st.Auth.OIDC.Secret),
		RedirectURL:  strings.TrimRight(st.General.PublicURL, "/") + "/api/v1/auth/oidc/callback",
		HTTPClient:   s.Out.Client,
	}
}

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) {
	st := s.Settings.Get()
	if !st.Auth.OIDC.Enabled || st.General.PublicURL == "" {
		writeErr(w, 404, "oidc_disabled", "El inicio de sesión con OIDC no está activado (requiere la URL pública)")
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
		http.Redirect(w, r, "/#/login?error=oidc", http.StatusFound)
		return
	}
	if _, err := s.Auth.Create(r.Context(), w, u.ID, s.clientIP(r), r.UserAgent()); err != nil {
		http.Redirect(w, r, "/#/login?error=oidc", http.StatusFound)
		return
	}
	s.Audit.Record(r.Context(), u.Username, "auth.login", "", "Inicio de sesión con OIDC", nil)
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
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeErr(w, 400, "invalid_credentials", "La contraseña actual no es correcta")
	case errors.Is(err, auth.ErrWeakPassword):
		writeErr(w, 400, "weak_password", "La contraseña necesita al menos 10 caracteres")
	case err != nil:
		writeErr(w, 500, "internal", err.Error())
	default:
		s.Audit.Record(r.Context(), c.actor(), "account.password", "user:"+c.User.Username, "Contraseña cambiada; se cerraron las demás sesiones", nil)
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
		writeErr(w, 400, "invalid_code", "El código no es correcto; comprueba la hora del móvil")
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "account.totp.enable", "user:"+c.User.Username, "Verificación en dos pasos activada", nil)
	w.WriteHeader(204)
}

func (s *Server) totpDisable(w http.ResponseWriter, r *http.Request, c *req) {
	var body struct{ Password string }
	if !decode(w, r, &body) {
		return
	}
	if err := s.Auth.DisableTOTP(r.Context(), c.User.ID, body.Password); err != nil {
		writeErr(w, 400, "invalid_credentials", "La contraseña no es correcta")
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "account.totp.disable", "user:"+c.User.Username, "Verificación en dos pasos desactivada", nil)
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
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (s *Server) sessionRevoke(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok {
		writeErr(w, 400, "bad_id", "")
		return
	}
	s.Auth.RevokeSession(r.Context(), c.User.ID, id)
	s.Audit.Record(r.Context(), c.actor(), "account.session.revoke", "session:"+strconv.FormatInt(id, 10), "Sesión cerrada a distancia", nil)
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
		writeErr(w, 400, "invalid_username", "Escribe un nombre de usuario de hasta 64 caracteres")
		return
	}
	u, err := s.Auth.CreateUser(r.Context(), strings.TrimSpace(body.Username), body.Password, body.Role, body.Scopes, body.AllowRestartWithDestructive)
	if err != nil {
		writeErr(w, 400, err.Error(), scopeErrMessage(err))
		return
	}
	s.Audit.Record(r.Context(), c.actor(), "user.create", "user:"+u.Username, "Usuario "+u.Username+" creado ("+strings.Join(u.Scopes, ", ")+")", nil)
	writeJSON(w, 201, u)
}

func scopeErrMessage(err error) string {
	switch {
	case errors.Is(err, auth.ErrRestartDestructiveTogether):
		return "«restart» y «destructive» no van juntos salvo que lo confirmes con allowRestartWithDestructive"
	case errors.Is(err, auth.ErrUnknownScope):
		return "Permisos válidos: read, logs, restart, update, destructive, admin"
	case errors.Is(err, auth.ErrNoScopes):
		return "Elige al menos un permiso"
	case errors.Is(err, auth.ErrWeakPassword):
		return "La contraseña necesita al menos 10 caracteres y no puede ser el nombre de usuario"
	}
	return ""
}

func (s *Server) usersDelete(w http.ResponseWriter, r *http.Request, c *req) {
	id, ok := pathID(r)
	if !ok || (c.User != nil && id == c.User.ID) {
		writeErr(w, 400, "cannot_delete_self", "No puedes borrar tu propia cuenta")
		return
	}
	var admins int
	s.Store.DB.QueryRowContext(r.Context(), `SELECT count(*) FROM users WHERE scopes LIKE '%"admin"%' AND id<>?`, id).Scan(&admins)
	if admins == 0 {
		writeErr(w, 400, "last_admin", "Debe quedar al menos una cuenta de administración")
		return
	}
	u, err := s.Auth.UserByID(r.Context(), id)
	if err != nil {
		writeErr(w, 404, "not_found", "")
		return
	}
	s.Store.DB.ExecContext(r.Context(), `DELETE FROM users WHERE id=?`, id)
	s.Audit.Record(r.Context(), c.actor(), "user.delete", "user:"+u.Username, "Usuario "+u.Username+" borrado", nil)
	w.WriteHeader(204)
}
