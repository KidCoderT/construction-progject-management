// Package web embeds the built frontend (web/dist, produced by `npm run build`)
// into the server binary.
package web

import (
	"embed"
	"io/fs"
)

// dist always holds at least .gitkeep, so the binary builds before the frontend does.
//
//go:embed all:dist
var dist embed.FS

func FS() fs.FS {
	sub, _ := fs.Sub(dist, "dist")
	return sub
}
