package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// CartonCost costs a carton job as qty x unit price:
//
//	cost = qty x unitPrice
//
// The result is a COST before profit — feed it to Total for
// profit/discount/VAT; none of those are applied here.
//
// [يحتاج تحققًا] The exact formula is unconfirmed: the audit of the
// original records only that carton exists as a tab, so this
// implements the basis maths only and invents no extra terms. The
// Stage 4 checkpoint must confirm from the original, and this
// function and its test must be updated if any answer differs:
//   - Is there a die-cut (or setup) fee?
//   - Does the per-piece price tier by quantity?
//   - Is there a minimum quantity (or a minimum charge)?
//
// qty must be > 0 and unitPrice must be >= 0 (zero is allowed: a
// free job costs 0). Inputs whose composition could overflow int64
// piasters are rejected by checking with division before
// multiplying, never wrapped.
func CartonCost(qty int, unitPrice money.Piaster) (money.Piaster, error) {
	if qty <= 0 {
		return 0, fmt.Errorf("pricing: carton qty must be > 0, got %d", qty)
	}
	if unitPrice < 0 {
		return 0, fmt.Errorf("pricing: carton unit price must be >= 0, got %d", unitPrice)
	}
	if unitPrice == 0 {
		return 0, nil
	}
	if int64(qty) > math.MaxInt64/int64(unitPrice) {
		return 0, fmt.Errorf("pricing: carton cost for %d pieces at %d piasters exceeds the maximum allowed amount",
			qty, unitPrice)
	}
	return money.Piaster(int64(qty) * int64(unitPrice)), nil
}
