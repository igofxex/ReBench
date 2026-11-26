package webui

import (
	"embed"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed all:dist
var embeddedDist embed.FS

// FS returns an fs.FS serving the built static frontend from uiDir when
// available (containing index.html), or falls back to the embedded placeholder.
func FS(uiDir string) fs.FS {
	if uiDir != "" {
		if info, err := os.Stat(filepath.Join(uiDir, "index.html")); err == nil && !info.IsDir() {
			return os.DirFS(uiDir)
		}
	}
	sub, err := fs.Sub(embeddedDist, "dist")
	if err != nil {
		return embeddedDist
	}
	return sub
}
