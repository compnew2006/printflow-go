package handler

import (
	"errors"
	"fmt"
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
