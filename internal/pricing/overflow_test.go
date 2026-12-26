package pricing_test

import (
	"errors"
	"math"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// Overflow is rejected inside pricing itself — no caller cap is
// load-bearing. Each case wrapped silently before the internal guard.
func TestTotalRejectsOverflow(t *testing.T) {
	cases := []struct {
		name string
		cost money.Piaster
		prof int
		disc money.Piaster
		vat  int
	}{
		{"profit product wraps", money.Piaster(math.MaxInt64), 1000, 0, 14},
		{"after-profit sum wraps", money.Piaster(math.MaxInt64 - 10), 100, 0, 0},
		{"vat product wraps", money.Piaster(math.MaxInt64 / 2), 0, 0, 1000},
		{"grand sum wraps", money.Piaster(math.MaxInt64 - 10), 0, 0, 100},
	}
	for _, tc := range cases {
		after, net, vat, grand, err := pricing.Total(tc.cost, tc.prof, tc.disc, tc.vat)
		if !errors.Is(err, pricing.ErrOverflow) {
			t.Errorf("%s: err = %v, want ErrOverflow", tc.name, err)
		}
		if after != 0 || net != 0 || vat != 0 || grand != 0 {
			t.Errorf("%s: returns not zeroed: %d %d %d %d", tc.name, after, net, vat, grand)
		}
	}
	// Handler-cap boundary still prices exactly: 1e14 cost, 1000%.
	after, _, _, grand, err := pricing.Total(100_000_000_000_000, 1000, 0, 14)
	if err != nil || after != 1_100_000_000_000_000 || grand != 1_254_000_000_000_000 {
		t.Errorf("cap boundary: after=%d grand=%d err=%v", after, grand, err)
	}
}

func TestOffsetCostRejectsOverflow(t *testing.T) {
	base := pricing.OffsetInput{Qty: 1000, PiecesPerSheet: 8, WasteSheets: 5, Colours: 1,
		PaperPrice: 600, PlatePrice: 12000, ImpressionPrice: 11000}
	cases := []struct {
		name   string
		mutate func(*pricing.OffsetInput)
	}{
		{"paper product wraps", func(in *pricing.OffsetInput) { in.PaperPrice = math.MaxInt64 }},
		{"plate+impression wraps", func(in *pricing.OffsetInput) {
			in.PlatePrice, in.ImpressionPrice = math.MaxInt64, 1
		}},
		{"finishing product wraps", func(in *pricing.OffsetInput) {
			in.Finishing = []pricing.FinishingService{{Label: "x", Basis: "per_piece", Rate: math.MaxInt64}}
		}},
		{"total sum wraps", func(in *pricing.OffsetInput) {
			in.PaperPrice, in.PlatePrice, in.ImpressionPrice = 0, math.MaxInt64-10, 0
			in.Finishing = []pricing.FinishingService{{Label: "x", Basis: "flat", Rate: 100}}
		}},
		{"sheets sum wraps", func(in *pricing.OffsetInput) {
			in.Qty, in.PiecesPerSheet, in.WasteSheets = math.MaxInt, 1, math.MaxInt
		}},
	}
	for _, tc := range cases {
		in := base
		tc.mutate(&in)
		if _, err := pricing.OffsetCost(in); !errors.Is(err, pricing.ErrOverflow) {
			t.Errorf("%s: err = %v, want ErrOverflow", tc.name, err)
		}
	}
	// Reference job unchanged: total cost 1010.00 before profit.
	b, err := pricing.OffsetCost(base)
	if err != nil || b.TotalCost != 101000 || b.Pulls != 125 || b.Sheets != 130 {
		t.Errorf("reference offset: %+v err=%v", b, err)
	}
}
