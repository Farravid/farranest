package diagrams

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

const (
	MaxHTML = 4 << 20
	MaxIR   = 1 << 20
)

var (
	nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	types  = map[string]bool{"architecture": true, "workflow": true, "sequence": true, "dataflow": true, "lifecycle": true,
		"erd": true, "class": true, "tree": true, "timeline": true, "waterfall": true}
)

// ValidName says whether name can be a diagram's name (and file name).
func ValidName(name string) bool {
	return nameRe.MatchString(name) && !strings.HasSuffix(name, "-story")
}

func validHTML(s string) error {
	switch {
	case len(s) > MaxHTML:
		return fmt.Errorf("the page is larger than %d MB", MaxHTML>>20)
	case !strings.HasPrefix(strings.ToLower(strings.TrimSpace(s[:min(len(s), 64)])), "<!doctype html"):
		return fmt.Errorf("it is not an HTML page")
	case !strings.Contains(s, `<meta name="generator" content="archify`):
		return fmt.Errorf("archify did not generate the page")
	}
	return nil
}

// validIR checks what a model delivered before archify sees it: the type
// the name says, a meta, and for an architecture every component placed and
// every reference landing on a component.
func validIR(ir []byte, typ string) error {
	if len(ir) > MaxIR {
		return fmt.Errorf("the IR is larger than %d MB", MaxIR>>20)
	}
	var v struct {
		Type       string          `json:"diagram_type"`
		Meta       json.RawMessage `json:"meta"`
		Components []struct {
			ID   string    `json:"id"`
			Pos  []float64 `json:"pos"`
			Size []float64 `json:"size"`
		} `json:"components"`
		Boundaries  []struct{ Wraps []string }  `json:"boundaries"`
		Connections []struct{ From, To string } `json:"connections"`
	}
	if err := json.Unmarshal(ir, &v); err != nil {
		return fmt.Errorf("the IR is not JSON: %v", err)
	}
	switch {
	case v.Type != typ:
		return fmt.Errorf("diagram_type is %q and should be %q", v.Type, typ)
	case len(v.Meta) == 0:
		return fmt.Errorf("the IR has no meta")
	case typ == "architecture" && len(v.Components) == 0:
		return fmt.Errorf("the IR has no components")
	}
	if typ != "architecture" {
		return nil
	}
	ids := map[string]bool{}
	for _, c := range v.Components {
		if len(c.Pos) != 2 || len(c.Size) != 2 {
			return fmt.Errorf("component %q has no pos and size", c.ID)
		}
		ids[c.ID] = true
	}
	for _, b := range v.Boundaries {
		for _, w := range b.Wraps {
			if !ids[w] {
				return fmt.Errorf("a frame wraps %q, which does not exist", w)
			}
		}
	}
	for _, k := range v.Connections {
		if !ids[k.From] || !ids[k.To] {
			return fmt.Errorf("a connection goes from %q to %q and one of them does not exist", k.From, k.To)
		}
	}
	return nil
}

// Dangling lists links of nodes (href, drilldowns, meta.parentHref) to a
// page that is not one of the diagrams: inside the map they would be a 404.
func Dangling(ds map[string]Diagram) []string {
	var out []string
	for name, d := range ds {
		var doc any
		if json.Unmarshal([]byte(d.IR), &doc) != nil {
			continue
		}
		var walk func(v any)
		walk = func(v any) {
			switch t := v.(type) {
			case map[string]any:
				for _, k := range []string{"href", "parentHref"} {
					if h, ok := t[k].(string); ok && h != "" {
						if _, ok := ds[linkTarget(h)]; !ok {
							out = append(out, fmt.Sprintf("link in %s to %q, which is not a diagram", name, h))
						}
					}
				}
				for _, c := range t {
					walk(c)
				}
			case []any:
				for _, c := range t {
					walk(c)
				}
			}
		}
		walk(doc)
	}
	return out
}

// linkTarget is the diagram a node's link points to.
func linkTarget(h string) string {
	return strings.TrimSuffix(strings.SplitN(strings.SplitN(h, "#", 2)[0], "?", 2)[0], ".html")
}

// unlink is the IR without the links to diagrams that are not in ds, or nil
// when it has none.
func unlink(ir string, ds map[string]Diagram) []byte {
	var doc any
	if json.Unmarshal([]byte(ir), &doc) != nil {
		return nil
	}
	cut := false
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for _, k := range []string{"href", "parentHref"} {
				if h, ok := t[k].(string); ok && h != "" {
					if _, ok := ds[linkTarget(h)]; !ok {
						delete(t, k)
						cut = true
					}
				}
			}
			for _, c := range t {
				walk(c)
			}
		case []any:
			for _, c := range t {
				walk(c)
			}
		}
	}
	walk(doc)
	if !cut {
		return nil
	}
	out, _ := json.Marshal(doc)
	return out
}
