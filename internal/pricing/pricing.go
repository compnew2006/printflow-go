// Package pricing is the shared pricing pipeline: cost → profit →
// discount → VAT, in that order. Money is int64 piasters throughout —
// float appears only for physical dimensions in centimetres, never money.
package pricing

import (
	"errors"
	"math"
	"math/bits"

	"printflow-go/internal/money"
)

// Line is one priced cost line.
type Line struct {
	Label string
	Cost  money.Piaster
}

// ErrNegativeCost is returned by Total when cost is negative.
// Negative cost is rejected, never clamped.
var ErrNegativeCost = errors.New("pricing: cost must be >= 0")

// ErrNegativeProfit is returned by Total when profitPct is negative.
// The profit floor is 0%: negative profit is rejected, never clamped.
var ErrNegativeProfit = errors.New("pricing: profit percentage must be >= 0")

// ErrNegativeVAT is returned by Total when vatPct is negative.
// Negative VAT is rejected, never clamped.
var ErrNegativeVAT = errors.New("pricing: VAT percentage must be >= 0")

// ErrOverflow is returned when an exact result would exceed int64
// piasters. Pricing guards itself: callers' business caps (the
// handler caps one line's cost at 1e14 piasters and profitPct at
// 1000) stay as product policy, but no caller — present or future —
// can make Total or OffsetCost wrap silently. Overflow is rejected,
// never clamped or wrapped.
var ErrOverflow = errors.New("pricing: amount too large")

// mulNonNeg returns a*b for a, b >= 0, or ok=false on int64 overflow.
func mulNonNeg(a, b int64) (int64, bool) {
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	if hi != 0 || lo > math.MaxInt64 {
		return 0, false
	}
	return int64(lo), true
}

// addNonNeg returns a+b for a, b >= 0, or ok=false on int64 overflow.
func addNonNeg(a, b int64) (int64, bool) {
	if a > math.MaxInt64-b {
		return 0, false
	}
	return a + b, true
}

// Total applies the pricing pipeline to cost:
//
//	afterProfit = cost + RoundHalfUp(cost*profitPct, 100)
//	net         = afterProfit - discount, with discount clamped to [0, afterProfit]
//	vat         = RoundHalfUp(net*vatPct, 100)
//	grand       = net + vat
//
// VAT is charged on the discounted net. cost, profitPct and vatPct
// must all be >= 0; a negative value returns ErrNegativeCost,
// ErrNegativeProfit or ErrNegativeVAT respectively (checked in that
// order), with the money returns zeroed. Any intermediate or final
// amount that would exceed int64 returns ErrOverflow, zeroed — the
// contract is enforced here, not delegated to callers.
func Total(cost money.Piaster, profitPct int, discount money.Piaster, vatPct int) (afterProfit, net, vat, grand money.Piaster, err error) {
	if cost < 0 {
		return 0, 0, 0, 0, ErrNegativeCost
	}
	if profitPct < 0 {
		return 0, 0, 0, 0, ErrNegativeProfit
	}
	if vatPct < 0 {
		return 0, 0, 0, 0, ErrNegativeVAT
	}
	profitProd, ok := mulNonNeg(int64(cost), int64(profitPct))
	if !ok {
		return 0, 0, 0, 0, ErrOverflow
	}
	after, ok := addNonNeg(int64(cost), money.RoundHalfUp(profitProd, 100))
	if !ok {
		return 0, 0, 0, 0, ErrOverflow
	}
	afterProfit = money.Piaster(after)
	if discount < 0 {
		discount = 0
	}
	if discount > afterProfit {
		discount = afterProfit
	}
	net = afterProfit - discount
	vatProd, ok := mulNonNeg(int64(net), int64(vatPct))
	if !ok {
		return 0, 0, 0, 0, ErrOverflow
	}
	vat = money.Piaster(money.RoundHalfUp(vatProd, 100))
	grandSum, ok := addNonNeg(int64(net), int64(vat))
	if !ok {
		return 0, 0, 0, 0, ErrOverflow
	}
	grand = money.Piaster(grandSum)
	return afterProfit, net, vat, grand, nil
}
