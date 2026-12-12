package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// PriceTier is a per-sheet price for a sheet-count range, inclusive on
// both ends: it applies when MinSheets <= sheets <= MaxSheets.
// MaxSheets == 0 means open-ended (the "501+" top tier): it applies to
// any sheet count >= MinSheets, and then MinSheets must be >= 1 — so a
// zero-value PriceTier{} is invalid, never a silent zero price.
// MaxSheets < 0 is invalid.
type PriceTier struct {
	MinSheets     int
	MaxSheets     int
	PricePerSheet money.Piaster
}

// DigitalInput is everything needed to cost a digital job. Dimensions
// are centimetres (sizes, not money — float64 is correct here); all
// prices are int64 piasters.
type DigitalInput struct {
	Qty       int
	ItemW     float64
	ItemH     float64
	PaperW    float64
	PaperH    float64
	Tiers     []PriceTier
	Finishing []FinishingService
}

// DigitalBreakdown is the costed digital job. Total is the full cost
// BEFORE profit — feed it to Total for profit/discount/VAT.
type DigitalBreakdown struct {
	PiecesPerSheet int
	Sheets         int           // ceil(Qty / PiecesPerSheet)
	PricePerSheet  money.Piaster // tier price that applied
	PreFinishing   money.Piaster // Sheets x PricePerSheet
	FinishingCost  money.Piaster
	Total          money.Piaster // PreFinishing + FinishingCost
	PerPiece       money.Piaster // Total / Qty, rounded half up
}

// Imposition returns how many items fit on one sheet: floor fit in both
// orientations, taking the better one. It returns 0 when the item fits
// neither orientation, or when any dimension is non-positive.
func Imposition(itemW, itemH, paperW, paperH float64) int {
	if !(itemW > 0) || !(itemH > 0) || !(paperW > 0) || !(paperH > 0) {
		return 0
	}
	straight := fit(paperW, itemW) * fit(paperH, itemH)
	rotated := fit(paperW, itemH) * fit(paperH, itemW)
	return max(straight, rotated)
}

// fit is floor(paper/item) with a small epsilon so an exact decimal fit
// (e.g. 59.4 / 29.7 = 2) is not lost to binary floating-point error.
func fit(paper, item float64) int {
	return int(math.Floor(paper/item + 1e-9))
}

// DigitalCost costs a digital job: imposition from the item and paper
// sizes, sheet count from qty, per-sheet price from the tier covering
// that sheet count, plus finishing services. Finishing is summed into
// Total, matching the original demo for digital (unlike offset bug B1,
// where the original omitted it).
//
// A sheet count no tier covers is an error, never a silent zero price.
func DigitalCost(in DigitalInput) (DigitalBreakdown, error) {
	if in.Qty <= 0 {
		return DigitalBreakdown{}, fmt.Errorf("pricing: digital qty must be > 0, got %d", in.Qty)
	}
	if !(in.ItemW > 0) || !(in.ItemH > 0) {
		return DigitalBreakdown{}, fmt.Errorf("pricing: digital item dimensions must be > 0, got %gx%g cm", in.ItemW, in.ItemH)
	}
	if !(in.PaperW > 0) || !(in.PaperH > 0) {
		return DigitalBreakdown{}, fmt.Errorf("pricing: digital paper dimensions must be > 0, got %gx%g cm", in.PaperW, in.PaperH)
	}
	for _, tier := range in.Tiers {
		if tier.PricePerSheet < 0 {
			return DigitalBreakdown{}, fmt.Errorf("pricing: digital tier %d-%d price per sheet must be >= 0, got %d",
				tier.MinSheets, tier.MaxSheets, tier.PricePerSheet)
		}
		if tier.MinSheets < 0 || tier.MaxSheets < 0 || (tier.MaxSheets == 0 && tier.MinSheets < 1) || (tier.MaxSheets != 0 && tier.MaxSheets < tier.MinSheets) {
			return DigitalBreakdown{}, fmt.Errorf("pricing: digital tier range %d-%d sheets is invalid",
				tier.MinSheets, tier.MaxSheets)
		}
	}

	piecesPerSheet := Imposition(in.ItemW, in.ItemH, in.PaperW, in.PaperH)
	if piecesPerSheet == 0 {
		return DigitalBreakdown{}, fmt.Errorf("pricing: digital item %gx%g cm does not fit paper %gx%g cm",
			in.ItemW, in.ItemH, in.PaperW, in.PaperH)
	}
	sheets := (in.Qty + piecesPerSheet - 1) / piecesPerSheet

	var pricePerSheet money.Piaster
	found := false
	for _, tier := range in.Tiers {
		if sheets >= tier.MinSheets && (tier.MaxSheets == 0 || sheets <= tier.MaxSheets) {
			pricePerSheet = tier.PricePerSheet
			found = true
			break // first matching tier wins
		}
	}
	if !found {
		return DigitalBreakdown{}, fmt.Errorf("pricing: no digital price tier covers %d sheets", sheets)
	}

	var finishing money.Piaster
	for _, f := range in.Finishing {
		if f.Rate < 0 {
			return DigitalBreakdown{}, fmt.Errorf("pricing: finishing %q rate must be >= 0, got %d", f.Label, f.Rate)
		}
		switch f.Basis {
		case "per_piece":
			finishing += f.Rate * money.Piaster(in.Qty)
		case "per_sheet", "per_face":
			// per_face: the rate already includes the chosen faces.
			finishing += f.Rate * money.Piaster(sheets)
		case "flat":
			finishing += f.Rate
		default:
			return DigitalBreakdown{}, fmt.Errorf("pricing: finishing %q has unknown basis %q", f.Label, f.Basis)
		}
	}

	b := DigitalBreakdown{
		PiecesPerSheet: piecesPerSheet,
		Sheets:         sheets,
		PricePerSheet:  pricePerSheet,
		PreFinishing:   pricePerSheet * money.Piaster(sheets),
		FinishingCost:  finishing,
	}
	b.Total = b.PreFinishing + b.FinishingCost
	b.PerPiece = money.Piaster(money.RoundHalfUp(int64(b.Total), int64(in.Qty)))
	return b, nil
}
