package llm

import (
	"runtime"
	"strings"
	"testing"
)

// A deeply nested answer must not be copied once per level.
func TestShortenDeepJSONKeepsMemorySmall(t *testing.T) {
	const depth = 2000
	text := strings.Repeat("[", depth) + `"` + strings.Repeat("a", 100<<10) + `"` + strings.Repeat("]", depth)
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	Wrap("test", text)
	runtime.ReadMemStats(&b)
	if n := b.TotalAlloc - a.TotalAlloc; n > 20<<20 {
		t.Errorf("wrapping took %d MB", n>>20)
	}
}
