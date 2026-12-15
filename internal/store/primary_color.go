package store

// Primary colour (owner order 2026-12-15): the tenant's brand
// colour from /settings/appearance — a preset palette or a custom
// hex — persisted on the org_settings singleton (migration 077)
// and applied to every surface as CSS custom-property overrides.
//
// Why a generated stylesheet instead of inline <style>: the CSP is
// default-src 'self' (internal/middleware), which blocks inline
// style elements and attributes. So the handler serves
// PrimaryColorCSS from same-origin endpoints (session / shop slug /
// portal token / request token, mirroring the org logo surfaces)
// and pages link it after /static/style.css. The override sets the
// same accent tokens style.css defines, for :root (light, incl.
// the public shop/portal which have no shell) and
// .app-shell.theme-dark (dark), so every component re-themes with
// no per-page rules.
//
// Automatic on-colour (owner order 2026-12-15): the text on a
// primary fill is never fixed white. A dark base gets white text;
// a light base (yellow, sky, …) gets dark tinted text — whichever
// clears WCAG AA 4.5:1 — so fonts never look faded on the chosen
// colour. A colour is refused only if neither white nor dark text
// can reach 4.5:1 on it (with the black fallback below that is a
// safety net, not an expected path: white failing implies black
// clears ~4.67:1). Derived variants keep the same guarantee in
// both themes (see DerivePrimaryPalette).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// DefaultPrimaryColor is the PrintFlow green the design tokens in
// static/style.css already use; existing tenants keep it until
// they pick another colour.
const DefaultPrimaryColor = "#0b6e4f"

// PrimaryColorPreset is one palette choice on the appearance page.
type PrimaryColorPreset struct {
	Name string
	Hex  string
}

// PrimaryColorPresets is the offered palette. Every hex clears
// 4.5:1 against white (pinned by TestPrimaryColorStore).
var PrimaryColorPresets = []PrimaryColorPreset{
	{Name: "أخضر PrintFlow", Hex: "#0b6e4f"}, // 6.25:1
	{Name: "أزرق", Hex: "#1d4ed8"},           // 6.70:1
	{Name: "بنفسجي", Hex: "#6d28d9"},         // 7.10:1
	{Name: "برتقالي", Hex: "#c2410c"},        // 5.18:1
	{Name: "فيروزي", Hex: "#0f766e"},         // 5.47:1
	{Name: "وردي غامق", Hex: "#be123c"},      // 6.29:1
	{Name: "رمادي مزرق", Hex: "#475569"},     // 7.58:1
}

type rgb struct{ r, g, b int }

func (c rgb) hex() string {
	return fmt.Sprintf("#%02x%02x%02x", c.r, c.g, c.b)
}

// mix blends c toward other by t (0 = c, 1 = other), per channel.
func (c rgb) mix(other rgb, t float64) rgb {
	blend := func(a, b int) int {
		return int(math.Round(float64(a) + (float64(b)-float64(a))*t))
	}
	return rgb{blend(c.r, other.r), blend(c.g, other.g), blend(c.b, other.b)}
}

var (
	rgbWhite = rgb{255, 255, 255}
	rgbBlack = rgb{0, 0, 0}
	// Surfaces accent-text renders on, from static/style.css tokens.
	// Light: surface/raised (white), bg, surface-muted, surface-hover
	// (the darkest, so the binding one). Dark: surface, raised/muted,
	// surface-hover (the lightest, binding). The derived soft tint is
	// checked on top of these at each call site.
	lightTextSurfaces  = []rgb{rgbWhite, {0xf4, 0xf6, 0xf3}, {0xed, 0xf1, 0xec}, {0xe4, 0xea, 0xe3}}
	lightFocusSurfaces = []rgb{rgbWhite, {0xf4, 0xf6, 0xf3}, {0xe4, 0xea, 0xe3}}
	darkTextSurfaces   = []rgb{{0x1b, 0x23, 0x1e}, {0x23, 0x2d, 0x26}, {0x2b, 0x37, 0x2e}}
	rgbDarkSurface     = darkTextSurfaces[0]
)

// parseHexColor parses a normalised #rrggbb (NormalizePrimaryColor
// output); ok=false for anything else.
func parseHexColor(hex string) (rgb, bool) {
	if len(hex) != 7 || hex[0] != '#' {
		return rgb{}, false
	}
	n, err := strconv.ParseUint(hex[1:], 16, 32)
	if err != nil {
		return rgb{}, false
	}
	return rgb{int(n >> 16 & 0xff), int(n >> 8 & 0xff), int(n & 0xff)}, true
}

// NormalizePrimaryColor accepts #rrggbb, rrggbb or #rgb in any
// case and returns the canonical lowercase #rrggbb.
func NormalizePrimaryColor(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "#")
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	}
	if len(s) != 6 {
		return "", validationErrorf("اكتب اللون بصيغة hex زي ‎#1d4ed8‎ — ست خانات بعد علامة #")
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return "", validationErrorf("اكتب اللون بصيغة hex زي ‎#1d4ed8‎ — أرقام وحروف من a لـ f بس")
		}
	}
	return "#" + s, nil
}

// relativeLuminance is the WCAG 2.x relative luminance of c.
func relativeLuminance(c rgb) float64 {
	channel := func(v int) float64 {
		f := float64(v) / 255
		if f <= 0.03928 {
			return f / 12.92
		}
		return math.Pow((f+0.055)/1.055, 2.4)
	}
	return 0.2126*channel(c.r) + 0.7152*channel(c.g) + 0.0722*channel(c.b)
}

// ContrastRatio is the WCAG contrast ratio between two #rrggbb
// colours (1..21). A malformed colour yields 0.
func ContrastRatio(a, b string) float64 {
	ca, okA := parseHexColor(a)
	cb, okB := parseHexColor(b)
	if !okA || !okB {
		return 0
	}
	la, lb := relativeLuminance(ca), relativeLuminance(cb)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// PrimaryColorContrast is the contrast of hex against the white
// text primary buttons carry — the 4.5:1 guard's measure.
func PrimaryColorContrast(hex string) float64 {
	return ContrastRatio(hex, "#ffffff")
}

// onAccentFor picks the text colour that sits on the base fill:
// white when it clears 4.5:1, else a dark tint of the base
// (near-black, hue preserved), else pure black.
func onAccentFor(base rgb) rgb {
	if ContrastRatio("#ffffff", base.hex()) >= 4.5 {
		return rgbWhite
	}
	dark := base.mix(rgbBlack, 0.88)
	if ContrastRatio(dark.hex(), base.hex()) >= 4.5 {
		return dark
	}
	return rgbBlack
}

// validatePrimaryColor is the save guard shared by
// SavePrimaryColor and SaveAppearance: format already normalised
// by the caller; here the colour must carry readable text —
// white or dark, whichever the automatic on-colour picks.
func validatePrimaryColor(color string) error {
	base, _ := parseHexColor(color)
	on := onAccentFor(base)
	if ratio := ContrastRatio(on.hex(), color); ratio < 4.5 {
		return validationErrorf(
			"اللون ده في النص: التباين بينه وبين الكتابة البيضا أو الغامقة %.1f:1 والمطلوب 4.5:1 على الأقل عشان الكلام على الزراير يبقى مقروء — اختار درجة أفتح أو أغمق منه",
			ratio)
	}
	return nil
}

// ensureSurfaceContrast mixes base toward `toward` (starting at
// start, 1% steps, each candidate rounded exactly as it will be
// emitted) until the result clears min contrast on EVERY surface.
// Terminates: toward is black or white, which clears every light
// resp. dark surface. Checking only soft/white was the review
// defect: text that passed on white failed on bg/muted/hover
// (yellow accent-text was 3.90:1 on surface-hover).
func ensureSurfaceContrast(base, toward rgb, start float64, surfaces []rgb, min float64) rgb {
	for t := start; ; t += 0.01 {
		if t > 1 {
			t = 1
		}
		c := base.mix(toward, t)
		ok := true
		for _, bg := range surfaces {
			if ContrastRatio(c.hex(), bg.hex()) < min {
				ok = false
				break
			}
		}
		if ok || t >= 1 {
			return c
		}
	}
}

// ensureFillContrast nudges a derived fill (hover/active) toward
// `toward` until the on-accent text reads on it at min ratio.
func ensureFillContrast(fill, on, toward rgb, min float64) rgb {
	for t := 0.05; ContrastRatio(on.hex(), fill.hex()) < min && t <= 1; t += 0.05 {
		fill = fill.mix(toward, 0.25)
	}
	return fill
}

// PrimaryColor returns the tenant's stored primary colour,
// defaulting to the PrintFlow green when unset or unreadable as a
// hex (a hand-edited row must never reach the stylesheet).
func (s *Store) PrimaryColor(ctx context.Context) (string, error) {
	var color string
	err := s.db.QueryRowContext(ctx,
		`SELECT primary_color FROM org_settings WHERE id = 1`).Scan(&color)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultPrimaryColor, nil
	}
	if err != nil {
		return "", fmt.Errorf("primary color: %w", err)
	}
	if normalized, err := NormalizePrimaryColor(color); err == nil {
		return normalized, nil
	}
	return DefaultPrimaryColor, nil
}

// SavePrimaryColor validates and stores the tenant's primary
// colour. Light colours are accepted — their button text flips
// dark automatically (onAccentFor); only a colour neither white
// nor dark text can read on is refused, writing nothing.
func (s *Store) SavePrimaryColor(ctx context.Context, raw string, actorID int64) error {
	color, err := NormalizePrimaryColor(raw)
	if err != nil {
		return err
	}
	if err := validatePrimaryColor(color); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save primary color: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO org_settings (id, primary_color) VALUES (1, ?)
		 ON CONFLICT(id) DO UPDATE SET primary_color = excluded.primary_color,
		   updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`, color,
	); err != nil {
		return fmt.Errorf("save primary color: %w", err)
	}
	if err := s.LogTx(ctx, tx, actorID, "settings.primary_color", "org_settings", "1", 1); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit primary color: %w", err)
	}
	return nil
}

// PrimaryVariant is one theme's derived accent token set.
type PrimaryVariant struct {
	Accent      string
	Hover       string
	Active      string
	Soft        string
	Text        string
	OnAccent    string
	Focus       string
	ShadowFocus string
}

// PrimaryPalette is the light + dark derivation of one base colour.
type PrimaryPalette struct {
	Light PrimaryVariant
	Dark  PrimaryVariant
}

// DerivePrimaryPalette derives hover/active/soft/text/focus for
// both themes from the base hex.
//
// Light: accent = base with the automatic on-colour (white on a
// dark base, dark tinted text on a light base — both >= 4.5:1 on
// accent, hover and active), hover/active darken toward black
// (nudged back toward white when dark text needs it, e.g. a mid
// grey), soft is a near-neutral tint (94% white light, 92% dark surface dark — a stronger tint turned bright yellow into heavy olive on large cards, Instinct 2026-12-15), accent-text darkens until it reads
// at >= 4.5:1 on soft AND white/surface, bg, surface-muted and
// surface-hover, and the focus ring darkens until it is >= 3:1
// (WCAG non-text) on white, bg and surface-hover.
//
// Dark: following the existing dark design (bright fill, dark text
// on it), the accent lightens toward white until it reads on the
// dark surface and the tinted near-black on-accent reads on it;
// accent-text lightens until it reads at >= 4.5:1 on the dark
// soft tint, surface, raised and surface-hover. The loops always
// terminate: pure white clears every dark check and pure black
// clears the light checks. All guarantees are pinned over a
// 4096-colour grid by TestPrimaryPaletteContrastSweep.
func DerivePrimaryPalette(hex string) PrimaryPalette {
	base, ok := parseHexColor(hex)
	if !ok {
		base, _ = parseHexColor(DefaultPrimaryColor)
	}

	soft := base.mix(rgbWhite, 0.94)
	text := ensureSurfaceContrast(base, rgbBlack, 0,
		append([]rgb{soft}, lightTextSurfaces...), 4.5)
	onAccentLight := onAccentFor(base)
	hoverLight := ensureFillContrast(base.mix(rgbBlack, 0.14), onAccentLight, rgbWhite, 4.5)
	activeLight := ensureFillContrast(base.mix(rgbBlack, 0.26), onAccentLight, rgbWhite, 4.5)
	focus := ensureSurfaceContrast(base, rgbBlack, 0, lightFocusSurfaces, 3)
	light := PrimaryVariant{
		Accent:      base.hex(),
		Hover:       hoverLight.hex(),
		Active:      activeLight.hex(),
		Soft:        soft.hex(),
		Text:        text.hex(),
		OnAccent:    onAccentLight.hex(),
		Focus:       focus.hex(),
		ShadowFocus: fmt.Sprintf("0 0 0 3px rgb(%d %d %d / .30)", focus.r, focus.g, focus.b),
	}

	onAccent := base.mix(rgbBlack, 0.78)
	accent := base
	for t := 0.30; t <= 1; t += 0.05 {
		accent = base.mix(rgbWhite, t)
		if ContrastRatio(accent.hex(), rgbDarkSurface.hex()) >= 4.5 &&
			ContrastRatio(onAccent.hex(), accent.hex()) >= 4.5 {
			break
		}
	}
	hover := accent.mix(rgbWhite, 0.16)
	active := accent.mix(rgbBlack, 0.12)
	if ContrastRatio(onAccent.hex(), active.hex()) < 4.5 {
		active = accent
	}
	darkSoft := base.mix(rgbDarkSurface, 0.92)
	darkText := ensureSurfaceContrast(base, rgbWhite, 0.30,
		append([]rgb{darkSoft}, darkTextSurfaces...), 4.5)
	dark := PrimaryVariant{
		Accent:      accent.hex(),
		Hover:       hover.hex(),
		Active:      active.hex(),
		Soft:        darkSoft.hex(),
		Text:        darkText.hex(),
		OnAccent:    onAccent.hex(),
		Focus:       hover.hex(),
		ShadowFocus: fmt.Sprintf("0 0 0 3px rgb(%d %d %d / .40)", accent.r, accent.g, accent.b),
	}
	return PrimaryPalette{Light: light, Dark: dark}
}

// PrimaryColorCSS renders the override stylesheet for one base
// colour. Only derived hex values are interpolated, and a
// malformed input falls back to the default green, so a stored
// value can never inject CSS.
func PrimaryColorCSS(hex string) string {
	p := DerivePrimaryPalette(hex)
	variant := func(v PrimaryVariant) string {
		return "--color-accent:" + v.Accent +
			";--color-accent-hover:" + v.Hover +
			";--color-accent-active:" + v.Active +
			";--color-accent-soft:" + v.Soft +
			";--color-accent-text:" + v.Text +
			";--color-on-accent:" + v.OnAccent +
			";--color-focus:" + v.Focus +
			";--shadow-focus:" + v.ShadowFocus
	}
	return ":root{" + variant(p.Light) + "}\n" +
		".app-shell.theme-dark{" + variant(p.Dark) + "}\n"
}

// SaveAppearance saves the appearance page in one transaction:
// theme default and/or primary colour (empty string keeps the
// stored value, so older forms posting only one field still
// work). Both values validate before anything is written — a
// refused colour never leaves a half-saved theme behind.
func (s *Store) SaveAppearance(ctx context.Context, theme, rawColor string, actorID int64) error {
	theme = strings.TrimSpace(theme)
	if theme != "" && theme != "light" && theme != "dark" && theme != "system" {
		return validationErrorf("اختار المظهر من القايمة: فاتح أو غامق أو حسب الجهاز")
	}
	color := ""
	if strings.TrimSpace(rawColor) != "" {
		normalized, err := NormalizePrimaryColor(rawColor)
		if err != nil {
			return err
		}
		if err := validatePrimaryColor(normalized); err != nil {
			return err
		}
		color = normalized
	}
	if theme == "" && color == "" {
		return validationErrorf("اختار المظهر أو اللون الأساسي الأول")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save appearance: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO org_settings (id) VALUES (1) ON CONFLICT(id) DO NOTHING`); err != nil {
		return fmt.Errorf("ensure org settings: %w", err)
	}
	if theme != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE org_settings SET theme_default = ?,
			   updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE id = 1`, theme,
		); err != nil {
			return fmt.Errorf("save theme: %w", err)
		}
		if err := s.LogTx(ctx, tx, actorID, "settings.appearance", "org_settings", "1", 1); err != nil {
			return err
		}
	}
	if color != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE org_settings SET primary_color = ?,
			   updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE id = 1`, color,
		); err != nil {
			return fmt.Errorf("save primary color: %w", err)
		}
		if err := s.LogTx(ctx, tx, actorID, "settings.primary_color", "org_settings", "1", 1); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit appearance: %w", err)
	}
	return nil
}
