package agent

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/farravid/farranest/internal/agentproto"
)

// State is what the agent keeps between runs: its own key and the hub's
// pinned key. Written with mode 0600.
type State struct {
	Seed     []byte `json:"seed"`
	HubKey   string `json:"hubKey,omitempty"`
	Enrolled bool   `json:"enrolled"`
}

func statePath(dir string) string { return filepath.Join(dir, "identity.json") }

func LoadState(dir string) (*State, error) {
	b, err := os.ReadFile(statePath(dir))
	if errors.Is(err, os.ErrNotExist) {
		st := &State{Seed: make([]byte, ed25519.SeedSize)}
		if _, err := rand.Read(st.Seed); err != nil {
			return nil, err
		}
		return st, st.Save(dir)
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil || len(st.Seed) != ed25519.SeedSize {
		return nil, errors.New("estado del agente dañado: " + statePath(dir))
	}
	return &st, nil
}

func (s *State) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	tmp := statePath(dir) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, statePath(dir))
}

func (s *State) Key() ed25519.PrivateKey { return ed25519.NewKeyFromSeed(s.Seed) }

func (s *State) Fingerprint() string {
	return agentproto.Fingerprint(s.Key().Public().(ed25519.PublicKey))
}
