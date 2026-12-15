package templates

import (
	"regexp"
	"strings"
	"testing"

	"printflow-go/static"
)

// Instinct external review 2026-12-15 (v0.4.1, evidence
// 70405_pos-open-shift-390px.jpg): POS with an open shift clipped
// ~20px at 390px. Root cause reproduced headless: the shift-head
// «تفاصيل الوردية (عمليات / وسائل دفع / مطابقة)» link is a
// .filters pill with white-space:nowrap inside a flex row; a flex
// item cannot shrink below its nowrap min-content, so at a larger
// device font scale the pill (377px) outgrew its panel (287px),
// widened the page (scrollWidth 429 at 390 viewport, root font
// 18px) and RTL shifted the whole page right, clipping the top
// bar and cards. body overflow-x:clip alone did not stop the
// html-level horizontal scroll.
//
// Review rounds on PR #217 hardened this guard: later combined
// rules reinstated nowrap at equal specificity, and first-block
// checks missed combined/multiline/descendant/@media rules. The
// guard therefore walks every rule in the cascade (see
// overflowViolations) and is itself mutation-tested below.
func TestNoPageLevelHorizontalOverflowGuards(t *testing.T) {
	for _, v := range overflowViolations(static.StyleCSS) {
		t.Error(v)
	}
}

// overflowViolations reports every rule in css that could widen
// the page sideways or spill pill/button text: nowrap/pre on the
// wrap-required selectors, max-width:none removing their cap,
// and any non-clip overflow on html. Wrap must also be explicit
// somewhere in each selector's cascade.
func overflowViolations(css string) []string {
	var violations []string
	// html must clip, never scroll/shift (visible/auto/scroll) and
	// never hidden (breaks sticky). The overflow shorthand counts.
	htmlBlocks := append(cssBlocksFor(css, "html"), cssBlocksFor(css, ":root")...)
	if len(htmlBlocks) == 0 {
		violations = append(violations, "no html rule found")
	}
	clip := false
	for _, block := range htmlBlocks {
		if badOverflowRe.MatchString(block) {
			violations = append(violations, "html rule sets a non-clip overflow (page can scroll/shift sideways, or sticky breaks):\n"+block)
		}
		if clipOverflowRe.MatchString(block) {
			clip = true
		}
	}
	if !clip {
		violations = append(violations, "html: no rule sets overflow-x: clip — viewport can scroll sideways")
	}
	for _, selector := range []string{".filters a", ".badge", ".stage", ".shell-back", "button", ".btn"} {
		blocks := cssBlocksFor(css, selector)
		if len(blocks) == 0 {
			violations = append(violations, "no CSS rules found for "+selector)
			continue
		}
		wraps, capped := false, false
		for _, block := range blocks {
			// Deliberate exception, exact selector list only:
			// top-bar buttons carry fixed short labels and the
			// bar wraps between controls. The cap check below
			// still applies to this block.
			exempt := selector == "button" && blockSelector(block) == topbarButtonSelectors
			if !exempt && noWrapRe.MatchString(block) {
				violations = append(violations, selector+" rule sets nowrap/pre (wins cascade over wrap):\n"+block)
			}
			if normalRe.MatchString(block) {
				wraps = true
			}
			if maxWidthCapRe.MatchString(block) {
				capped = true
			}
			if maxWidthNoneRe.MatchString(block) {
				violations = append(violations, selector+" rule removes the width cap (max-width: none):\n"+block)
			}
		}
		if !wraps {
			violations = append(violations, selector+": no rule sets white-space: normal — long text spills instead of wrapping")
		}
		if selector != "button" && !capped {
			violations = append(violations, selector+": no rule caps max-width: 100%")
		}
	}
	return violations
}

const topbarButtonSelectors = ".shell-topbar button, .shell-topbar summary, .shell-menu-btn, .shell-current-app"

var (
	noWrapRe       = regexp.MustCompile(`(?i)(white-space|text-wrap|text-wrap-mode)\s*:\s*(nowrap|pre)([\s;!}]|$)`)
	normalRe       = regexp.MustCompile(`(?i)white-space\s*:\s*normal\b`)
	maxWidthCapRe  = regexp.MustCompile(`(?i)max-(width|inline-size)\s*:\s*100%`)
	maxWidthNoneRe = regexp.MustCompile(`(?i)max-(width|inline-size)\s*:\s*(none|initial|unset|revert)\b`)
	badOverflowRe  = regexp.MustCompile(`(?i)overflow(-x|-inline)?\s*:\s*(visible|auto|scroll|hidden|initial|unset|revert)\b`)
	clipOverflowRe = regexp.MustCompile(`(?i)overflow-x\s*:\s*clip\b`)
	commentRe      = regexp.MustCompile(`(?s)/\*.*?\*/`)
)

// blockSelector returns the normalised selector list of a block
// returned by cssBlocksFor.
func blockSelector(block string) string {
	sel, _, _ := strings.Cut(block, "{")
	parts := strings.Split(sel, ",")
	for i := range parts {
		parts[i] = strings.Join(strings.Fields(parts[i]), " ")
	}
	return strings.Join(parts, ", ")
}

// cssBlocksFor returns the rule blocks that can style selector
// in the shapes this stylesheet uses (heuristic guard, not a
// CSS engine — attribute selectors, universal !important and
// var() values are out of scope):
// combined and multiline selector lists, descendant/compound/
// pseudo selectors (td .badge, span.badge, .badge:hover,
// .filters a.active, :is(.badge, .stage)), and rules nested in
// @media/@supports/@layer or native nesting. ".btn" does not
// match ".btn-secondary" and ".badge" does not match
// ".badge--success".
func cssBlocksFor(css, selector string) []string {
	var blocks []string
	var walk func(css, parent string)
	walk = func(css, parent string) {
		for {
			open := strings.Index(css, "{")
			if open < 0 {
				return
			}
			depth, close := 0, -1
			for i := open; i < len(css); i++ {
				switch css[i] {
				case '{':
					depth++
				case '}':
					depth--
					if depth == 0 {
						close = i
					}
				}
				if close >= 0 {
					break
				}
			}
			if close < 0 {
				return
			}
			selectorText := css[:open]
			if i := strings.LastIndex(selectorText, "}"); i >= 0 {
				selectorText = selectorText[i+1:]
			}
			if i := strings.LastIndex(selectorText, ";"); i >= 0 {
				selectorText = selectorText[i+1:]
			}
			selectorText = strings.TrimSpace(selectorText)
			body := css[open+1 : close]
			if strings.HasPrefix(selectorText, "@") {
				walk(body, parent) // @media/@supports/@layer: nested rules
			} else {
				if parent != "" {
					if strings.Contains(selectorText, "&") {
						selectorText = strings.ReplaceAll(selectorText, "&", parent)
					} else {
						selectorText = parent + " " + selectorText
					}
				}
				if selectorMatches(selectorText, selector) {
					blocks = append(blocks, selectorText+" {"+body+"}")
				}
				if strings.Contains(body, "{") {
					walk(body, selectorText) // native nesting
				}
			}
			css = css[close+1:]
		}
	}
	walk(commentRe.ReplaceAllString(css, ""), "")
	return blocks
}

// selectorPattern quotes selector for regex use, matching
// element names case-insensitively (BUTTON, .filters A, HTML)
// while class names stay case-sensitive (.BADGE is not .badge).
func selectorPattern(selector string) string {
	tokens := strings.Fields(selector)
	for i, tok := range tokens {
		if strings.HasPrefix(tok, ".") {
			tokens[i] = regexp.QuoteMeta(tok)
		} else if strings.HasPrefix(tok, ":") {
			// Pseudo-classes are ASCII case-insensitive (:ROOT).
			tokens[i] = "(?i:" + regexp.QuoteMeta(tok) + ")"
		} else if j := strings.Index(tok, "."); j > 0 {
			tokens[i] = "(?i:" + regexp.QuoteMeta(tok[:j]) + ")" + regexp.QuoteMeta(tok[j:])
		} else {
			tokens[i] = "(?i:" + regexp.QuoteMeta(tok) + ")"
		}
	}
	return strings.Join(tokens, `\s*(?:>\s*|\s+)`)
}

func selectorMatches(selectorText, selector string) bool {
	component := regexp.MustCompile(`(^|[^A-Za-z0-9_-])` + selectorPattern(selector) + `([^A-Za-z0-9_-]|$)`)
	for _, part := range strings.Split(selectorText, ",") {
		part = strings.Join(strings.Fields(part), " ")
		if part == selector || component.MatchString(part) {
			return true
		}
		// Compound ending in the target: span.badge, a.badge,
		// .x.badge. Element targets (button) need a combinator
		// boundary so .mybutton does not match.
		if len(part) > len(selector) && strings.EqualFold(part[len(part)-len(selector):], selector) &&
			(strings.HasPrefix(selector, ".") || part[len(part)-len(selector):] == selector) {
			before := part[len(part)-len(selector)-1]
			if strings.HasPrefix(selector, ".") {
				if before != '-' && before != '_' {
					return true
				}
			} else if strings.ContainsRune(" >+~", rune(before)) {
				return true
			}
		}
	}
	return false
}

// The guard itself is mutation-tested: each synthetic stylesheet
// is the real one plus one bad rule (or, for the exception case,
// only the legitimate rule), and must be caught (or allowed).
func TestOverflowGuardMutations(t *testing.T) {
	bad := map[string]string{
		"media-first badge nowrap":   "@media (max-width:40rem){ .badge{white-space:nowrap} }",
		"media-first filters nowrap": "@media (max-width:40rem){ .filters a{white-space:nowrap} }",
		"media-first html visible":   "@media (max-width:40rem){ html{overflow-x:visible} }",
		"supports badge nowrap":      "@supports (display:flex){ .stage{white-space:nowrap} }",
		"uppercase nowrap":           ".badge{WHITE-SPACE:NOWRAP}",
		"uppercase max-width none":   ".badge{Max-Width:None}",
		"uppercase html visible":     "html{OVERFLOW-X:VISIBLE}",
		"html overflow shorthand":    "html{overflow:visible}",
		"compound span badge":        "span.badge{white-space:nowrap}",
		"pseudo badge hover":         ".badge:hover{white-space:nowrap}",
		"compound badge active":      ".badge.active{white-space:nowrap}",
		"filters a active":           ".filters a.active{white-space:nowrap}",
		"sibling badge":              ".x+.badge{white-space:nowrap}",
		"is badge":                   ":is(.badge,.stage){white-space:nowrap}",
		"multiline list badge":       ".badge,\n.other{white-space:nowrap !important}",
		"btn nowrap":                 ".btn{white-space:nowrap}",
		"exception poisoning":        ".shell-topbar button, .pos-panel button{white-space:nowrap}",
		"text-wrap nowrap":           ".badge{text-wrap:nowrap}",
		"badge max-width none":       ".badge{max-width:none}",
		"shell-back nowrap":          ".shell-back{white-space:pre}",
		"element case button":        "BUTTON{white-space:nowrap}",
		"element case html":          "HTML{overflow-x:visible}",
		"element case filters A":     ".filters A{white-space:nowrap}",
		"root alias html":            ":root{overflow-x:visible}",
		"root alias uppercase":       ":ROOT{overflow-x:visible}",
		"native nesting filters":     ".filters{a{white-space:nowrap}}",
		"native nesting child":       ".filters{>a{white-space:nowrap}}",
		"child combinator filters":   ".filters>a{white-space:nowrap}",
		"child combinator case":      ".filters>A{white-space:nowrap}",
		"text-wrap-mode nowrap":      ".badge{text-wrap-mode:nowrap}",
		"overflow-inline visible":    "html{overflow-inline:visible}",
		"overflow-x initial":         "html{overflow-x:initial}",
		"max-width initial":          ".badge{max-width:initial}",
		"max-inline-size none":       ".badge{max-inline-size:none}",
	}
	for name, rule := range bad {
		if got := overflowViolations(static.StyleCSS + "\n" + rule); len(got) == 0 {
			t.Errorf("%s: mutation not caught: %s", name, rule)
		}
	}
	// Legitimate rules must not false-positive.
	good := map[string]string{
		"pre-wrap wraps":     ".badge{white-space:pre-wrap}",
		"badge variant":      ".badge--success{white-space:nowrap}",
		"btn variant":        ".btn-secondary{white-space:nowrap}",
		"media badge normal": "@media (max-width:40rem){ .badge{white-space:normal} }",
		"class case differs": ".BADGE{white-space:nowrap}",
	}
	for name, rule := range good {
		if got := overflowViolations(static.StyleCSS + "\n" + rule); len(got) != 0 {
			t.Errorf("%s: false positive %v for %s", name, got, rule)
		}
	}
}
