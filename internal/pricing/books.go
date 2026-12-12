package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// BooksCost costs a books & notes job as pages x qty x binding
// price:
//
//	cost = pages x qty x bindingPrice
//
// The result is a COST before profit — feed it to Total for
// profit/discount/VAT; none of those are applied here.
//
// [يحتاج تحققًا] The exact formula is unconfirmed: the audit of the
// original records only that books & notes exist as a tab, so this
// implements the basis maths only and invents no extra terms. The
// Stage 4 checkpoint must confirm from the original, and this
// function and its test must be updated if any answer differs:
//   - Is there a per-page print price separate from binding?
//   - Does cover type change the price?
//
// pages and qty must both be > 0 and bindingPrice must be >= 0
// (zero is allowed: a free job costs 0). Inputs whose composition
// could overflow int64 piasters are rejected by checking with
// division before each multiplication, never wrapped.
func BooksCost(pages, qty int, bindingPrice money.Piaster) (money.Piaster, error) {
	if pages <= 0 {
		return 0, fmt.Errorf("pricing: books pages must be > 0, got %d", pages)
	}
	if qty <= 0 {
		return 0, fmt.Errorf("pricing: books qty must be > 0, got %d", qty)
	}
	if bindingPrice < 0 {
		return 0, fmt.Errorf("pricing: books binding price must be >= 0, got %d", bindingPrice)
	}
	if bindingPrice == 0 {
		return 0, nil
	}
	if int64(pages) > math.MaxInt64/int64(qty) {
		return 0, errBooksOverflow(pages, qty, bindingPrice)
	}
	pieces := int64(pages) * int64(qty)
	if pieces > math.MaxInt64/int64(bindingPrice) {
		return 0, errBooksOverflow(pages, qty, bindingPrice)
	}
	return money.Piaster(pieces * int64(bindingPrice)), nil
}

func errBooksOverflow(pages, qty int, bindingPrice money.Piaster) error {
	return fmt.Errorf("pricing: books cost for %d pages x %d at %d piasters exceeds the maximum allowed amount",
		pages, qty, bindingPrice)
}
