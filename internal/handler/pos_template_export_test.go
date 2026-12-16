package handler

import "html/template"

// Test-only seam (Instinct #247 caveat): the POS templates are
// package-level vars, so the external handler_test package cannot
// swap one to inject a render failure. These helpers live in a
// _test.go file — they are compiled into the test binary only and
// never ship in production — and each returns a restore func the
// caller must run (t.Cleanup) so the real template is put back.
// Swapping a package-level var is not parallel-safe: tests using
// these helpers must not call t.Parallel.

func SwapPOSTemplateForTest(tmpl *template.Template) func() {
	orig := posTemplate
	posTemplate = tmpl
	return func() { posTemplate = orig }
}

func SwapPOSShiftTemplateForTest(tmpl *template.Template) func() {
	orig := posShiftTemplate
	posShiftTemplate = tmpl
	return func() { posShiftTemplate = orig }
}

func SwapPOSReportsTemplateForTest(tmpl *template.Template) func() {
	orig := posReportsTemplate
	posReportsTemplate = tmpl
	return func() { posReportsTemplate = orig }
}
