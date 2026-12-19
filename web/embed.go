// Package web holds the built UI that is embedded in the server binary.
package web

import (
	"embed"
	"io/fs"
)

// Vite builds into dist/app, which is not committed. dist/placeholder is, so
// the Go packages compile and test without a UI build.
//
//go:embed all:dist
var dist embed.FS

// UI returns the built UI, or a placeholder page if it was not built.
func UI() fs.FS {
	for _, dir := range []string{"dist/app", "dist/placeholder"} {
		sub, err := fs.Sub(dist, dir)
		if err != nil {
			continue
		}
		if _, err := fs.Stat(sub, "index.html"); err == nil {
			return sub
		}
	}
	panic("web: no index.html embedded")
}
