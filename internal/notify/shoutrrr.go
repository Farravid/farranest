package notify

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/farravid/farranest/internal/outbound"
	"github.com/nicholas-fedor/shoutrrr"
	"github.com/nicholas-fedor/shoutrrr/pkg/router"
	"github.com/nicholas-fedor/shoutrrr/pkg/types"
)

// Shoutrrr sends through one shoutrrr URL (telegram://…, discord://…, smtp://…).
// It is the only file that imports shoutrrr.
type Shoutrrr struct {
	ID, URL string // URL revealed; it carries the service's credentials
	Out     *outbound.Registry
	// send is nil in production (the shoutrrr router); tests replace it.
	send func(ctx context.Context, url, message string, params map[string]string) error
}

func (s *Shoutrrr) Name() string { return "shoutrrr:" + s.ID }

// Send ignores Actions: approval buttons only work through ntfy. The link goes
// at the end of the message so the notice still points at the approval.
func (s *Shoutrrr) Send(ctx context.Context, n Notification) error {
	msg := n.Message
	if !n.bodyTemplated && n.Title != "" && dropsTitle(s.URL) {
		msg = n.Title + "\n" + msg
	}
	if n.Click != "" && !n.bodyTemplated {
		msg += "\n" + n.Click
	}
	send := s.send
	if send == nil {
		send = s.route
	}
	if err := send(ctx, s.URL, msg, map[string]string{"title": n.Title}); err != nil {
		// Library errors can quote the URL or the token inside a request URL.
		msg := redact(err.Error(), s.URL)
		if unreached(err) {
			return fmt.Errorf("%w: %s", errUnreached, msg)
		}
		return errors.New(msg)
	}
	s.Out.Touch(s.Name())
	return nil
}

// dropsTitle says whether shoutrrr sends only the message to this URL, without
// an error: these services have no title of their own. Read from the code of
// v0.28.0; look again when a new version adds services.
func dropsTitle(raw string) bool {
	param := func(key string) string {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		for k, v := range u.Query() {
			if strings.EqualFold(k, key) {
				return v[0]
			}
		}
		return ""
	}
	switch ShoutrrrScheme(raw) {
	case "googlechat", "hangouts", "rocketchat", "wecom", "mqtt", "mqtts", "logger":
		return true
	case "generic":
		return param("template") == ""
	case "ifttt":
		v := param("titlevalue")
		return v == "" || v == "0"
	}
	return false
}

func (s *Shoutrrr) route(ctx context.Context, rawURL, message string, params map[string]string) error {
	opts := types.SenderOptions{}
	if s.Out != nil {
		opts.HTTPClient = s.Out.Client
	}
	r, err := shoutrrr.CreateSenderWithOptions(opts, rawURL)
	if err != nil {
		return err
	}
	defer r.Close()
	p := types.Params(params)
	return errors.Join(r.SendContext(ctx, message, &p)...)
}

// ValidateShoutrrrURL checks that raw names a known service and parses.
func ValidateShoutrrrURL(raw string) error {
	r, err := router.New(nil)
	if err != nil {
		return err
	}
	if _, err := r.Locate(raw); err != nil {
		return errors.New(redact(err.Error(), raw))
	}
	return nil
}

// ShoutrrrScheme is the service name of a shoutrrr URL ("telegram", "generic"),
// the only part safe to show.
func ShoutrrrScheme(raw string) string {
	scheme, _, _ := strings.Cut(raw, "://")
	scheme, _, _ = strings.Cut(scheme, "+")
	return strings.ToLower(scheme)
}

// redact removes the URL and its credentials from a library error message.
func redact(msg, raw string) string {
	secrets := []string{raw}
	if u, err := url.Parse(raw); err == nil {
		if u.User != nil {
			secrets = append(secrets, u.User.Username())
			if p, ok := u.User.Password(); ok {
				secrets = append(secrets, p)
			}
		}
		for _, vs := range u.Query() {
			secrets = append(secrets, vs...)
		}
	}
	for _, sec := range secrets {
		if len(sec) >= 4 {
			msg = strings.ReplaceAll(msg, sec, "***")
		}
	}
	return msg
}
