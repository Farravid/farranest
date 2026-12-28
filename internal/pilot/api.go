package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/farravid/farranest/internal/caller"
)

// call runs one API route as Farranest with the given scopes and decodes the
// answer into out. Any status outside 2xx is an error with the API's message.
func (p *Pilot) call(ctx context.Context, scopes []string, method, path string, body any, headers map[string]string, out any) error {
	if p.Doer == nil {
		return errors.New("the pilot has no access to the API")
	}
	st, raw, err := p.Doer.Do(ctx, caller.System(scopes...), method, path, body, headers)
	if err != nil {
		return err
	}
	if st < 200 || st > 299 {
		var e struct {
			Error, Message string
		}
		json.Unmarshal(raw, &e)
		msg := e.Message
		if msg == "" {
			msg = e.Error
		}
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return &apiError{Status: st, Code: e.Error, Msg: msg}
	}
	if out != nil && len(raw) > 0 && string(raw) != "null" {
		return json.Unmarshal(raw, out)
	}
	return nil
}

type apiError struct {
	Status int
	Code   string
	Msg    string
}

func (e *apiError) Error() string { return fmt.Sprintf("the API answered %d: %s", e.Status, e.Msg) }

func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == 404
}

func (p *Pilot) read(ctx context.Context, path string, out any) error {
	return p.call(ctx, []string{"read"}, "GET", path, nil, nil, out)
}

func esc(s string) string { return url.PathEscape(s) }
