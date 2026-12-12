package pricing_test

import (
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// Reference arithmetic from the audit of the original demo: 500 flyers
// 21x29.7 cm on 48.8x33 cm paper -> 2 pcs/sheet, 250 sheets, tier
// 101-500 at 1100/sheet -> 275000 before finishing; matte lamination
// per_sheet 600 x 250 = 150000; total 425000; per piece 850. Unlike
// offset (audit bug B1), digital finishing DID add in the original
// (2750 before, 4250 after) — this must match.
func TestDigitalReference(t *testing.T) {
	b, err := pricing.DigitalCost(pricing.DigitalInput{Qty: 500, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33, Tiers: []pricing.PriceTier{{MinSheets: 101, MaxSheets: 500, PricePerSheet: 1100}}, Finishing: []pricing.FinishingService{{Label: "سولفان مطفي", Basis: "per_sheet", Rate: 600}}})
	if err != nil {
		t.Fatal(err)
	}
	if b.PiecesPerSheet != 2 || b.Sheets != 250 || b.PreFinishing != 275000 || b.Total != 425000 || b.PerPiece != 850 {
		t.Fatalf("got %+v", b)
	}
	if b.PricePerSheet != 1100 || b.FinishingCost != 150000 {
		t.Fatalf("got %+v", b)
	}
}

func TestDigitalNoFinishing(t *testing.T) {
	b, err := pricing.DigitalCost(pricing.DigitalInput{Qty: 500, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33, Tiers: []pricing.PriceTier{{MinSheets: 101, MaxSheets: 500, PricePerSheet: 1100}}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Sheets != 250 || b.PreFinishing != 275000 || b.FinishingCost != 0 || b.Total != 275000 || b.PerPiece != 550 {
		t.Fatalf("got %+v", b)
	}
}

func TestDigitalSheetsRoundUpAndTierBySheets(t *testing.T) {
	// 501 pieces at 2/sheet needs 251 sheets (ceil). Tier is chosen by
	// sheet count, not qty: 251 sheets lands in the second tier.
	b, err := pricing.DigitalCost(pricing.DigitalInput{Qty: 501, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33, Tiers: []pricing.PriceTier{
		{MinSheets: 1, MaxSheets: 250, PricePerSheet: 1300},
		{MinSheets: 251, MaxSheets: 500, PricePerSheet: 1100},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Sheets != 251 || b.PricePerSheet != 1100 || b.PreFinishing != 251*1100 {
		t.Fatalf("got %+v", b)
	}
}

func TestDigitalFinishingBases(t *testing.T) {
	// Same bases as offset: per_piece x Qty, per_face x Sheets (rate
	// already includes faces), flat once.
	b, err := pricing.DigitalCost(pricing.DigitalInput{Qty: 500, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33,
		Tiers: []pricing.PriceTier{{MinSheets: 101, MaxSheets: 500, PricePerSheet: 1100}},
		Finishing: []pricing.FinishingService{
			{Label: "قص", Basis: "per_piece", Rate: 5},
			{Label: "سولفان وجهين", Basis: "per_face", Rate: 600},
			{Label: "تجهيز", Basis: "flat", Rate: 5000},
		}})
	if err != nil {
		t.Fatal(err)
	}
	want := 5*500 + 600*250 + 5000
	if b.FinishingCost != money.Piaster(want) || b.Total != 275000+money.Piaster(want) {
		t.Fatalf("got %+v, want finishing %d", b, want)
	}
}

func TestImposition(t *testing.T) {
	cases := []struct {
		name                         string
		itemW, itemH, paperW, paperH float64
		want                         int
	}{
		{"audit flyer", 21, 29.7, 48.8, 33, 2},
		{"rotated wins", 30, 20, 45, 65, 4}, // straight 1x3=3, rotated 2x2=4
		{"exact fit", 10, 10, 30, 20, 6},
		{"exact decimal fit", 29.7, 21, 59.4, 42, 4},
		{"too big both orientations", 50, 40, 48.8, 33, 0},
		{"one side too big", 10, 50, 48.8, 33, 0},
		{"zero item", 0, 10, 48.8, 33, 0},
		{"negative paper", 10, 10, -48.8, 33, 0},
	}
	for _, c := range cases {
		if got := pricing.Imposition(c.itemW, c.itemH, c.paperW, c.paperH); got != c.want {
			t.Errorf("%s: Imposition(%v,%v,%v,%v) = %d, want %d", c.name, c.itemW, c.itemH, c.paperW, c.paperH, got, c.want)
		}
	}
}

func TestDigitalValidation(t *testing.T) {
	valid := pricing.DigitalInput{Qty: 500, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33, Tiers: []pricing.PriceTier{{MinSheets: 101, MaxSheets: 500, PricePerSheet: 1100}}}
	cases := []struct {
		name   string
		mutate func(*pricing.DigitalInput)
	}{
		{"zero qty", func(in *pricing.DigitalInput) { in.Qty = 0 }},
		{"negative qty", func(in *pricing.DigitalInput) { in.Qty = -5 }},
		{"zero item width", func(in *pricing.DigitalInput) { in.ItemW = 0 }},
		{"negative item height", func(in *pricing.DigitalInput) { in.ItemH = -1 }},
		{"zero paper width", func(in *pricing.DigitalInput) { in.PaperW = 0 }},
		{"negative paper height", func(in *pricing.DigitalInput) { in.PaperH = -33 }},
		{"item does not fit", func(in *pricing.DigitalInput) { in.ItemW, in.ItemH = 60, 50 }},
		{"no tiers", func(in *pricing.DigitalInput) { in.Tiers = nil }},
		{"no tier covers sheets", func(in *pricing.DigitalInput) {
			in.Tiers = []pricing.PriceTier{{MinSheets: 1, MaxSheets: 100, PricePerSheet: 1300}}
		}},
		{"negative tier price", func(in *pricing.DigitalInput) { in.Tiers[0].PricePerSheet = -1 }},
		{"negative finishing rate", func(in *pricing.DigitalInput) {
			in.Finishing = []pricing.FinishingService{{Label: "سولفان", Basis: "per_sheet", Rate: -600}}
		}},
		{"unknown finishing basis", func(in *pricing.DigitalInput) {
			in.Finishing = []pricing.FinishingService{{Label: "سولفان", Basis: "per_kilo", Rate: 600}}
		}},
	}
	for _, c := range cases {
		in := valid
		// Deep-copy slices so mutations don't leak between cases.
		in.Tiers = append([]pricing.PriceTier(nil), valid.Tiers...)
		c.mutate(&in)
		if _, err := pricing.DigitalCost(in); err == nil {
			t.Errorf("%s: expected error, got nil", c.name)
		}
	}
}

// Coordinator ruling 2: MaxSheets == 0 means an open-ended top tier
// ("501+"), covering any sheet count >= MinSheets.
func TestDigitalOpenEndedTopTier(t *testing.T) {
	tiers := []pricing.PriceTier{
		{MinSheets: 1, MaxSheets: 500, PricePerSheet: 1100},
		{MinSheets: 501, MaxSheets: 0, PricePerSheet: 900},
	}
	// 2 pieces/sheet: qty 1200 -> 600 sheets, in the open-ended tier.
	b, err := pricing.DigitalCost(pricing.DigitalInput{
		Qty: 1200, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33, Tiers: tiers,
	})
	if err != nil {
		t.Fatal(err)
	}
	if b.Sheets != 600 || b.PricePerSheet != 900 || b.Total != 600*900 {
		t.Fatalf("got %+v, want 600 sheets at 900", b)
	}
	// Boundary: qty 1002 -> exactly 501 sheets, still the open tier.
	b, err = pricing.DigitalCost(pricing.DigitalInput{
		Qty: 1002, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33, Tiers: tiers,
	})
	if err != nil {
		t.Fatal(err)
	}
	if b.Sheets != 501 || b.PricePerSheet != 900 {
		t.Fatalf("got %+v, want 501 sheets at 900", b)
	}
	// Below the open tier's minimum with no other tier: still an error,
	// never a silent price. Qty 100 -> 50 sheets.
	if _, err := pricing.DigitalCost(pricing.DigitalInput{
		Qty: 100, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33,
		Tiers: []pricing.PriceTier{{MinSheets: 501, MaxSheets: 0, PricePerSheet: 900}},
	}); err == nil {
		t.Fatal("expected no-tier-covers error below open-ended tier minimum, got nil")
	}
}

func TestDigitalInvalidTierRanges(t *testing.T) {
	// MaxSheets < 0 stays invalid; a bounded range with Max < Min too.
	// An open-ended tier (MaxSheets == 0) needs MinSheets >= 1, so the
	// zero-value PriceTier{} is invalid — it must never silently price
	// every job at 0.
	for _, tier := range []pricing.PriceTier{
		{MinSheets: 501, MaxSheets: -1, PricePerSheet: 900},
		{MinSheets: 500, MaxSheets: 100, PricePerSheet: 900},
		{MinSheets: -1, MaxSheets: 100, PricePerSheet: 900},
		{},
	} {
		if _, err := pricing.DigitalCost(pricing.DigitalInput{
			Qty: 1200, ItemW: 21, ItemH: 29.7, PaperW: 48.8, PaperH: 33,
			Tiers: []pricing.PriceTier{tier},
		}); err == nil {
			t.Errorf("tier %+v: expected invalid-range error, got nil", tier)
		}
	}
}
