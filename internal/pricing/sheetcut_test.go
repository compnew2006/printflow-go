package pricing_test

import (
	"math"
	"testing"

	"printflow-go/internal/pricing"
)

// EgyPrint item 5 exact example: sheet 122x244 cm, piece 30x20 cm,
// kerf 3 mm, qty 20, sheet price 300 EGP (30000 piasters)
// -> 48 pieces/sheet, 1 sheet, waste 3.3%, cost 15.00 EGP/piece.
func TestSheetCutExactExample(t *testing.T) {
	got, err := pricing.SheetCut(pricing.SheetCutInput{
		SheetW: 122, SheetH: 244,
		PieceW: 30, PieceH: 20,
		KerfMM: 3, Qty: 20, SheetPrice: 30000,
		AllowRotation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.PiecesPerSheet != 48 {
		t.Fatalf("PiecesPerSheet = %d, want 48", got.PiecesPerSheet)
	}
	if got.SheetsNeeded != 1 {
		t.Fatalf("SheetsNeeded = %d, want 1", got.SheetsNeeded)
	}
	if got.WastePctTenths != 33 {
		t.Fatalf("WastePctTenths = %d, want 33 (3.3%%)", got.WastePctTenths)
	}
	if got.CostPerPiece != 1500 {
		t.Fatalf("CostPerPiece = %d piasters, want 1500 (15.00 EGP)", got.CostPerPiece)
	}
	if got.TotalCost != 30000 {
		t.Fatalf("TotalCost = %d, want 30000", got.TotalCost)
	}
	if got.Cols*got.Rows != 48 {
		t.Fatalf("layout %dx%d does not multiply to 48", got.Cols, got.Rows)
	}
	// Both orientations fit 48 here; the straight one wins the tie.
	if got.Rotated {
		t.Fatalf("Rotated = true, want false on a tie (straight %dx%d)", got.Cols, got.Rows)
	}
	if got.Cols != 4 || got.Rows != 12 {
		t.Fatalf("layout = %dx%d, want 4x12", got.Cols, got.Rows)
	}
}

// Rotation is used only when it fits strictly more, and only when
// allowed: sheet 100x70, piece 60x30, no kerf -> straight 1x2=2,
// rotated 3x1=3.
func TestSheetCutRotation(t *testing.T) {
	base := pricing.SheetCutInput{
		SheetW: 100, SheetH: 70, PieceW: 60, PieceH: 30,
		Qty: 3, SheetPrice: 9000,
	}
	rot := base
	rot.AllowRotation = true
	got, err := pricing.SheetCut(rot)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Rotated || got.PiecesPerSheet != 3 || got.Cols != 3 || got.Rows != 1 {
		t.Fatalf("rotated layout = %+v, want rotated 3x1=3", got)
	}
	if got.PieceW != 30 || got.PieceH != 60 {
		t.Fatalf("oriented piece = %gx%g, want 30x60", got.PieceW, got.PieceH)
	}
	if got.SheetsNeeded != 1 || got.CostPerPiece != 3000 {
		t.Fatalf("sheets/cost = %d/%d, want 1/3000", got.SheetsNeeded, got.CostPerPiece)
	}

	got, err = pricing.SheetCut(base) // AllowRotation false
	if err != nil {
		t.Fatal(err)
	}
	if got.Rotated || got.PiecesPerSheet != 2 || got.SheetsNeeded != 2 {
		t.Fatalf("unrotated = %+v, want straight 2/sheet, 2 sheets", got)
	}
}

// Kerf is consumed between pieces, not at the sheet edges:
// 50x50 pieces on a 100x100 sheet fit 4 with no kerf, but a 3 mm
// kerf makes two across need 100.3 cm, so only 1 fits.
func TestSheetCutKerf(t *testing.T) {
	base := pricing.SheetCutInput{
		SheetW: 100, SheetH: 100, PieceW: 50, PieceH: 50,
		Qty: 4, SheetPrice: 10000, AllowRotation: true,
	}
	got, err := pricing.SheetCut(base)
	if err != nil {
		t.Fatal(err)
	}
	if got.PiecesPerSheet != 4 || got.WastePctTenths != 0 {
		t.Fatalf("no kerf = %+v, want 4/sheet, 0 waste", got)
	}
	withKerf := base
	withKerf.KerfMM = 3
	got, err = pricing.SheetCut(withKerf)
	if err != nil {
		t.Fatal(err)
	}
	if got.PiecesPerSheet != 1 || got.SheetsNeeded != 4 {
		t.Fatalf("kerf 3mm = %+v, want 1/sheet, 4 sheets", got)
	}
}

// Sheets needed rounds up and cost/piece is total sheet cost over the
// requested qty (not over sheet capacity), rounded half up to the
// piaster: qty 49 at 48/sheet -> 2 sheets, 60000/49 = 1224.49 -> 1224.
func TestSheetCutSheetsAndCostRounding(t *testing.T) {
	got, err := pricing.SheetCut(pricing.SheetCutInput{
		SheetW: 122, SheetH: 244, PieceW: 30, PieceH: 20,
		KerfMM: 3, Qty: 49, SheetPrice: 30000, AllowRotation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.SheetsNeeded != 2 || got.TotalCost != 60000 || got.CostPerPiece != 1224 {
		t.Fatalf("got sheets=%d total=%d perPiece=%d, want 2/60000/1224",
			got.SheetsNeeded, got.TotalCost, got.CostPerPiece)
	}
}

// Regression: a tiny piece must be rejected, never overflow
// cols*rows into a negative PiecesPerSheet that slips past the
// does-not-fit guard (piece 1e-9 cm on a 100x100 sheet fits ~1e11
// across; the product overflows int). Minimum dimension is 0.1 cm
// (1 mm), cols/rows are capped, and pieces/sheet is capped — a
// layout denser than the caps is an error, not a wrapped count.
func TestSheetCutRejectsTinyPieceOverflow(t *testing.T) {
	for name, in := range map[string]pricing.SheetCutInput{
		"tiny piece": {
			SheetW: 100, SheetH: 100, PieceW: 1e-9, PieceH: 1e-9,
			Qty: 1, SheetPrice: 10000, AllowRotation: true,
		},
		"piece below 1mm": {
			SheetW: 100, SheetH: 100, PieceW: 0.01, PieceH: 10,
			Qty: 1, SheetPrice: 10000, AllowRotation: true,
		},
		"sheet below 1mm": {
			SheetW: 0.01, SheetH: 100, PieceW: 0.01, PieceH: 10,
			Qty: 1, SheetPrice: 10000,
		},
		// At the 1 mm minimum on the largest sheet the grid is
		// 10,000x10,000 = 100M pieces — over the pieces cap.
		"too dense": {
			SheetW: 1000, SheetH: 1000, PieceW: 0.1, PieceH: 0.1,
			Qty: 1, SheetPrice: 10000, AllowRotation: true,
		},
	} {
		got, err := pricing.SheetCut(in)
		if err == nil {
			t.Errorf("%s: expected error, got %+v", name, got)
		}
		if got.PiecesPerSheet < 0 {
			t.Errorf("%s: PiecesPerSheet overflowed to %d", name, got.PiecesPerSheet)
		}
	}
}

func TestSheetCutRejectsBadInputs(t *testing.T) {
	valid := pricing.SheetCutInput{
		SheetW: 122, SheetH: 244, PieceW: 30, PieceH: 20,
		KerfMM: 3, Qty: 20, SheetPrice: 30000, AllowRotation: true,
	}
	cases := map[string]func(*pricing.SheetCutInput){
		"zero sheet width":  func(in *pricing.SheetCutInput) { in.SheetW = 0 },
		"negative sheet":    func(in *pricing.SheetCutInput) { in.SheetH = -1 },
		"zero piece":        func(in *pricing.SheetCutInput) { in.PieceW = 0 },
		"NaN piece":         func(in *pricing.SheetCutInput) { in.PieceH = math.NaN() },
		"infinite sheet":    func(in *pricing.SheetCutInput) { in.SheetW = math.Inf(1) },
		"negative kerf":     func(in *pricing.SheetCutInput) { in.KerfMM = -0.1 },
		"NaN kerf":          func(in *pricing.SheetCutInput) { in.KerfMM = math.NaN() },
		"zero qty":          func(in *pricing.SheetCutInput) { in.Qty = 0 },
		"negative price":    func(in *pricing.SheetCutInput) { in.SheetPrice = -1 },
		"piece too big":     func(in *pricing.SheetCutInput) { in.PieceW, in.PieceH = 300, 300 },
		"piece too big one": func(in *pricing.SheetCutInput) { in.PieceW, in.PieceH = 250, 10 },
	}
	for name, mutate := range cases {
		in := valid
		mutate(&in)
		if _, err := pricing.SheetCut(in); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
	}
}
