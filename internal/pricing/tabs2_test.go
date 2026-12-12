package pricing_test

import (
	"math"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// Basis maths only until the Stage 4 checkpoint confirms the exact
// formulas from the original ([يحتاج تحققًا] on all three functions).

func TestSilkscreenBasisMaths(t *testing.T) {
	// 3 colours x 100 pieces x 250 piasters per colour = 75,000.
	got, err := pricing.SilkscreenCost(3, 100, 250)
	if err != nil {
		t.Fatal(err)
	}
	if got != 75_000 {
		t.Fatalf("got %d, want 75000", got)
	}
}

func TestSilkscreenZeroPriceAllowed(t *testing.T) {
	got, err := pricing.SilkscreenCost(4, 1000, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestSilkscreenValidation(t *testing.T) {
	cases := []struct {
		name    string
		colours int
		qty     int
		price   money.Piaster
	}{
		{"zero colours", 0, 100, 250},
		{"negative colours", -1, 100, 250},
		{"zero qty", 3, 0, 250},
		{"negative qty", 3, -100, 250},
		{"negative price", 3, 100, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.SilkscreenCost(tc.colours, tc.qty, tc.price)
			if err == nil {
				t.Fatalf("got %d, want error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestSilkscreenOverflowRejected(t *testing.T) {
	cases := []struct {
		name    string
		colours int
		qty     int
		price   money.Piaster
	}{
		{"huge colours", math.MaxInt, 2, 1},
		{"huge qty", 2, math.MaxInt, 1},
		{"huge price", 2, 1, money.Piaster(math.MaxInt64)},
		// Each factor is plausible alone; the product is not:
		// 1e6 x 1e6 x 1e7 = 1e19 > MaxInt64.
		{"composition", 1_000_000, 1_000_000, 10_000_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.SilkscreenCost(tc.colours, tc.qty, tc.price)
			if err == nil {
				t.Fatalf("got %d, want overflow error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestLaserBasisMaths(t *testing.T) {
	// 12.5 minutes x 800 piasters/minute = 10,000.
	got, err := pricing.LaserCost(12.5, 800, "أكريليك")
	if err != nil {
		t.Fatal(err)
	}
	if got != 10_000 {
		t.Fatalf("got %d, want 10000", got)
	}
}

func TestLaserAllKnownMaterials(t *testing.T) {
	// The material is validated/recorded only; it has no price effect
	// until the checkpoint confirms one ([يحتاج تحققًا]), so every
	// known material costs the same basis amount.
	for _, material := range []string{"أكريليك", "MDF", "خشب", "جلد", "زجاج", "معدن"} {
		got, err := pricing.LaserCost(10, 500, material)
		if err != nil {
			t.Fatalf("material %q: %v", material, err)
		}
		if got != 5_000 {
			t.Fatalf("material %q: got %d, want 5000", material, got)
		}
	}
}

func TestLaserRoundsHalfUpToPiasters(t *testing.T) {
	// 1.5 min x 333 = 499.5 piasters -> 500 (half up, not banker's).
	got, err := pricing.LaserCost(1.5, 333, "خشب")
	if err != nil {
		t.Fatal(err)
	}
	if got != 500 {
		t.Fatalf("got %d, want 500", got)
	}
	// 0.25 min x 333 = 83.25 piasters -> 83.
	got, err = pricing.LaserCost(0.25, 333, "خشب")
	if err != nil {
		t.Fatal(err)
	}
	if got != 83 {
		t.Fatalf("got %d, want 83", got)
	}
}

func TestLaserZeroPriceAllowed(t *testing.T) {
	got, err := pricing.LaserCost(30, 0, "MDF")
	if err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestLaserValidation(t *testing.T) {
	cases := []struct {
		name     string
		minutes  float64
		price    money.Piaster
		material string
	}{
		{"zero minutes", 0, 500, "خشب"},
		{"negative minutes", -5, 500, "خشب"},
		{"NaN minutes", math.NaN(), 500, "خشب"},
		{"infinite minutes", math.Inf(1), 500, "خشب"},
		{"negative price", 10, -1, "خشب"},
		{"empty material", 10, 500, ""},
		{"unknown material", 10, 500, "بلاستيك"},
		// Exact match only: no case-folding or trimming, so data
		// errors surface instead of being silently canonicalised.
		{"lowercase material", 10, 500, "mdf"},
		{"leading-space material", 10, 500, " خشب"},
		{"trailing-space material", 10, 500, "خشب "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.LaserCost(tc.minutes, tc.price, tc.material)
			if err == nil {
				t.Fatalf("got %d, want error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestLaserBelowResolutionRejected(t *testing.T) {
	// Minutes are scaled to micro-minutes; a positive duration below
	// that resolution errors rather than silently costing 0.
	got, err := pricing.LaserCost(1e-9, 500, "خشب")
	if err == nil {
		t.Fatalf("got %d, want below-resolution error", got)
	}
	if got != 0 {
		t.Fatalf("got %d on error, want 0", got)
	}
}

func TestLaserOverflowRejected(t *testing.T) {
	cases := []struct {
		name    string
		minutes float64
		price   money.Piaster
	}{
		{"huge price", 2, money.Piaster(math.MaxInt64)},
		{"huge minutes", 1e300, 1},
		// Boundary: float64(math.MaxInt64) rounds up to 2^63, so
		// minutes exactly at MaxInt64/1e6 slips past a ">" guard
		// and int64(minutes x 1e6) wraps to math.MinInt64. Must
		// error, never return a negative cost.
		{"overflow guard boundary", float64(math.MaxInt64) / 1_000_000, 1},
		{"just above overflow guard boundary", math.Nextafter(float64(math.MaxInt64)/1_000_000, math.Inf(1)), 1},
		// 1e9 minutes x 1e10 piasters/minute = 1e19 > MaxInt64.
		{"composition", 1e9, 10_000_000_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.LaserCost(tc.minutes, tc.price, "معدن")
			if err == nil {
				t.Fatalf("got %d, want overflow error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestCartonBasisMaths(t *testing.T) {
	// 500 pieces x 1,250 piasters = 625,000.
	got, err := pricing.CartonCost(500, 1250)
	if err != nil {
		t.Fatal(err)
	}
	if got != 625_000 {
		t.Fatalf("got %d, want 625000", got)
	}
}

func TestCartonZeroPriceAllowed(t *testing.T) {
	got, err := pricing.CartonCost(500, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestCartonValidation(t *testing.T) {
	cases := []struct {
		name  string
		qty   int
		price money.Piaster
	}{
		{"zero qty", 0, 1250},
		{"negative qty", -500, 1250},
		{"negative price", 500, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.CartonCost(tc.qty, tc.price)
			if err == nil {
				t.Fatalf("got %d, want error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestCartonOverflowRejected(t *testing.T) {
	cases := []struct {
		name  string
		qty   int
		price money.Piaster
	}{
		{"huge qty", math.MaxInt, 2},
		{"huge price", 2, money.Piaster(math.MaxInt64)},
		// 1e9 pieces x 1e10 piasters = 1e19 > MaxInt64.
		{"composition", 1_000_000_000, 10_000_000_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.CartonCost(tc.qty, tc.price)
			if err == nil {
				t.Fatalf("got %d, want overflow error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}
