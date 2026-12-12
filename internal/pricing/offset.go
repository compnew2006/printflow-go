package pricing

import (
	"fmt"

	"printflow-go/internal/money"
)

// FinishingService is one offset finishing service (cutting, lamination,
// ...). Basis says what Rate is charged per:
//
//	per_piece  Rate x Qty
//	per_sheet  Rate x Sheets (pulls + waste)
//	per_face   Rate x Sheets — the rate already includes the chosen
//	           faces (e.g. a two-sided lamination rate is entered as
//	           the combined per-sheet price), so there is no separate
//	           faces count in OffsetInput
//	flat       Rate once
//
// An unknown Basis is an error, never a silent zero.
type FinishingService struct {
	Label string
	Basis string
	Rate  money.Piaster
}

// OffsetInput is everything needed to cost an offset job. PlatePrice and
// ImpressionPrice are per-colour prices; both are multiplied by Colours.
type OffsetInput struct {
	Qty             int
	PiecesPerSheet  int
	WasteSheets     int
	Colours         int
	PaperPrice      money.Piaster // per sheet
	PlatePrice      money.Piaster // per colour
	ImpressionPrice money.Piaster // per colour
	Finishing       []FinishingService
}

// OffsetBreakdown is the costed offset job. TotalCost is the full cost
// BEFORE profit — feed it to Total for profit/discount/VAT.
type OffsetBreakdown struct {
	Pulls         int // sheets printed: ceil(Qty / PiecesPerSheet)
	Sheets        int // Pulls + WasteSheets (paper actually consumed)
	PaperCost     money.Piaster
	PrintCost     money.Piaster // plates + impressions, per colour
	FinishingCost money.Piaster
	TotalCost     money.Piaster
}

// OffsetCost costs an offset job. Finishing services are summed into
// TotalCost before profit — the original demo omitted them from the
// total (audit bug B1), which this fixes.
func OffsetCost(in OffsetInput) (OffsetBreakdown, error) {
	if in.Qty <= 0 {
		return OffsetBreakdown{}, fmt.Errorf("pricing: offset qty must be > 0, got %d", in.Qty)
	}
	if in.PiecesPerSheet <= 0 {
		return OffsetBreakdown{}, fmt.Errorf("pricing: offset pieces per sheet must be > 0, got %d", in.PiecesPerSheet)
	}
	if in.WasteSheets < 0 {
		return OffsetBreakdown{}, fmt.Errorf("pricing: offset waste sheets must be >= 0, got %d", in.WasteSheets)
	}
	if in.Colours <= 0 {
		return OffsetBreakdown{}, fmt.Errorf("pricing: offset colours must be > 0, got %d", in.Colours)
	}
	if in.PaperPrice < 0 || in.PlatePrice < 0 || in.ImpressionPrice < 0 {
		return OffsetBreakdown{}, fmt.Errorf("pricing: offset prices must be >= 0, got paper %d, plate %d, impression %d",
			in.PaperPrice, in.PlatePrice, in.ImpressionPrice)
	}

	pulls := (in.Qty + in.PiecesPerSheet - 1) / in.PiecesPerSheet
	sheets := pulls + in.WasteSheets

	var finishing money.Piaster
	for _, f := range in.Finishing {
		if f.Rate < 0 {
			return OffsetBreakdown{}, fmt.Errorf("pricing: finishing %q rate must be >= 0, got %d", f.Label, f.Rate)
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
			return OffsetBreakdown{}, fmt.Errorf("pricing: finishing %q has unknown basis %q", f.Label, f.Basis)
		}
	}

	b := OffsetBreakdown{
		Pulls:         pulls,
		Sheets:        sheets,
		PaperCost:     in.PaperPrice * money.Piaster(sheets),
		PrintCost:     (in.PlatePrice + in.ImpressionPrice) * money.Piaster(in.Colours),
		FinishingCost: finishing,
	}
	b.TotalCost = b.PaperCost + b.PrintCost + b.FinishingCost
	return b, nil
}
