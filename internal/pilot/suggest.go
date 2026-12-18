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
	// suggests: "icon", "group", "why" for services; "name" for devices.
	Suggest(ctx context.Context, kind string, items []map[string]string) (map[string]map[string]string, error)
}

func (p *Pilot) suggester() Suggester {
	if p.AI == nil || !p.settings().UseAI {
		return nil
	}
	s, _ := p.AI()
	return s
}

// AISuggester asks the inventory agent in its «piloto» mode
// (internal/agentes: its prompt, its model and its activity).
type AISuggester struct {
	Agents perfiles.Runner
}

func (s AISuggester) Suggest(ctx context.Context, kind string, items []map[string]string) (map[string]map[string]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	if len(items) > 40 {
		items = items[:40]
	}
	data, _ := json.Marshal(items)
	clean := strings.NewReplacer("<<<", "", ">>>", "").Replace(string(data))
	var ask string
	switch kind {
	case "service":
		ask = `Para cada servicio, sugiere "icon" (uno de: ` + strings.Join(iconList(), ", ") + `), "group" (uno de: ` + strings.Join(Groups, ", ") + `) y "why" (una frase corta en castellano).`
	case "device":
		ask = `Para cada dispositivo de la red, sugiere "name": un nombre corto en castellano (máximo 40 caracteres) a partir de su fabricante, como «Enchufe Shelly» o «Altavoz Sonos». Solo si el fabricante lo deja claro.`
	default:
		return nil, errors.New("tipo desconocido")
	}
	what := map[string]string{"service": "servicios", "device": "dispositivos"}[kind]
	var ans map[string]map[string]string
	_, err := s.Agents.Run(ctx, perfiles.Call{Agent: "inventario", Mode: "piloto", User: ask + "\n<<<datos>>>\n" + clean + "\n<<<fin>>>",
		Subject: fmt.Sprintf("%d %s sin nombre", len(items), what), Link: "/agents",
		Outcome: func(out string) (string, error) {
			out = strings.TrimSpace(out)
			if i := strings.IndexByte(out, '{'); i > 0 {
				out = out[i:]
			}
			if i := strings.LastIndexByte(out, '}'); i >= 0 && i < len(out)-1 {
				out = out[:i+1]
			}
			if err := json.Unmarshal([]byte(out), &ans); err != nil {
				return "", errors.New("la IA no respondió JSON válido")
			}
			return fmt.Sprintf("%d sugerencias", len(ans)), nil
		}})
	if err != nil {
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
