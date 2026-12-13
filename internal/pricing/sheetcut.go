package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// Sheet-cut calculator (EgyPrint item 5): how many pieces cut from one
// sheet, how many sheets a quantity needs, the layout waste, and the
// sheet cost carried by each requested piece.
//
// This extends the existing imposition fit (Imposition/SuggestPieces,
// digital.go/offset.go) with the two things that fit cannot express:
// a saw/blade kerf consumed between pieces, and the chosen layout
// (columns x rows, straight or rotated) the page draws. With kerf 0
// and rotation allowed, PiecesPerSheet equals
// Imposition(pieceW, pieceH, sheetW, sheetH).

// SheetCutInput is one sheet-cut calculation. Sheet and piece
// dimensions are centimetres; KerfMM is millimetres (the unit blades
// are specified in) and may be 0. SheetPrice is piasters per sheet.
type SheetCutInput struct {
	SheetW float64
	SheetH float64
	PieceW float64
	PieceH float64
	KerfMM float64
	Qty    int
	// SheetPrice is the cost of one whole sheet, piasters, >= 0.
	SheetPrice money.Piaster
	// AllowRotation lets the layout turn every piece 90 degrees when
	// that fits strictly more pieces. A tie keeps the straight layout.
	AllowRotation bool
}

// SheetCutResult is the calculated layout and its cost.
type SheetCutResult struct {
	Cols           int
	Rows           int
	PiecesPerSheet int // Cols x Rows
	Rotated        bool
	// PieceW/PieceH are the piece dimensions as laid out (swapped
	// when Rotated), for drawing the layout.
	PieceW float64
	PieceH float64
	// SheetsNeeded is ceil(Qty / PiecesPerSheet).
	SheetsNeeded int
	// WastePctTenths is the unused share of one full sheet's area in
	// tenths of a percent (33 = 3.3%), rounded half up. It is a
	// property of the layout, not of Qty: a part-filled last sheet
	// does not change it.
	WastePctTenths int
	TotalCost      money.Piaster // SheetsNeeded x SheetPrice
	// CostPerPiece is TotalCost over the requested Qty (not over
	// sheet capacity), rounded half up to the piaster.
	CostPerPiece money.Piaster
}

// SheetCut lays PieceW x PieceH pieces on a SheetW x SheetH sheet in a
// straight grid (all pieces the same orientation — no mixed/nested
// layouts), optionally rotated, with KerfMM lost between neighbouring
// pieces. Kerf is not charged at the sheet edges: n pieces across
// need n*piece + (n-1)*kerf <= sheet, i.e. the existing fit() applied
// to (sheet+kerf)/(piece+kerf).
func SheetCut(in SheetCutInput) (SheetCutResult, error) {
	if !(in.SheetW > 0) || !(in.SheetH > 0) || math.IsInf(in.SheetW, 0) || math.IsInf(in.SheetH, 0) {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut sheet dimensions must be > 0, got %gx%g cm", in.SheetW, in.SheetH)
	}
	if !(in.PieceW > 0) || !(in.PieceH > 0) || math.IsInf(in.PieceW, 0) || math.IsInf(in.PieceH, 0) {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut piece dimensions must be > 0, got %gx%g cm", in.PieceW, in.PieceH)
	}
	if !(in.KerfMM >= 0) || math.IsInf(in.KerfMM, 0) {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut kerf must be >= 0 mm, got %g", in.KerfMM)
	}
	if in.Qty <= 0 {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut qty must be > 0, got %d", in.Qty)
	}
	if in.SheetPrice < 0 {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut sheet price must be >= 0, got %d", in.SheetPrice)
	}

	kerf := in.KerfMM / 10 // cm
	cols := fit(in.SheetW+kerf, in.PieceW+kerf)
	rows := fit(in.SheetH+kerf, in.PieceH+kerf)
	res := SheetCutResult{Cols: cols, Rows: rows, PieceW: in.PieceW, PieceH: in.PieceH}
	if in.AllowRotation {
		rCols := fit(in.SheetW+kerf, in.PieceH+kerf)
		rRows := fit(in.SheetH+kerf, in.PieceW+kerf)
		if rCols*rRows > cols*rows {
			res.Cols, res.Rows = rCols, rRows
			res.PieceW, res.PieceH = in.PieceH, in.PieceW
			res.Rotated = true
		}
	}
	res.PiecesPerSheet = res.Cols * res.Rows
	if res.PiecesPerSheet == 0 {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut piece %gx%g cm does not fit sheet %gx%g cm",
			in.PieceW, in.PieceH, in.SheetW, in.SheetH)
	}

	res.SheetsNeeded = (in.Qty + res.PiecesPerSheet - 1) / res.PiecesPerSheet
	if in.SheetPrice > 0 && int64(res.SheetsNeeded) > math.MaxInt64/int64(in.SheetPrice) {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut total cost overflows (%d sheets x %d piasters)",
			res.SheetsNeeded, in.SheetPrice)
	}
	res.TotalCost = in.SheetPrice * money.Piaster(res.SheetsNeeded)
	res.CostPerPiece = money.Piaster(money.RoundHalfUp(int64(res.TotalCost), int64(in.Qty)))

	sheetArea := in.SheetW * in.SheetH
	usedArea := float64(res.PiecesPerSheet) * in.PieceW * in.PieceH
	waste := 1 - usedArea/sheetArea
	if waste < 0 {
		waste = 0 // float dust on an exact fit; kerf area is layout waste, already counted
	}
	res.WastePctTenths = int(math.Floor(waste*1000 + 0.5))
	return res, nil
}
