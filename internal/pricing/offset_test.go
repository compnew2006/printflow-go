package pricing_test

import (
	"testing"

	"printflow-go/internal/pricing"
)

// Reference arithmetic from the audit of the original demo. Finishing
// services MUST be summed into total cost before profit (audit bug B1:
// the demo left the total at 101000 instead of 145000).
func TestOffsetReferenceWithFinishing(t *testing.T) {
	b, err := pricing.OffsetCost(pricing.OffsetInput{Qty: 1000, PiecesPerSheet: 8, WasteSheets: 5, Colours: 1, PaperPrice: 600, PlatePrice: 12000, ImpressionPrice: 11000, Finishing: []pricing.FinishingService{{Label: "قص", Basis: "per_piece", Rate: 5}, {Label: "سولفان", Basis: "per_sheet", Rate: 300}}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Pulls != 125 || b.Sheets != 130 || b.PaperCost != 78000 || b.PrintCost != 23000 || b.FinishingCost != 44000 || b.TotalCost != 145000 {
		t.Fatalf("got %+v", b)
	}
}

func TestOffsetNoFinishing(t *testing.T) {
	b, err := pricing.OffsetCost(pricing.OffsetInput{Qty: 1000, PiecesPerSheet: 8, WasteSheets: 5, Colours: 1, PaperPrice: 600, PlatePrice: 12000, ImpressionPrice: 11000})
	if err != nil {
		t.Fatal(err)
	}
	if b.Pulls != 125 || b.Sheets != 130 || b.PaperCost != 78000 || b.PrintCost != 23000 || b.FinishingCost != 0 || b.TotalCost != 101000 {
		t.Fatalf("got %+v", b)
	}
}

func TestOffsetPullsRoundUpAndColoursMultiply(t *testing.T) {
	// 1001 pieces at 8/sheet needs 126 pulls (ceil), no waste.
	// Plate and impression prices are per colour: 4 colours.
	b, err := pricing.OffsetCost(pricing.OffsetInput{Qty: 1001, PiecesPerSheet: 8, WasteSheets: 0, Colours: 4, PaperPrice: 600, PlatePrice: 12000, ImpressionPrice: 11000})
	if err != nil {
		t.Fatal(err)
	}
	if b.Pulls != 126 || b.Sheets != 126 || b.PaperCost != 126*600 || b.PrintCost != 4*(12000+11000) || b.TotalCost != 126*600+4*23000 {
		t.Fatalf("got %+v", b)
	}
}

func TestOffsetFinishingBases(t *testing.T) {
	// per_face: rate already includes the chosen faces, so Rate x Sheets.
	// flat: Rate once, regardless of qty/sheets.
	b, err := pricing.OffsetCost(pricing.OffsetInput{Qty: 1000, PiecesPerSheet: 8, WasteSheets: 5, Colours: 1, PaperPrice: 600, PlatePrice: 12000, ImpressionPrice: 11000, Finishing: []pricing.FinishingService{{Label: "سولفان وجهين", Basis: "per_face", Rate: 600}, {Label: "تجهيز", Basis: "flat", Rate: 5000}}})
	if err != nil {
		t.Fatal(err)
	}
	if b.FinishingCost != 600*130+5000 || b.TotalCost != 101000+600*130+5000 {
		t.Fatalf("got %+v", b)
	}
}

func TestOffsetValidation(t *testing.T) {
	valid := pricing.OffsetInput{Qty: 1000, PiecesPerSheet: 8, WasteSheets: 5, Colours: 1, PaperPrice: 600, PlatePrice: 12000, ImpressionPrice: 11000}
	cases := []struct {
		name   string
		mutate func(*pricing.OffsetInput)
	}{
		{"qty zero", func(in *pricing.OffsetInput) { in.Qty = 0 }},
		{"qty negative", func(in *pricing.OffsetInput) { in.Qty = -1 }},
		{"pieces per sheet zero", func(in *pricing.OffsetInput) { in.PiecesPerSheet = 0 }},
		{"negative waste", func(in *pricing.OffsetInput) { in.WasteSheets = -1 }},
		{"colours zero", func(in *pricing.OffsetInput) { in.Colours = 0 }},
		{"negative paper price", func(in *pricing.OffsetInput) { in.PaperPrice = -1 }},
		{"negative plate price", func(in *pricing.OffsetInput) { in.PlatePrice = -1 }},
		{"negative impression price", func(in *pricing.OffsetInput) { in.ImpressionPrice = -1 }},
		{"negative finishing rate", func(in *pricing.OffsetInput) {
			in.Finishing = []pricing.FinishingService{{Label: "قص", Basis: "per_piece", Rate: -5}}
		}},
		{"unknown basis", func(in *pricing.OffsetInput) {
			in.Finishing = []pricing.FinishingService{{Label: "قص", Basis: "per_box", Rate: 5}}
		}},
		{"empty basis", func(in *pricing.OffsetInput) {
			in.Finishing = []pricing.FinishingService{{Label: "قص", Basis: "", Rate: 5}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := valid
			tc.mutate(&in)
			if _, err := pricing.OffsetCost(in); err == nil {
				t.Fatal("expected error, got nil")
			}
		})
	}
}
