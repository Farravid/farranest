package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ServerStats is what the AI server is doing now, for the chat header: why an
// answer takes long (the model is loading, or busy answering someone else).
// Only RustingStrata publishes it (GET /api/stats); other servers give nil.
type ServerStats struct {
	Model   string `json:"model"`
	Loading bool   `json:"loading"`
	Busy    int    `json:"busy"`  // replies being generated, ours included
	Slots   int    `json:"slots"` // replies it generates at once
	// The last answered request.
	TokensPerSec float64 `json:"tokensPerSec"` // generation speed
	PrefillMs    float64 `json:"prefillMs"`    // reading the prompt, up to the first token
	CachedPct    float64 `json:"cachedPct"`    // prompt reused from the cache
	VRAMUsed     uint64  `json:"vramUsed"`
	VRAMTotal    uint64  `json:"vramTotal"`
	Device       string  `json:"device"`
}

// StatsReader asks the server at base (the OpenAI base URL, «…/v1») and keeps
// the answer a few seconds: every open chat polls it. One that answers 404 is not
// asked again for ten minutes: it may be the proxy, with the server restarting.
type StatsReader struct {
	Client *http.Client

	mu   sync.Mutex
	at   time.Time
	key  string
	last *ServerStats
	// none is the connection whose server answered that it has no stats.
	none [2]string
}

func (r *StatsReader) Get(ctx context.Context, base, apiKey string) *ServerStats {
	base = strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1")
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.none == [2]string{base, apiKey} && time.Since(r.at) < 10*time.Minute {
		return nil
	}
	if r.key == base && time.Since(r.at) < 4*time.Second {
		return r.last
	}
	r.key, r.at, r.last = base, time.Now(), nil
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/stats", nil)
	if err != nil {
		return nil
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := r.Client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		r.none = [2]string{base, apiKey}
	}
	if resp.StatusCode != 200 {
		return nil
	}
	r.last = parseStats(resp.Body)
	return r.last
}

func parseStats(body interface{ Read([]byte) (int, error) }) *ServerStats {
	var raw struct {
		Model   *string   `json:"model"`
		Loading bool      `json:"loading"`
		Busy    int       `json:"busy"`
		Slots   int       `json:"slots"`
		Device  string    `json:"device"`
		VRAM    *[]uint64 `json:"vram"`
		Recent  []struct {
			Cached     int     `json:"cached_tokens"`
			Prompt     int     `json:"prompt_tokens"`
			Completion int     `json:"completion_tokens"`
			PrefillMs  float64 `json:"prefill_ms"`
			DecodeMs   float64 `json:"decode_ms"`
		} `json:"recent"`
	}
	if json.NewDecoder(body).Decode(&raw) != nil || raw.Slots == 0 {
		return nil // not RustingStrata
	}
	s := &ServerStats{Loading: raw.Loading, Busy: raw.Busy, Slots: raw.Slots, Device: raw.Device}
	if raw.Model != nil {
		s.Model = *raw.Model
	}
	if raw.VRAM != nil && len(*raw.VRAM) == 2 {
		s.VRAMUsed, s.VRAMTotal = (*raw.VRAM)[0], (*raw.VRAM)[1]
	}
	if n := len(raw.Recent); n > 0 {
		l := raw.Recent[n-1]
		if l.DecodeMs > 0 && l.Completion > 1 {
			s.TokensPerSec = float64(l.Completion) / (l.DecodeMs / 1000)
		}
		s.PrefillMs = l.PrefillMs
		if l.Prompt > 0 {
			s.CachedPct = 100 * float64(l.Cached) / float64(l.Prompt)
		}
	}
	return s
}
