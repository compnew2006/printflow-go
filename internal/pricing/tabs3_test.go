package pricing_test

import (
	"math"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// Basis maths only until the Stage 4 checkpoint confirms the exact
// formulas from the original ([يحتاج تحققًا] on all four functions).
//
// Paper prints & services has no function here: per the plan it
// reuses offset/digital + finishing, so no separate formula is
// invented for it.

func TestExternalBasisMaths(t *testing.T) {
	// 10,000 piasters external cost + 25% margin = 12,500.
	got, err := pricing.ExternalCost(10_000, 25)
	if err != nil {
		t.Fatal(err)
	}
	if got != 12_500 {
		t.Fatalf("got %d, want 12500", got)
	}
}

func TestExternalMarginRoundsHalfUp(t *testing.T) {
	// 150 x 5% = 7.5 piasters margin -> 8 (half up), total 158.
	got, err := pricing.ExternalCost(150, 5)
	if err != nil {
		t.Fatal(err)
	}
	if got != 158 {
		t.Fatalf("got %d, want 158", got)
	}
	// 333 x 10% = 33.3 piasters margin -> 33, total 366.
	got, err = pricing.ExternalCost(333, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got != 366 {
		t.Fatalf("got %d, want 366", got)
	}
}

func TestExternalZeroCostAndZeroMargin(t *testing.T) {
	got, err := pricing.ExternalCost(0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("zero cost: got %d, want 0", got)
	}
	got, err = pricing.ExternalCost(10_000, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != 10_000 {
		t.Fatalf("zero margin: got %d, want 10000", got)
	}
}

func TestExternalValidation(t *testing.T) {
	cases := []struct {
		name      string
		cost      money.Piaster
		marginPct int
	}{
		{"negative cost", -1, 25},
		{"negative margin", 10_000, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.ExternalCost(tc.cost, tc.marginPct)
			if err == nil {
				t.Fatalf("got %d, want error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestExternalOverflowRejected(t *testing.T) {
	cases := []struct {
		name      string
		cost      money.Piaster
		marginPct int
	}{
		{"max cost with margin", money.Piaster(math.MaxInt64), 100},
		{"max cost with 1% margin", money.Piaster(math.MaxInt64), 1},
		// 5e18 + 100% = 1e19 > MaxInt64.
		{"composition", 5_000_000_000_000_000_000, 100},
		{"huge margin", 10_000, math.MaxInt},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.ExternalCost(tc.cost, tc.marginPct)
			if err == nil {
				t.Fatalf("got %d, want overflow error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestExternalLargeFittingComposition(t *testing.T) {
	// cost = MaxInt64/2 with 100% margin: the raw product
	// cost x marginPct overflows int64, but the margin amount and
	// the total (MaxInt64-1) fit, so this must not be rejected.
	got, err := pricing.ExternalCost(money.Piaster(math.MaxInt64/2), 100)
	if err != nil {
		t.Fatal(err)
	}
	if got != money.Piaster(math.MaxInt64-1) {
		t.Fatalf("got %d, want %d", got, math.MaxInt64-1)
	}
	// Max cost with zero margin is itself.
	got, err = pricing.ExternalCost(money.Piaster(math.MaxInt64), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != money.Piaster(math.MaxInt64) {
		t.Fatalf("got %d, want %d", got, math.MaxInt64)
	}
}

func directSaleTiers() []pricing.PriceTier {
	// MinSheets/MaxSheets are quantity bounds here and
	// PricePerSheet is the price per unit (see DirectSaleCost).
	return []pricing.PriceTier{
		{MinSheets: 1, MaxSheets: 10, PricePerSheet: 500},
		{MinSheets: 11, MaxSheets: 100, PricePerSheet: 450},
		{MinSheets: 101, MaxSheets: 0, PricePerSheet: 400}, // open-ended top tier
	}
}

func TestDirectSaleBasisMaths(t *testing.T) {
	cases := []struct {
		qty  int
		want money.Piaster
	}{
		{1, 500},      // first tier, lower bound
		{10, 5_000},   // first tier, upper bound: 10 x 500
		{11, 4_950},   // second tier: 11 x 450
		{100, 45_000}, // second tier, upper bound: 100 x 450
		{101, 40_400}, // open-ended tier: 101 x 400
		{1000, 400_000},
	}
	for _, tc := range cases {
		got, err := pricing.DirectSaleCost(tc.qty, directSaleTiers())
		if err != nil {
			t.Fatalf("qty %d: %v", tc.qty, err)
		}
		if got != tc.want {
			t.Fatalf("qty %d: got %d, want %d", tc.qty, got, tc.want)
		}
	}
}

func TestDirectSaleFirstMatchingTierWins(t *testing.T) {
	tiers := []pricing.PriceTier{
		{MinSheets: 1, MaxSheets: 100, PricePerSheet: 500},
		{MinSheets: 50, MaxSheets: 0, PricePerSheet: 400},
	}
	got, err := pricing.DirectSaleCost(60, tiers)
	if err != nil {
		t.Fatal(err)
	}
	if got != 30_000 {
		t.Fatalf("got %d, want 30000 (first matching tier)", got)
	}
}

func TestDirectSaleNoCoveringTierErrors(t *testing.T) {
	// A quantity no tier covers is an error, never priced at 0.
	cases := []struct {
		name  string
		qty   int
		tiers []pricing.PriceTier
	}{
		{"gap between tiers", 15, []pricing.PriceTier{
			{MinSheets: 1, MaxSheets: 10, PricePerSheet: 500},
			{MinSheets: 21, MaxSheets: 0, PricePerSheet: 400},
		}},
		{"below first tier", 5, []pricing.PriceTier{
			{MinSheets: 10, MaxSheets: 0, PricePerSheet: 400},
		}},
		{"above last tier", 500, []pricing.PriceTier{
			{MinSheets: 1, MaxSheets: 100, PricePerSheet: 500},
		}},
		{"no tiers", 5, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.DirectSaleCost(tc.qty, tc.tiers)
			if err == nil {
				t.Fatalf("got %d, want no-covering-tier error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestDirectSaleZeroPriceTierAllowed(t *testing.T) {
	// An explicit zero price is a free product; only a missing tier
	// is an error.
	got, err := pricing.DirectSaleCost(5, []pricing.PriceTier{
		{MinSheets: 1, MaxSheets: 0, PricePerSheet: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestDirectSaleValidation(t *testing.T) {
	cases := []struct {
		name  string
		qty   int
		tiers []pricing.PriceTier
	}{
		{"zero qty", 0, directSaleTiers()},
		{"negative qty", -5, directSaleTiers()},
		// Task 13 rule: a zero-value tier is invalid, never a
		// silent zero price.
		{"zero-value tier", 5, []pricing.PriceTier{{}}},
		{"open-ended tier with min 0", 5, []pricing.PriceTier{
			{MinSheets: 0, MaxSheets: 0, PricePerSheet: 500},
		}},
		{"max below min", 5, []pricing.PriceTier{
			{MinSheets: 10, MaxSheets: 5, PricePerSheet: 500},
		}},
		{"negative min", 5, []pricing.PriceTier{
			{MinSheets: -1, MaxSheets: 10, PricePerSheet: 500},
		}},
		{"negative max", 5, []pricing.PriceTier{
			{MinSheets: 1, MaxSheets: -5, PricePerSheet: 500},
		}},
		{"negative price", 5, []pricing.PriceTier{
			{MinSheets: 1, MaxSheets: 10, PricePerSheet: -1},
		}},
		// Every tier is validated, even one the qty does not use
		// (same rule as DigitalCost).
		{"invalid unused tier", 5, []pricing.PriceTier{
			{MinSheets: 1, MaxSheets: 10, PricePerSheet: 500},
			{},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.DirectSaleCost(tc.qty, tc.tiers)
			if err == nil {
				t.Fatalf("got %d, want error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestDirectSaleOverflowRejected(t *testing.T) {
	cases := []struct {
		name  string
		qty   int
		tiers []pricing.PriceTier
	}{
		{"huge qty", math.MaxInt, []pricing.PriceTier{
			{MinSheets: 1, MaxSheets: 0, PricePerSheet: 2},
		}},
		{"huge price", 2, []pricing.PriceTier{
			{MinSheets: 1, MaxSheets: 0, PricePerSheet: money.Piaster(math.MaxInt64)},
		}},
		// 1e9 units x 1e10 piasters = 1e19 > MaxInt64.
		{"composition", 1_000_000_000, []pricing.PriceTier{
			{MinSheets: 1, MaxSheets: 0, PricePerSheet: 10_000_000_000},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.DirectSaleCost(tc.qty, tc.tiers)
			if err == nil {
				t.Fatalf("got %d, want overflow error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestNCRBasisMaths(t *testing.T) {
	// 3 copies x 2 colours x 100 books x 150 piasters = 90,000.
	got, err := pricing.NCRCost(3, 2, 100, 150)
	if err != nil {
		t.Fatal(err)
	}
	if got != 90_000 {
		t.Fatalf("got %d, want 90000", got)
	}
}

func TestNCRZeroPriceAllowed(t *testing.T) {
	got, err := pricing.NCRCost(3, 2, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestNCRValidation(t *testing.T) {
	cases := []struct {
		name    string
		copies  int
		colours int
		qty     int
		price   money.Piaster
	}{
		{"zero copies", 0, 2, 100, 150},
		{"negative copies", -3, 2, 100, 150},
		{"zero colours", 3, 0, 100, 150},
		{"negative colours", 3, -2, 100, 150},
		{"zero qty", 3, 2, 0, 150},
		{"negative qty", 3, 2, -100, 150},
		{"negative price", 3, 2, 100, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.NCRCost(tc.copies, tc.colours, tc.qty, tc.price)
			if err == nil {
				t.Fatalf("got %d, want error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestNCROverflowRejected(t *testing.T) {
	cases := []struct {
		name    string
		copies  int
		colours int
		qty     int
		price   money.Piaster
	}{
		{"huge copies", math.MaxInt, 2, 1, 1},
		{"huge colours", 2, math.MaxInt, 1, 1},
		{"huge qty", 2, 1, math.MaxInt, 1},
		{"huge price", 2, 1, 1, money.Piaster(math.MaxInt64)},
		// Each factor is plausible alone; the product is not:
		// 1e6 x 1e6 x 1e6 x 10 = 1e19 > MaxInt64.
		{"composition", 1_000_000, 1_000_000, 1_000_000, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.NCRCost(tc.copies, tc.colours, tc.qty, tc.price)
			if err == nil {
				t.Fatalf("got %d, want overflow error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestBooksBasisMaths(t *testing.T) {
	// 200 pages x 50 books x 30 piasters = 300,000.
	got, err := pricing.BooksCost(200, 50, 30)
	if err != nil {
		t.Fatal(err)
	}
	if got != 300_000 {
		t.Fatalf("got %d, want 300000", got)
	}
}

func TestBooksZeroPriceAllowed(t *testing.T) {
	got, err := pricing.BooksCost(200, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestBooksValidation(t *testing.T) {
	cases := []struct {
		name  string
		pages int
		qty   int
		price money.Piaster
	}{
		{"zero pages", 0, 50, 30},
		{"negative pages", -200, 50, 30},
		{"zero qty", 200, 0, 30},
		{"negative qty", 200, -50, 30},
		{"negative price", 200, 50, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.BooksCost(tc.pages, tc.qty, tc.price)
			if err == nil {
				t.Fatalf("got %d, want error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestBooksOverflowRejected(t *testing.T) {
	cases := []struct {
		name  string
		pages int
		qty   int
		price money.Piaster
	}{
		{"huge pages", math.MaxInt, 2, 1},
		{"huge qty", 2, math.MaxInt, 1},
		{"huge price", 2, 1, money.Piaster(math.MaxInt64)},
		// 1e9 pages x 1e9 books x 10 piasters = 1e19 > MaxInt64.
		{"composition", 1_000_000_000, 1_000_000_000, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.BooksCost(tc.pages, tc.qty, tc.price)
			if err == nil {
				t.Fatalf("got %d, want overflow error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}
