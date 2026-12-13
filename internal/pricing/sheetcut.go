package pricing

import (
	"fmt"
	"math"
	"math/bits"

	"printflow-go/internal/money"
)

// Sheet-cut bounds. The dimension range keeps fit() ratios sane: a
// piece below 1 mm is not a print piece, and without a minimum a
// tiny piece (e.g. 1e-9 cm) makes cols*rows overflow int and wrap
// negative, slipping past the does-not-fit guard. The cols/rows and
// pieces caps are checked before multiplying, so no layout count
// can wrap even if the dimension bounds ever change.
const (
	MinSheetCutDimCM  = 0.1    // 1 mm
	MaxSheetCutDimCM  = 1000.0 // 10 m, beyond any real sheet
	MaxSheetCutKerfMM = 50.0
	MaxSheetCutQty    = 10_000_000
	MaxSheetCutCols   = 10_000
	MaxSheetCutRows   = 10_000
	MaxSheetCutPieces = 10_000_000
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
// Imposition(pieceW, pieceH, sheetW, sheetH) in layouts SheetCut
// accepts; where no piece fits Imposition returns 0 while SheetCut
// errors (422 in the UI), and over-cap layouts are rejected here
// while Imposition still returns the count.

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
	if !(in.SheetW >= MinSheetCutDimCM) || !(in.SheetH >= MinSheetCutDimCM) ||
		in.SheetW > MaxSheetCutDimCM || in.SheetH > MaxSheetCutDimCM {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut sheet dimensions must be %g-%g cm, got %gx%g cm",
			MinSheetCutDimCM, MaxSheetCutDimCM, in.SheetW, in.SheetH)
	}
	if !(in.PieceW >= MinSheetCutDimCM) || !(in.PieceH >= MinSheetCutDimCM) ||
		in.PieceW > MaxSheetCutDimCM || in.PieceH > MaxSheetCutDimCM {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut piece dimensions must be %g-%g cm, got %gx%g cm",
			MinSheetCutDimCM, MaxSheetCutDimCM, in.PieceW, in.PieceH)
	}
	if !(in.KerfMM >= 0) || in.KerfMM > MaxSheetCutKerfMM {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut kerf must be 0-%g mm, got %g", MaxSheetCutKerfMM, in.KerfMM)
	}
	if in.Qty <= 0 || in.Qty > MaxSheetCutQty {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut qty must be 1-%d, got %d", MaxSheetCutQty, in.Qty)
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
		// Compare layouts without multiplying into overflow:
		// bits.Mul64 gives the full 128-bit product.
		if layoutGreater(rCols, rRows, cols, rows) {
			res.Cols, res.Rows = rCols, rRows
			res.PieceW, res.PieceH = in.PieceH, in.PieceW
			res.Rotated = true
		}
	}
	if res.Cols <= 0 || res.Rows <= 0 {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut piece %gx%g cm does not fit sheet %gx%g cm",
			in.PieceW, in.PieceH, in.SheetW, in.SheetH)
	}
	// Cap before multiplying (division check), so PiecesPerSheet
	// can never wrap: a denser layout is an error, not a count.
	if res.Cols > MaxSheetCutCols || res.Rows > MaxSheetCutRows ||
		res.Rows > MaxSheetCutPieces/res.Cols {
		return SheetCutResult{}, fmt.Errorf("pricing: sheet-cut layout %dx%d exceeds caps (%d cols, %d rows, %d pieces per sheet)",
			res.Cols, res.Rows, MaxSheetCutCols, MaxSheetCutRows, MaxSheetCutPieces)
	}
	res.PiecesPerSheet = res.Cols * res.Rows
	if res.PiecesPerSheet <= 0 {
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

// layoutGreater reports whether aCols*aRows > bCols*bRows, comparing
// the full 128-bit products so the comparison itself cannot overflow
// (non-positive sides count as 0 pieces).
func layoutGreater(aCols, aRows, bCols, bRows int) bool {
	prod := func(cols, rows int) (uint64, uint64) {
		if cols <= 0 || rows <= 0 {
			return 0, 0
		}
		return bits.Mul64(uint64(cols), uint64(rows))
	}
	aHi, aLo := prod(aCols, aRows)
	bHi, bLo := prod(bCols, bRows)
	return aHi > bHi || (aHi == bHi && aLo > bLo)
}
