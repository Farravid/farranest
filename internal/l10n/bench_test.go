package l10n

import (
	"fmt"
	"testing"
)

// A miss walks every entry: it bounds what an uncached string costs.
func BenchmarkTranslateMiss(b *testing.B) {
	c := Default()
	for i := 0; i < b.N; i++ {
		c.translate(ES, fmt.Sprintf("grafana/grafana-oss:11.%d some container data", i%7), 0)
	}
}
