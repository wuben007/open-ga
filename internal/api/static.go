package api

import (
	"io/fs"
	"path/filepath"
	"strings"
)

// staticFS 由 main 包注入（embed.FS）。
var staticFS fs.FS

// SetStaticFS 注入内嵌前端资源。
func SetStaticFS(f fs.FS) { staticFS = f }

func fsReadFile(f fs.FS, name string) ([]byte, error) {
	return fs.ReadFile(f, filepath.ToSlash(name))
}

func contentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	default:
		return "application/octet-stream"
	}
}
