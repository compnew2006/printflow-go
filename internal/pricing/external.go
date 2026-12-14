package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// ExternalCost costs work bought from an outside supplier as the
// external cost plus a margin percentage on that cost:
//
//	cost = externalCost + RoundHalfUp(externalCost x marginPct, 100)
//
// rounded half-up to whole piasters via money.RoundHalfUp. The
// margin IS this function's basis, so it is applied here; the
// result is the SELLING BASIS feeding Total for discount/VAT (a
// further profit percentage there is the caller's choice, none is
// added here). It is NOT the line's cost — the margin is profit —
// so callers must record the bought-in externalCost itself as the
// cost (finishBasisLineWithTrueCost), never this result.
//
// [يحتاج تحققًا] The exact formula is unconfirmed: the audit of the
// original records only that external work exists as a tab with an
// external-cost module, so this implements the basis maths only and
// invents no extra terms. The Stage 4 checkpoint must confirm from
// the original, and this function and its test must be updated if
// any answer differs:
//   - Is the margin a percentage on cost (as here) or on price?
//   - Is there a transport/handling fee on top?
//
// cost and marginPct must both be >= 0 (zero is allowed: zero cost
// costs 0, zero margin returns the cost unchanged). Inputs whose
// composition could overflow int64 piasters are rejected by
// checking with division before multiplying, never wrapped.
func ExternalCost(cost money.Piaster, marginPct int) (money.Piaster, error) {
	if cost < 0 {
		return 0, fmt.Errorf("pricing: external cost must be >= 0, got %d", cost)
	}
	if marginPct < 0 {
		return 0, fmt.Errorf("pricing: external margin percentage must be >= 0, got %d", marginPct)
	}
	if cost == 0 || marginPct == 0 {
		return cost, nil
	}

	// Margin amount = RoundHalfUp(cost x marginPct, 100). Reduce
	// the fraction marginPct/100 first, then split cost by the
	// denominator, so every multiplication can be checked with
	// division beforehand and only compositions whose margin (or
	// total) genuinely exceeds int64 are rejected — cost x
	// marginPct overflowing on its own is not enough to reject.
	num := int64(marginPct)
	den := int64(100)
	if g := gcd64(num, den); g > 1 {
		num /= g
		den /= g
	}
	// cost = q*den + r, num = nq*den + nr, so
	// cost x num / den = q*num + r*nq + r*nr/den, and only the
	// last term carries a fraction to round.
	q, r := int64(cost)/den, int64(cost)%den
	nq, nr := num/den, num%den

	if q > math.MaxInt64/num {
		return 0, errExternalOverflow(cost, marginPct)
	}
	margin := q * num
	if r > 0 && nq > math.MaxInt64/r {
		return 0, errExternalOverflow(cost, marginPct)
	}
	if term := r * nq; term > math.MaxInt64-margin {
		return 0, errExternalOverflow(cost, marginPct)
	} else {
		margin += term
	}
	// r < den <= 100 and nr < den <= 100, so r*nr cannot overflow.
	if term := money.RoundHalfUp(r*nr, den); term > math.MaxInt64-margin {
		return 0, errExternalOverflow(cost, marginPct)
	} else {
		margin += term
	}
	if margin > math.MaxInt64-int64(cost) {
		return 0, errExternalOverflow(cost, marginPct)
	}
	return cost + money.Piaster(margin), nil
}

func errExternalOverflow(cost money.Piaster, marginPct int) error {
	return fmt.Errorf("pricing: external cost %d piasters with %d%% margin exceeds the maximum allowed amount",
		cost, marginPct)
}
