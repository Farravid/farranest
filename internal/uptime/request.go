package uptime

import (
	"errors"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpguts"

	"github.com/farravid/farranest/internal/netcheck"
)

// HTTPHeader is a header an HTTP monitor sends. The value of a Secret header
// is stored sealed, never returned by the API and only opened to send it.
type HTTPHeader = netcheck.Header

var httpMethods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

// errSecretNeeded: the target moved to another server and a saved secret
// would follow it. Whoever can edit the address would otherwise get the
// password or token sent to a server of their choice without ever seeing it.
var errSecretNeeded = errors.New("secret_needed")

// errSecretNeededFrom: a saved secret would travel to another machine.
var errSecretNeededFrom = errors.New("secret_needed_from")

// validateRequest checks the request fields of an HTTP monitor whose secrets
// are already sealed (or, in an import plan, still plain).
func (c *Config) validateRequest() error {
	ok := c.Method == ""
	for _, m := range httpMethods {
		ok = ok || m == c.Method
	}
	if !ok {
		return errors.New("invalid_method")
	}
	if len(c.Body) > netcheck.MaxBody {
		return errors.New("body_too_large")
	}
	if len(c.Headers) > netcheck.MaxHeaders {
		return errors.New("invalid_header")
	}
	for i, h := range c.Headers {
		if !httpguts.ValidHeaderFieldName(h.Name) || (!h.Secret && !httpguts.ValidHeaderFieldValue(h.Value)) || (h.Secret && h.Value == "") {
			return errors.New("invalid_header")
		}
		// Requests send only the last of a repeated name, and keeping a
		// secret on save or undo matches by name: one name, one header.
		for _, p := range c.Headers[:i] {
			if strings.EqualFold(p.Name, h.Name) {
				return errors.New("invalid_header")
			}
		}
	}
	switch c.Auth {
	case "":
	case "basic":
		if c.AuthUser == "" || strings.Contains(c.AuthUser, ":") {
			return errors.New("invalid_auth")
		}
	case "bearer":
		if c.AuthSecret == "" {
			return errors.New("auth_secret_required")
		}
	default:
		return errors.New("invalid_auth")
	}
	return nil
}

// clearRequest drops the request fields of a monitor that is not HTTP, so a
// type change leaves no secret behind.
func (c *Config) clearRequest() {
	if c.Type == "http" {
		if c.Auth == "" {
			c.AuthUser, c.AuthSecret = "", ""
		}
		c.Method = strings.ToUpper(strings.TrimSpace(c.Method))
		if c.Method == "GET" {
			c.Method = ""
		}
		for i := range c.Headers {
			c.Headers[i].Name = strings.TrimSpace(c.Headers[i].Name)
		}
		if !netcheck.MethodHasBody(c.Method) {
			c.Body = ""
		}
		return
	}
	c.Method, c.Headers, c.Body, c.Auth, c.AuthUser, c.AuthSecret = "", nil, "", "", "", ""
}

// HasSecrets: the monitor carries a password, token or secret header.
func (c Config) HasSecrets() bool {
	if c.AuthSecret != "" {
		return true
	}
	for _, h := range c.Headers {
		if h.Secret {
			return true
		}
	}
	return false
}

// redacted is the configuration as the API shows it: secrets blank.
func (c Config) redacted() Config {
	c.AuthSecret = ""
	if c.Headers != nil {
		hs := make([]HTTPHeader, len(c.Headers))
		copy(hs, c.Headers)
		for i := range hs {
			if hs[i].Secret {
				hs[i].Value = ""
			}
		}
		c.Headers = hs
	}
	return c
}

// liftURLCredentials moves a user and password written in an HTTP target
// (https://user:pass@host/) to basic auth, where the password is sealed and
// never returned: in the target it would show to every reader of the
// monitor, the webhook, MCP and the AI.
func (c *Config) liftURLCredentials() {
	if c.Type != "http" {
		return
	}
	u, err := url.Parse(strings.TrimSpace(c.Target))
	if err != nil || u.User == nil {
		return
	}
	user := u.User.Username()
	pass, hasPass := u.User.Password()
	u.User = nil
	c.Target = u.String()
	if user == "" && !hasPass {
		return
	}
	c.Auth, c.AuthUser = "basic", user
	if hasPass {
		c.AuthSecret = pass
	}
}

// Secrets fields of a monitor: its auth secret and its secret headers.
const (
	FieldAuthSecret = netcheck.FieldAuthSecret
	FieldHeader     = netcheck.FieldHeader
)

// sealSecrets seals the plain secrets cfg brings. A blank secret, or the
// sealed value prev already had, keeps prev's: the API never returns secrets,
// so an edit sends them back blank. A kept secret may not follow the target
// to another origin.
func sealSecrets(cfg *Config, prev *Config, seal func(field, plain string) (string, error)) error {
	if !cfg.HasSecrets() && (prev == nil || !prev.HasSecrets()) {
		return nil
	}
	// A secret of another kind of auth is not this one's: a PATCH decoded on
	// top of the stored config would otherwise turn a password into a token.
	if prev != nil && prev.Auth != cfg.Auth && cfg.AuthSecret == prev.AuthSecret {
		cfg.AuthSecret = ""
	}
	kept := false
	doSeal := func(field, plain string) (string, error) {
		if seal == nil {
			return "", errors.New("secrets_unavailable")
		}
		return seal(field, plain)
	}
	if cfg.Auth != "" {
		switch {
		case prev != nil && prev.Auth == cfg.Auth && prev.AuthSecret != "" && (cfg.AuthSecret == "" || cfg.AuthSecret == prev.AuthSecret):
			cfg.AuthSecret, kept = prev.AuthSecret, true
		case cfg.AuthSecret != "":
			s, err := doSeal(FieldAuthSecret, cfg.AuthSecret)
			if err != nil {
				return err
			}
			cfg.AuthSecret = s
		}
	}
	for i := range cfg.Headers {
		h := &cfg.Headers[i]
		if !h.Secret {
			continue
		}
		var old string
		if prev != nil {
			for _, p := range prev.Headers {
				if p.Secret && strings.EqualFold(p.Name, h.Name) {
					old = p.Value
				}
			}
		}
		switch {
		case old != "" && (h.Value == "" || h.Value == old):
			h.Value, kept = old, true
		case h.Value != "":
			if !httpguts.ValidHeaderFieldValue(h.Value) {
				return errors.New("invalid_header")
			}
			s, err := doSeal(FieldHeader, h.Value)
			if err != nil {
				return err
			}
			h.Value = s
		}
	}
	if kept && prev != nil && prev.origin() != cfg.origin() {
		return errSecretNeeded
	}
	// The same address is another server seen from another network, and the
	// machine itself gets to see the secret.
	if kept && prev != nil && prev.CheckFrom != cfg.CheckFrom {
		return errSecretNeededFrom
	}
	return nil
}

// origin is where the request goes: the target's origin and the Host header,
// since a proxy routes by Host and another Host is another service.
func (c *Config) origin() string {
	o := origin(c.Target)
	for _, h := range c.Headers {
		if strings.EqualFold(strings.TrimSpace(h.Name), "Host") {
			o += " host=" + strings.ToLower(strings.TrimSpace(h.Value))
		}
	}
	return o
}

// origin is scheme://host:port in lower case: http and https differ, since a
// secret would travel in clear.
func origin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return strings.ToLower(strings.TrimSpace(raw))
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}
