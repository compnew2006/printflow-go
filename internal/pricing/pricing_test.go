package pricing_test

import (
	"errors"
	"testing"

	"printflow-go/internal/money"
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
	after, net, vat, grand, err := pricing.Total(101000, -1, 0, 14)
	if !errors.Is(err, pricing.ErrNegativeProfit) {
		t.Fatalf("expected ErrNegativeProfit, got %v", err)
	}
	if after != 0 || net != 0 || vat != 0 || grand != 0 {
		t.Fatalf("money returns not zeroed on error: got %d %d %d %d", after, net, vat, grand)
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

func TestTotalNegativeCost(t *testing.T) {
	after, net, vat, grand, err := pricing.Total(-10000, 10, 0, 14)
	if !errors.Is(err, pricing.ErrNegativeCost) {
		t.Fatalf("expected ErrNegativeCost, got %v", err)
	}
	if after != 0 || net != 0 || vat != 0 || grand != 0 {
		t.Fatalf("money returns not zeroed on error: got %d %d %d %d", after, net, vat, grand)
	}
}

func TestTotalNegativeVAT(t *testing.T) {
	after, net, vat, grand, err := pricing.Total(10000, 10, 0, -14)
	if !errors.Is(err, pricing.ErrNegativeVAT) {
		t.Fatalf("expected ErrNegativeVAT, got %v", err)
	}
	if after != 0 || net != 0 || vat != 0 || grand != 0 {
		t.Fatalf("money returns not zeroed on error: got %d %d %d %d", after, net, vat, grand)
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

func TestTotalBoundaries(t *testing.T) {
	cases := []struct {
		name                                   string
		cost                                   money.Piaster
		profitPct                              int
		discount                               money.Piaster
		vatPct                                 int
		wantAfter, wantNet, wantVAT, wantGrand money.Piaster
	}{
		// profitPct 0: afterProfit == cost, VAT on full net.
		{"zero profit", 10000, 0, 0, 14, 10000, 10000, 1400, 11400},
		// vatPct 0: grand == net.
		{"zero VAT", 10000, 10, 0, 0, 11000, 11000, 0, 11000},
		// discount == afterProfit: net, VAT and grand all 0.
		{"discount equals afterProfit", 10000, 10, 11000, 14, 11000, 0, 0, 0},
		// Exact .5 half-up on profit: 1050*5/100 = 52.5 -> 53.
		{"half-up profit", 1050, 5, 0, 0, 1103, 1103, 0, 1103},
		// Exact .5 half-up on VAT: 1050*5/100 = 52.5 -> 53.
		{"half-up VAT", 1050, 0, 0, 5, 1050, 1050, 53, 1103},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			after, net, vat, grand, err := pricing.Total(tc.cost, tc.profitPct, tc.discount, tc.vatPct)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if after != tc.wantAfter || net != tc.wantNet || vat != tc.wantVAT || grand != tc.wantGrand {
				t.Fatalf("got %d %d %d %d, want %d %d %d %d",
					after, net, vat, grand,
					tc.wantAfter, tc.wantNet, tc.wantVAT, tc.wantGrand)
			}
		})
	}
}
