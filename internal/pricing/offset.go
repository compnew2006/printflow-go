package pricing

import (
	"fmt"
	"math"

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
//
// ItemW/ItemH/PaperW/PaperH (centimetres) are optional: when all four
// are given, the breakdown carries the suggested pieces per sheet and
// Warnings can flag a pieces-per-sheet left at 1. Zero means unknown.
type OffsetInput struct {
	Qty             int
	PiecesPerSheet  int
	WasteSheets     int
	Colours         int
	PaperPrice      money.Piaster // per sheet
	PlatePrice      money.Piaster // per colour
	ImpressionPrice money.Piaster // per colour
	Finishing       []FinishingService
	ItemW           float64
	ItemH           float64
	PaperW          float64
	PaperH          float64
}

// OffsetBreakdown is the costed offset job. TotalCost is the full cost
// BEFORE profit — feed it to Total for profit/discount/VAT.
type OffsetBreakdown struct {
	Pulls                   int // sheets printed: ceil(Qty / PiecesPerSheet)
	Sheets                  int // Pulls + WasteSheets (paper actually consumed)
	PaperCost               money.Piaster
	PrintCost               money.Piaster // plates + impressions, per colour
	FinishingCost           money.Piaster
	TotalCost               money.Piaster
	PiecesPerSheet          int // as entered
	SuggestedPiecesPerSheet int // fit from item/paper sizes; 0 when sizes unknown
}

// SuggestPieces returns how many items of itemW x itemH cm fit on a
// paperW x paperH cm sheet — the same floor fit as Imposition, both
// orientations. It returns 0 when any size is unknown (zero, negative,
// or NaN) or the item does not fit.
func SuggestPieces(itemW, itemH, paperW, paperH float64) int {
	return Imposition(itemW, itemH, paperW, paperH)
}

// Warnings returns user-facing warnings about the costed job. It warns
// when pieces per sheet is 1 but the item would fit 4 or more per
// sheet — the original demo defaulted pieces/sheet to 1 with no
// suggestion, silently inflating the sheet count (audit trap).
func (b OffsetBreakdown) Warnings() []string {
	if b.PiecesPerSheet == 1 && b.SuggestedPiecesPerSheet >= 4 {
		return []string{fmt.Sprintf(
			"تنبيه: عدد القطع في الفرخ 1، لكن مقاس الشغل يسمح بـ %s في الفرخ — راجع عدد القطع قبل ما تكمل عشان عدد الأفرخ ما يزيدش على الفاضي",
			ArabicCountLabel(b.SuggestedPiecesPerSheet, "قطعة", "قطعتان", "قطع"))}
	}
	return nil
}

// OffsetCost costs an offset job. Finishing services are summed into
// TotalCost before profit — the original demo omitted them from the
// total (audit bug B1), which this fixes. Every product and sum is
// overflow-checked here (ErrOverflow): no caller cap is load-bearing
// for correctness, however large the entered qty or rates.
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
	// Sizes are optional (0 = unknown), but a negative, NaN, or
	// infinite size is an entry error, not "unknown".
	if !(in.ItemW >= 0) || !(in.ItemH >= 0) || !(in.PaperW >= 0) || !(in.PaperH >= 0) ||
		math.IsInf(in.ItemW, 0) || math.IsInf(in.ItemH, 0) || math.IsInf(in.PaperW, 0) || math.IsInf(in.PaperH, 0) {
		return OffsetBreakdown{}, fmt.Errorf("pricing: offset item/paper dimensions must be >= 0, got item %gx%g cm, paper %gx%g cm",
			in.ItemW, in.ItemH, in.PaperW, in.PaperH)
	}

	// Ceil division written so Qty near MaxInt cannot wrap.
	pulls := (in.Qty-1)/in.PiecesPerSheet + 1
	sheets64, ok := addNonNeg(int64(pulls), int64(in.WasteSheets))
	if !ok {
		return OffsetBreakdown{}, ErrOverflow
	}
	sheets := int(sheets64)

	var finishing int64
	for _, f := range in.Finishing {
		if f.Rate < 0 {
			return OffsetBreakdown{}, fmt.Errorf("pricing: finishing %q rate must be >= 0, got %d", f.Label, f.Rate)
		}
		var mult int64
		switch f.Basis {
		case "per_piece":
			mult = int64(in.Qty)
		case "per_sheet", "per_face":
			// per_face: the rate already includes the chosen faces.
			mult = int64(sheets)
		case "flat":
			mult = 1
		default:
			return OffsetBreakdown{}, fmt.Errorf("pricing: finishing %q has unknown basis %q", f.Label, f.Basis)
		}
		prod, ok := mulNonNeg(int64(f.Rate), mult)
		if !ok {
			return OffsetBreakdown{}, ErrOverflow
		}
		if finishing, ok = addNonNeg(finishing, prod); !ok {
			return OffsetBreakdown{}, ErrOverflow
		}
	}

	paperCost, ok := mulNonNeg(int64(in.PaperPrice), int64(sheets))
	if !ok {
		return OffsetBreakdown{}, ErrOverflow
	}
	platePlus, ok := addNonNeg(int64(in.PlatePrice), int64(in.ImpressionPrice))
	if !ok {
		return OffsetBreakdown{}, ErrOverflow
	}
	printCost, ok := mulNonNeg(platePlus, int64(in.Colours))
	if !ok {
		return OffsetBreakdown{}, ErrOverflow
	}
	total, ok := addNonNeg(paperCost, printCost)
	if !ok {
		return OffsetBreakdown{}, ErrOverflow
	}
	if total, ok = addNonNeg(total, finishing); !ok {
		return OffsetBreakdown{}, ErrOverflow
	}

	return OffsetBreakdown{
		Pulls:                   pulls,
		Sheets:                  sheets,
		PaperCost:               money.Piaster(paperCost),
		PrintCost:               money.Piaster(printCost),
		FinishingCost:           money.Piaster(finishing),
		TotalCost:               money.Piaster(total),
		PiecesPerSheet:          in.PiecesPerSheet,
		SuggestedPiecesPerSheet: SuggestPieces(in.ItemW, in.ItemH, in.PaperW, in.PaperH),
	}, nil
}
