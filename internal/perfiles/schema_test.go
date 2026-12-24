package perfiles

import (
	"strings"
	"testing"
)

// A schema asks for what its contract does: no key or fixed word of its own.
func TestSchemasFollowTheContract(t *testing.T) {
	var check func(key, contract string, schema map[string]any)
	check = func(key, contract string, schema map[string]any) {
		props, _ := schema["properties"].(map[string]any)
		for name, p := range props {
			if !strings.Contains(contract, `"`+name+`"`) {
				t.Errorf("%s: the contract has no %q", key, name)
			}
			check(key+"."+name, contract, p.(map[string]any))
		}
		if item, ok := schema["items"].(map[string]any); ok {
			check(key, contract, item)
		}
		words, _ := schema["enum"].([]string)
		for _, w := range words {
			if !strings.Contains(contract, `"`+w) && !strings.Contains(contract, w+`"`) && !strings.Contains(contract, "|"+w+"|") {
				t.Errorf("%s: the contract has no %q", key, w)
			}
		}
	}
	for _, p := range All {
		for _, m := range p.Modes {
			fixed := p.ID == "updates" || p.ID == "watchdog" || p.ID == "review"
			if (m.Schema != nil) != fixed {
				t.Errorf("%s/%s: schema %v", p.ID, m.ID, m.Schema != nil)
			}
			check(p.ID+"/"+m.ID, m.Contract, m.Schema)
		}
	}
}
