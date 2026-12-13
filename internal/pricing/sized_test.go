package pricing_test

import (
	"testing"

	"printflow-go/internal/pricing"
)

// EgyPrint item 3 exact example: qty 2, 200x100 cm (=2 m² each),
// 50 EGP/m² (5000 piasters) -> 200 EGP = 20000 piasters.
func TestAreaCostExactExample(t *testing.T) {
	got, err := pricing.AreaCost(200, 100, 5000, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != 20000 {
		t.Fatalf("got %d, want 20000", got)
	}
}

// Quote example basis: qty 3, 100x50 cm (=0.5 m²), 80 EGP/m² -> 120 EGP.
func TestAreaCostQuoteExample(t *testing.T) {
	got, err := pricing.AreaCost(100, 50, 8000, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got != 12000 {
		t.Fatalf("got %d, want 12000", got)
	}
}

// Minimum billable area: 50x50 cm = 0.25 m² billed as 1 m².
func TestAreaCostMinBillable(t *testing.T) {
	got, err := pricing.AreaCost(50, 50, 5000, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got != 10000 {
		t.Fatalf("got %d, want 10000 (min 1m² x 50 x qty2)", got)
	}
	// Min below actual area changes nothing.
	got, err = pricing.AreaCost(200, 100, 5000, 1, 1)
	if err != nil || got != 10000 {
		t.Fatalf("got %d, %v; want 10000", got, err)
	}
}

// Linear metre: qty 3 x 250 cm x 40 EGP/linear-m = 3 x 2.5 x 40 = 300 EGP.
func TestLinearCost(t *testing.T) {
	got, err := pricing.LinearCost(250, 4000, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got != 30000 {
		t.Fatalf("got %d, want 30000", got)
	}
}

func TestSizedCostRejectsBadInputs(t *testing.T) {
	for _, tc := range []func() error{
		func() error { _, err := pricing.AreaCost(0, 100, 5000, 1, 0); return err },
		func() error { _, err := pricing.AreaCost(100, -5, 5000, 1, 0); return err },
		func() error { _, err := pricing.AreaCost(100, 100, -1, 1, 0); return err },
		func() error { _, err := pricing.AreaCost(100, 100, 5000, 0, 0); return err },
		func() error { _, err := pricing.AreaCost(100, 100, 5000, 1, -1); return err },
		func() error { _, err := pricing.LinearCost(0, 4000, 1); return err },
		func() error { _, err := pricing.LinearCost(100, 4000, 0); return err },
	} {
		if err := tc(); err == nil {
			t.Fatal("expected error, got nil")
		}
	}
}
