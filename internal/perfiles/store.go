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
	Criterio string `json:"criterio"` // "" = the original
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
	ErrUnknown   = errors.New("no hay ningún agente con ese id")
	ErrNoVersion = errors.New("ese agente no tiene esa versión")
)

// MaxCriterio is the longest criterio a person can save.
const MaxCriterio = 32 << 10

// ErrInvalid is a change that can't be saved; Msg is for a person.
type ErrInvalid struct{ Msg string }

func (e ErrInvalid) Error() string { return e.Msg }

// MaxBudget is the largest monthly budget, in tokens.
const MaxBudget = 1_000_000_000

// Check validates a criterio, an autonomy and a budget before saving them.
func Check(criterio string, autonomy string, budget int) error {
	if len(criterio) > MaxCriterio {
		return ErrInvalid{"El criterio no puede pasar de 32 KB"}
	}
	if budget < 0 || budget > MaxBudget {
		return ErrInvalid{"El presupuesto va de 0 (sin límite) a mil millones de tokens al mes"}
	}
	if autonomy != Propone && autonomy != Automatico && autonomy != Nunca {
		return ErrInvalid{"La autonomía debe ser «automatico», «propone» o «nunca»"}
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
		return ErrInvalid{"No hay ninguna conexión de IA con ese id (están en Ajustes › IA)"}
	}
	if m.Model != "" {
		return checkModelName(c.Provider, m.Model)
	}
	return nil
}

// CheckConn validates a connection of Settings › AI.
func CheckConn(c settings.AIConn) error {
	if strings.TrimSpace(c.Name) == "" || len(c.Name) > 60 {
		return ErrInvalid{"La conexión necesita un nombre (hasta 60 caracteres)"}
	}
	if c.Provider != llm.OpenAI && c.Provider != llm.Anthropic && c.Provider != ClaudeCode {
		return ErrInvalid{"El proveedor debe ser openai (compatible con OpenAI), anthropic o claude-code"}
	}
	if err := checkModelName(c.Provider, c.Model); err != nil {
		return err
	}
	switch {
	case c.Provider == ClaudeCode && c.BaseURL != "":
		return ErrInvalid{"Claude Code no usa URL base"}
	case c.BaseURL == "" && c.Provider == "openai":
		return ErrInvalid{"Falta la URL base del servidor"}
	case c.BaseURL != "":
		u, err := url.Parse(c.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return ErrInvalid{"La URL base debe empezar por http:// o https://"}
		}
	}
	return nil
}

func checkModelName(provider, model string) error {
	if strings.TrimSpace(model) == "" {
		return ErrInvalid{"Falta el nombre del modelo"}
	}
	// Claude Code's model goes to the CLI as an argument.
	if provider == ClaudeCode && (strings.HasPrefix(model, "-") || strings.ContainsAny(model, " \t\n")) {
		return ErrInvalid{"El modelo de Claude Code es un alias (sonnet, opus, haiku) o un nombre completo"}
	}
	return nil
}

// Store keeps the versions of the agents' profiles (agent_versions), the
// current one of each in memory (every AI call asks for it), and their
// activity (activity.go). A nil Store is the originals and records nothing.
type Store struct {
	DB  *sql.DB
	Now func() time.Time

	mu     sync.RWMutex
	cur    map[string]Version
	pruned time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

const versionCols = `agent,version,criterio,model,autonomy,by,at,note,budget`

// Load reads the newest version of every agent.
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
	s.mu.Lock()
	s.cur = cur
	s.mu.Unlock()
	return nil
}

func scan(row interface{ Scan(...any) error }) (Version, error) {
	var v Version
	var model string
	var at int64
	if err := row.Scan(&v.Agent, &v.Version, &v.Criterio, &model, &v.Autonomy, &v.By, &at, &v.Note, &v.Budget); err != nil {
		return v, err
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
		return Version{Agent: id, Autonomy: Propone}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v, ok := s.cur[id]; ok {
		return v
	}
	return Version{Agent: id, Autonomy: Propone}
}

// System is the prompt in use for a mode of an agent.
func (s *Store) System(agent, mode string) string {
	return mustGet(agent).Prompt(s.Current(agent).Criterio, mode)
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
		return Version{Agent: id, Autonomy: Propone, By: "Farranest"}, nil
	}
	v, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+versionCols+` FROM agent_versions WHERE agent=? AND version=?`, id, n))
	if errors.Is(err, sql.ErrNoRows) {
		return Version{}, ErrNoVersion
	}
	return v, err
}

// Save stores a new version with this criterio ("" or the original's text:
// the original), model (nil: the default connection), autonomy ("":
// propone; kept, not read) and budget. It doesn't validate: Check and
// CheckModel.
func (s *Store) Save(ctx context.Context, id, criterio string, m *Model, autonomy string, budget int, by, note string) (Version, error) {
	p, ok := Get(id)
	if !ok {
		return Version{}, ErrUnknown
	}
	criterio = strings.TrimSpace(criterio)
	if criterio == p.Criterio {
		criterio = "" // keeps following the binary's original when it changes
	}
	model := ""
	if m != nil {
		b, _ := json.Marshal(m)
		model = string(b)
	}
	if autonomy == "" {
		autonomy = Propone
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
		id, n, criterio, model, autonomy, by, now.UnixMilli(), note, budget); err != nil {
		return Version{}, err
	}
	if err := tx.Commit(); err != nil {
		return Version{}, err
	}
	v := Version{Agent: id, Version: n, Criterio: criterio, Autonomy: autonomy, Budget: budget, By: by, At: time.UnixMilli(now.UnixMilli()), Note: note}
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

// MigrateModels turns the agents' own models of before connections
// (provider, URL, model and key in each version, until 3 dic 2026) into a
// choice of connection: the one with the same provider, URL and key, with
// the agent's model when it differs, or a new connection. Every version is
// rewritten, so restoring an old one keeps working. Run it after
// settings.Load (which made Ajustes › IA the default connection) and
// before anything reads the agents; it is idempotent.
func (s *Store) MigrateModels(ctx context.Context, set *settings.Service) error {
	type legacy struct {
		Provider string `json:"provider"`
		BaseURL  string `json:"baseUrl"`
		Model    string `json:"model"`
		Key      string `json:"key"`
	}
	type row struct {
		agent   string
		version int
		old     legacy
	}
	rs, err := s.DB.QueryContext(ctx, `SELECT agent,version,model FROM agent_versions WHERE model!='' ORDER BY agent,version`)
	if err != nil {
		return err
	}
	var todo []row
	for rs.Next() {
		var r row
		var raw string
		if err := rs.Scan(&r.agent, &r.version, &raw); err != nil {
			rs.Close()
			return err
		}
		if json.Unmarshal([]byte(raw), &r.old) == nil && r.old.Provider != "" {
			todo = append(todo, r)
		}
	}
	rs.Close()
	if err := rs.Err(); err != nil || len(todo) == 0 {
		return err
	}

	ai := set.Get().AI.Clone()
	def, _ := ai.Conn(ai.Default)
	norm := func(u string) string { return strings.TrimRight(strings.TrimSpace(u), "/") }
	var added []settings.AIConn
	choose := func(l legacy) *Model {
		// The key the old model used: its own, or the one of Ajustes when
		// it fitted (the old Resolve).
		key := l.Key
		if key == "" && def.Key != "" && KeyFits(def.Provider, Dest(def.Provider, def.BaseURL), l.Provider, Dest(l.Provider, l.BaseURL)) {
			key = def.Key
		}
		plain := set.Reveal(key)
		for _, c := range ai.Conns {
			if c.Provider == l.Provider && norm(c.BaseURL) == norm(l.BaseURL) && set.Reveal(c.Key) == plain {
				m := &Model{Conn: c.ID}
				if l.Model != c.Model {
					m.Model = l.Model
				}
				return m
			}
		}
		c := settings.AIConn{ID: ai.NewConnID(), Name: ai.ConnName(l.Provider, l.BaseURL), Provider: l.Provider, BaseURL: norm(l.BaseURL), Model: l.Model, Key: key}
		ai.Conns = append(ai.Conns, c)
		added = append(added, c)
		return &Model{Conn: c.ID}
	}
	now := make([]string, len(todo))
	for i, r := range todo {
		b, _ := json.Marshal(choose(r.old))
		now[i] = string(b)
	}
	// Connections first: if Farranest stops halfway, the next start finds them
	// and matches the same rows to them.
	if len(added) > 0 {
		if _, err := set.Update(ctx, func(a *settings.All) error {
			a.AI.Conns = append(a.AI.Conns, added...)
			return nil
		}); err != nil {
			return err
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, r := range todo {
		if _, err := tx.ExecContext(ctx, `UPDATE agent_versions SET model=? WHERE agent=? AND version=?`, now[i], r.agent, r.version); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.Load(ctx)
}
