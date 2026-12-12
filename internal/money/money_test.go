package money_test

import (
	"testing"

	"printflow-go/internal/money"
)

func TestRoundHalfUp(t *testing.T) {
	if got := money.RoundHalfUp(152500, 1000); got != 153 {
		t.Fatalf("got %d, want 153", got)
	}
	if got := money.RoundHalfUp(152499, 1000); got != 152 {
		t.Fatalf("got %d, want 152", got)
	}
	if got := money.RoundHalfUp(152712, 1000); got != 153 {
		t.Fatalf("got %d, want 153", got)
	}
}

func TestPiasterString(t *testing.T) {
	if got := money.Piaster(124351).String(); got != "1243.51" {
		t.Fatalf("got %q, want %q", got, "1243.51")
	}
	if got := money.Piaster(0).String(); got != "0.00" {
		t.Fatalf("got %q, want %q", got, "0.00")
	}
}
