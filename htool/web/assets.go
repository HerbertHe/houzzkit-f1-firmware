// Package web contains the workbench assets embedded in htoold.
package web

import (
	"embed"
	"path"
)

// Files holds the workbench templates and static assets.
//
//go:embed pages/* scripts/* styles/* icons/* skills/*
var Files embed.FS

// StaticPath maps an allowed public asset URL to its embedded location.
func StaticPath(publicPath string) string {
	directory := ""
	switch path.Ext(publicPath) {
	case ".js":
		directory = "scripts"
	case ".css":
		directory = "styles"
	case ".svg":
		directory = "icons"
	}
	return path.Join(directory, path.Base(publicPath))
}
