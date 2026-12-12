// Package pricing is the shared pricing pipeline: cost → profit →
// discount → VAT, in that order. Money is int64 piasters throughout —
// float appears only for physical dimensions in centimetres, never money.
package pricing

import (
	"errors"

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
// order), with the money returns zeroed.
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
	afterProfit = cost + money.Piaster(money.RoundHalfUp(int64(cost)*int64(profitPct), 100))
	if discount < 0 {
		discount = 0
	}
	if discount > afterProfit {
		discount = afterProfit
	}
	net = afterProfit - discount
	vat = money.Piaster(money.RoundHalfUp(int64(net)*int64(vatPct), 100))
	grand = net + vat
	return afterProfit, net, vat, grand, nil
}
