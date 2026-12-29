// Package web holds the browser interface, embedded so the server is one binary.
package web

import "embed"

//go:embed index.html app.css app.js lib.js fonts
var Files embed.FS
