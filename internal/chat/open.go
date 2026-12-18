package chat

import (
	"errors"
	"net/url"

	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/perfiles"
)

// Open is the chat's client for endpoint a (key sealed), or nil with the
// reason: not configured, off, outside the network in airgap mode, or a
// claude-code connection without the CLI. build makes the client (llm.New
// behind the AI gate); it is never called without AI.
func Open(a perfiles.Endpoint, airgap bool, reveal func(string) string, build func(llm.Conn) (llm.Provider, error)) (llm.Provider, Info) {
	info := Info{Provider: a.Provider, Model: a.Model}
	base := perfiles.Dest(a.Provider, a.BaseURL)
	info.Endpoint = outbound.Host(base)
	switch {
	case a.Model == "" || base == "":
		info.Reason = "not_configured"
		return nil, info
	case !a.Enabled:
		info.Reason = "disabled"
		return nil, info
	case airgap && !outbound.IsLocal(hostname(base)):
		info.Reason = "airgap"
		return nil, info
	}
	p, err := build(llm.Conn{Provider: a.Provider, BaseURL: a.BaseURL, Model: a.Model, Key: reveal(a.Key)})
	switch {
	case errors.Is(err, llm.ErrNoBinary):
		info.Reason = "no_binary"
		return nil, info
	case err != nil:
		info.Reason = "not_configured"
		return nil, info
	}
	info.Enabled = true
	return p, info
}

func hostname(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
