// Package caller is who is acting: a person, an API key or Farranest itself. The
// HTTP layer, MCP and runbooks share it so every path checks the same scopes
// and writes the same audit actor (ARCHITECTURE.md, single-door principle).
package caller

import (
	"context"
	"encoding/json"
	"slices"
)

type Caller struct {
	Kind   string   // user | apikey | system | agent
	Name   string   // username, key name or "system"
	Actor  string   // audit actor: "sam", "key:hermes", "system"
	Scopes []string // read, logs, restart, update, destructive, admin
	UserID int64
	KeyID  int64
	// SessionID is the web session a person acts from (0: none, or a proxy signs them in).
	SessionID int64
	// Via is how a person acts when it isn't the web directly: "chat" for the
	// in-panel AI chat (the audit shows «sam (chat IA)»).
	Via string
	// Conv is the conversation, when Via is "chat".
	Conv int64
	// Unasked: the assistant acts for the person without having asked them, so
	// it does not count as their approval.
	Unasked bool
	// Approved: a person approved this request of a key, so what it does step by
	// step doesn't ask again for touching something marked as hands off.
	Approved bool
}

func (c Caller) Has(scope string) bool { return slices.Contains(c.Scopes, scope) }

// System is Farranest acting on its own (automatic runbooks, incorporation).
func System(scopes ...string) Caller {
	return Caller{Kind: "system", Name: "system", Actor: "system", Scopes: scopes}
}

// Agent is one of Farranest's AI agents reading through MCP (internal/agentes):
// Farranest itself, with only the scopes of its tools. Its actions never go
// through it but through the pilot's gate.
func Agent(name string, scopes ...string) Caller {
	return Caller{Kind: "agent", Name: name, Actor: "agent:" + name, Scopes: scopes}
}

// Doer runs one API route in-process as c, through the same scope checks,
// audit, idempotency and approvals as an HTTP request. It is the only way MCP
// and runbooks act on the system.
type Doer interface {
	Do(ctx context.Context, c Caller, method, path string, body any, headers map[string]string) (status int, resp json.RawMessage, err error)
}
