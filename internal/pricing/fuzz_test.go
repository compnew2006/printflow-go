package pricing_test

import (
	"errors"
	"math"
	"math/big"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// roundHalfUpBig is the exact oracle for RoundHalfUp on non-negative
// inputs: floor((2n + d) / 2d) computed with big.Int.
func roundHalfUpBig(n, d *big.Int) *big.Int {
	num := new(big.Int).Lsh(new(big.Int).Set(n), 1)
	num.Add(num, d)
	den := new(big.Int).Lsh(new(big.Int).Set(d), 1)
	return num.Quo(num, den)
}

// FuzzTotal drives pricing.Total over the full input space and checks
// it against a big.Int oracle plus the pipeline invariants: VAT only
// on the discounted net, nothing negative, discount clamped, and any
// exact result past int64 rejected with ErrOverflow instead of
// wrapping. Monotonicity: one more piaster of cost never lowers the
// grand total.
func FuzzTotal(f *testing.F) {
	// Reference job: cost 1010.00, profit 20%, discount 10%, VAT 14%
	// -> grand 1243.51.
	f.Add(int64(101000), 20, int64(12120), 14)
	f.Add(int64(0), 0, int64(0), 0)
	f.Add(int64(100_000_000_000_000), 1000, int64(0), 14) // handler caps
	f.Add(int64(math.MaxInt64), 1000, int64(0), 14)
	f.Add(int64(math.MaxInt64), 0, int64(0), 0)
	f.Add(int64(-1), 20, int64(0), 14)
	f.Fuzz(func(t *testing.T, cost int64, profitPct int, discount int64, vatPct int) {
		after, net, vat, grand, err := pricing.Total(
			money.Piaster(cost), profitPct, money.Piaster(discount), vatPct)

		if cost < 0 || profitPct < 0 || vatPct < 0 {
			if err == nil {
				t.Fatalf("Total(%d,%d,%d,%d): negative input accepted", cost, profitPct, discount, vatPct)
			}
			return
		}

		// Oracle in exact arithmetic.
		hundred := big.NewInt(100)
		profit := roundHalfUpBig(
			new(big.Int).Mul(big.NewInt(cost), big.NewInt(int64(profitPct))), hundred)
		wantAfter := new(big.Int).Add(big.NewInt(cost), profit)
		clamped := discount
		if clamped < 0 {
			clamped = 0
		}
		if big.NewInt(clamped).Cmp(wantAfter) > 0 {
			// discount > afterProfit: net = 0 (only reachable when
			// wantAfter fits int64, checked below via overflow path).
			clamped = -1 // sentinel: net is 0
		}
		wantNet := new(big.Int)
		if clamped >= 0 {
			wantNet.Sub(wantAfter, big.NewInt(clamped))
		}
		wantVAT := roundHalfUpBig(
			new(big.Int).Mul(wantNet, big.NewInt(int64(vatPct))), hundred)
		wantGrand := new(big.Int).Add(wantNet, wantVAT)

		// Overflow is judged on intermediates too: cost*profitPct
		// and net*vatPct must themselves fit int64.
		profitProd := new(big.Int).Mul(big.NewInt(cost), big.NewInt(int64(profitPct)))
		vatProd := new(big.Int).Mul(wantNet, big.NewInt(int64(vatPct)))
		fits := profitProd.IsInt64() && wantAfter.IsInt64() &&
			vatProd.IsInt64() && wantGrand.IsInt64()

		if !fits {
			if !errors.Is(err, pricing.ErrOverflow) {
				t.Fatalf("Total(%d,%d,%d,%d): err=%v, want ErrOverflow (after=%s grand=%s)",
					cost, profitPct, discount, vatPct, err, wantAfter, wantGrand)
			}
			if after != 0 || net != 0 || vat != 0 || grand != 0 {
				t.Fatalf("Total overflow must zero returns, got %d %d %d %d", after, net, vat, grand)
			}
			return
		}
		if err != nil {
			t.Fatalf("Total(%d,%d,%d,%d): unexpected err %v", cost, profitPct, discount, vatPct, err)
		}
		if int64(after) != wantAfter.Int64() || int64(net) != wantNet.Int64() ||
			int64(vat) != wantVAT.Int64() || int64(grand) != wantGrand.Int64() {
			t.Fatalf("Total(%d,%d,%d,%d) = %d/%d/%d/%d, want %s/%s/%s/%s",
				cost, profitPct, discount, vatPct, after, net, vat, grand,
				wantAfter, wantNet, wantVAT, wantGrand)
		}
		// Invariants: VAT after discount, nothing negative.
		if after < money.Piaster(cost) || net < 0 || net > after || vat < 0 || grand != net+vat {
			t.Fatalf("Total(%d,%d,%d,%d) broke invariants: %d/%d/%d/%d",
				cost, profitPct, discount, vatPct, after, net, vat, grand)
		}
		// Monotonicity in cost (same percentages and discount).
		if cost < math.MaxInt64 {
			_, _, _, grand2, err2 := pricing.Total(
				money.Piaster(cost+1), profitPct, money.Piaster(discount), vatPct)
			if err2 == nil && grand2 < grand {
				t.Fatalf("Total not monotone: cost %d grand %d, cost %d grand %d",
					cost, grand, cost+1, grand2)
			}
		}
	})
}

// FuzzOffsetCost checks OffsetCost against a big.Int oracle: exact
// pulls/sheets and component costs, or ErrOverflow when any product
// or sum passes int64 — never a wrapped total.
func FuzzOffsetCost(f *testing.F) {
	// Reference job: 1000 pieces, 8/sheet, waste 5, 1 colour.
	f.Add(1000, 8, 5, 1, int64(600), int64(12000), int64(11000), int64(5), int64(300))
	f.Add(1, 1, 0, 1, int64(0), int64(0), int64(0), int64(0), int64(0))
	f.Add(math.MaxInt32, 1, math.MaxInt32, 4, int64(math.MaxInt64), int64(1), int64(1), int64(1), int64(1))
	f.Fuzz(func(t *testing.T, qty, pieces, waste, colours int,
		paper, plate, impression, finPiece, finSheet int64) {
		in := pricing.OffsetInput{
			Qty: qty, PiecesPerSheet: pieces, WasteSheets: waste, Colours: colours,
			PaperPrice: money.Piaster(paper), PlatePrice: money.Piaster(plate),
			ImpressionPrice: money.Piaster(impression),
			Finishing: []pricing.FinishingService{
				{Label: "قص", Basis: "per_piece", Rate: money.Piaster(finPiece)},
				{Label: "سولفان", Basis: "per_sheet", Rate: money.Piaster(finSheet)},
			},
		}
		b, err := pricing.OffsetCost(in)
		if qty <= 0 || pieces <= 0 || waste < 0 || colours <= 0 ||
			paper < 0 || plate < 0 || impression < 0 || finPiece < 0 || finSheet < 0 {
			if err == nil {
				t.Fatalf("OffsetCost(%+v): invalid input accepted", in)
			}
			return
		}
		pulls := (int64(qty)-1)/int64(pieces) + 1
		sheets := new(big.Int).Add(big.NewInt(pulls), big.NewInt(int64(waste)))
		mul := func(a int64, b *big.Int) *big.Int {
			return new(big.Int).Mul(big.NewInt(a), b)
		}
		finishing := new(big.Int).Add(
			mul(finPiece, big.NewInt(int64(qty))), mul(finSheet, sheets))
		paperCost := mul(paper, sheets)
		platePlus := new(big.Int).Add(big.NewInt(plate), big.NewInt(impression))
		printCost := new(big.Int).Mul(platePlus, big.NewInt(int64(colours)))
		total := new(big.Int).Add(paperCost, printCost)
		total.Add(total, finishing)

		fits := sheets.IsInt64() && finishing.IsInt64() && paperCost.IsInt64() &&
			platePlus.IsInt64() && printCost.IsInt64() && total.IsInt64() &&
			mul(finPiece, big.NewInt(int64(qty))).IsInt64() &&
			mul(finSheet, sheets).IsInt64()
		if !fits {
			if !errors.Is(err, pricing.ErrOverflow) {
				t.Fatalf("OffsetCost(%+v): err=%v, want ErrOverflow (total=%s)", in, err, total)
			}
			return
		}
		if err != nil {
			t.Fatalf("OffsetCost(%+v): unexpected err %v", in, err)
		}
		if int64(b.Pulls) != pulls || int64(b.Sheets) != sheets.Int64() ||
			int64(b.PaperCost) != paperCost.Int64() ||
			int64(b.PrintCost) != printCost.Int64() ||
			int64(b.FinishingCost) != finishing.Int64() ||
			int64(b.TotalCost) != total.Int64() {
			t.Fatalf("OffsetCost(%+v) = %+v, want pulls %d sheets %s total %s",
				in, b, pulls, sheets, total)
		}
		if b.TotalCost < 0 || b.PaperCost < 0 || b.PrintCost < 0 || b.FinishingCost < 0 {
			t.Fatalf("OffsetCost(%+v) negative component: %+v", in, b)
		}
	})
}
