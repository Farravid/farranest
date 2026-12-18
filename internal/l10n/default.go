package l10n

import (
	"maps"
	"net/http"
	"sync"
)

// es collects the Spanish catalog; each es_*.go file adds its area in init.
var es = map[string]string{}

func register(m map[string]string) {
	for k, v := range m {
		if old, ok := es[k]; ok && old != v {
			panic("l10n: " + k + " has two translations: " + old + " / " + v)
		}
	}
	maps.Copy(es, m)
}

var (
	defOnce sync.Once
	def     *Catalog
)

// Default is the hub's catalog. TestDefaultCatalog guards that it builds.
func Default() *Catalog {
	defOnce.Do(func() {
		c, err := NewCatalog(es)
		if err != nil {
			panic("l10n: " + err.Error())
		}
		def = c
	})
	return def
}

// Translate translates s to lang with the hub's catalog.
func Translate(lang, s string) string { return Default().Translate(lang, s) }

// Middleware translates responses with the hub's catalog.
func Middleware(next http.Handler) http.Handler { return Default().Middleware(next) }
