// Package web embeds the dashboard so that the whole tool ships as one
// static binary — convenient on a robot dog, where there is no build machine
// and usually no node_modules either.
package web

import "embed"

// Static holds index.html, app.js, style.css and the vendored ECharts build.
//
// The "all:" prefix matters: it also embeds files that start with "." or "_",
// which plain //go:embed skips.
//
//go:embed all:static
var Static embed.FS
