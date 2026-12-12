package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// NCRCost costs an NCR (carbonless copy) job as copies x colours x
// qty x unit price:
//
//	cost = copies x colours x qty x unitPrice
//
// The result is a COST before profit — feed it to Total for
// profit/discount/VAT; none of those are applied here.
//
// [يحتاج تحققًا] The exact formula is unconfirmed: the audit of the
// original records only that NCR books exist as a tab, so this
// implements the basis maths only and invents no extra terms. The
// Stage 4 checkpoint must confirm from the original, and this
// function and its test must be updated if any answer differs:
//   - Is the price per book or per copy?
//   - Are there perforation/numbering fees?
//   - Do colours change the price (as the basis assumes) or not?
//
// copies, colours and qty must all be > 0 and unitPrice must be
// >= 0 (zero is allowed: a free job costs 0). Inputs whose
// composition could overflow int64 piasters are rejected by
// checking with division before each multiplication, never
// wrapped.
func NCRCost(copies, colours, qty int, unitPrice money.Piaster) (money.Piaster, error) {
	if copies <= 0 {
		return 0, fmt.Errorf("pricing: NCR copies must be > 0, got %d", copies)
	}
	if colours <= 0 {
		return 0, fmt.Errorf("pricing: NCR colours must be > 0, got %d", colours)
	}
	if qty <= 0 {
		return 0, fmt.Errorf("pricing: NCR qty must be > 0, got %d", qty)
	}
	if unitPrice < 0 {
		return 0, fmt.Errorf("pricing: NCR unit price must be >= 0, got %d", unitPrice)
	}
	if unitPrice == 0 {
		return 0, nil
	}
	if int64(copies) > math.MaxInt64/int64(colours) {
		return 0, errNCROverflow(copies, colours, qty, unitPrice)
	}
	pieces := int64(copies) * int64(colours)
	if pieces > math.MaxInt64/int64(qty) {
		return 0, errNCROverflow(copies, colours, qty, unitPrice)
	}
	pieces *= int64(qty)
	if pieces > math.MaxInt64/int64(unitPrice) {
		return 0, errNCROverflow(copies, colours, qty, unitPrice)
	}
	return money.Piaster(pieces * int64(unitPrice)), nil
}

func errNCROverflow(copies, colours, qty int, unitPrice money.Piaster) error {
	return fmt.Errorf("pricing: NCR cost for %d copies x %d colours x %d at %d piasters exceeds the maximum allowed amount",
		copies, colours, qty, unitPrice)
}
