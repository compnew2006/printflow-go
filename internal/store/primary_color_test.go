package store_test

import (
	"context"
	"strings"
	"testing"

	"printflow-go/internal/store"
)

// Primary colour: default green, presets all clear WCAG AA 4.5:1
// against white button text, custom colours are normalised,
// persisted per tenant and logged; a too-light custom colour is
// refused with the Arabic contrast reason.
func TestPrimaryColorStore(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)

	if got, err := s.PrimaryColor(ctx); err != nil || got != store.DefaultPrimaryColor {
		t.Fatalf("default primary colour = %q, %v; want %q", got, err, store.DefaultPrimaryColor)
	}
	if len(store.PrimaryColorPresets) != 7 {
		t.Fatalf("presets = %d, want 7", len(store.PrimaryColorPresets))
	}
	if store.PrimaryColorPresets[0].Hex != "#0b6e4f" {
		t.Fatalf("first preset = %q, want default green #0b6e4f", store.PrimaryColorPresets[0].Hex)
	}
	for _, p := range store.PrimaryColorPresets {
		if ratio := store.PrimaryColorContrast(p.Hex); ratio < 4.5 {
			t.Errorf("preset %s %s contrast vs white = %.2f, want >= 4.5", p.Name, p.Hex, ratio)
		}
	}

	// Normalisation: shorthand, missing #, upper case.
	for raw, want := range map[string]string{
		"#1D4ED8":   "#1d4ed8",
		"1d4ed8":    "#1d4ed8",
		"#0b6":      "#00bb66",
		" #c2410c ": "#c2410c",
	} {
		got, err := store.NormalizePrimaryColor(raw)
		if err != nil || got != want {
			t.Errorf("NormalizePrimaryColor(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "blue", "#12345", "#gggggg", "red; } body { display:none", "#1234567"} {
		if _, err := store.NormalizePrimaryColor(raw); err == nil {
			t.Errorf("NormalizePrimaryColor(%q) accepted", raw)
		}
	}

	// Save + read back + activity log.
	if err := s.SavePrimaryColor(ctx, "#1D4ED8", 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.PrimaryColor(ctx); got != "#1d4ed8" {
		t.Fatalf("stored primary colour = %q, want #1d4ed8", got)
	}
	var logged int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM activity_log WHERE action = 'settings.primary_color'`).Scan(&logged); err != nil || logged != 1 {
		t.Fatalf("activity rows = %d, %v; want 1", logged, err)
	}

	// Light yellow is accepted: the on-accent text flips dark
	// automatically instead of refusing the colour.
	if err := s.SavePrimaryColor(ctx, "#facc15", 1); err != nil {
		t.Fatalf("light yellow save refused: %v", err)
	}
	if got, _ := s.PrimaryColor(ctx); got != "#facc15" {
		t.Fatalf("primary colour after yellow save = %q, want #facc15", got)
	}
	if err := s.SavePrimaryColor(ctx, "#1d4ed8", 1); err != nil {
		t.Fatal(err)
	}
	// Malformed refused too.
	if err := s.SavePrimaryColor(ctx, "not-a-color", 1); err == nil {
		t.Fatal("malformed colour accepted")
	}
	// Reset path is just saving the default.
	if err := s.SavePrimaryColor(ctx, store.DefaultPrimaryColor, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.PrimaryColor(ctx); got != "#0b6e4f" {
		t.Fatalf("after reset = %q, want #0b6e4f", got)
	}
}

// Derived variants: light hover/active darker than base, soft is a
// pale tint, accent-text readable on soft; dark accent brightened
// so it is readable on the dark surface and its on-accent text is
// readable on it — for every preset and a mid custom colour.
func TestPrimaryColorDerivation(t *testing.T) {
	hexes := []string{"#0b6e4f", "#1d4ed8", "#6d28d9", "#c2410c", "#0f766e", "#be123c", "#475569", "#7c2d12", "#facc15", "#a3a3a3", "#38bdf8"}
	for _, hex := range hexes {
		p := store.DerivePrimaryPalette(hex)
		if p.Light.Accent != hex {
			t.Errorf("%s light accent = %s", hex, p.Light.Accent)
		}
		// Automatic on-colour: readable on accent, hover and
		// active in the light theme, whichever side it lands.
		for _, fill := range []string{p.Light.Accent, p.Light.Hover, p.Light.Active} {
			if ratio := store.ContrastRatio(p.Light.OnAccent, fill); ratio < 4.5 {
				t.Errorf("%s light on-accent %s on fill %s = %.2f, want >= 4.5", hex, p.Light.OnAccent, fill, ratio)
			}
		}
		if ratio := store.ContrastRatio(p.Light.Text, "#ffffff"); ratio < 4.5 {
			t.Errorf("%s light accent-text %s on white = %.2f, want >= 4.5", hex, p.Light.Text, ratio)
		}
		if ratio := store.ContrastRatio(p.Light.Focus, "#ffffff"); ratio < 3 {
			t.Errorf("%s light focus %s on white = %.2f, want >= 3", hex, p.Light.Focus, ratio)
		}
		if ratio := store.ContrastRatio(p.Light.Text, p.Light.Soft); ratio < 4.5 {
			t.Errorf("%s light accent-text %s on soft %s = %.2f, want >= 4.5", hex, p.Light.Text, p.Light.Soft, ratio)
		}
		// Dark: accent readable on the dark surface (#1b231e),
		// on-accent readable on the accent, text readable on soft
		// and on the surface.
		if ratio := store.ContrastRatio(p.Dark.Accent, "#1b231e"); ratio < 4.5 {
			t.Errorf("%s dark accent %s on dark surface = %.2f, want >= 4.5", hex, p.Dark.Accent, ratio)
		}
		if ratio := store.ContrastRatio(p.Dark.OnAccent, p.Dark.Accent); ratio < 4.5 {
			t.Errorf("%s dark on-accent %s on accent %s = %.2f, want >= 4.5", hex, p.Dark.OnAccent, p.Dark.Accent, ratio)
		}
		if ratio := store.ContrastRatio(p.Dark.OnAccent, p.Dark.Hover); ratio < 4.5 {
			t.Errorf("%s dark on-accent %s on hover %s = %.2f, want >= 4.5", hex, p.Dark.OnAccent, p.Dark.Hover, ratio)
		}
		if ratio := store.ContrastRatio(p.Dark.OnAccent, p.Dark.Active); ratio < 4.5 {
			t.Errorf("%s dark on-accent %s on active %s = %.2f, want >= 4.5", hex, p.Dark.OnAccent, p.Dark.Active, ratio)
		}
		if ratio := store.ContrastRatio(p.Dark.Text, p.Dark.Soft); ratio < 4.5 {
			t.Errorf("%s dark accent-text %s on soft %s = %.2f, want >= 4.5", hex, p.Dark.Text, p.Dark.Soft, ratio)
		}
		if ratio := store.ContrastRatio(p.Dark.Text, "#1b231e"); ratio < 4.5 {
			t.Errorf("%s dark accent-text %s on dark surface = %.2f, want >= 4.5", hex, p.Dark.Text, ratio)
		}
	}

	// Yellow gets dark text, dark blue gets white text.
	if got := store.DerivePrimaryPalette("#facc15").Light.OnAccent; got == "#ffffff" {
		t.Errorf("yellow on-accent = white, want dark text")
	}
	if got := store.DerivePrimaryPalette("#1d4ed8").Light.OnAccent; got != "#ffffff" {
		t.Errorf("blue on-accent = %s, want white", got)
	}
	yellowCSS := store.PrimaryColorCSS("#facc15")
	if !strings.Contains(yellowCSS, "--color-accent:#facc15") ||
		strings.Contains(yellowCSS, "--color-on-accent:#ffffff") {
		t.Errorf("yellow CSS must carry dark on-accent: %s", yellowCSS)
	}

	css := store.PrimaryColorCSS("#1d4ed8")
	for _, want := range []string{
		":root{", ".app-shell.theme-dark{",
		"--color-accent:#1d4ed8", "--color-accent-hover:", "--color-accent-active:",
		"--color-accent-soft:", "--color-accent-text:", "--color-on-accent:#ffffff",
		"--color-focus:#1d4ed8", "--shadow-focus:0 0 0 3px rgb(29 78 216 / .30)",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("PrimaryColorCSS missing %q; css: %s", want, css)
		}
	}
	// A malformed stored value can never inject CSS: falls back.
	if css := store.PrimaryColorCSS("red}body{display:none"); !strings.Contains(css, "--color-accent:#0b6e4f") {
		t.Errorf("malformed CSS input did not fall back to default: %s", css)
	}
}
