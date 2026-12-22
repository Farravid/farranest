// Package farranest embeds the compiled web UI (dist/, produced by `npm run build`).
package farranest

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

//go:embed src/styles/tokens.css public/icon.svg
//go:embed src/assets/fonts/atkinson-hyperlegible-next-latin-wght-normal.woff2
//go:embed src/assets/fonts/atkinson-hyperlegible-next-latin-ext-wght-normal.woff2
var statusFiles embed.FS

// StatusAssets are the web UI's files that the public status page reuses
// (internal/statuspage), at their paths in the repository.
func StatusAssets() fs.FS { return statusFiles }

// Dist returns the UI files rooted at dist/.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
