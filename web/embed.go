// Package web embeds the production build of the React control console
// (web/dist) so the single Go binary can serve the UI without external files.
//
// Rebuild the assets with `npm run build` inside web/ before `go build`.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// Dist returns the built frontend files rooted at the dist directory.
func Dist() fs.FS {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
