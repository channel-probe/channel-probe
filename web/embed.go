// Package web holds the static probe board page.
package web

import "embed"

// Files is the board page: index.html and what it loads.
//
//go:embed *.html *.js *.css
var Files embed.FS
