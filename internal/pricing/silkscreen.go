package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// SilkscreenCost costs a silkscreen job as colours x qty x price:
//
//	cost = colours x qty x pricePerColour
//
// The result is a COST before profit — feed it to Total for
// profit/discount/VAT; none of those are applied here.
//
// [يحتاج تحققًا] The exact formula is unconfirmed: the audit of the
// original records only that silkscreen exists as a tab, and
// per-colour pricing is the plan's basis, so this implements the
// basis maths only and invents no extra terms. The Stage 4
// checkpoint must confirm from the original, and this function and
// its test must be updated if any answer differs:
//   - Is there a screen/setup fee per colour?
//   - Is there a minimum quantity (or a minimum charge)?
//   - Does the per-colour price tier by quantity?
//
// colours and qty must be > 0 and pricePerColour must be >= 0 (zero
// is allowed: a free job costs 0). Inputs whose composition could
// overflow int64 piasters are rejected by checking with division
// before each multiplication, never wrapped.
func SilkscreenCost(colours, qty int, pricePerColour money.Piaster) (money.Piaster, error) {
	if colours <= 0 {
		return 0, fmt.Errorf("pricing: silkscreen colours must be > 0, got %d", colours)
	}
	if qty <= 0 {
		return 0, fmt.Errorf("pricing: silkscreen qty must be > 0, got %d", qty)
	}
	if pricePerColour < 0 {
		return 0, fmt.Errorf("pricing: silkscreen price per colour must be >= 0, got %d", pricePerColour)
	}
	if pricePerColour == 0 {
		return 0, nil
	}
	if int64(colours) > math.MaxInt64/int64(qty) {
		return 0, errSilkscreenOverflow(colours, qty, pricePerColour)
	}
	pieces := int64(colours) * int64(qty)
	if pieces > math.MaxInt64/int64(pricePerColour) {
		return 0, errSilkscreenOverflow(colours, qty, pricePerColour)
	}
	return money.Piaster(pieces * int64(pricePerColour)), nil
}

func errSilkscreenOverflow(colours, qty int, pricePerColour money.Piaster) error {
	return fmt.Errorf("pricing: silkscreen cost for %d colours x %d pieces at %d piasters per colour exceeds the maximum allowed amount",
		colours, qty, pricePerColour)
}
