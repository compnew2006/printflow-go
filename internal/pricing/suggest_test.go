package pricing_test

import (
	"math"
	"strings"
	"testing"

	"printflow-go/internal/pricing"
)

// Coordinator ruling 1: plain floor-fit max for A4 (21x29.7) on a
// 70x100 sheet is 9 (3x3 straight), not the plan's 8 — no invented
// margin/gripper formula.
func TestSuggestPiecesA4On70x100(t *testing.T) {
	if got := pricing.SuggestPieces(21, 29.7, 70, 100); got != 9 {
		t.Fatalf("got %d, want 9", got)
	}
}

func TestSuggestPiecesUnknownSizes(t *testing.T) {
	cases := []struct {
		name                         string
		itemW, itemH, paperW, paperH float64
		want                         int
	}{
		{"all zero", 0, 0, 0, 0, 0},
		{"zero item width", 0, 29.7, 70, 100, 0},
		{"zero paper height", 21, 29.7, 70, 0, 0},
		{"negative item", -21, 29.7, 70, 100, 0},
		{"negative paper", 21, 29.7, -70, 100, 0},
		{"NaN item", math.NaN(), 29.7, 70, 100, 0},
		{"item too big", 80, 110, 70, 100, 0},
		{"rotated wins", 30, 20, 45, 65, 4},
		{"audit flyer", 21, 29.7, 48.8, 33, 2},
	}
	for _, c := range cases {
		if got := pricing.SuggestPieces(c.itemW, c.itemH, c.paperW, c.paperH); got != c.want {
			t.Errorf("%s: SuggestPieces(%v,%v,%v,%v) = %d, want %d",
				c.name, c.itemW, c.itemH, c.paperW, c.paperH, got, c.want)
		}
	}
}

// The silent trap from the audit: pieces/sheet left at the demo default
// of 1 while the item would fit 9-up, inflating the sheet count.
func TestOffsetWarningsFiresAtOnePiecePerSheet(t *testing.T) {
	b, err := pricing.OffsetCost(pricing.OffsetInput{
		Qty: 1000, PiecesPerSheet: 1, WasteSheets: 5, Colours: 1,
		PaperPrice: 600, PlatePrice: 12000, ImpressionPrice: 11000,
		ItemW: 21, ItemH: 29.7, PaperW: 70, PaperH: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if b.PiecesPerSheet != 1 || b.SuggestedPiecesPerSheet != 9 {
		t.Fatalf("got pieces %d suggested %d, want 1 and 9", b.PiecesPerSheet, b.SuggestedPiecesPerSheet)
	}
	w := b.Warnings()
	if len(w) != 1 {
		t.Fatalf("got %d warnings %v, want 1", len(w), w)
	}
	if !strings.Contains(w[0], "9 قطع في الفرخ") {
		t.Fatalf("warning %q does not name the suggested fit 9", w[0])
	}
}

func TestOffsetWarningsBoundaryFitFour(t *testing.T) {
	// 35x50 on 70x100 fits exactly 4 — the threshold, so it fires.
	b, err := pricing.OffsetCost(pricing.OffsetInput{
		Qty: 100, PiecesPerSheet: 1, Colours: 1,
		ItemW: 35, ItemH: 50, PaperW: 70, PaperH: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if b.SuggestedPiecesPerSheet != 4 || len(b.Warnings()) != 1 {
		t.Fatalf("got suggested %d warnings %v, want 4 and 1 warning", b.SuggestedPiecesPerSheet, b.Warnings())
	}
}

func TestOffsetWarningsDoesNotFire(t *testing.T) {
	cases := []struct {
		name string
		in   pricing.OffsetInput
	}{
		{"pieces above one", pricing.OffsetInput{
			Qty: 1000, PiecesPerSheet: 8, Colours: 1,
			ItemW: 21, ItemH: 29.7, PaperW: 70, PaperH: 100,
		}},
		{"fit below four", pricing.OffsetInput{
			Qty: 1000, PiecesPerSheet: 1, Colours: 1,
			ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33, // fits 2
		}},
		{"no sizes given", pricing.OffsetInput{
			Qty: 1000, PiecesPerSheet: 1, Colours: 1,
		}},
		{"partial sizes", pricing.OffsetInput{
			Qty: 1000, PiecesPerSheet: 1, Colours: 1, ItemW: 21,
		}},
	}
	for _, c := range cases {
		b, err := pricing.OffsetCost(c.in)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if w := b.Warnings(); len(w) != 0 {
			t.Errorf("%s: got warnings %v, want none", c.name, w)
		}
	}
}

func TestOffsetNegativeSizesRejected(t *testing.T) {
	// Negative, NaN, and +Inf sizes are entry errors, not "unknown".
	for _, c := range []struct {
		name string
		in   pricing.OffsetInput
	}{
		{"negative item width", pricing.OffsetInput{
			Qty: 1000, PiecesPerSheet: 1, Colours: 1,
			ItemW: -21, ItemH: 29.7, PaperW: 70, PaperH: 100,
		}},
		{"NaN item width", pricing.OffsetInput{
			Qty: 1000, PiecesPerSheet: 1, Colours: 1,
			ItemW: math.NaN(), ItemH: 29.7, PaperW: 70, PaperH: 100,
		}},
		{"+Inf paper width", pricing.OffsetInput{
			Qty: 1000, PiecesPerSheet: 1, Colours: 1,
			ItemW: 21, ItemH: 29.7, PaperW: math.Inf(1), PaperH: 100,
		}},
	} {
		if _, err := pricing.OffsetCost(c.in); err == nil {
			t.Errorf("%s: expected error, got nil", c.name)
		}
	}
}
