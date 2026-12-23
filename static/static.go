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

// KanbanJS is the production-board drag-and-drop client, served
// embedded at /static/kanban.js like live.js: same-origin, CSP
// default-src 'self' allows it, no inline script.
//
//go:embed kanban.js
var KanbanJS string

// PosJS is the POS cashier client (F2/F9 shortcuts, on-screen
// numpad, dimension/returns dialogs), served embedded at
// /static/pos.js like live.js: same-origin, so CSP default-src
// 'self' allows it and no inline script is needed.
//
//go:embed pos.js
var PosJS string

// WorkorderJS is the work-order pricing page client (Enter guard on
// the pricing line forms), served embedded at /static/workorder.js
// like live.js: same-origin, CSP default-src 'self' allows it and
// no inline script is needed.
//
//go:embed workorder.js
var WorkorderJS string

// ValidateJS is the Arabic browser-validation client, served
// embedded at /static/validate.js like live.js: same-origin, so
// CSP default-src 'self' allows it and no inline script is needed.
//
//go:embed validate.js
var ValidateJS string

// RobotsTXT is the default-deny robots.txt (Task 38), served at
// /robots.txt unless PRINTFLOW_ROBOTS_ALLOW opens crawling.
//
//go:embed robots.txt
var RobotsTXT string
