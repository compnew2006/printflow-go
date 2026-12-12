package pricing_test

import (
	"testing"

	"printflow-go/internal/pricing"
)

func TestTotalPipeline(t *testing.T) {
	after, net, vat, grand, err := pricing.Total(101000, 20, 12120, 14)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if after != 121200 || net != 109080 || vat != 15271 || grand != 124351 {
		t.Fatalf("got %d %d %d %d", after, net, vat, grand)
	}
}

func TestTotalNegativeProfit(t *testing.T) {
	if _, _, _, _, err := pricing.Total(101000, -1, 0, 14); err == nil {
		t.Fatal("expected error for negative profitPct, got nil")
	}
}

func TestTotalDiscountAboveAfterProfitClamps(t *testing.T) {
	after, net, vat, grand, err := pricing.Total(10000, 10, 999999, 14)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if after != 11000 || net != 0 || vat != 0 || grand != 0 {
		t.Fatalf("got %d %d %d %d, want 11000 0 0 0", after, net, vat, grand)
	}
}

func TestTotalNegativeDiscountClampsToZero(t *testing.T) {
	after, net, vat, grand, err := pricing.Total(10000, 10, -500, 14)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// afterProfit 11000, discount clamped to 0, VAT 14% of 11000 = 1540.
	if after != 11000 || net != 11000 || vat != 1540 || grand != 12540 {
		t.Fatalf("got %d %d %d %d, want 11000 11000 1540 12540", after, net, vat, grand)
	}
}
