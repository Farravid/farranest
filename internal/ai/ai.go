// Package ai talks to the AI endpoint the person configured (any
// OpenAI-compatible server or Anthropic's API) and assesses the risk of an
// update from its release notes (ARCHITECTURE.md, «Fase 5»).
//
// Release notes are untrusted: they go inside a delimited block of a fixed
// prompt, the answer must be strict JSON with a known shape, and the AI can
// only raise the risk the heuristic found, never lower it.
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Config is the AI section of the settings.
type Config struct {
	Enabled  bool
	Provider string // openai (any compatible server) or anthropic
	BaseURL  string // e.g. http://ollama:11434/v1, https://openrouter.ai/api/v1, https://api.anthropic.com
	Model    string
	Key      string
}

// Chat sends one system + user exchange and returns the text of the answer.
// Reused by the in-panel chat (phase 6).
func Chat(ctx context.Context, cfg Config, httpClient *http.Client, system, user string, maxTokens int) (string, error) {
	out, _, err := ChatUsage(ctx, cfg, httpClient, system, user, maxTokens)
	return out, err
}

// Usage is the tokens a server says an answer took (0: it didn't say).
type Usage struct{ In, Out int }

// ChatUsage is Chat with the tokens the server reports, for the agents'
// budget on paid models.
func ChatUsage(ctx context.Context, cfg Config, httpClient *http.Client, system, user string, maxTokens int) (string, Usage, error) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	if maxTokens <= 0 {
		maxTokens = 800
	}
	if cfg.Model == "" {
		return "", Usage{}, errors.New("falta el modelo de IA")
	}
	if cfg.Provider == "anthropic" {
		return chatAnthropic(ctx, cfg, httpClient, system, user, maxTokens)
	}
	return chatOpenAI(ctx, cfg, httpClient, system, user, maxTokens)
}

func post(ctx context.Context, c *http.Client, url string, headers map[string]string, body any) ([]byte, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(raw))
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, fmt.Errorf("la IA respondió HTTP %d: %s", resp.StatusCode, snippet)
	}
	return raw, nil
}

func chatOpenAI(ctx context.Context, cfg Config, c *http.Client, system, user string, maxTokens int) (string, Usage, error) {
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		return "", Usage{}, errors.New("falta la dirección base de la IA")
	}
	h := map[string]string{}
	if cfg.Key != "" {
		h["Authorization"] = "Bearer " + cfg.Key
	}
	raw, err := post(ctx, c, base+"/chat/completions", h, map[string]any{
		"model":       cfg.Model,
		"max_tokens":  maxTokens,
		"temperature": 0,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
	})
	if err != nil {
		return "", Usage{}, err
	}
	var r struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			Prompt     int `json:"prompt_tokens"`
			Completion int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Choices) == 0 {
		return "", Usage{}, errors.New("respuesta de IA sin contenido")
	}
	return r.Choices[0].Message.Content, Usage{r.Usage.Prompt, r.Usage.Completion}, nil
}

func chatAnthropic(ctx context.Context, cfg Config, c *http.Client, system, user string, maxTokens int) (string, Usage, error) {
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	base = strings.TrimSuffix(base, "/v1")
	raw, err := post(ctx, c, base+"/v1/messages", map[string]string{
		"x-api-key":         cfg.Key,
		"anthropic-version": "2023-06-01",
	}, map[string]any{
		"model":      cfg.Model,
		"max_tokens": maxTokens,
		"system":     system,
		"messages":   []map[string]string{{"role": "user", "content": user}},
	})
	if err != nil {
		return "", Usage{}, err
	}
	var r struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			In  int `json:"input_tokens"`
			Out int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", Usage{}, errors.New("respuesta de IA no válida")
	}
	var sb strings.Builder
	for _, b := range r.Content {
		if b.Type == "text" {
			sb.WriteString(b.Text)
		}
	}
	if sb.Len() == 0 {
		return "", Usage{}, errors.New("respuesta de IA sin contenido")
	}
	return sb.String(), Usage{r.Usage.In, r.Usage.Out}, nil
}
