package farranest

import (
	"embed"
	"io/fs"
)

// The documentation the assistants search (internal/knowledge). The .mdx pages
// and compare/ are left out: they present Farranest, they don't explain it.
//
//go:embed website/src/content/docs/*.md
var docs embed.FS

// Docs returns the pages of the documentation, <page>.md at the root.
func Docs() fs.FS {
	sub, err := fs.Sub(docs, "website/src/content/docs")
	if err != nil {
		panic(err)
	}
	return sub
}
