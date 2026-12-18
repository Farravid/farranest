package auth

import (
	"encoding/json"
	"errors"
	"slices"
)

// Scopes are the single permission model for web sessions and API keys.
const (
	ScopeRead        = "read"
	ScopeLogs        = "logs"
	ScopeRestart     = "restart"
	ScopeUpdate      = "update"
	ScopeDestructive = "destructive"
	ScopeAdmin       = "admin"
)

var AllScopes = []string{ScopeRead, ScopeLogs, ScopeRestart, ScopeUpdate, ScopeDestructive, ScopeAdmin}

// RoleScopes are the presets applied when a user is created by role.
func RoleScopes(role string) []string {
	if role == "admin" {
		return slices.Clone(AllScopes)
	}
	return []string{ScopeRead}
}

var (
	ErrUnknownScope               = errors.New("unknown_scope")
	ErrNoScopes                   = errors.New("no_scopes")
	ErrRestartDestructiveTogether = errors.New("restart_destructive_together")
)

// NormalizeScopes validates an explicit scope list. restart and destructive
// together need allowBoth: an agent that can restart things should not also be
// able to delete them unless someone decided so on purpose.
func NormalizeScopes(in []string, allowBoth bool) ([]string, error) {
	out := []string{}
	for _, s := range AllScopes {
		if slices.Contains(in, s) {
			out = append(out, s)
		}
	}
	for _, s := range in {
		if !slices.Contains(AllScopes, s) {
			return nil, ErrUnknownScope
		}
	}
	if len(out) == 0 {
		return nil, ErrNoScopes
	}
	if slices.Contains(out, ScopeRestart) && slices.Contains(out, ScopeDestructive) && !allowBoth {
		return nil, ErrRestartDestructiveTogether
	}
	return out, nil
}

func encodeScopes(s []string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func decodeScopes(s string) []string {
	var out []string
	json.Unmarshal([]byte(s), &out)
	if out == nil {
		out = []string{}
	}
	return out
}
