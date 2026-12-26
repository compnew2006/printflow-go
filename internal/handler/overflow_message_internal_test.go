package handler

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"printflow-go/internal/pricing"
)

// PR #283 evaluation follow-up: pricing.ErrOverflow must surface as the
// too-large message, never as the negative-profit / bad-offset messages
// (misleading if overflow ever becomes reachable past the handler caps).
func TestPricingErrMsgMapsOverflowToTooLarge(t *testing.T) {
	if got := pricingErrMsg(pricing.ErrOverflow, "fallback"); got != tooLargeMsg {
		t.Errorf("ErrOverflow mapped to %q, want tooLargeMsg", got)
	}
	if got := pricingErrMsg(fmt.Errorf("wrap: %w", pricing.ErrOverflow), "fallback"); got != tooLargeMsg {
		t.Errorf("wrapped ErrOverflow mapped to %q, want tooLargeMsg", got)
	}
	if got := pricingErrMsg(errors.New("negative profit"), "fallback"); got != "fallback" {
		t.Errorf("other error mapped to %q, want fallback", got)
	}
}

// Structural guard (PR #287 evaluation follow-up): every pricing.Total /
// pricing.OffsetCost call site in workorder.go must route its error through
// pricingErrMsg, so a future call site cannot silently resurrect the
// misleading overflow message. End-to-end overflow is unreachable past the
// handler caps, so this pins the wiring the unit test cannot.
func TestPricingCallSitesRouteThroughPricingErrMsg(t *testing.T) {
	src, err := os.ReadFile("workorder.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Count(string(src), "pricing.Total(") + strings.Count(string(src), "pricing.OffsetCost(")
	routed := strings.Count(string(src), "pricingErrMsg(err,")
	if calls == 0 || routed < calls {
		t.Errorf("pricing call sites = %d, pricingErrMsg(err, ...) routings = %d; every call site must route its error", calls, routed)
	}
}
