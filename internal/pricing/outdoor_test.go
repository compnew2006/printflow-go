package pricing_test

import (
	"math"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/pricing"
)

// Basis maths only until the Stage 4 checkpoint confirms the exact
// formula from the original ([يحتاج تحققًا]): area x price x qty.
// 2m x 1m at 5000 piasters/m² = 10000 piasters.
func TestOutdoorBasisMaths(t *testing.T) {
	got, err := pricing.OutdoorCost(2, 1, 5000, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got != 10000 {
		t.Fatalf("got %d, want 10000", got)
	}
}

func TestOutdoorQtyMultiplies(t *testing.T) {
	got, err := pricing.OutdoorCost(2, 1, 5000, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got != 30000 {
		t.Fatalf("got %d, want 30000", got)
	}
}

func TestOutdoorFractionalArea(t *testing.T) {
	// 1.5m x 0.5m = 0.75m²; 0.75 x 5000 x 2 = 7500.
	got, err := pricing.OutdoorCost(1.5, 0.5, 5000, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got != 7500 {
		t.Fatalf("got %d, want 7500", got)
	}
}

func TestOutdoorRoundsHalfUpToPiasters(t *testing.T) {
	// 0.5m² x 5001 = 2500.5 piasters -> 2501 (half up, not banker's).
	got, err := pricing.OutdoorCost(0.5, 1, 5001, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got != 2501 {
		t.Fatalf("got %d, want 2501", got)
	}
	// 0.25m² x 5001 = 1250.25 piasters -> 1250.
	got, err = pricing.OutdoorCost(0.5, 0.5, 5001, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1250 {
		t.Fatalf("got %d, want 1250", got)
	}
}

func TestOutdoorZeroPriceAllowed(t *testing.T) {
	got, err := pricing.OutdoorCost(2, 1, 0, 5)
	if err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

func TestOutdoorLargeValidJob(t *testing.T) {
	// 10m x 5m = 50m²; 50 x 10000 x 100 = 50,000,000 piasters.
	got, err := pricing.OutdoorCost(10, 5, 10000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got != 50_000_000 {
		t.Fatalf("got %d, want 50000000", got)
	}
}

func TestOutdoorValidation(t *testing.T) {
	cases := []struct {
		name          string
		width, height float64
		price         money.Piaster
		qty           int
	}{
		{"zero width", 0, 1, 5000, 1},
		{"negative width", -2, 1, 5000, 1},
		{"zero height", 2, 0, 5000, 1},
		{"negative height", 2, -1, 5000, 1},
		{"NaN width", math.NaN(), 1, 5000, 1},
		{"NaN height", 2, math.NaN(), 5000, 1},
		{"infinite width", math.Inf(1), 1, 5000, 1},
		{"infinite height", 2, math.Inf(1), 5000, 1},
		{"zero qty", 2, 1, 5000, 0},
		{"negative qty", 2, 1, 5000, -1},
		{"negative price", 2, 1, -1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.OutdoorCost(tc.width, tc.height, tc.price, tc.qty)
			if err == nil {
				t.Fatalf("got %d, want error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}

func TestOutdoorOverflowRejected(t *testing.T) {
	cases := []struct {
		name          string
		width, height float64
		price         money.Piaster
		qty           int
	}{
		// 2m² x MaxInt64 piasters/m² cannot fit int64 piasters.
		{"huge price", 2, 1, money.Piaster(math.MaxInt64), 1},
		// Qty alone pushes the composition past int64.
		{"huge qty", 2, 1, 5000, math.MaxInt},
		// Each factor is plausible alone; the product is not:
		// 1e6 m² x 1e12 piasters/m² x 1000.
		{"composition", 1000, 1000, 1_000_000_000_000, 1000},
		// Dimensions far beyond any print job.
		{"huge dimensions", 1e9, 1e9, 5000, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pricing.OutdoorCost(tc.width, tc.height, tc.price, tc.qty)
			if err == nil {
				t.Fatalf("got %d, want overflow error", got)
			}
			if got != 0 {
				t.Fatalf("got %d on error, want 0", got)
			}
		})
	}
}
