// Package web 内嵌前端静态资源，供 //go:embed 使用。
package web

import "embed"

// FS 包含 dist/ 下的全部前端文件。
//
//go:embed all:dist
var FS embed.FS
