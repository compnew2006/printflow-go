// Package static embeds the server's static assets. It lives at the
// repository root next to style.css because go:embed cannot reference
// parent directories, so internal/templates cannot embed this file.
package static

import _ "embed"

// StyleCSS is the one hand-written stylesheet, served embedded at
// /static/style.css. No external fonts or assets.
//
//go:embed style.css
var StyleCSS string

// LiveJS is the live order-status client (Task L2), served embedded
// at /static/live.js like the stylesheet: same-origin, so CSP
// default-src 'self' allows it and no inline script is needed.
//
//go:embed live.js
var LiveJS string
