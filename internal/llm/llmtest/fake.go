// Package llmtest has a fake llm.Provider for the tests of the packages
// that use one. It lives apart so it never goes into the binary.
package llmtest

import (
	"context"
	"errors"
	"sync"

	"github.com/farravid/farranest/internal/llm"
)

// Fake answers each Stream with the next of Replies and keeps the requests
// it got. With no reply left it fails.
type Fake struct {
	Replies []llm.Msg

	mu   sync.Mutex
	reqs []llm.Request
}

func (f *Fake) Stream(ctx context.Context, r llm.Request, onText func(string)) (llm.Msg, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, r)
	if len(f.Replies) == 0 {
		return llm.Msg{}, errors.New("llmtest: no reply left")
	}
	m := f.Replies[0]
	f.Replies = f.Replies[1:]
	if m.Role == "" {
		m.Role = "assistant"
	}
	if onText != nil && m.Text != "" {
		onText(m.Text)
	}
	return m, nil
}

// Requests are the requests Stream got, in order.
func (f *Fake) Requests() []llm.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llm.Request(nil), f.reqs...)
}
