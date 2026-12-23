package pilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/farravid/farranest/internal/perfiles"
)

// Suggester is the AI's part: names, icons and groups the rules can't find.
// Its answer is only a suggestion; the detectors validate it like a rule's.
type Suggester interface {
	// Suggest gets items keyed by "id" and returns, per id, the fields it
	// suggests: "icon", "group", "why" for services; "name" for devices. An
	// error means the model did not answer.
	Suggest(ctx context.Context, kind string, items []map[string]string) (map[string]map[string]string, error)
}

func (p *Pilot) suggester() Suggester {
	if p.AI == nil || !p.settings().UseAI {
		return nil
	}
	s, _ := p.AI()
	return s
}

// AISuggester asks the inventory agent in its pilot mode
// (internal/agentes: its prompt, its model and its activity).
type AISuggester struct {
	Agents perfiles.Runner
}

func (s AISuggester) Suggest(ctx context.Context, kind string, items []map[string]string) (map[string]map[string]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	data, _ := json.Marshal(items)
	clean := strings.NewReplacer("<<<", "", ">>>", "").Replace(string(data))
	var ask string
	switch kind {
	case "service":
		ask = `For each service, suggest "icon" (one of: ` + strings.Join(iconList(), ", ") + `), "group" (one of: ` + strings.Join(Groups, ", ") + `) and "why" (one short sentence in English).`
	case "device":
		ask = `For each network device, suggest "name": a short English name (40 characters at most) from its maker, like "Shelly plug" or "Sonos speaker". Only when the maker makes it clear.`
	default:
		return nil, errors.New("unknown kind")
	}
	subject := fmt.Sprintf("%d unnamed services", len(items))
	if kind == "device" {
		subject = fmt.Sprintf("%d unnamed devices", len(items))
	}
	var ans map[string]map[string]string
	rep, err := s.Agents.Run(ctx, perfiles.Call{Agent: "inventory", Mode: "pilot", User: ask + "\n<<<data>>>\n" + clean + "\n<<<end>>>",
		Subject: subject, Link: "/agents",
		Outcome: func(out string) (string, error) {
			ans = nil // the answer may come twice
			out = strings.TrimSpace(out)
			if i := strings.IndexByte(out, '{'); i > 0 {
				out = out[i:]
			}
			if i := strings.LastIndexByte(out, '}'); i >= 0 && i < len(out)-1 {
				out = out[:i+1]
			}
			if err := json.Unmarshal([]byte(out), &ans); err != nil {
				return "", errors.New("the AI did not answer valid JSON")
			}
			return fmt.Sprintf("%d suggestions", len(ans)), nil
		}})
	if err != nil && strings.TrimSpace(rep.Text) == "" {
		return nil, err
	}
	return ans, nil
}

func iconList() []string {
	out := make([]string, 0, len(Icons))
	for k := range Icons {
		out = append(out, k)
	}
	return out
}
