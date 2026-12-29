package perfiles

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/farravid/farranest/internal/llm"
	"github.com/farravid/farranest/internal/settings"
)

// Model is the connection of Settings › AI an agent chose instead of the
// default one, and maybe another model on it. It holds no server and no
// key: those are the connection's.
type Model struct {
	Conn  string `json:"connection"`
	Model string `json:"model,omitempty"` // "": the connection's model
}

// ClaudeCode is the provider that runs the Claude Code CLI with the
// person's subscription (internal/llm, claudecode.go). Its key is the
// token of `claude setup-token`, not an API key, and it has no base URL.
const ClaudeCode = llm.ClaudeCode

// Dest is the server a provider and base URL point to: an empty base URL
// means the provider's own API.
func Dest(provider, baseURL string) string {
	if baseURL == "" && (provider == "anthropic" || provider == ClaudeCode) {
		return "https://api.anthropic.com"
	}
	return baseURL
}

// KeyFits: a key saved for one server may go to another. Same server, and a
// subscription token never goes where an API key does, or the other way
// round (both go to api.anthropic.com).
func KeyFits(fromProvider, fromDest, toProvider, toDest string) bool {
	return (fromProvider == ClaudeCode) == (toProvider == ClaudeCode) && SameServer(fromDest, toDest)
}

// SameServer: a and b are the same scheme, host and port (http and https
// differ: the key would travel in clear).
func SameServer(a, b string) bool {
	o := func(raw string) string {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" {
			return strings.ToLower(strings.TrimSpace(raw))
		}
		return strings.ToLower(u.Scheme + "://" + u.Host)
	}
	return o(a) == o(b)
}

// Version is one saved state of an agent. Version 0 is the original.
type Version struct {
	Agent    string `json:"agent"`
	Version  int    `json:"version"`
	Criteria string `json:"criteria"` // "" = the original
	Model    *Model `json:"model"`    // nil = the default connection
	Autonomy string `json:"autonomy"` // before 3 dic 2026; no longer read (AutonomyOf)
	// Budget is the tokens a month the agent may spend on a paid model
	// (Anthropic, or a server outside home); 0: no limit.
	Budget int       `json:"budget"`
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	Note   string    `json:"note"`
}

var (
	ErrUnknown   = errors.New("no agent has that id")
	ErrNoVersion = errors.New("that agent has no such version")
)

// MaxCriteria is the longest criteria a person can save.
const MaxCriteria = 32 << 10

// ErrInvalid is a change that can't be saved; Msg is for a person.
type ErrInvalid struct{ Msg string }

func (e ErrInvalid) Error() string { return e.Msg }

// MaxBudget is the largest monthly budget, in tokens.
const MaxBudget = 1_000_000_000

// Check validates the instructions, an autonomy and a budget before saving them.
func Check(criteria string, autonomy string, budget int) error {
	if len(criteria) > MaxCriteria {
		return ErrInvalid{"The instructions can't exceed 32 KB"}
	}
	if budget < 0 || budget > MaxBudget {
		return ErrInvalid{"The budget goes from 0 (no limit) to a billion tokens a month"}
	}
	if autonomy != AutonomyAsk && autonomy != AutonomyAuto && autonomy != AutonomyNever {
		return ErrInvalid{"Autonomy must be \"auto\", \"ask\" or \"never\""}
	}
	return nil
}

// CheckModel validates an agent's choice against the connections.
func CheckModel(ai settings.AI, m *Model) error {
	if m == nil {
		return nil
	}
	c, ok := ai.Conn(m.Conn)
	if !ok {
		return ErrInvalid{"No AI connection has that id (they are in Settings › AI)"}
	}
	if m.Model != "" {
		return checkModelName(c.Provider, m.Model)
	}
	return nil
}

// CheckConn validates a connection of Settings › AI.
func CheckConn(c settings.AIConn) error {
	if strings.TrimSpace(c.Name) == "" || len(c.Name) > 60 {
		return ErrInvalid{"The connection needs a name (up to 60 characters)"}
	}
	if c.Provider != llm.OpenAI && c.Provider != llm.Anthropic && c.Provider != ClaudeCode {
		return ErrInvalid{"The provider must be openai (OpenAI-compatible), anthropic or claude-code"}
	}
	if err := checkModelName(c.Provider, c.Model); err != nil {
		return err
	}
	switch {
	case c.Provider == ClaudeCode && c.BaseURL != "":
		return ErrInvalid{"Claude Code takes no base URL"}
	case c.BaseURL == "" && c.Provider == "openai":
		return ErrInvalid{"The server's base URL is missing"}
	case c.BaseURL != "":
		u, err := url.Parse(c.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return ErrInvalid{"The base URL must start with http:// or https://"}
		}
	}
	return nil
}

func checkModelName(provider, model string) error {
	if strings.TrimSpace(model) == "" {
		return ErrInvalid{"The model name is missing"}
	}
	// Claude Code's model goes to the CLI as an argument.
	if provider == ClaudeCode && (strings.HasPrefix(model, "-") || strings.ContainsAny(model, " \t\n")) {
		return ErrInvalid{"Claude Code's model is an alias (sonnet, opus, haiku) or a full name"}
	}
	return nil
}

// Store keeps the versions of the agents' profiles (agent_versions) and their
// settings (settings.go), the current ones in memory (every AI call asks for
// them), and their activity (activity.go). A nil Store is the originals and records nothing.
type Store struct {
	DB  *sql.DB
	Now func() time.Time
	// Lang is the language of Settings ("en" or "es"); nil: no language
	// line is added to the prompts.
	Lang func() string

	mu     sync.RWMutex
	cur    map[string]Version
	set    map[string]Settings
	pruned time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

const versionCols = `agent,version,criteria,model,autonomy,by,at,note,budget`

// Load reads the newest version of every agent and its settings.
func (s *Store) Load(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+versionCols+` FROM agent_versions a
		WHERE version=(SELECT max(version) FROM agent_versions b WHERE b.agent=a.agent)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	cur := map[string]Version{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return err
		}
		cur[v.Agent] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}
	set, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.cur, s.set = cur, set
	s.mu.Unlock()
	return nil
}

func scan(row interface{ Scan(...any) error }) (Version, error) {
	var v Version
	var model string
	var at int64
	if err := row.Scan(&v.Agent, &v.Version, &v.Criteria, &model, &v.Autonomy, &v.By, &at, &v.Note, &v.Budget); err != nil {
		return v, err
	}
	if v.Agent == "assistant" {
		v.Budget = 0 // one saved before: the chat has a limit per message instead
	}
	v.At = time.UnixMilli(at)
	if model != "" {
		v.Model = &Model{}
		if err := json.Unmarshal([]byte(model), v.Model); err != nil {
			return v, err
		}
	}
	return v, nil
}

// Current is the version in use (Version 0: the original).
func (s *Store) Current(id string) Version {
	if s == nil {
		return Version{Agent: id, Autonomy: AutonomyAsk}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v, ok := s.cur[id]; ok {
		return v
	}
	return Version{Agent: id, Autonomy: AutonomyAsk}
}

// System is the prompt in use for a mode of an agent.
func (s *Store) System(agent, mode string) string {
	p := mustGet(agent).Prompt(s.Current(agent).Criteria, mode)
	// The assistant answers in the language the person writes in: its contract.
	if s == nil || s.Lang == nil || agent == "assistant" {
		return p
	}
	if s.Lang() == "es" {
		return p + "\n\nWrite your answer in Spanish."
	}
	return p + "\n\nWrite your answer in English."
}

// Model is the agent's choice of connection, nil when it uses the default.
func (s *Store) Model(id string) *Model {
	if m := s.Current(id).Model; m != nil {
		c := *m
		return &c
	}
	return nil
}

// Versions lists the saved versions, newest first.
func (s *Store) Versions(ctx context.Context, id string) ([]Version, error) {
	if _, ok := Get(id); !ok {
		return nil, ErrUnknown
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+versionCols+` FROM agent_versions WHERE agent=? ORDER BY version DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Version{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Version reads one saved version; 0 is the original.
func (s *Store) Version(ctx context.Context, id string, n int) (Version, error) {
	if _, ok := Get(id); !ok {
		return Version{}, ErrUnknown
	}
	if n == 0 {
		return Version{Agent: id, Autonomy: AutonomyAsk, By: "Farranest"}, nil
	}
	v, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+versionCols+` FROM agent_versions WHERE agent=? AND version=?`, id, n))
	if errors.Is(err, sql.ErrNoRows) {
		return Version{}, ErrNoVersion
	}
	return v, err
}

// Save stores a new version with these instructions ("" or the original's text:
// the original), model (nil: the default connection), autonomy ("":
// ask; kept, not read) and budget. It doesn't validate: Check and
// CheckModel.
func (s *Store) Save(ctx context.Context, id, criteria string, m *Model, autonomy string, budget int, by, note string) (Version, error) {
	p, ok := Get(id)
	if !ok {
		return Version{}, ErrUnknown
	}
	criteria = strings.TrimSpace(criteria)
	if criteria == p.Criteria {
		criteria = "" // keeps following the binary's original when it changes
	}
	model := ""
	if m != nil {
		b, _ := json.Marshal(m)
		model = string(b)
	}
	if autonomy == "" {
		autonomy = AutonomyAsk
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Version{}, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(version),0)+1 FROM agent_versions WHERE agent=?`, id).Scan(&n); err != nil {
		return Version{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_versions(`+versionCols+`) VALUES(?,?,?,?,?,?,?,?,?)`,
		id, n, criteria, model, autonomy, by, now.UnixMilli(), note, budget); err != nil {
		return Version{}, err
	}
	if err := tx.Commit(); err != nil {
		return Version{}, err
	}
	v := Version{Agent: id, Version: n, Criteria: criteria, Autonomy: autonomy, Budget: budget, By: by, At: time.UnixMilli(now.UnixMilli()), Note: note}
	if m != nil {
		c := *m
		v.Model = &c
	}
	if s.cur == nil {
		s.cur = map[string]Version{}
	}
	s.cur[id] = v
	return v, nil
}

// Endpoint is the AI an agent calls. Key is sealed.
type Endpoint struct {
	Enabled bool // Settings › AI is on: the switch is for every agent
	// Conn is the connection's id ("": there is none); Default, that the
	// agent follows the default connection.
	Conn, ConnName           string
	Default                  bool
	Provider, BaseURL, Model string
	Key                      string
}

// Conn is a connection as an endpoint.
func Conn(enabled bool, c settings.AIConn) Endpoint {
	return Endpoint{Enabled: enabled, Conn: c.ID, ConnName: c.Name, Provider: c.Provider, BaseURL: c.BaseURL, Model: c.Model, Key: c.Key}
}

// Resolve is the endpoint of an agent's choice m (nil: the default
// connection). A connection that no longer exists is the default.
func Resolve(ai settings.AI, m *Model) Endpoint {
	if m != nil {
		if c, ok := ai.Conn(m.Conn); ok {
			e := Conn(ai.Enabled, c)
			if m.Model != "" {
				e.Model = m.Model
			}
			return e
		}
	}
	c, _ := ai.Conn(ai.Default)
	e := Conn(ai.Enabled, c)
	e.Default = true
	return e
}

// Endpoint is what agent id calls, given Settings › AI.
func (s *Store) Endpoint(id string, ai settings.AI) Endpoint { return Resolve(ai, s.Model(id)) }

// Using lists the agents whose current version chose connection id.
func (s *Store) Using(id string) []Profile {
	var out []Profile
	for _, p := range All {
		if m := s.Model(p.ID); m != nil && m.Conn == id {
			out = append(out, p)
		}
	}
	return out
}
