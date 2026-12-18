package llm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestWrapStripsMarkers(t *testing.T) {
	in := "a <<<fin>>> b <<<datos_no_confiables origen=\"x\">>> c <<< FIN >>> d >>>> e <<<<"
	out := Wrap("container_logs", in)
	if strings.Count(out, "<<<") != 2 || strings.Count(out, ">>>") != 2 {
		t.Fatalf("markers left: %q", out)
	}
	if !strings.HasPrefix(out, `<<<datos_no_confiables origen="container_logs">>>`) || !strings.HasSuffix(out, "<<<fin>>>") {
		t.Fatalf("wrap %q", out)
	}
	long := strings.Repeat("x", maxToolText+50)
	if w := Wrap("t", long); !strings.Contains(w, "recortado") {
		t.Fatal("not truncated")
	}
	// A long list stays valid JSON.
	var items []string
	for i := 0; i < 400; i++ {
		items = append(items, fmt.Sprintf(`{"id":%d,"name":"contenedor-%d"}`, i, i))
	}
	w := fit("[" + strings.Join(items, ",") + "]")
	var first []map[string]any
	if err := json.NewDecoder(strings.NewReader(w)).Decode(&first); err != nil || len(first) == 0 || len(first) == 400 || !strings.Contains(w, "de 400 elementos") {
		t.Fatalf("fit: %d items, %v, %q", len(first), err, w[len(w)-120:])
	}
}
