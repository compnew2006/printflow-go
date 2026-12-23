package templates

import (
	"html/template"
	"regexp"
	"strings"
	"testing"

	"printflow-go/static"
)

// Login first-screen polish (owner note 2026-12-23, v0.6.5 on his
// Mac): the first-login hint's long English path
// (/Users/airm2/Downloads/data/first-login.txt) broke out of the
// notice box on the left and wrapped ugly with no direction
// isolation. Root cause: the path was a bare inline <code dir=ltr>
// with no break rule, inside a flex-centred card whose min-width
// defaults to min-content — the unbreakable path widened/spilled
// the card instead of wrapping inside it.
//
// Guard: the hint path is its own block, LTR-isolated and safely
// breakable anywhere (paths have no spaces; a single segment can
// exceed the card), the auth/error cards may shrink below
// min-content, and no later rule may reinstate nowrap/pre on the
// path. Rendering a very long path pins the markup end to end.
func TestLoginFirstLoginHintPathIsolatedAndBreakable(t *testing.T) {
	longPath := "/Users/airm2/Downloads/some-very-long-folder-name/" +
		"another-extremely-long-segment-without-any-spaces/data/first-login.txt"
	tmpl, err := template.New("login").Parse(LoginHTML)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	data := struct {
		Error          string
		CSRFToken      string
		FirstLoginHint string
	}{CSRFToken: "tok", FirstLoginHint: longPath}
	if err := tmpl.Execute(&out, data); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{
		`<p class="notice first-login-hint">`,
		`<code class="first-login-path" dir="ltr">` + longPath + `</code>`,
		`<bdi dir="ltr">system</bdi>`,
		`<bdi dir="ltr">admin</bdi>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered login missing %q", want)
		}
	}
	if strings.Contains(html, "<br><code") {
		t.Error("login hint still glues the path inline with <br><code>")
	}

	css := static.StyleCSS

	// The path block: isolated LTR, block-level so it owns its
	// lines, breakable anywhere, capped to the notice box.
	pathBlocks := cssBlocksFor(css, ".first-login-path")
	if len(pathBlocks) == 0 {
		t.Fatal("style.css has no .first-login-path rule")
	}
	joined := strings.Join(pathBlocks, "\n")
	for _, decl := range []string{
		"display: block",
		"direction: ltr",
		"unicode-bidi: isolate",
		"overflow-wrap: anywhere",
		"max-width: 100%",
	} {
		if !strings.Contains(joined, decl) {
			t.Errorf(".first-login-path cascade missing %q:\n%s", decl, joined)
		}
	}
	noWrap := regexp.MustCompile(`(?i)white-space\s*:\s*(nowrap|pre)\b`)
	for _, block := range pathBlocks {
		if noWrap.MatchString(block) {
			t.Errorf(".first-login-path rule forbids wrapping (path spills the box):\n%s", block)
		}
	}

	// The hint box itself wraps long tokens instead of spilling.
	hintBlocks := cssBlocksFor(css, ".first-login-hint")
	if !strings.Contains(strings.Join(hintBlocks, "\n"), "overflow-wrap: anywhere") {
		t.Errorf(".first-login-hint cascade missing overflow-wrap: anywhere:\n%s",
			strings.Join(hintBlocks, "\n"))
	}

	// Auth (login + change-password share body.auth-page) and
	// error cards are flex items: without min-width: 0 their
	// min-content (a long path/message) forces them wider than
	// the viewport instead of letting content wrap inside.
	for _, selector := range []string{"body.auth-page main", ".error-card"} {
		blocks := cssBlocksFor(css, selector)
		if len(blocks) == 0 {
			t.Errorf("style.css has no %s rule", selector)
			continue
		}
		if !strings.Contains(strings.Join(blocks, "\n"), "min-width: 0") {
			t.Errorf("%s cascade missing min-width: 0 (flex card cannot shrink below min-content):\n%s",
				selector, strings.Join(blocks, "\n"))
		}
	}
	if !strings.Contains(ChangePasswordHTML, `<body class="auth-page">`) {
		t.Error("change_password.html no longer shares the auth card shell")
	}
}
